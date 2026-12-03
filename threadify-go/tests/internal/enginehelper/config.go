package enginehelper

import (
	"github.com/threadify/engine/internal/config"
)

func GenerateTestConfig(pgConn, natsURL string, jwksURL string) (*config.Config, error) {
	// Create a minimal config for testing
	cfg := &config.Config{}

	// Basic server config
	cfg.Server.Host = "127.0.0.1"
	cfg.Server.Port = 0 // Let httptest.NewServer decide

	// Postgres
	cfg.Postgres.URL = pgConn
	cfg.Postgres.MaxConnections = 10

	// These tests explicitly use their shared external broker and seed persistence themselves.
	cfg.RuntimeMode = "engine"
	cfg.NATS.Mode = "external"
	cfg.NATS.URL = natsURL
	cfg.NATS.StreamName = "NOTIFICATIONS"
	cfg.NATS.ConsumerAckWaitSeconds = 1
	cfg.NATS.ConsumerMaxDeliver = 3
	cfg.NATS.PoolSize = 1
	cfg.NATS.AckWaitSeconds = 30

	// Security
	cfg.Security.HashChainSecrets = map[string]string{"1.0": "test-secret"}
	cfg.Security.HashChainCurrentVersion = "1.0"

	// JWT
	cfg.JWT.Secret = "test-jwt-secret"
	cfg.JWT.Issuer = "threadify-test"
	cfg.JWT.Audience = "threadify-engine-test"
	cfg.JWT.ExpirationHours = 24

	// JWKS
	cfg.JWKS.URL = jwksURL + "/auth/v1/.well-known/jwks.json"
	cfg.JWKS.Audience = "authenticated"
	cfg.JWKS.Issuer = jwksURL

	// Notification System
	cfg.NotificationSystem.DefaultScope = "participant"
	cfg.NotificationSystem.Scopes = map[string]config.ScopeConfig{
		"owner": {
			Permissions: []string{"read", "write", "admin"},
		},
		"participant": {
			Permissions: []string{"read", "write"},
		},
		"external": {
			Permissions: []string{"read"},
		},
	}

	// Cache
	cfg.Cache.ContractTTLMs = 1000

	return cfg, nil
}
