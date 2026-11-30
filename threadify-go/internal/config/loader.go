package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	sharedconfig "threadify-go/shared/config"
	"time"

	"github.com/spf13/viper"
)

const defaultMetricsPort = 8082

func LoadFromViper(v *viper.Viper) (*Config, error) {
	if v == nil {
		v = viper.GetViper()
	}
	setRuntimeDefaults(v)
	var cfg Config

	if err := v.Unmarshal(&cfg); err != nil {
		return nil, fmt.Errorf("unmarshal config: %w", err)
	}
	applyAIEnvironment(&cfg)
	cfg.Classifier.BaseURL = expandEnv(cfg.Classifier.BaseURL)
	cfg.Classifier.Model = expandEnv(cfg.Classifier.Model)

	cfg.Registry.URL = expandEnv(cfg.Registry.URL)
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
	cfg.Supabase.URL = expandEnv(cfg.Supabase.URL)
	cfg.Supabase.PublishableKey = expandEnv(cfg.Supabase.PublishableKey)

	// Expand environment variables for hash chain secrets
	for key, secret := range cfg.Security.HashChainSecrets {
		cfg.Security.HashChainSecrets[key] = expandEnv(secret)
	}

	// Expand environment variables for billing configuration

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

// setRuntimeDefaults supplies safe defaults without overriding explicitly configured values.
func setRuntimeDefaults(v *viper.Viper) {
	v.SetDefault("server.public_url", "$THREADIFY_PUBLIC_URL:")
	v.SetDefault("runtime_mode", "combined")
	v.SetDefault("rules.engine", RulesEngineCode)
	v.SetDefault("nats.mode", "embedded")
	v.SetDefault("nats.store_dir", "data/jetstream")
	v.SetDefault("nats.max_memory_bytes", int64(64<<20))
	v.SetDefault("nats.max_store_bytes", int64(8<<30))
	v.SetDefault("nats.archival_max_bytes", int64(1<<30))
	v.SetDefault("nats.archival_max_age_hours", 0)
	v.SetDefault("nats.pool_size", 2)
	v.SetDefault("nats.archiver_max_deliver", -1)
	v.SetDefault("nats.archiver_ack_wait_seconds", 30)
	// These defaults make the complete NATS section optional, including the
	// notification stream required by all normal Engine startup paths.
	v.SetDefault("nats.cluster_id", "threadify-cluster")
	v.SetDefault("nats.client_id", "threadify-server")
	v.SetDefault("nats.stream_name", "NOTIFICATIONS")
	v.SetDefault("nats.retention_hours", 48)
	v.SetDefault("nats.max_age_hours", 168)
	v.SetDefault("nats.ack_wait_seconds", 30)
	v.SetDefault("nats.consumer_ack_wait_seconds", 30)
	v.SetDefault("nats.consumer_max_deliver", 3)
	v.SetDefault("nats.consumer_max_ack_pending", 100)
	v.SetDefault("nats.notifications_retention_days", 3)
	v.SetDefault("nats.notifications_max_bytes", int64(256<<20))
	v.SetDefault("nats.dlq_retention_days", 7)
	v.SetDefault("nats.dlq_max_bytes", int64(100<<20))
	v.SetDefault("postgres.max_connections", 25)
	v.SetDefault("postgres.max_idle_connections", 5)
	v.SetDefault("archiver.enabled", true)
	v.SetDefault("archiver.streams.batch_size", 100)
	v.SetDefault("archiver.streams.block_timeout_ms", 1000)
	v.SetDefault("archiver.streams.step_state_flush_interval_ms", 1000)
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
		if cfg.Classifier.Auth == "threadify_license" && cfg.Registry.LicenseKey == "" {
			return fmt.Errorf("classifier.auth=threadify_license requires license_key")
		}
		if cfg.Classifier.TimeoutMs < 0 || cfg.Classifier.TimeoutMs > 30000 {
			return fmt.Errorf("classifier.timeout_ms must be between 0 and 30000")
		}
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

// applyLicenseSettings resolves license_key and server.browser_origin, falling
// back to the legacy registry.* keys so existing configurations keep working.
// Both spellings are kept in sync after loading.
func applyLicenseSettings(cfg *Config) error {
	settings := []struct {
		key, legacyKey string
		value, legacy  *string
	}{
		{"license_key", "registry.license_key", &cfg.LicenseKey, &cfg.Registry.LicenseKey},
		{"server.browser_origin", "registry.browser_origin", &cfg.Server.BrowserOrigin, &cfg.Registry.BrowserOrigin},
	}
	for _, s := range settings {
		if *s.value != "" && *s.legacy != "" && *s.value != *s.legacy {
			return fmt.Errorf("%s and %s are both set to different values; keep only %s", s.key, s.legacyKey, s.key)
		}
		if *s.value == "" {
			*s.value = *s.legacy
		}
		*s.legacy = *s.value
	}
	return nil
}

// applyAIEnvironment expands $VAR:default placeholders in ai.* settings and
// fills unset gateway fields from THREADIFY_AI_GATEWAY_* environment variables.
// Auth defaults to "custom" so custom gateways never receive a Threadify license.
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
	if cfg.AI.Gateway.BaseURL != "" && cfg.AI.Gateway.Auth == "" {
		cfg.AI.Gateway.Auth = "custom"
	}
}
