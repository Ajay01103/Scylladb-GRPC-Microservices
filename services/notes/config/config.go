package config

import (
	"strings"

	"github.com/spf13/viper"
)

type Config struct {
	GRPCPort                string
	ScyllaHosts             []string
	ScyllaPort              int
	ScyllaUsername          string
	ScyllaPassword          string
	ScyllaDatacenter        string
	ScyllaReplicationFactor int
	JWKSEndpoint            string
	S3Endpoint              string
	S3Bucket                string
	S3Region                string
	S3AccessKeyID           string
	S3SecretAccessKey       string

	// Collaboration (collab-svc runs in this process, /collab/v1/{docId})
	RedisURL       string
	NodeID         string
	CollabWSURL      string
	FrontendOrigin   string
	MaxFrameBytes    int
	MaxUpdateBytes   int
	InternalRPCToken string
}

func Load() (*Config, error) {
	viper.SetDefault("GRPC_PORT", "9092")
	viper.SetDefault("SCYLLA_HOSTS", "localhost")
	viper.SetDefault("SCYLLA_PORT", 9042)
	viper.SetDefault("SCYLLA_USERNAME", "cassandra")
	viper.SetDefault("SCYLLA_PASSWORD", "cassandra")
	viper.SetDefault("SCYLLA_DATACENTER", "datacenter1")
	viper.SetDefault("SCYLLA_REPLICATION_FACTOR", 1)
	viper.SetDefault("JWKS_ENDPOINT", "http://localhost:50051/.well-known/jwks.json")
	viper.SetDefault("S3_ENDPOINT", "http://localhost:9000")
	viper.SetDefault("S3_BUCKET", "uploads")
	viper.SetDefault("S3_REGION", "us-east-1")
	viper.SetDefault("AWS_ACCESS_KEY_ID", "rustfsadmin")
	viper.SetDefault("AWS_SECRET_ACCESS_KEY", "rustfsadmin")
	viper.SetDefault("REDIS_URL", "redis://localhost:6379")
	viper.SetDefault("NODE_ID", "collab-node-1")
	viper.SetDefault("COLLAB_WS_URL", "ws://localhost:9092")
	viper.SetDefault("FRONTEND_ORIGIN", "http://localhost:3000,http://127.0.0.1:3000")
	viper.SetDefault("MAX_FRAME_BYTES", 2<<20)
	viper.SetDefault("MAX_UPDATE_BYTES", 1<<20)
	viper.SetDefault("INTERNAL_RPC_TOKEN", "dev-internal-token")

	viper.AutomaticEnv()

	return &Config{
		GRPCPort:                viper.GetString("GRPC_PORT"),
		ScyllaHosts:             []string{viper.GetString("SCYLLA_HOSTS")},
		ScyllaPort:              viper.GetInt("SCYLLA_PORT"),
		ScyllaUsername:          viper.GetString("SCYLLA_USERNAME"),
		ScyllaPassword:          viper.GetString("SCYLLA_PASSWORD"),
		ScyllaDatacenter:        viper.GetString("SCYLLA_DATACENTER"),
		ScyllaReplicationFactor: viper.GetInt("SCYLLA_REPLICATION_FACTOR"),
		JWKSEndpoint:            viper.GetString("JWKS_ENDPOINT"),
		S3Endpoint:              viper.GetString("S3_ENDPOINT"),
		S3Bucket:                viper.GetString("S3_BUCKET"),
		S3Region:                viper.GetString("S3_REGION"),
		S3AccessKeyID:           viper.GetString("AWS_ACCESS_KEY_ID"),
		S3SecretAccessKey:       viper.GetString("AWS_SECRET_ACCESS_KEY"),
		RedisURL:                viper.GetString("REDIS_URL"),
		NodeID:                  viper.GetString("NODE_ID"),
		CollabWSURL:             viper.GetString("COLLAB_WS_URL"),
		FrontendOrigin:          viper.GetString("FRONTEND_ORIGIN"),
		MaxFrameBytes:           viper.GetInt("MAX_FRAME_BYTES"),
		MaxUpdateBytes:          viper.GetInt("MAX_UPDATE_BYTES"),
		InternalRPCToken:        viper.GetString("INTERNAL_RPC_TOKEN"),
	}, nil
}

func (c *Config) AllowedOrigins() []string {
	parts := strings.Split(c.FrontendOrigin, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}
