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
	defaultMetricsPort          = 8082
	defaultCloudAgentModel      = "threadify-agent"
	defaultCloudClassifierModel = "threadify-classifier"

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
	// Resolve Registry URL before AI and classifier defaults so auth=threadify_license inherits Registry's domain.
	cfg.Registry.URL = expandEnv(cfg.Registry.URL)
	// Honor platform-injected $PORT (for example Vercel Containers) unless SERVER_PORT is explicitly set.
	if strings.TrimSpace(os.Getenv("SERVER_PORT")) == "" {
		if rawPort := strings.TrimSpace(os.Getenv("PORT")); rawPort != "" {
			if port, err := strconv.Atoi(rawPort); err == nil && port > 0 && port <= 65535 {
				cfg.Server.Port = port
			}
		}
	}
	applyAIEnvironment(&cfg)
	applyClassifierEnvironment(&cfg)
	publicURL, err := sharedconfig.NormalizePublicURL(expandEnv(cfg.Server.PublicURL))
	if err != nil {
		return nil, fmt.Errorf("server.public_url: %w", err)
	}
	cfg.Server.PublicURL = publicURL
	cfg.Registry.BrowserOrigin = expandEnv(cfg.Registry.BrowserOrigin)
	cfg.Registry.LicenseKey = expandEnv(cfg.Registry.LicenseKey)
	cfg.Registry.InstallationID = expandEnv(cfg.Registry.InstallationID)
	cfg.Registry.CompanyID = expandEnv(cfg.Registry.CompanyID)
	cfg.LicenseKey = expandEnv(cfg.LicenseKey)
	cfg.Server.BrowserOrigin = expandEnv(cfg.Server.BrowserOrigin)
	if err := applyLicenseSettings(&cfg); err != nil {
		return nil, err
	}
	cfg.NATS.URL = expandEnv(cfg.NATS.URL)
	cfg.NATS.StoreDir = expandEnv(cfg.NATS.StoreDir)
	// Persistent embedded storage follows the installed binary, never the shell's
	// working directory. Absolute paths still support mounted data volumes.
	if cfg.NATS.Mode == "embedded" && cfg.NATS.StoreDir != "" && !filepath.IsAbs(cfg.NATS.StoreDir) {
		executable, err := os.Executable()
		if err != nil {
			return nil, fmt.Errorf("locate binary for embedded storage: %w", err)
		}
		executable, err = filepath.EvalSymlinks(executable)
		if err != nil {
			return nil, fmt.Errorf("resolve installed binary: %w", err)
		}
		cfg.NATS.StoreDir = filepath.Join(filepath.Dir(executable), cfg.NATS.StoreDir)
	}
	cfg.JWT.Secret = expandEnv(cfg.JWT.Secret)

	if err := ValidateRuntime(&cfg); err != nil {
		return nil, err
	}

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

	return &cfg, nil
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
	} {
		v.MustBindEnv(binding[0], binding[1])
	}
	v.SetDefault("server.public_url", "$THREADIFY_PUBLIC_URL:")
	v.SetDefault("runtime_mode", "combined")
	v.SetDefault("rules.engine", RulesEngineCode)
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
	v.SetDefault("archiver.streams.batch_size", 100)
	v.SetDefault("archiver.streams.block_timeout_ms", 1000)
	v.SetDefault("archiver.streams.step_state_flush_interval_ms", 1000)
	v.SetDefault("otel.buffer_size", 64)
	v.SetDefault("otel.max_buffer_spans", 512)
	v.SetDefault("otel.flush_interval_ms", 15)
}

func ValidateRuntime(cfg *Config) error {
	switch cfg.Rules.Engine {
	case "", RulesEngineCode:
	default:
		return fmt.Errorf("rules.engine must be %q (Gherkin has been removed)", RulesEngineCode)
	}
	if cfg.Classifier.BaseURL != "" {
		if cfg.Classifier.Model == "" {
			return fmt.Errorf("classifier.model is required when classifier.base_url is set")
		}
		if cfg.Classifier.Auth != "" && cfg.Classifier.Auth != "custom" && cfg.Classifier.Auth != "threadify_license" {
			return fmt.Errorf("classifier.auth must be custom or threadify_license")
		}
		if cfg.Classifier.Auth == "threadify_license" && cfg.Classifier.APIKeyEnv != "" {
			return fmt.Errorf("classifier.auth=threadify_license cannot be combined with classifier.api_key_env")
		}
		if cfg.Classifier.Auth == "threadify_license" && cfg.Registry.LicenseKey == "" {
			return fmt.Errorf("classifier.auth=threadify_license requires license_key")
		}
		if cfg.Classifier.TimeoutMs < 0 || cfg.Classifier.TimeoutMs > 30000 {
			return fmt.Errorf("classifier.timeout_ms must be between 0 and 30000")
		}
	}
	if cfg.AI != nil && cfg.AI.Gateway.Auth == "threadify_license" && cfg.AI.Gateway.APIKeyEnv != "" {
		return fmt.Errorf("ai.gateway.auth=threadify_license cannot be combined with ai.gateway.api_key_env")
	}
	switch cfg.RuntimeMode {
	case "", "combined", "engine", "writer":
	default:
		return fmt.Errorf("runtime_mode must be combined, engine, or writer")
	}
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
	case "external":
		if cfg.NATS.URL == "" {
			return fmt.Errorf("nats.url is required in external mode")
		}
	default:
		return fmt.Errorf("nats.mode must be embedded or external")
	}
	if cfg.NATS.ArchivalMaxBytes <= 0 || cfg.NATS.ArchivalMaxAgeHours < 0 {
		return fmt.Errorf("archival_max_bytes must be positive and archival_max_age_hours cannot be negative")
	}
	if cfg.NATS.NotificationsMaxBytes < 0 || cfg.NATS.DLQMaxBytes < 0 || cfg.NATS.NotificationsRetentionDays < 0 || cfg.NATS.DLQRetentionDays < 0 {
		return fmt.Errorf("notification and DLQ retention/size limits cannot be negative")
	}
	if cfg.NATS.PoolSize <= 0 {
		return fmt.Errorf("nats.pool_size must be positive")
	}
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

// applyAIEnvironment expands $VAR:default placeholders in ai.* settings and
// fills unset gateway fields from THREADIFY_AI_GATEWAY_* environment variables.
// When auth=threadify_license omits base_url or model, defaults resolve against
// Registry's consolidated /api/ai/v1 endpoint.
func applyAIEnvironment(cfg *Config) {
	envEnabled, hasEnvEnabled := os.LookupEnv("THREADIFY_AI_ENABLED")
	envFields := []string{
		"THREADIFY_AI_GATEWAY_URL", "THREADIFY_AI_GATEWAY_MODEL",
		"THREADIFY_AI_GATEWAY_AUTH", "THREADIFY_AI_GATEWAY_API_KEY_ENV",
		"THREADIFY_AI_GATEWAY_CA_FILE", "THREADIFY_AI_GATEWAY_CERT_FILE", "THREADIFY_AI_GATEWAY_KEY_FILE",
	}
	if cfg.AI == nil {
		anyEnv := hasEnvEnabled
		for _, name := range envFields {
			if strings.TrimSpace(os.Getenv(name)) != "" {
				anyEnv = true
				break
			}
		}
		if !anyEnv {
			return
		}
		cfg.AI = &AIConfig{}
	}
	cfg.AI.Agent.URL = strings.TrimSpace(expandEnv(cfg.AI.Agent.URL))
	bindings := []struct {
		dst *string
		env string
	}{
		{&cfg.AI.Gateway.BaseURL, "THREADIFY_AI_GATEWAY_URL"},
		{&cfg.AI.Gateway.Model, "THREADIFY_AI_GATEWAY_MODEL"},
		{&cfg.AI.Gateway.Auth, "THREADIFY_AI_GATEWAY_AUTH"},
		{&cfg.AI.Gateway.APIKeyEnv, "THREADIFY_AI_GATEWAY_API_KEY_ENV"},
		{&cfg.AI.Gateway.TLS.CAFile, "THREADIFY_AI_GATEWAY_CA_FILE"},
		{&cfg.AI.Gateway.TLS.CertFile, "THREADIFY_AI_GATEWAY_CERT_FILE"},
		{&cfg.AI.Gateway.TLS.KeyFile, "THREADIFY_AI_GATEWAY_KEY_FILE"},
	}
	for _, b := range bindings {
		*b.dst = strings.TrimSpace(expandEnv(*b.dst))
		if *b.dst == "" {
			*b.dst = strings.TrimSpace(os.Getenv(b.env))
		}
	}
	if cfg.AI.Enabled == nil && hasEnvEnabled {
		v := strings.EqualFold(strings.TrimSpace(envEnabled), "true") || strings.TrimSpace(envEnabled) == "1"
		cfg.AI.Enabled = &v
	}
	if cfg.AI.Gateway.Auth == "threadify_license" {
		if cfg.AI.Gateway.BaseURL == "" {
			cfg.AI.Gateway.BaseURL = registry.AIGatewayURL(cfg.Registry.URL)
		}
		if cfg.AI.Gateway.Model == "" {
			cfg.AI.Gateway.Model = defaultCloudAgentModel
		}
	}
	if cfg.AI.Gateway.BaseURL != "" && cfg.AI.Gateway.Auth == "" {
		cfg.AI.Gateway.Auth = "custom"
	}
}

// applyClassifierEnvironment expands classifier.* settings and fills unset fields from
// THREADIFY_CLASSIFIER_* env vars. When auth=threadify_license omits base_url or model,
// defaults resolve against Registry's /api/ai/v1/systemone endpoint.
func applyClassifierEnvironment(cfg *Config) {
	bindings := []struct {
		dst *string
		env string
	}{
		{&cfg.Classifier.BaseURL, "THREADIFY_CLASSIFIER_URL"},
		{&cfg.Classifier.Model, "THREADIFY_CLASSIFIER_MODEL"},
		{&cfg.Classifier.Auth, "THREADIFY_CLASSIFIER_AUTH"},
		{&cfg.Classifier.APIKeyEnv, "THREADIFY_CLASSIFIER_API_KEY_ENV"},
	}
	for _, b := range bindings {
		*b.dst = strings.TrimSpace(expandEnv(*b.dst))
		if *b.dst == "" {
			*b.dst = strings.TrimSpace(os.Getenv(b.env))
		}
	}
	if cfg.Classifier.TimeoutMs == 0 {
		if raw := strings.TrimSpace(os.Getenv("THREADIFY_CLASSIFIER_TIMEOUT_MS")); raw != "" {
			if parsed, err := strconv.Atoi(raw); err == nil {
				cfg.Classifier.TimeoutMs = parsed
			}
		}
	}
	if cfg.Classifier.Auth == "threadify_license" {
		if cfg.Classifier.BaseURL == "" {
			cfg.Classifier.BaseURL = registry.AIGatewayURL(cfg.Registry.URL)
		}
		if cfg.Classifier.Model == "" {
			cfg.Classifier.Model = defaultCloudClassifierModel
		}
	}
}
