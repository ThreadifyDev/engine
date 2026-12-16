package config

import (
	"github.com/spf13/viper"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func runtimeConfig(t *testing.T, source string) (*Config, error) {
	t.Helper()
	v := viper.New()
	v.SetConfigType("yaml")
	if err := v.ReadConfig(strings.NewReader(source)); err != nil {
		t.Fatal(err)
	}
	return LoadFromViper(v)
}

func TestLegacyRedisSectionIgnored(t *testing.T) {
	if _, err := runtimeConfig(t, "redis:\n  mode: external\n  url: redis://legacy:6379/0\n"); err != nil {
		t.Fatalf("legacy redis section should be ignored cleanly: %v", err)
	}
}

func TestCombinedRuntimeDefaults(t *testing.T) {
	cfg, err := runtimeConfig(t, "nats:\n  url: nats://old-host:4222\n")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.NATS.Mode != "embedded" || cfg.RuntimeMode != "combined" || !cfg.Archiver.Enabled {
		t.Fatalf("wrong defaults: mode=%s broker=%s writer=%v", cfg.RuntimeMode, cfg.NATS.Mode, cfg.Archiver.Enabled)
	}
	// Default per-stream ceilings must fit inside the 125 MiB starter store without requiring env overrides.
	if cfg.NATS.ArchivalMaxAgeHours != 0 || cfg.NATS.ArchivalMaxBytes != DefaultArchivalMaxBytes ||
		cfg.NATS.NotificationsMaxBytes != DefaultNotificationsMaxBytes || cfg.NATS.DLQMaxBytes != DefaultDLQMaxBytes ||
		cfg.Archiver.Streams.BlockTimeout <= 0 {
		t.Fatalf("unexpected default NATS limits: archival=%d notif=%d dlq=%d", cfg.NATS.ArchivalMaxBytes, cfg.NATS.NotificationsMaxBytes, cfg.NATS.DLQMaxBytes)
	}
}
func TestExternalWriterConfiguration(t *testing.T) {
	t.Setenv("TEST_NATS_URL", "nats://127.0.0.1:4222")
	cfg, err := runtimeConfig(t, "runtime_mode: writer\nnats:\n  mode: external\n  url: '$TEST_NATS_URL'\n")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.NATS.URL != "nats://127.0.0.1:4222" {
		t.Fatal("URL not expanded")
	}
}
func TestInvalidRuntimeConfiguration(t *testing.T) {
	for _, source := range []string{
		"runtime_mode: writer\n", "runtime_mode: typo\n", "nats:\n  mode: external\n", "nats:\n  mode: typo\n",
		"nats:\n  store_dir: ''\n", "nats:\n  archival_max_bytes: -1\n", "archiver:\n  streams:\n    batch_size: 0\n",
	} {
		t.Run(source, func(t *testing.T) {
			if _, err := runtimeConfig(t, source); err == nil {
				t.Fatal("expected validation error")
			}
		})
	}
}
func TestPersistenceCanBeDisabledExplicitly(t *testing.T) {
	cfg, err := runtimeConfig(t, "archiver:\n  enabled: false\n")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Archiver.Enabled {
		t.Fatal("explicit false overridden")
	}
}

// A launch from another directory cannot silently select a different broker store.
func TestEmbeddedStorageFollowsInstalledBinary(t *testing.T) {
	t.Chdir(t.TempDir())
	cfg, err := runtimeConfig(t, "{}")
	if err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	executable, err = filepath.EvalSymlinks(executable)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(filepath.Dir(executable), "data", "jetstream")
	if cfg.NATS.StoreDir != want || cfg.NATS.StreamName != "NOTIFICATIONS" {
		t.Fatalf("storage=%q want=%q stream=%q", cfg.NATS.StoreDir, want, cfg.NATS.StreamName)
	}
}

// Explicit absolute paths preserve externally mounted or separately managed storage.
func TestEmbeddedStorageAbsoluteOverride(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "store")
	cfg, err := runtimeConfig(t, "nats:\n  store_dir: '"+dir+"'\n")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.NATS.StoreDir != dir {
		t.Fatalf("storage override changed: %q", cfg.NATS.StoreDir)
	}
}

// TestNATSAndPostgresLimitsConfigurableViaEnv proves the shared loader owns hosted environment bindings.
func TestNATSAndPostgresLimitsConfigurableViaEnv(t *testing.T) {
	t.Setenv("NATS_MAX_MEMORY_BYTES", "33554432")
	t.Setenv("NATS_MAX_STORE_BYTES", "536870912")
	t.Setenv("NATS_ARCHIVAL_MAX_BYTES", "134217728")
	t.Setenv("NATS_ARCHIVAL_MAX_AGE_HOURS", "4")
	t.Setenv("NATS_NOTIFICATIONS_MAX_BYTES", "67108864")
	t.Setenv("NATS_NOTIFICATIONS_RETENTION_DAYS", "2")
	t.Setenv("NATS_DLQ_MAX_BYTES", "33554432")
	t.Setenv("NATS_DLQ_RETENTION_DAYS", "5")
	t.Setenv("POSTGRES_MAX_CONNECTIONS", "12")
	t.Setenv("POSTGRES_MAX_IDLE_CONNECTIONS", "3")

	v := viper.New()
	v.SetConfigType("yaml")
	// Deliberately omit AutomaticEnv and key replacement, as the standalone archiver does.
	// YAML values must lose to explicitly supplied deployment variables.
	if err := v.ReadConfig(strings.NewReader("postgres:\n  max_connections: 25\n  max_idle_connections: 5\n")); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFromViper(v)
	// A valid hosted environment must load without caller-specific Viper setup.
	if err != nil {
		t.Fatal(err)
	}
	// Assert the full environment rulebook so a missing binding cannot silently use a larger default.
	if cfg.NATS.MaxMemoryBytes != 33554432 || cfg.NATS.MaxStoreBytes != 536870912 || cfg.NATS.ArchivalMaxAgeHours != 4 ||
		cfg.NATS.ArchivalMaxBytes != 134217728 || cfg.NATS.NotificationsMaxBytes != 67108864 ||
		cfg.NATS.NotificationsRetentionDays != 2 || cfg.NATS.DLQMaxBytes != 33554432 ||
		cfg.NATS.DLQRetentionDays != 5 || cfg.Postgres.MaxConnections != 12 || cfg.Postgres.MaxIdleConnections != 3 {
		t.Fatalf("env overrides not applied: nats=%+v postgres=%+v", cfg.NATS, cfg.Postgres)
	}
}

// TestHostedConnectionEnvironmentWithoutYAML covers entry points with no configured NATS or PostgreSQL section.
func TestHostedConnectionEnvironmentWithoutYAML(t *testing.T) {
	t.Setenv("NATS_MODE", "external")
	t.Setenv("NATS_URL", "nats://127.0.0.1:4223")
	t.Setenv("NATS_STORE_DIR", t.TempDir())
	t.Setenv("POSTGRES_URL", "postgres://localhost/threadify_test?sslmode=disable")
	cfg, err := LoadFromViper(viper.New())
	// Explicit bindings must participate in Unmarshal even when no YAML keys exist.
	if err != nil {
		t.Fatal(err)
	}
	// Preserve deployment routing and mounted storage independently of the invoking binary.
	if cfg.NATS.Mode != "external" || cfg.NATS.URL != os.Getenv("NATS_URL") ||
		cfg.NATS.StoreDir != os.Getenv("NATS_STORE_DIR") || cfg.Postgres.URL != os.Getenv("POSTGRES_URL") {
		t.Fatalf("hosted connection environment not applied: mode=%s store=%s", cfg.NATS.Mode, cfg.NATS.StoreDir)
	}
}

// TestMalformedHostedLimitEnvironmentRejected prevents a bad numeric override from silently selecting defaults.
func TestMalformedHostedLimitEnvironmentRejected(t *testing.T) {
	for _, name := range []string{"NATS_MAX_MEMORY_BYTES", "NATS_MAX_STORE_BYTES", "NATS_ARCHIVAL_MAX_BYTES", "NATS_NOTIFICATIONS_MAX_BYTES", "NATS_DLQ_MAX_BYTES", "POSTGRES_MAX_CONNECTIONS", "POSTGRES_MAX_IDLE_CONNECTIONS"} {
		// Every capacity input must be decoded before startup, including both PostgreSQL pool settings.
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, "invalid-number")
			_, err := LoadFromViper(viper.New())
			// Invalid limits must fail rather than unexpectedly exceed the paid tier's capacity.
			if err == nil {
				t.Fatalf("expected invalid %s to fail configuration loading", name)
			}
		})
	}
}

func TestMinimalConfigSuppliesRuntimeDefaults(t *testing.T) {
	cfg, err := runtimeConfig(t, "{}")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Host != "0.0.0.0" || cfg.Server.Port != 8081 || cfg.Logging.Level != "info" {
		t.Fatalf("unexpected core defaults: server=%+v logging=%+v", cfg.Server, cfg.Logging)
	}
	if cfg.Cache.RulebookTTLMs != 18000000 || cfg.WebSocket.MaxInFlightMax != 100 || cfg.WebSocket.MaxInFlightDefault != 10 || cfg.WebSocket.ReadDeadlineSeconds != 60 {
		t.Fatalf("unexpected cache/ws defaults: cache=%+v ws=%+v", cfg.Cache, cfg.WebSocket)
	}
	if cfg.NotificationSystem.DefaultScope != "participant" || len(cfg.NotificationSystem.Scopes) != 3 {
		t.Fatalf("unexpected notification_system defaults: %+v", cfg.NotificationSystem)
	}
}

func TestExplicitNotificationScopesNotMergedWithDefaults(t *testing.T) {
	cfg, err := runtimeConfig(t, `notification_system:
  default_scope: custom
  scopes:
    custom:
      description: Custom scope
      permissions:
        - completions
`)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.NotificationSystem.DefaultScope != "custom" || len(cfg.NotificationSystem.Scopes) != 1 {
		t.Fatalf("expected only custom scope, got %+v", cfg.NotificationSystem)
	}
}
