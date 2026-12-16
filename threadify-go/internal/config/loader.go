package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	sharedconfig "threadify-go/shared/config"
	"threadify-go/shared/registry"
	"time"

	"github.com/spf13/viper"
)

const (
	defaultMetricsPort = 8082

	// Starter-safe JetStream per-stream ceilings: 7*8 + 32 + 16 = 104 MiB, leaving 21 MiB within a 125 MiB store.
	DefaultArchivalMaxBytes      int64 = 8 << 20
	DefaultNotificationsMaxBytes int64 = 32 << 20
	DefaultDLQMaxBytes           int64 = 16 << 20
)

func LoadFromViper(v *viper.Viper) (*Config, error) {
	if v == nil {
		v = viper.GetViper()
	}
	setRuntimeDefaults(v)
	var cfg Config

	if err := v.Unmarshal(&cfg); err != nil {
		return nil, fmt.Errorf("unmarshal config: %w", err)
	}
	// Resolve Registry URL before AI defaults so auth=threadify_license inherits Registry's domain.
	cfg.Registry.URL = expandEnv(cfg.Registry.URL)
	applyPlatformPort(&cfg)
	applyAIEnvironment(&cfg)

	publicURL, err := sharedconfig.NormalizePublicURL(expandEnv(cfg.Server.PublicURL))
	if err != nil {
		return nil, fmt.Errorf("server.public_url: %w", err)
	}
	cfg.Server.PublicURL = publicURL
	expandCoreEnvFields(&cfg)
	if err := applyLicenseSettings(&cfg); err != nil {
		return nil, err
	}
	if err := resolveEmbeddedStoreDir(&cfg); err != nil {
		return nil, err
	}
	if err := ValidateRuntime(&cfg); err != nil {
		return nil, err
	}

	finalizeRuntimeFields(&cfg)
	return &cfg, nil
}

// applyPlatformPort honors platform-injected $PORT (for example Vercel Containers) unless SERVER_PORT is explicitly set.
func applyPlatformPort(cfg *Config) {
	if strings.TrimSpace(os.Getenv("SERVER_PORT")) != "" {
		return
	}
	rawPort := strings.TrimSpace(os.Getenv("PORT"))
	if rawPort == "" {
		return
	}
	if port, err := strconv.Atoi(rawPort); err == nil && port > 0 && port <= 65535 {
		cfg.Server.Port = port
	}
}

func expandCoreEnvFields(cfg *Config) {
	cfg.Registry.BrowserOrigin = expandEnv(cfg.Registry.BrowserOrigin)
	cfg.Registry.LicenseKey = expandEnv(cfg.Registry.LicenseKey)
	cfg.Registry.InstallationID = expandEnv(cfg.Registry.InstallationID)
	cfg.Registry.CompanyID = expandEnv(cfg.Registry.CompanyID)
	cfg.LicenseKey = expandEnv(cfg.LicenseKey)
	cfg.Server.BrowserOrigin = expandEnv(cfg.Server.BrowserOrigin)
	cfg.NATS.URL = expandEnv(cfg.NATS.URL)
	cfg.NATS.StoreDir = expandEnv(cfg.NATS.StoreDir)
	cfg.JWT.Secret = expandEnv(cfg.JWT.Secret)
}

// resolveEmbeddedStoreDir anchors relative embedded NATS storage next to the installed binary,
// never the shell's working directory. Absolute paths still support mounted data volumes.
func resolveEmbeddedStoreDir(cfg *Config) error {
	if cfg.NATS.Mode != "embedded" || cfg.NATS.StoreDir == "" || filepath.IsAbs(cfg.NATS.StoreDir) {
		return nil
	}
	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate binary for embedded storage: %w", err)
	}
	executable, err = filepath.EvalSymlinks(executable)
	if err != nil {
		return fmt.Errorf("resolve installed binary: %w", err)
	}
	cfg.NATS.StoreDir = filepath.Join(filepath.Dir(executable), cfg.NATS.StoreDir)
	return nil
}

func finalizeRuntimeFields(cfg *Config) {
	// Expand environment variables for PostgreSQL URL
	cfg.Postgres.URL = expandEnv(cfg.Postgres.URL)

	// Expand environment variables for JWKS configuration
	cfg.JWKS.URL = expandEnv(cfg.JWKS.URL)
	cfg.JWKS.Audience = expandEnv(cfg.JWKS.Audience)
	cfg.JWKS.Issuer = expandEnv(cfg.JWKS.Issuer)

	// Expand environment variable for optional signing master key
	cfg.Security.SigningMasterKey = strings.TrimSpace(expandEnv(cfg.Security.SigningMasterKey))
	if cfg.Security.SigningMasterKey == "" {
		cfg.Security.SigningMasterKey = strings.TrimSpace(os.Getenv("THREADIFY_SIGNING_MASTER_KEY"))
	}

	cfg.Archiver.Retry.InitialBackoff = time.Duration(cfg.Archiver.Retry.InitialBackoffMs) * time.Millisecond
	cfg.Archiver.Retry.MaxBackoff = time.Duration(cfg.Archiver.Retry.MaxBackoffMs) * time.Millisecond
	cfg.Archiver.Streams.BlockTimeout = time.Duration(cfg.Archiver.Streams.BlockTimeoutMs) * time.Millisecond
	cfg.Archiver.Streams.StepStateFlushInterval = time.Duration(cfg.Archiver.Streams.StepStateFlushIntervalMs) * time.Millisecond
	if cfg.Archiver.MetricsPort == 0 {
		cfg.Archiver.MetricsPort = defaultMetricsPort
	}
	applyNotificationSystemDefaults(cfg)
}

func applyNotificationSystemDefaults(cfg *Config) {
	if len(cfg.NotificationSystem.Scopes) == 0 && cfg.NotificationSystem.DefaultScope == "" {
		cfg.NotificationSystem = defaultNotificationSystemConfig()
	}
}

func defaultNotificationSystemConfig() NotificationSystemConfig {
	return NotificationSystemConfig{
		DefaultScope: "participant",
		Scopes: map[string]ScopeConfig{
			"owner": {
				Description: "Full access to all notifications",
				Permissions: []string{"all_violations", "all_completions", "thread_lifecycle"},
			},
			"participant": {
				Description: "Normal access for active parties",
				Permissions: []string{"own_step_violations", "critical_violations", "completions", "thread_lifecycle"},
			},
			"observer": {
				Description: "Read-only access for monitoring",
				Permissions: []string{"completions", "thread_lifecycle"},
			},
		},
	}
}

// expandEnv expands environment variables in the format "$VAR:default"
// If the environment variable is not set, it returns the default value after the colon
func expandEnv(value string) string {
	if !strings.HasPrefix(value, "$") {
		return value
	}

	parts := strings.SplitN(value[1:], ":", 2)
	envVar := parts[0]
	defaultVal := ""
	if len(parts) == 2 {
		defaultVal = parts[1]
	}

	if val := os.Getenv(envVar); val != "" {
		return val
	}
	return defaultVal
}

// setRuntimeDefaults supplies defaults and binds hosted limits for every config-loading entry point.
func setRuntimeDefaults(v *viper.Viper) {
	// Explicit names make environment-only limits work even when a caller omits AutomaticEnv or a key replacer.
	// Each binding has a static key/name pair, so MustBindEnv cannot receive its invalid zero-argument form.
	for _, binding := range [][2]string{
		{"server.host", "SERVER_HOST"},
		{"server.port", "SERVER_PORT"},
		{"nats.mode", "NATS_MODE"},
		{"nats.url", "NATS_URL"},
		{"nats.store_dir", "NATS_STORE_DIR"},
		{"nats.max_memory_bytes", "NATS_MAX_MEMORY_BYTES"},
		{"nats.max_store_bytes", "NATS_MAX_STORE_BYTES"},
		{"nats.archival_max_bytes", "NATS_ARCHIVAL_MAX_BYTES"},
		{"nats.archival_max_age_hours", "NATS_ARCHIVAL_MAX_AGE_HOURS"},
		{"nats.notifications_max_bytes", "NATS_NOTIFICATIONS_MAX_BYTES"},
		{"nats.notifications_retention_days", "NATS_NOTIFICATIONS_RETENTION_DAYS"},
		{"nats.dlq_max_bytes", "NATS_DLQ_MAX_BYTES"},
		{"nats.dlq_retention_days", "NATS_DLQ_RETENTION_DAYS"},
		{"postgres.url", "POSTGRES_URL"},
		{"postgres.max_connections", "POSTGRES_MAX_CONNECTIONS"},
		{"postgres.max_idle_connections", "POSTGRES_MAX_IDLE_CONNECTIONS"},
		{"security.signing_master_key", "THREADIFY_SIGNING_MASTER_KEY"},
		{"rules.profile_decisions", "RULES_PROFILE_DECISIONS"},
	} {
		v.MustBindEnv(binding[0], binding[1])
	}
	v.SetDefault("server.host", "0.0.0.0")
	v.SetDefault("server.port", 8081)
	v.SetDefault("server.public_url", "$THREADIFY_PUBLIC_URL:")
	v.SetDefault("server.browser_origin", "$THREADIFY_BROWSER_ORIGIN:")
	v.SetDefault("runtime_mode", "combined")
	v.SetDefault("logging.level", "info")
	v.SetDefault("cache.rulebook_ttl_ms", 18000000)
	v.SetDefault("rules.profile_decisions", ProfileDecisionsModeObserve)
	v.SetDefault("websocket.handshake_timeout_seconds", 10)
	v.SetDefault("websocket.read_buffer_size", 1024)
	v.SetDefault("websocket.write_buffer_size", 1024)
	v.SetDefault("websocket.max_in_flight_max", 100)
	v.SetDefault("websocket.max_in_flight_default", 10)
	v.SetDefault("websocket.read_deadline_seconds", 60)
	v.SetDefault("timeouts.default_operation_seconds", 30)
	v.SetDefault("timeouts.validation_seconds", 60)
	v.SetDefault("timeouts.database_query_seconds", 10)
	v.SetDefault("timeouts.nats_publish_seconds", 5)
	v.SetDefault("timeouts.archival_operation_seconds", 30)
	v.SetDefault("nats.mode", "embedded")
	v.SetDefault("nats.store_dir", "data/jetstream")
	v.SetDefault("nats.max_memory_bytes", int64(64<<20))
	v.SetDefault("nats.max_store_bytes", int64(8<<30))
	v.SetDefault("nats.archival_max_bytes", DefaultArchivalMaxBytes)
	v.SetDefault("nats.archival_max_age_hours", 0)
	v.SetDefault("nats.pool_size", 2)
	v.SetDefault("nats.archiver_max_deliver", -1)
	v.SetDefault("nats.archiver_ack_wait_seconds", 30)
	// These defaults make the complete NATS section optional, including the
	// notification stream required by all normal Engine startup paths.
	v.SetDefault("nats.client_id", "threadify-server")
	v.SetDefault("nats.stream_name", "NOTIFICATIONS")
	v.SetDefault("nats.ack_wait_seconds", 30)
	v.SetDefault("nats.consumer_ack_wait_seconds", 30)
	v.SetDefault("nats.consumer_max_deliver", 3)
	v.SetDefault("nats.consumer_max_ack_pending", 100)
	v.SetDefault("nats.notifications_retention_days", 3)
	v.SetDefault("nats.notifications_max_bytes", DefaultNotificationsMaxBytes)
	v.SetDefault("nats.dlq_retention_days", 7)
	v.SetDefault("nats.dlq_max_bytes", DefaultDLQMaxBytes)
	v.SetDefault("postgres.max_connections", 40)
	v.SetDefault("postgres.max_idle_connections", 10)
	v.SetDefault("archiver.enabled", true)
	v.SetDefault("archiver.retry.max_attempts", 6)
	v.SetDefault("archiver.retry.initial_backoff_ms", 1000)
	v.SetDefault("archiver.retry.max_backoff_ms", 16000)
	v.SetDefault("archiver.streams.consumer_group", "archiver-group")
	v.SetDefault("archiver.streams.batch_size", 100)
	v.SetDefault("archiver.streams.block_timeout_ms", 1000)
	v.SetDefault("archiver.streams.step_state_flush_interval_ms", 1000)
}

func ValidateRuntime(cfg *Config) error {
	if err := validateCoreRuntime(cfg); err != nil {
		return err
	}
	if err := validateNATSMode(cfg); err != nil {
		return err
	}
	if err := validateNATSLimits(cfg); err != nil {
		return err
	}
	return validateArchiverRuntime(cfg)
}

func validateCoreRuntime(cfg *Config) error {
	switch mode := strings.ToLower(strings.TrimSpace(cfg.Rules.ProfileDecisions)); mode {
	case "":
		cfg.Rules.ProfileDecisions = ProfileDecisionsModeObserve
	case ProfileDecisionsModeEnforce, ProfileDecisionsModeObserve:
		cfg.Rules.ProfileDecisions = mode
	default:
		return fmt.Errorf("rules.profile_decisions must be %q or %q", ProfileDecisionsModeEnforce, ProfileDecisionsModeObserve)
	}
	if cfg.AI != nil && cfg.AI.Gateway.Auth == "threadify_license" && cfg.AI.Gateway.APIKeyEnv != "" {
		return fmt.Errorf("ai.gateway.auth=threadify_license cannot be combined with ai.gateway.api_key_env")
	}
	switch cfg.RuntimeMode {
	case "", "combined", "engine", "writer":
	default:
		return fmt.Errorf("runtime_mode must be combined, engine, or writer")
	}
	return nil
}

func validateNATSMode(cfg *Config) error {
	switch cfg.NATS.Mode {
	case "embedded":
		if strings.TrimSpace(cfg.NATS.StoreDir) == "" {
			return fmt.Errorf("nats.store_dir is required in embedded mode")
		}
		if cfg.NATS.MaxMemoryBytes <= 0 || cfg.NATS.MaxStoreBytes <= 0 {
			return fmt.Errorf("embedded NATS storage and memory limits must be positive")
		}
		if cfg.RuntimeMode == "engine" || cfg.RuntimeMode == "writer" {
			return fmt.Errorf("split engine/writer modes require nats.mode=external; independent embedded brokers do not share messages")
		}
		return nil
	case "external":
		if cfg.NATS.URL == "" {
			return fmt.Errorf("nats.url is required in external mode")
		}
		return nil
	default:
		return fmt.Errorf("nats.mode must be embedded or external")
	}
}

func validateNATSLimits(cfg *Config) error {
	if cfg.NATS.ArchivalMaxBytes <= 0 || cfg.NATS.ArchivalMaxAgeHours < 0 {
		return fmt.Errorf("archival_max_bytes must be positive and archival_max_age_hours cannot be negative")
	}
	if cfg.NATS.NotificationsMaxBytes < 0 || cfg.NATS.DLQMaxBytes < 0 || cfg.NATS.NotificationsRetentionDays < 0 || cfg.NATS.DLQRetentionDays < 0 {
		return fmt.Errorf("notification and DLQ retention/size limits cannot be negative")
	}
	if cfg.NATS.PoolSize <= 0 {
		return fmt.Errorf("nats.pool_size must be positive")
	}
	return nil
}

func validateArchiverRuntime(cfg *Config) error {
	if cfg.Archiver.Enabled && (cfg.Archiver.Streams.BatchSize <= 0 || cfg.Archiver.Streams.BlockTimeoutMs <= 0 || cfg.Archiver.Streams.StepStateFlushIntervalMs <= 0) {
		return fmt.Errorf("archiver batch size and flush intervals must be positive")
	}
	if cfg.RuntimeMode == "writer" && !cfg.Archiver.Enabled {
		return fmt.Errorf("writer mode requires archiver.enabled=true")
	}
	return nil
}

// applyLicenseSettings wires top-level license_key and server.browser_origin onto Registry and rejects removed registry.* keys.
func applyLicenseSettings(cfg *Config) error {
	// Reject removed legacy registry.* spellings so operators migrate cleanly to license_key and server.browser_origin.
	if cfg.Registry.LicenseKey != "" {
		return fmt.Errorf("registry.license_key is removed; set top-level license_key instead")
	}
	if cfg.Registry.BrowserOrigin != "" {
		return fmt.Errorf("registry.browser_origin is removed; set server.browser_origin instead")
	}
	cfg.Registry.LicenseKey = cfg.LicenseKey
	cfg.Registry.BrowserOrigin = cfg.Server.BrowserOrigin
	return nil
}

var aiGatewayEnvNames = []string{
	"THREADIFY_AI_GATEWAY_URL", "THREADIFY_AI_GATEWAY_MODEL", "THREADIFY_AI_GATEWAY_CLI_MODEL",
	"THREADIFY_AI_GATEWAY_AUTH", "THREADIFY_AI_GATEWAY_API_KEY_ENV",
	"THREADIFY_AI_GATEWAY_CA_FILE", "THREADIFY_AI_GATEWAY_CERT_FILE", "THREADIFY_AI_GATEWAY_KEY_FILE",
}

func hasAnyAIEnv(hasEnvEnabled bool) bool {
	if hasEnvEnabled {
		return true
	}
	for _, name := range aiGatewayEnvNames {
		if strings.TrimSpace(os.Getenv(name)) != "" {
			return true
		}
	}
	return false
}

// applyAIEnvironment expands $VAR:default placeholders in ai.* settings and
// fills unset gateway fields from THREADIFY_AI_GATEWAY_* environment variables.
// When auth=threadify_license omits base_url or model, defaults resolve against
// Registry's consolidated /api/ai/v1 endpoint.
func applyAIEnvironment(cfg *Config) {
	envEnabled, hasEnvEnabled := os.LookupEnv("THREADIFY_AI_ENABLED")
	if cfg.AI == nil {
		if !hasAnyAIEnv(hasEnvEnabled) {
			return
		}
		cfg.AI = &AIConfig{}
	}
	cfg.AI.Agent.URL = strings.TrimSpace(expandEnv(cfg.AI.Agent.URL))
	expandAIGatewayFields(cfg.AI)
	if cfg.AI.Enabled == nil && hasEnvEnabled {
		v := strings.EqualFold(strings.TrimSpace(envEnabled), "true") || strings.TrimSpace(envEnabled) == "1"
		cfg.AI.Enabled = &v
	}
	applyAIGatewayDefaults(cfg)
}

func expandAIGatewayFields(ai *AIConfig) {
	gw := &ai.Gateway
	bindings := []struct {
		dst *string
		env string
	}{
		{&gw.BaseURL, "THREADIFY_AI_GATEWAY_URL"},
		{&gw.Model, "THREADIFY_AI_GATEWAY_MODEL"},
		{&gw.CLIModel, "THREADIFY_AI_GATEWAY_CLI_MODEL"},
		{&gw.Auth, "THREADIFY_AI_GATEWAY_AUTH"},
		{&gw.APIKeyEnv, "THREADIFY_AI_GATEWAY_API_KEY_ENV"},
		{&gw.TLS.CAFile, "THREADIFY_AI_GATEWAY_CA_FILE"},
		{&gw.TLS.CertFile, "THREADIFY_AI_GATEWAY_CERT_FILE"},
		{&gw.TLS.KeyFile, "THREADIFY_AI_GATEWAY_KEY_FILE"},
	}
	for _, b := range bindings {
		*b.dst = strings.TrimSpace(expandEnv(*b.dst))
		if *b.dst == "" {
			*b.dst = strings.TrimSpace(os.Getenv(b.env))
		}
	}
}

func applyAIGatewayDefaults(cfg *Config) {
	if cfg.AI.Gateway.Auth == "threadify_license" {
		if cfg.AI.Gateway.BaseURL == "" {
			cfg.AI.Gateway.BaseURL = registry.AIGatewayURL(cfg.Registry.URL)
		}
		if cfg.AI.Gateway.Model == "" {
			cfg.AI.Gateway.Model = registry.DefaultAgentModel
		}
	}
	if cfg.AI.Gateway.BaseURL != "" && cfg.AI.Gateway.Auth == "" {
		cfg.AI.Gateway.Auth = "custom"
	}
}
