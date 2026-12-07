package config

import (
	"threadify-go/shared/registry"
	"time"
)

// Config represents the complete application configuration
type Config struct {
	// Invocation-only settings are never accepted from YAML.
	ConfigPath          string                   `yaml:"-" mapstructure:"-"`
	WithAgent           bool                     `yaml:"-" mapstructure:"-"`
	AgentVersion        string                   `yaml:"-" mapstructure:"-"`
	AgentCacheDir       string                   `yaml:"-" mapstructure:"-"`
	AgentRuntimeArchive string                   `yaml:"-" mapstructure:"-"`
	AI                  *AIConfig                `yaml:"ai" mapstructure:"ai"`
	Classifier          ClassifierConfig         `yaml:"classifier" mapstructure:"classifier"`
	LicenseKey          string                   `yaml:"license_key" mapstructure:"license_key"`
	Registry            registry.Config          `yaml:"registry" mapstructure:"registry"` // legacy registry.* keys; resolved by applyLicenseSettings
	RuntimeMode         string                   `yaml:"runtime_mode" mapstructure:"runtime_mode"`
	Server              ServerConfig             `yaml:"server" mapstructure:"server"`
	Postgres            PostgresConfig           `yaml:"postgres" mapstructure:"postgres"`
	JWT                 JWTConfig                `yaml:"jwt" mapstructure:"jwt"`
	Auth                AuthConfig               `yaml:"auth" mapstructure:"auth"`
	Cache               CacheConfig              `yaml:"cache" mapstructure:"cache"`
	Logging             LoggingConfig            `yaml:"logging" mapstructure:"logging"`
	Timeouts            TimeoutsConfig           `yaml:"timeouts" mapstructure:"timeouts"`
	NotificationSystem  NotificationSystemConfig `yaml:"notification_system" mapstructure:"notification_system"`
	Archiver            ArchiverConfig           `yaml:"archiver" mapstructure:"archiver"`
	NATS                NATSConfig               `yaml:"nats" mapstructure:"nats"`
	Security            SecurityConfig           `yaml:"security" mapstructure:"security"`
	WebSocket           WebSocketConfig          `yaml:"websocket" mapstructure:"websocket"`
	Performance         PerformanceConfig        `yaml:"performance" mapstructure:"performance"`
	JWKS                JWKSSettings             `yaml:"jwks" mapstructure:"jwks"`
	Rules               RulesConfig              `yaml:"rules" mapstructure:"rules"`
	Workflows           WorkflowsConfig          `yaml:"workflows" mapstructure:"workflows"`
	OTel                OTelConfig               `yaml:"otel" mapstructure:"otel"`
}

// OTelConfig configures size- and time-based batch buffering for OTLP trace ingestion.
type OTelConfig struct {
	BufferSize      int `yaml:"buffer_size" mapstructure:"buffer_size"`             // Max trace groups buffered before immediate flush (default: 64)
	MaxBufferSpans  int `yaml:"max_buffer_spans" mapstructure:"max_buffer_spans"`   // Max spans buffered before immediate flush (default: 512)
	FlushIntervalMs int `yaml:"flush_interval_ms" mapstructure:"flush_interval_ms"` // Fallback time flush when buffer_size isn't full (default: 15ms)
}

// WorkflowsConfig configures hosted workflow secrets, env allowlisting and
// outbound HTTP egress.
type WorkflowsConfig struct {
	// Secrets and AllowedSecretEnv are installation-wide. Only workflows in the
	// default team can read them unless ShareGlobalSecrets is true.
	Secrets          map[string]string `yaml:"secrets" mapstructure:"secrets"`
	AllowedSecretEnv []string          `yaml:"allowed_secret_env" mapstructure:"allowed_secret_env"`
	// TeamSecrets holds per-team secrets keyed by team slug or ID.
	TeamSecrets map[string]map[string]string `yaml:"team_secrets" mapstructure:"team_secrets"`
	// ShareGlobalSecrets lets workflows in every team read Secrets and AllowedSecretEnv.
	ShareGlobalSecrets bool `yaml:"share_global_secrets" mapstructure:"share_global_secrets"`
	// HTTP controls where ctx.http(...) may connect.
	HTTP WorkflowHTTPConfig `yaml:"http" mapstructure:"http"`
}

// WorkflowHTTPConfig is the egress policy for hosted workflow ctx.http(...) calls.
// Public hosts are reachable by default. Loopback, private and link-local
// addresses are blocked unless the host is listed in an allowlist (or
// AllowPrivateNetworks is set); cloud metadata addresses are always blocked.
type WorkflowHTTPConfig struct {
	// AllowedHosts applies to every team. Entries are host names ("billing.internal"),
	// wildcards ("*.internal.example.com"), IPs or CIDRs ("10.0.0.0/8"). When any
	// allowlist applies to a team, its workflows may only call matching hosts.
	AllowedHosts []string `yaml:"allowed_hosts" mapstructure:"allowed_hosts"`
	// TeamAllowedHosts adds entries per team, keyed by team slug or ID.
	TeamAllowedHosts map[string][]string `yaml:"team_allowed_hosts" mapstructure:"team_allowed_hosts"`
	// AllowPrivateNetworks permits loopback and private-range addresses for any
	// allowed host (self-hosted Engines inside a trusted network).
	AllowPrivateNetworks bool `yaml:"allow_private_networks" mapstructure:"allow_private_networks"`
}

// Rule engine used by the deployment (code rulebooks only).
const (
	RulesEngineCode = "code" // TypeScript rulebooks run in the QuickJS sandbox
)

// RulesConfig configures the rulebook engine. All deployments run code rulebooks.
type RulesConfig struct {
	Engine string `yaml:"engine" mapstructure:"engine"`
}

// ClassifierConfig controls optional process-grounded action interpretation.
// It is separate from the conversational agent's AI gateway settings.
type ClassifierConfig struct {
	BaseURL   string `yaml:"base_url" mapstructure:"base_url"`
	Model     string `yaml:"model" mapstructure:"model"`
	Auth      string `yaml:"auth" mapstructure:"auth"`
	APIKeyEnv string `yaml:"api_key_env" mapstructure:"api_key_env"`
	TimeoutMs int    `yaml:"timeout_ms" mapstructure:"timeout_ms"`
}

// AIConfig is shared with the separately running agent through the same YAML.
// Gateway secrets and TLS files are resolved only by the model-calling process.
type AIConfig struct {
	Enabled *bool `yaml:"enabled" mapstructure:"enabled"`
	Agent   struct {
		URL string `yaml:"url" mapstructure:"url"`
	} `yaml:"agent" mapstructure:"agent"`
	Gateway struct {
		Auth      string `yaml:"auth" mapstructure:"auth"`
		BaseURL   string `yaml:"base_url" mapstructure:"base_url"`
		Model     string `yaml:"model" mapstructure:"model"`
		APIKeyEnv string `yaml:"api_key_env" mapstructure:"api_key_env"`
		TLS       struct {
			CAFile   string `yaml:"ca_file" mapstructure:"ca_file"`
			CertFile string `yaml:"cert_file" mapstructure:"cert_file"`
			KeyFile  string `yaml:"key_file" mapstructure:"key_file"`
		} `yaml:"tls" mapstructure:"tls"`
	} `yaml:"gateway" mapstructure:"gateway"`
}

// ServerConfig holds server configuration
type ServerConfig struct {
	PublicURL     string `yaml:"public_url" mapstructure:"public_url"`
	BrowserOrigin string `yaml:"browser_origin" mapstructure:"browser_origin"`
	Port          int    `yaml:"port" mapstructure:"port"`
	Host          string `yaml:"host" mapstructure:"host"`
}

// PostgresConfig holds PostgreSQL configuration
type PostgresConfig struct {
	URL                string `yaml:"url" mapstructure:"url"`
	Host               string `yaml:"host" mapstructure:"host"`
	Port               int    `yaml:"port" mapstructure:"port"`
	User               string `yaml:"user" mapstructure:"user"`
	Password           string `yaml:"password" mapstructure:"password"`
	Name               string `yaml:"name" mapstructure:"name"`
	MaxConnections     int    `yaml:"max_connections" mapstructure:"max_connections"`
	MaxIdleConnections int    `yaml:"max_idle_connections" mapstructure:"max_idle_connections"`
}

// JWTConfig holds JWT configuration
type JWTConfig struct {
	Secret          string `yaml:"secret" mapstructure:"secret"`
	Issuer          string `yaml:"issuer" mapstructure:"issuer"`
	Audience        string `yaml:"audience" mapstructure:"audience"`
	Realm           string `yaml:"realm" mapstructure:"realm"`
	ExpirationHours int    `yaml:"expiration_hours" mapstructure:"expiration_hours"`
}

// AuthConfig holds authentication service configuration
type AuthConfig struct {
	CacheTTLSeconds int `yaml:"cache_ttl_seconds" mapstructure:"cache_ttl_seconds"` // API key and roles cache TTL (default: 3600)
}

// CacheConfig holds cache configuration
type CacheConfig struct {
	ContractTTLMs int `yaml:"contract_ttl_ms" mapstructure:"contract_ttl_ms"` // Default: 18000000ms (5 hours)
}

// LoggingConfig holds logging configuration
type LoggingConfig struct {
	Level string `yaml:"level" mapstructure:"level"`
}

// TimeoutsConfig holds timeout configuration for context operations
type TimeoutsConfig struct {
	DefaultOperationSeconds  int `yaml:"default_operation_seconds" mapstructure:"default_operation_seconds"`
	ValidationSeconds        int `yaml:"validation_seconds" mapstructure:"validation_seconds"`
	DatabaseQuerySeconds     int `yaml:"database_query_seconds" mapstructure:"database_query_seconds"`
	NatsPublishSeconds       int `yaml:"nats_publish_seconds" mapstructure:"nats_publish_seconds"`
	ArchivalOperationSeconds int `yaml:"archival_operation_seconds" mapstructure:"archival_operation_seconds"`
}

// NATSConfig holds NATS configuration
type NATSConfig struct {
	Mode                       string `yaml:"mode" mapstructure:"mode"`
	StoreDir                   string `yaml:"store_dir" mapstructure:"store_dir"`
	MaxMemoryBytes             int64  `yaml:"max_memory_bytes" mapstructure:"max_memory_bytes"`
	MaxStoreBytes              int64  `yaml:"max_store_bytes" mapstructure:"max_store_bytes"`
	ArchivalMaxBytes           int64  `yaml:"archival_max_bytes" mapstructure:"archival_max_bytes"`
	ArchivalMaxAgeHours        int    `yaml:"archival_max_age_hours" mapstructure:"archival_max_age_hours"`
	URL                        string `yaml:"url" mapstructure:"url"`
	ClientID                   string `yaml:"client_id" mapstructure:"client_id"`
	StreamName                 string `yaml:"stream_name" mapstructure:"stream_name"`
	AckWaitSeconds             int    `yaml:"ack_wait_seconds" mapstructure:"ack_wait_seconds"`
	ConsumerAckWaitSeconds     int    `yaml:"consumer_ack_wait_seconds" mapstructure:"consumer_ack_wait_seconds"`
	ConsumerMaxDeliver         int    `yaml:"consumer_max_deliver" mapstructure:"consumer_max_deliver"`
	ConsumerMaxAckPending      int    `yaml:"consumer_max_ack_pending" mapstructure:"consumer_max_ack_pending"`
	ArchiverMaxDeliver         int    `yaml:"archiver_max_deliver" mapstructure:"archiver_max_deliver"`
	ArchiverAckWaitSeconds     int    `yaml:"archiver_ack_wait_seconds" mapstructure:"archiver_ack_wait_seconds"`
	NotificationsRetentionDays int    `yaml:"notifications_retention_days" mapstructure:"notifications_retention_days"`
	NotificationsMaxBytes      int64  `yaml:"notifications_max_bytes" mapstructure:"notifications_max_bytes"`
	DLQRetentionDays           int    `yaml:"dlq_retention_days" mapstructure:"dlq_retention_days"`
	DLQMaxBytes                int64  `yaml:"dlq_max_bytes" mapstructure:"dlq_max_bytes"`
	PoolSize                   int    `yaml:"pool_size" mapstructure:"pool_size"`
}

// NotificationSystemConfig holds notification system configuration
type NotificationSystemConfig struct {
	Scopes       map[string]ScopeConfig `yaml:"scopes" mapstructure:"scopes"`
	DefaultScope string                 `yaml:"default_scope" mapstructure:"default_scope"`
}

// ScopeConfig holds configuration for a notification scope
type ScopeConfig struct {
	Description string   `yaml:"description" mapstructure:"description"`
	Permissions []string `yaml:"permissions" mapstructure:"permissions"`
}

// ArchiverConfig holds archiver configuration
type ArchiverConfig struct {
	Enabled     bool          `yaml:"enabled" mapstructure:"enabled"`
	MetricsPort int           `yaml:"metrics_port" mapstructure:"metrics_port"`
	Retry       RetryConfig   `yaml:"retry" mapstructure:"retry"`
	Streams     StreamsConfig `yaml:"streams" mapstructure:"streams"`
}

// RetryConfig holds retry configuration
type RetryConfig struct {
	MaxAttempts      int           `yaml:"max_attempts" mapstructure:"max_attempts"`
	InitialBackoffMs int           `yaml:"initial_backoff_ms" mapstructure:"initial_backoff_ms"`
	MaxBackoffMs     int           `yaml:"max_backoff_ms" mapstructure:"max_backoff_ms"`
	InitialBackoff   time.Duration // Computed from InitialBackoffMs
	MaxBackoff       time.Duration // Computed from MaxBackoffMs
}

// StreamsConfig holds streams configuration
type StreamsConfig struct {
	ConsumerGroup            string        `yaml:"consumer_group" mapstructure:"consumer_group"`
	BlockTimeoutMs           int           `yaml:"block_timeout_ms" mapstructure:"block_timeout_ms"`
	BatchSize                int           `yaml:"batch_size" mapstructure:"batch_size"`
	StepStateFlushIntervalMs int           `yaml:"step_state_flush_interval_ms" mapstructure:"step_state_flush_interval_ms"`
	BlockTimeout             time.Duration // Computed
	StepStateFlushInterval   time.Duration // Computed
}

// SecurityConfig holds security configuration
type SecurityConfig struct {
	// SigningMasterKey optionally encrypts hybrid signing key seeds at rest in PostgreSQL (AES-256-GCM).
	SigningMasterKey string `yaml:"signing_master_key" mapstructure:"signing_master_key"`
}

// WebSocketConfig holds WebSocket configuration
type WebSocketConfig struct {
	HandshakeTimeoutSeconds int `yaml:"handshake_timeout_seconds" mapstructure:"handshake_timeout_seconds"`
	ReadBufferSize          int `yaml:"read_buffer_size" mapstructure:"read_buffer_size"`
	WriteBufferSize         int `yaml:"write_buffer_size" mapstructure:"write_buffer_size"`
	MaxInFlightMax          int `yaml:"max_in_flight_max" mapstructure:"max_in_flight_max"`
	MaxInFlightDefault      int `yaml:"max_in_flight_default" mapstructure:"max_in_flight_default"`
	ReadDeadlineSeconds     int `yaml:"read_deadline_seconds" mapstructure:"read_deadline_seconds"`
}

// PerformanceConfig holds performance monitoring configuration
type PerformanceConfig struct {
	MonitoringEnabled bool `yaml:"monitoring_enabled" mapstructure:"monitoring_enabled"`
}

// JWKSSettings holds the JWKS endpoint configuration
type JWKSSettings struct {
	URL      string `yaml:"url" mapstructure:"url"`
	Audience string `yaml:"audience" mapstructure:"audience"`
	Issuer   string `yaml:"issuer" mapstructure:"issuer"`
}
