package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func loadSource(t *testing.T, source string) (*Config, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(path)
}

// TestSharedLicenseSettings verifies top-level license keys resolve and removed registry.* keys are rejected.
func TestSharedLicenseSettings(t *testing.T) {
	cfg, err := loadSource(t, "license_key: lic_new\nserver:\n  browser_origin: https://engine.example.test\n")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Registry.LicenseKey != "lic_new" || cfg.Registry.BrowserOrigin != "https://engine.example.test" {
		t.Fatalf("new keys not resolved: %+v", cfg.Registry)
	}
	for _, src := range []string{
		"registry:\n  license_key: lic_old\n",
		"registry:\n  browser_origin: https://old.example.test\n",
	} {
		if _, err = loadSource(t, src); err == nil || !strings.Contains(err.Error(), "is removed") {
			t.Fatalf("expected removed-key error for %q, got %v", src, err)
		}
	}
}
