package config

import (
	"fmt"
	"os"
	"strings"
	"threadify-go/shared/registry"

	"gopkg.in/yaml.v3"
)

// JWKSSettings holds the JWKS endpoint configuration used by the engine to
// validate bearer tokens issued by any OIDC-compliant auth provider.
type JWKSSettings struct {
	URL      string `yaml:"url"`
	Audience string `yaml:"audience"`
	Issuer   string `yaml:"issuer"`
}

// Config holds shared YAML configuration loaded by auxiliary utilities.
type Config struct {
	LicenseKey string          `yaml:"license_key"`
	Registry   registry.Config `yaml:"registry"`
	Postgres   struct {
		URL                string `yaml:"url"`
		Host               string `yaml:"host"`
		Port               int    `yaml:"port"`
		User               string `yaml:"user"`
		Password           string `yaml:"password"`
		Name               string `yaml:"name"`
		MaxConnections     int    `yaml:"max_connections"`
		MaxIdleConnections int    `yaml:"max_idle_connections"`
	} `yaml:"postgres"`

	Server struct {
		Port          int    `yaml:"port"`
		Host          string `yaml:"host"`
		BrowserOrigin string `yaml:"browser_origin"`
	} `yaml:"server"`

	AuthProvider string       `yaml:"auth_provider"`
	JWKS         JWKSSettings `yaml:"jwks"`
}

// Load parses a YAML config file, expands $VAR:default placeholders, and wires license fields onto Registry.
func Load(path string) (*Config, error) {
	cfg, err := parseYAML[Config](path)
	if err != nil {
		return nil, err
	}

	cfg.expandEnvVars()
	if err := cfg.applyLicenseSettings(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// expandEnvVars expands $VAR:default syntax across supported shared config fields.
func (c *Config) expandEnvVars() {
	expand := expandEnv

	c.Postgres.URL = expand(c.Postgres.URL)
	c.Registry.URL = expand(c.Registry.URL)
	c.Registry.InstallationID = expand(c.Registry.InstallationID)
	c.Registry.CompanyID = expand(c.Registry.CompanyID)
	c.LicenseKey = expand(c.LicenseKey)
	c.Server.BrowserOrigin = expand(c.Server.BrowserOrigin)

	c.JWKS.URL = expand(c.JWKS.URL)
	c.JWKS.Audience = expand(c.JWKS.Audience)
	c.JWKS.Issuer = expand(c.JWKS.Issuer)
}

func parseYAML[T any](path string) (*T, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read config file %q: %w", path, err)
	}
	var v T
	if err := yaml.Unmarshal(data, &v); err != nil {
		return nil, fmt.Errorf("failed to parse config file %q: %w", path, err)
	}
	return &v, nil
}

func expandEnv(value string) string {
	if !strings.HasPrefix(value, "$") {
		return value
	}
	name, def, _ := strings.Cut(value[1:], ":")
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

// applyLicenseSettings populates Registry runtime fields from top-level license_key and server.browser_origin.
func (c *Config) applyLicenseSettings() error {
	// Reject deprecated registry.license_key and registry.browser_origin fields rather than silently merging them.
	if c.Registry.LicenseKey != "" {
		return fmt.Errorf("registry.license_key is removed; set top-level license_key instead")
	}
	if c.Registry.BrowserOrigin != "" {
		return fmt.Errorf("registry.browser_origin is removed; set server.browser_origin instead")
	}
	c.Registry.LicenseKey = c.LicenseKey
	c.Registry.BrowserOrigin = c.Server.BrowserOrigin
	return nil
}
