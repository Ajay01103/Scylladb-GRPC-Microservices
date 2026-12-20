package collab

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"go.uber.org/zap"

	pb "github.com/Ajay01103/go-notion/notes/gen/pb"
	"github.com/Ajay01103/go-notion/notes/internal/apperr"
	"github.com/Ajay01103/go-notion/notes/internal/authz"
	"github.com/Ajay01103/go-notion/notes/internal/notes"
	"github.com/Ajay01103/go-notion/notes/internal/tickets"
)

const ProtocolVersion = 1

type Server struct {
	cfg      Config
	manager  *Manager
	tickets  *tickets.Store
	notes    *notes.Service
	authz    *authz.Service
	logger   *zap.Logger
	upgrader websocket.Upgrader
}

func NewServer(cfg Config, manager *Manager, ticketStore *tickets.Store, notesSvc *notes.Service, az *authz.Service, logger *zap.Logger) *Server {
	cfg.applyDefaults()
	s := &Server{
		cfg:     cfg,
		manager: manager,
		tickets: ticketStore,
		notes:   notesSvc,
		authz:   az,
		logger:  logger,
	}
	s.upgrader = websocket.Upgrader{
		ReadBufferSize:  4096,
		WriteBufferSize: 4096,
		Subprotocols:    []string{"collab.v1"},
		CheckOrigin: func(r *http.Request) bool {
			origin := strings.TrimRight(r.Header.Get("Origin"), "/")
			if origin == "" {
				return false
			}
			for _, allowed := range cfg.AllowedOrigins {
				if strings.TrimRight(allowed, "/") == origin {
					return true
				}
			}
			return false
		},
	}
	return s
}

// HandleWS serves /collab/v1/{docId}.
func (s *Server) HandleWS(w http.ResponseWriter, r *http.Request, docIDStr string) {
	docID, err := uuid.Parse(docIDStr)
	if err != nil {
		http.Error(w, "invalid doc id", http.StatusBadRequest)
		return
	}

	origin := strings.TrimRight(r.Header.Get("Origin"), "/")
	originOK := false
	if origin != "" {
		for _, allowed := range s.cfg.AllowedOrigins {
			if strings.TrimRight(allowed, "/") == origin {
				originOK = true
				break
			}
		}
	}
	if !originOK {
		http.Error(w, "forbidden origin", http.StatusForbidden)
		return
	}

	ticket := r.URL.Query().Get("ticket")
	userID, err := s.tickets.Redeem(r.Context(), ticket, docID)
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	role, err := s.notes.ResolveRole(r.Context(), docID, userID)
	if err != nil {
		if apperr.CodeOf(err) == apperr.CodeNotFound {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		s.logger.Error("collab role check failed", zap.Error(err), zap.String("doc_id", docID.String()))
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if role.Rank() < authz.RoleViewer.Rank() {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}

	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		s.logger.Debug("collab upgrade failed", zap.Error(err))
		return
	}
	conn.SetReadLimit(int64(s.cfg.MaxFrameBytes))

	// First frame must be Hello (protocol negotiation).
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	msgType, payload, err := conn.ReadMessage()
	if err != nil || msgType != websocket.BinaryMessage {
		_ = conn.Close()
		return
	}
	var cf clientFrame
	if err := decodeClientFrame(payload, &cf); err != nil || cf.kind != clientFrameHello {
		_ = conn.WriteMessage(websocket.BinaryMessage, errorFrame("INVALID_FRAME", "hello frame required", true))
		_ = conn.Close()
		return
	}
	hello := cf.hello
	if hello == nil {
		hello = &pb.Hello{}
	}
	if hello.GetProtocolVersion() > ProtocolVersion {
		_ = conn.WriteMessage(websocket.BinaryMessage, errorFrame("UPGRADE_REQUIRED", "client protocol is newer than server", true))
		_ = conn.WriteControl(websocket.CloseMessage,
			websocket.FormatCloseMessage(4002, "UPGRADE_REQUIRED"), time.Now().Add(2*time.Second))
		_ = conn.Close()
		return
	}
	_ = conn.SetReadDeadline(time.Time{})

	p := &peer{
		conn:              &connShim{conn: conn},
		send:              make(chan []byte, 256),
		userID:            userID,
		role:              role,
		awarenessClientID: hello.GetAwarenessClientId(),
		pushLimiter:       newTokenBucket(200, 200),
		byteLimiter:       newTokenBucket(4<<20, 4<<20),
	}

	// manager.Join blocks running readPump; run it in this handler goroutine.
	ctx := r.Context()
	if err := s.manager.Join(ctx, docID, p, hello); err != nil {
		s.logger.Warn("collab join failed", zap.String("doc_id", docID.String()), zap.Error(err))
		_ = conn.WriteMessage(websocket.BinaryMessage, errorFrame("RESYNC", "owner unavailable; retry", true))
		_ = conn.Close()
	}
}

var _ = errors.Is
var _ = context.Background
