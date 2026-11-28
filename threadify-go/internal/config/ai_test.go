package config

import "testing"

func TestAIGatewayYAML(t *testing.T) {
	cfg, err := runtimeConfig(t, `ai:
  enabled: false
  agent:
    url: https://agent.test
  gateway:
    auth: custom
    base_url: https://gateway.test/v1
    model: org/model
    api_key_env: LOCAL_AI_KEY
    tls:
      ca_file: certs/ca.pem
      cert_file: certs/client.pem
      key_file: certs/client-key.pem
`)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AI == nil || cfg.AI.Enabled == nil || *cfg.AI.Enabled {
		t.Fatal("AI disable flag was lost")
	}
	if cfg.AI.Agent.URL != "https://agent.test" {
		t.Fatal("external agent URL was lost")
	}
	if cfg.AI.Gateway.Auth != "custom" || cfg.AI.Gateway.Model != "org/model" || cfg.AI.Gateway.APIKeyEnv != "LOCAL_AI_KEY" || cfg.AI.Gateway.TLS.KeyFile != "certs/client-key.pem" {
		t.Fatal("gateway config was lost")
	}
}

func TestAIGatewayEnvDefaultsToCustomAndAllowsCloudOverride(t *testing.T) {
	t.Setenv("THREADIFY_AI_GATEWAY_URL", "https://custom.gateway.test/v1")
	t.Setenv("THREADIFY_AI_GATEWAY_MODEL", "org/model")
	t.Setenv("THREADIFY_AI_GATEWAY_CA_FILE", "certs/ca.pem")
	t.Setenv("THREADIFY_AI_GATEWAY_CERT_FILE", "certs/client.pem")
	t.Setenv("THREADIFY_AI_GATEWAY_KEY_FILE", "certs/client-key.pem")
	cfg, err := runtimeConfig(t, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AI == nil {
		t.Fatal("expected AI config from env")
	}
	if cfg.AI.Gateway.Auth != "custom" {
		t.Fatalf("expected default auth custom, got %q", cfg.AI.Gateway.Auth)
	}
	if cfg.AI.Gateway.BaseURL != "https://custom.gateway.test/v1" || cfg.AI.Gateway.Model != "org/model" {
		t.Fatalf("unexpected gateway config: %+v", cfg.AI.Gateway)
	}
	if cfg.AI.Gateway.TLS.CAFile != "certs/ca.pem" || cfg.AI.Gateway.TLS.CertFile != "certs/client.pem" || cfg.AI.Gateway.TLS.KeyFile != "certs/client-key.pem" {
		t.Fatalf("expected TLS file paths from env, got %+v", cfg.AI.Gateway.TLS)
	}

	t.Setenv("THREADIFY_AI_GATEWAY_AUTH", "threadify_license")
	t.Setenv("THREADIFY_AI_GATEWAY_URL", "https://ai.threadify.dev/v1")
	t.Setenv("THREADIFY_AI_GATEWAY_MODEL", "threadify-agent")
	cloudCfg, err := runtimeConfig(t, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	if cloudCfg.AI.Gateway.Auth != "threadify_license" || cloudCfg.AI.Gateway.BaseURL != "https://ai.threadify.dev/v1" || cloudCfg.AI.Gateway.Model != "threadify-agent" {
		t.Fatalf("unexpected cloud gateway config: %+v", cloudCfg.AI.Gateway)
	}
}
