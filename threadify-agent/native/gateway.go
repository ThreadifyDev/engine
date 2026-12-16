package main

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"
)

// Configuration errors name only the field, never a value from Engine YAML.
type configReader struct{ err error }

func (r *configReader) mapping(value any, path string, allowed ...string) object {
	m := obj(value)
	if r.err != nil {
		return nil
	}
	for k := range m {
		if !slices.Contains(allowed, k) {
			m = nil
			break
		}
	}
	if m == nil {
		r.err = fmt.Errorf("%s must be a mapping containing only supported settings", path)
	}
	return m
}

func (r *configReader) field(m object, k string) string {
	raw, ok := m[k]
	if !ok {
		return ""
	}
	value, ok := raw.(string)
	if !ok && r.err == nil {
		r.err = fmt.Errorf("%s must be a string", k)
	}
	if strings.HasPrefix(value, "$") {
		name, def, _ := strings.Cut(value[1:], ":")
		value = os.Getenv(name)
		if value == "" {
			value = def
		}
	}
	return strings.TrimSpace(value)
}

func gateway(path string) (object, error) {
	raw, err := os.ReadFile(path)
	var value any
	if err != nil || yaml.Unmarshal(raw, &value) != nil {
		return nil, errors.New("Unable to read Threadify AI configuration YAML")
	}
	root := obj(value)
	if root["ai"] == nil {
		return nil, errors.New("Threadify configuration requires an ai section")
	}
	r := configReader{}
	ai := r.mapping(root["ai"], "ai", "enabled", "gateway", "agent")
	if flag, ok := ai["enabled"]; ok {
		if _, ok := flag.(bool); !ok {
			return nil, errors.New("ai.enabled must be a boolean")
		}
		if !yes(flag) {
			return nil, errors.New("Threadify AI is disabled by configuration")
		}
	}
	return r.gatewaySettings(path, root, ai)
}

func (r *configReader) optionalField(m object, k string) string {
	if m[k] == nil {
		return ""
	}
	return r.field(m, k)
}

func isInvalidCLIModelRune(r rune) bool {
	return unicode.IsSpace(r) || unicode.IsControl(r)
}

func validateGatewaySettings(base, model, cliModel string) (*url.URL, error) {
	u, valid := parseURL(base)
	if !valid || u.RawQuery != "" || u.ForceQuery {
		return nil, errors.New("ai.gateway.base_url must be an HTTP(S) URL without credentials, query or fragment")
	}
	if model == "" || strings.IndexFunc(model, unicode.IsSpace) >= 0 {
		return nil, errors.New("ai.gateway.model must be a non-empty model identifier")
	}
	if cliModel != "" && strings.IndexFunc(cliModel, isInvalidCLIModelRune) >= 0 {
		return nil, errors.New("ai.gateway.cli_model must be a valid model identifier")
	}
	return u, nil
}

func (r *configReader) gatewaySettings(path string, root, ai object) (object, error) {
	g := r.mapping(ai["gateway"], "ai.gateway", "base_url", "model", "cli_model", "auth", "api_key_env", "tls")
	base, model := r.field(g, "base_url"), r.field(g, "model")
	cliModel := r.optionalField(g, "cli_model")
	keyName := r.field(g, "api_key_env")
	auth := r.optionalField(g, "auth")
	if r.err != nil {
		return nil, r.err
	}
	u, err := validateGatewaySettings(base, model, cliModel)
	if err != nil {
		return nil, err
	}
	normalizedAuth := auth
	if normalizedAuth == "" {
		normalizedAuth = "custom"
	}
	out := object{
		"base_url":        strings.TrimRight(base, "/"),
		"model":           model,
		"cli_model":       cliModel,
		"auth":            normalizedAuth,
		"api_key":         "",
		"installation_id": "",
	}
	if err := r.tls(g, out, path, u); err != nil {
		return nil, err
	}
	return r.credentials(root, out, u, auth, keyName)
}

func (r *configReader) credentials(root, out object, u *url.URL, auth, keyName string) (object, error) {
	switch auth {
	case "", "custom":
		if keyName != "" {
			if !regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`).MatchString(keyName) {
				return nil, errors.New("ai.gateway.api_key_env must name an environment variable")
			}
			out["api_key"] = os.Getenv(keyName)
			if trim(out["api_key"]) == "" {
				return nil, errors.New("The environment variable named by ai.gateway.api_key_env is empty or unset")
			}
		}
	case "threadify_license":
		if keyName != "" {
			return nil, errors.New("threadify_license auth cannot be combined with api_key_env")
		}
		return r.license(root, out, u)

	default:
		return nil, errors.New("ai.gateway.auth must be custom or threadify_license")
	}
	return out, nil
}

func (r *configReader) tls(g, out object, path string, u *url.URL) error {
	if tls, ok := g["tls"]; ok {
		opts := r.mapping(tls, "ai.gateway.tls", "ca_file", "cert_file", "key_file")
		if len(opts) > 0 && u.Scheme != "https" {
			return errors.New("ai.gateway.tls requires an HTTPS gateway")
		}
		for k := range opts {
			if v := r.field(opts, k); v != "" {
				if !filepath.IsAbs(v) {
					v = filepath.Join(filepath.Dir(path), v)
				}
				out[k] = v
			}
		}
		if r.err != nil {
			return r.err
		}
		if (out["cert_file"] == nil) != (out["key_file"] == nil) {
			return errors.New("ai.gateway.tls requires both cert_file and key_file")
		}
	}
	return nil
}

func (r *configReader) license(root, out object, u *url.URL) (object, error) {
	if !licenseEndpoint(u) {
		return nil, errors.New("threadify_license auth requires HTTPS except on loopback")
	}
	registry := obj(root["registry"])
	if root["registry"] != nil && registry == nil {
		return nil, errors.New("registry must be a mapping for threadify_license auth")
	}
	if registry["license_key"] != nil && registry["license_key"] != "" {
		return nil, errors.New("registry.license_key is removed; set top-level license_key instead")
	}
	key, install := r.field(root, "license_key"), r.field(registry, "installation_id")
	if r.err != nil {
		return nil, r.err
	}
	if key == "" {
		key = env("THREADIFY_LICENSE_KEY", "")
	}
	if install == "" {
		install = env("THREADIFY_INSTALLATION_ID", "")
	}
	if key == "" {
		return nil, errors.New("threadify_license auth requires the Engine's existing license")
	}
	out["api_key"] = key
	out["installation_id"] = install
	return out, nil
}

func licenseEndpoint(u *url.URL) bool {
	return u.Scheme == "https" || strings.EqualFold(u.Hostname(), "localhost") || net.ParseIP(u.Hostname()).IsLoopback()
}
