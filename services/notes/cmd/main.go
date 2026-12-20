package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"connectrpc.com/connect"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/gocql/gocql"
	"go.uber.org/zap"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/h2c"

	authpb "github.com/Ajay01103/go-notion/auth/gen/pb"
	authpbconnect "github.com/Ajay01103/go-notion/auth/gen/pb/pbconnect"
	notesconfig "github.com/Ajay01103/go-notion/notes/config"
	"github.com/Ajay01103/go-notion/notes/db"
	"github.com/Ajay01103/go-notion/notes/gen/pb/pbconnect"
	"github.com/Ajay01103/go-notion/notes/internal/assets"
	"github.com/Ajay01103/go-notion/notes/internal/authz"
	"github.com/Ajay01103/go-notion/notes/internal/collab"
	"github.com/Ajay01103/go-notion/notes/internal/collab/store"
	"github.com/Ajay01103/go-notion/notes/internal/notes"
	s3svc "github.com/Ajay01103/go-notion/notes/internal/s3"
	"github.com/Ajay01103/go-notion/notes/internal/tickets"
	"github.com/Ajay01103/go-notion/notes/server"
	"github.com/Ajay01103/go-notion/pkg/interceptor"
	"github.com/Ajay01103/go-notion/pkg/jwks"
	pkglogger "github.com/Ajay01103/go-notion/pkg/logger"
	"github.com/Ajay01103/go-notion/pkg/redisclient"
	"github.com/Ajay01103/go-notion/pkg/token"
	workspaceconnect "github.com/Ajay01103/go-notion/workspace/gen/pb/pbconnect"
)

func corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Connect-Protocol-Version, Authorization, Connect-Timeout-Ms")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusOK)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "notes service exited with error: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	logger := pkglogger.New()
	defer logger.Sync()

	undo := zap.ReplaceGlobals(logger)
	defer undo()

	cfg, err := notesconfig.Load()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	session, err := db.Connect(ctx, db.Config{
		Hosts:             cfg.ScyllaHosts,
		Port:              cfg.ScyllaPort,
		Username:          cfg.ScyllaUsername,
		Password:          cfg.ScyllaPassword,
		Consistency:       gocql.LocalQuorum,
		Datacenter:        cfg.ScyllaDatacenter,
		ReplicationFactor: cfg.ScyllaReplicationFactor,
	})
	cancel()
	if err != nil {
		return fmt.Errorf("connect to scylladb: %w", err)
	}
	defer session.Close()

	ctx, cancel = context.WithTimeout(context.Background(), 30*time.Second)
	hasMigrations, err := db.Migrate(ctx, session)
	cancel()
	if err != nil {
		return fmt.Errorf("run migrations: %w", err)
	}
	if hasMigrations {
		logger.Info("database migrations applied successfully")
	}

	rdb, err := redisclient.NewClientFromURL(cfg.RedisURL)
	if err != nil {
		return fmt.Errorf("create redis client: %w", err)
	}
	defer rdb.Close()

	jwksStore := jwks.NewScyllaStore(session)
	jwksCtx, jwksCancel := context.WithCancel(context.Background())
	defer jwksCancel()
	jwksCache, err := jwks.New(jwksCtx,
		jwks.WithJWKSURL(cfg.JWKSEndpoint),
		jwks.WithFetchTimeout(10*time.Second),
		jwks.WithRefreshInterval(1*time.Hour),
		jwks.WithMinRefreshInterval(15*time.Minute),
		jwks.WithScyllaDB(jwksStore, "notes"),
	)
	if err != nil {
		return fmt.Errorf("create jwks cache: %w", err)
	}
	jwksVerifier := jwks.NewVerifier(jwksCache, token.TokenIssuer, token.TokenAudience)

	s3awscfg, err := config.LoadDefaultConfig(context.Background(),
		config.WithRegion(cfg.S3Region),
		config.WithEndpointResolverWithOptions(aws.EndpointResolverWithOptionsFunc(
			func(service, region string, options ...any) (aws.Endpoint, error) {
				return aws.Endpoint{URL: cfg.S3Endpoint, HostnameImmutable: true}, nil
			},
		)),
		config.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(cfg.S3AccessKeyID, cfg.S3SecretAccessKey, "")),
	)
	if err != nil {
		return fmt.Errorf("load s3 config: %w", err)
	}
	s3client := s3.NewFromConfig(s3awscfg, func(o *s3.Options) {
		o.UsePathStyle = true
	})
	s3Presigner := s3svc.New(s3client, cfg.S3Bucket)

	// Authz goes through workspace-svc gRPC; notes never reads workspace_ks.
	// Internal RPCs carry a shared service token because there is no end-user
	// bearer token on the WebSocket/worker paths.
	internalAuth := connect.UnaryInterceptorFunc(func(next connect.UnaryFunc) connect.UnaryFunc {
		return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
			req.Header().Set("X-Internal-Token", cfg.InternalRPCToken)
			return next(ctx, req)
		}
	})
	workspaceClient := workspaceconnect.NewWorkspaceServiceClient(http.DefaultClient, workspaceRPCURL(), connect.WithGRPC(), connect.WithInterceptors(internalAuth))
	authzSvc := authz.New(workspaceClient)

	notesSvc := notes.New(session, logger, authzSvc, rdb)
	assetsSvc := assets.New(session, logger, notesSvc, s3Presigner)
	ticketStore := tickets.New(rdb)

	// collab-svc: sequenced relay + durable log, no Yjs parsing in Go.
	restoreCtx, restoreCancel := context.WithCancel(context.Background())
	defer restoreCancel()
	collabCfg := collab.Config{
		NodeID:             cfg.NodeID,
		MaxFrameBytes:      cfg.MaxFrameBytes,
		MaxUpdateBytes:     cfg.MaxUpdateBytes,
		MaxConnsPerUserDoc: 8,
		AllowedOrigins:     cfg.AllowedOrigins(),
		IdleTimeout:        30 * time.Second,
		LeaseTTL:           15 * time.Second,
	}
	collabStore := store.New(session)
	collabManager := collab.NewManager(collabCfg, logger, collabStore, notesSvc, authzSvc, ticketStore, rdb)
	collabManager.StartRestoreSubscriber(restoreCtx)
	collabServer := collab.NewServer(collabCfg, collabManager, ticketStore, notesSvc, authzSvc, logger)

	notesServer := server.New(notesSvc, assetsSvc, ticketStore, cfg.CollabWSURL)

	loggingInterceptor := interceptor.NewLoggingInterceptor(logger)
	authClient := authpbconnect.NewAuthServiceClient(http.DefaultClient, authRPCURL(), connect.WithGRPC())
	revocationChecker := interceptor.TokenRevocationCheckerFunc(func(ctx context.Context, rawToken string) error {
		response, err := authClient.ValidateToken(ctx, connect.NewRequest(&authpb.ValidateTokenRequest{AccessToken: rawToken}))
		if err != nil {
			return err
		}
		if !response.Msg.GetValid() {
			return errors.New("access token is revoked")
		}
		return nil
	})
	authInterceptor := interceptor.NewAuthInterceptorWithRevocation(jwksVerifier, revocationChecker)

	mux := http.NewServeMux()
	path, handler := pbconnect.NewNotesServiceHandler(
		notesServer,
		connect.WithInterceptors(authInterceptor, loggingInterceptor),
	)
	mux.Handle(path, corsMiddleware(handler))

	// Collaboration WebSocket endpoint: /collab/v1/{docId}?ticket=...
	mux.HandleFunc("GET /collab/v1/{docId}", func(w http.ResponseWriter, r *http.Request) {
		collabServer.HandleWS(w, r, r.PathValue("docId"))
	})

	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})

	addr := fmt.Sprintf(":%s", cfg.GRPCPort)
	srv := &http.Server{Addr: addr, Handler: h2c.NewHandler(mux, &http2.Server{})}
	serverErrCh := make(chan error, 1)

	go func() {
		logger.Info("NOTES SERVICE started at ConnectRPC server", zap.String("addr", addr))
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			serverErrCh <- err
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(quit)

	select {
	case err := <-serverErrCh:
		return fmt.Errorf("listen and serve: %w", err)
	case <-quit:
	}

	ctx, cancel = context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Drain all rooms: writers finish, leases are released, sockets close.
	restoreCancel()
	collabManager.Shutdown(ctx)

	if err := srv.Shutdown(ctx); err != nil {
		return fmt.Errorf("graceful shutdown: %w", err)
	}
	return nil
}

func authRPCURL() string {
	if value := os.Getenv("AUTH_RPC_URL"); value != "" {
		return value
	}
	return "http://localhost:50051"
}

func workspaceRPCURL() string {
	if value := os.Getenv("WORKSPACE_RPC_URL"); value != "" {
		return value
	}
	return "http://localhost:9091"
}
