package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/internal/config"
	"go.uber.org/zap"
)

func clearAgentEnvironment(t *testing.T) {
	t.Helper()
	for _, name := range []string{"THREADIFY_AGENT_URL", "THREADIFY_HARNEST_URL"} {
		t.Setenv(name, "")
		require.NoError(t, os.Unsetenv(name))
	}
}

func TestAgentActivationConfiguration(t *testing.T) {
	clearAgentEnvironment(t)
	for _, tc := range []struct {
		name, external, mode, wantState string
		local, disabled, wantError      bool
	}{
		{name: "absent", mode: "none", wantState: "disabled"},
		{name: "local", local: true, mode: "local", wantState: "starting"},
		{name: "external", external: "https://agent.example.test", mode: "external", wantState: "starting"},
		{name: "explicit disable", external: "https://agent.example.test", disabled: true, mode: "none", wantState: "disabled"},
		{name: "conflicting activation", local: true, external: "https://agent.example.test", wantError: true},
		{name: "conflicting disable", local: true, disabled: true, wantError: true},
		{name: "malformed external URL", external: "file:///tmp/agent", wantError: true},
		{name: "credentials in URL", external: "https://user:secret@agent.example.test", wantError: true},
		{name: "path in URL", external: "https://agent.example.test/private", wantError: true},
		{name: "Engine sharing endpoint rejected", external: "https://engine.example.test/v1/agent/shared", wantError: true},
		{name: "Engine sharing endpoint trailing slash rejected", external: "https://engine.example.test/v1/agent/shared/", wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{WithAgent: tc.local, AI: &config.AIConfig{}}
			cfg.AI.Agent.URL = tc.external
			if tc.disabled {
				enabled := false
				cfg.AI.Enabled = &enabled
			}
			err := ValidateAgentConfiguration(cfg)
			if tc.wantError {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			connection := newAgentConnection(cfg, zap.NewNop())
			t.Cleanup(func() { require.NoError(t, connection.close()) })
			status := connection.snapshot()
			require.Equal(t, tc.mode, status.Mode)
			require.Equal(t, tc.wantState, status.Status)
			require.Equal(t, tc.mode != "none", status.Enabled)
		})
	}
}

func TestAgentExternalSettingPrecedence(t *testing.T) {
	clearAgentEnvironment(t)
	cfg := &config.Config{AI: &config.AIConfig{}}
	cfg.AI.Agent.URL = "https://yaml.test"
	require.Equal(t, "https://yaml.test", externalAgentURL(cfg))
	t.Setenv("THREADIFY_AGENT_URL", "https://env.test")
	require.Equal(t, "https://env.test", externalAgentURL(cfg))
	t.Setenv("THREADIFY_AGENT_URL", "")
	require.Empty(t, externalAgentURL(cfg))
}

func TestAgentGatewaySettingsAloneDoNotActivateAgent(t *testing.T) {
	clearAgentEnvironment(t)
	enabled := true
	cfg := &config.Config{AI: &config.AIConfig{Enabled: &enabled}}
	cfg.AI.Gateway.BaseURL = "http://localhost:11434/v1"
	cfg.AI.Gateway.Model = "some-model"
	connection := newAgentConnection(cfg, zap.NewNop())
	connection.start(context.Background(), "http://engine.invalid")
	require.Nil(t, connection.local)
	// The agentStatus GraphQL query answers with this snapshot.
	status, err := json.Marshal(connection.snapshot())
	require.NoError(t, err)
	require.JSONEq(t, `{"enabled":false,"status":"disabled","mode":"none"}`, string(status))
	w := httptest.NewRecorder()
	connection.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/harnest/responses", nil))
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	require.Contains(t, w.Body.String(), "disabled")
	require.NoError(t, connection.close())
}

func TestLicensedBundledAgentUsesRegistryDefault(t *testing.T) {
	t.Setenv("THREADIFY_LICENSE_KEY", "test-license")
	t.Setenv("THREADIFY_REGISTRY_URL", "https://registry.example.test/")
	cfg := &config.Config{WithAgent: true}
	defaults := buildAIGatewayDefaults(cfg, "installation", "local")
	require.Equal(t, "threadify_license", defaults.Auth)
	require.Equal(t, "https://registry.example.test/api/ai/v1", defaults.BaseURL)
	require.Equal(t, "threadify-agent", defaults.Model)
	require.Equal(t, "test-license", defaults.LicenseKey)
	require.Nil(t, cfg.AI, "deriving defaults must not modify the deployment config")

	cfg.Registry.LicenseKey = "configured-license"
	cfg.Registry.URL = "https://custom-registry.example.test"
	cfg.AI = &config.AIConfig{}
	cfg.AI.Gateway.Model = "deepseek/deepseek-flash"
	cfg.AI.Gateway.CLIModel = "openai/gpt-6-luna"
	override := buildAIGatewayDefaults(cfg, "installation", "local")
	require.Equal(t, "threadify_license", override.Auth)
	require.Equal(t, "configured-license", override.LicenseKey)
	require.Equal(t, "https://custom-registry.example.test/api/ai/v1", override.BaseURL)
	require.Equal(t, cfg.AI.Gateway.Model, override.Model)
	require.Equal(t, cfg.AI.Gateway.CLIModel, override.CLIModel)
}

func TestAgentDefaultRequiresLicensedBundledMode(t *testing.T) {
	t.Setenv("THREADIFY_LICENSE_KEY", "")
	require.Empty(t, buildAIGatewayDefaults(&config.Config{}, "id", "local").BaseURL)
	t.Setenv("THREADIFY_LICENSE_KEY", "test-license")
	for _, mode := range []string{"none", "external"} {
		require.Empty(t, buildAIGatewayDefaults(&config.Config{}, "id", mode).BaseURL)
	}
	for _, setup := range []func(*config.AIConfig){
		func(ai *config.AIConfig) { ai.Gateway.Auth = "custom" },
		func(ai *config.AIConfig) { ai.Gateway.APIKeyEnv = "CUSTOM_KEY" },
		func(ai *config.AIConfig) { ai.Gateway.TLS.CAFile = "ca.pem" },
		func(ai *config.AIConfig) { disabled := false; ai.Enabled = &disabled },
		func(ai *config.AIConfig) { ai.Gateway.BaseURL = "https://custom.example.test/v1" },
	} {
		cfg := &config.Config{AI: &config.AIConfig{}}
		setup(cfg.AI)
		defaults := buildAIGatewayDefaults(cfg, "id", "local")
		require.Equal(t, "custom", defaults.Auth)
		require.Equal(t, cfg.AI.Gateway.BaseURL, defaults.BaseURL)
		require.Empty(t, defaults.Model)
	}
}

func TestAgentExternalAvailability(t *testing.T) {
	clearAgentEnvironment(t)
	for _, code := range []int{http.StatusOK, http.StatusUnauthorized, http.StatusServiceUnavailable, http.StatusTemporaryRedirect} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				require.Equal(t, "/healthz", r.URL.Path)
				require.Empty(t, r.Header.Get("Authorization"))
				w.Header().Set("Location", "https://must-not-follow.invalid")
				w.WriteHeader(code)
			}))
			defer upstream.Close()
			cfg := &config.Config{AI: &config.AIConfig{}}
			cfg.AI.Agent.URL = upstream.URL
			connection := newAgentConnection(cfg, zap.NewNop())
			defer connection.close()
			connection.start(context.Background(), "http://engine.invalid")
			want := "unavailable"
			if code == http.StatusOK {
				want = "ready"
			}
			require.Eventually(t, func() bool { return connection.snapshot().Status == want }, time.Second, time.Millisecond*5)
			require.True(t, connection.snapshot().Enabled)
		})
	}
}

func TestAgentWriterModeRejectsLocalActivation(t *testing.T) {
	clearAgentEnvironment(t)
	require.ErrorContains(t, ValidateAgentConfiguration(&config.Config{RuntimeMode: "writer", WithAgent: true}), "writer")
}
