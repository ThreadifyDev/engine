package app

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/internal/config"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/middleware"
	sharedauth "threadify-go/shared/auth"
	"threadify-go/shared/rbac"
)

// TestAgentServiceURLConfig verifies THREADIFY_AGENT_URL controls proxy routing without legacy env fallbacks.
func TestAgentServiceURLMigration(t *testing.T) {
	t.Setenv("THREADIFY_AGENT_URL", "http://threadify-agent:8090")
	require.Equal(t, "http://threadify-agent:8090", agentServiceURL())
	t.Setenv("THREADIFY_AGENT_URL", "")
	require.Empty(t, agentServiceURL())
	w := httptest.NewRecorder()
	configuredAgentProxy(agentServiceURL(), nil).ServeHTTP(w, httptest.NewRequest("POST", "/api/harnest/responses", nil))
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	require.Contains(t, w.Body.String(), "THREADIFY_AGENT_URL")
	require.NotContains(t, w.Body.String(), "HARNEST")
	require.NoError(t, os.Unsetenv("THREADIFY_AGENT_URL"))
	require.Empty(t, agentServiceURL())
}

func TestAgentProxyScopesTransportAndCredentials(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/responses", r.URL.Path)
		require.Equal(t, "Bearer synthetic-session", r.Header.Get("Authorization"))
		for _, header := range []string{"Cookie", "Origin", "X-API-Key", "X-Threadify-CSRF", "X-Forwarded-Host"} {
			require.Empty(t, r.Header.Get(header))
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Set-Cookie", "should-not-escape=1")
		_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\"}\n\n")
	}))
	defer upstream.Close()
	r := httptest.NewRequest("POST", "/api/harnest/responses", strings.NewReader(`{"input":"Hello"}`))
	r.Header.Set("Authorization", "Bearer synthetic-session")
	r.Header.Set("Cookie", "private-cookie=1")
	r.Header.Set("Origin", "https://threadify.test")
	r.Header.Set("X-Forwarded-Host", "spoofed.test")
	w := httptest.NewRecorder()
	agentProxy(upstream.URL).ServeHTTP(w, r)
	require.Equal(t, 200, w.Code)
	require.Contains(t, w.Body.String(), "response.completed")
	require.Empty(t, w.Header().Get("Set-Cookie"))
	require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
}

func TestAgentProxyRejectsUnrelatedRoutesAndRedirects(t *testing.T) {
	for _, path := range []string{"/docs", "/admin", "/sessions/../docs", "/client-tools/x/extra", "/sessions/a/b/c"} {
		require.False(t, allowedAgentRoute("POST", path))
	}
	require.True(t, allowedAgentRoute("POST", "/client-tools/client_tool_123"))
	require.True(t, allowedAgentRoute("GET", "/sessions/session-123/messages"))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "https://unexpected.test", 307) }))
	defer server.Close()
	w := httptest.NewRecorder()
	agentProxy(server.URL).ServeHTTP(w, httptest.NewRequest("POST", "/api/harnest/responses", nil))
	require.Equal(t, 502, w.Code)
}

func TestAgentProxyUsesPrivateLocalTLSTransport(t *testing.T) {
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "Bearer signed-in-user", r.Header.Get("Authorization"))
		_, _ = io.WriteString(w, "private agent reached")
	}))
	defer upstream.Close()
	request := httptest.NewRequest(http.MethodPost, "/api/harnest/responses", nil)
	request.Header.Set("Authorization", "Bearer signed-in-user")
	w := httptest.NewRecorder()
	agentProxyWithTransport(upstream.URL, upstream.Client().Transport).ServeHTTP(w, request)
	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), "private agent reached")
}

func TestAgentIdentityReturnsOnlyScopedFacts(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/identity", func(c *gin.Context) {
		c.Set(sharedauth.CtxUserID, "user-1")
		c.Set(sharedauth.CtxCompanyID, "company-1")
		c.Set(sharedauth.CtxEmail, "not-in-response@example.test")
		agentIdentity(nil)(c)
	})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/identity", nil))
	require.JSONEq(t, `{"user_id":"user-1","company_id":"company-1","permissions":[]}`, w.Body.String())
}

func TestAgentDisabledByYAMLDoesNotCallHarnest(t *testing.T) {
	enabled := false
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("disabled agent contacted upstream") }))
	defer upstream.Close()
	w := httptest.NewRecorder()
	configuredAgentProxy(upstream.URL, &config.AIConfig{Enabled: &enabled}).ServeHTTP(w, httptest.NewRequest("POST", "/api/harnest/responses", nil))
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	require.Contains(t, w.Body.String(), "disabled by configuration")
}

func TestAgentProxyCLIHeaderForwarding(t *testing.T) {
	t.Run("forwards X-API-Key and strips unrelated headers", func(t *testing.T) {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, "/responses", r.URL.Path)
			require.Equal(t, "tfcli_synthetic-cli-key", r.Header.Get("X-API-Key"))
			require.Equal(t, "application/json", r.Header.Get("Content-Type"))
			require.Equal(t, "text/event-stream", r.Header.Get("Accept"))
			for _, header := range []string{"Authorization", "X-Threadify-Agent-Model", "Cookie", "Origin", "X-Threadify-CSRF", "X-Forwarded-Host"} {
				require.Empty(t, r.Header.Values(header), "header %s must not be forwarded", header)
			}
			w.WriteHeader(http.StatusOK)
		}))
		defer upstream.Close()

		req := httptest.NewRequest(http.MethodPost, "/api/harnest/responses", strings.NewReader(`{"input":"Hello"}`))
		req.Header.Set("X-API-Key", "tfcli_synthetic-cli-key")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "text/event-stream")
		req.Header.Set("Cookie", "private-cookie=1")
		req.Header.Set("Origin", "https://threadify.test")
		req.Header.Set("X-Threadify-CSRF", "csrf-token")
		req.Header.Set("X-Forwarded-Host", "spoofed.test")
		w := httptest.NewRecorder()
		agentProxy(upstream.URL).ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code)
	})

	t.Run("Authorization takes precedence over X-API-Key and drops CLI model header", func(t *testing.T) {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, "Bearer synthetic-session", r.Header.Get("Authorization"))
			require.Equal(t, "application/json", r.Header.Get("Content-Type"))
			require.Equal(t, "application/json", r.Header.Get("Accept"))
			require.Empty(t, r.Header.Values("X-API-Key"))
			require.Empty(t, r.Header.Values("X-Threadify-Agent-Model"))
			w.WriteHeader(http.StatusOK)
		}))
		defer upstream.Close()

		req := httptest.NewRequest(http.MethodPost, "/api/harnest/responses", strings.NewReader(`{"input":"Hello"}`))
		req.Header.Set("Authorization", "Bearer synthetic-session")
		req.Header.Set("X-API-Key", "tfcli_should-not-forward")
		req.Header.Set("X-Threadify-Agent-Model", "openai/gpt-4o")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		w := httptest.NewRecorder()
		agentProxy(upstream.URL).ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code)
	})
}

func TestAgentProxyCLIModelHeaderValidation(t *testing.T) {
	maxLenModel := strings.Repeat("m", 200)
	cases := []struct {
		name      string
		headerVal string
		want      string
	}{
		{name: "valid model", headerVal: "openai/gpt-4o", want: "openai/gpt-4o"},
		{name: "valid trimmed model", headerVal: "  anthropic/claude-sonnet-4-6  ", want: "anthropic/claude-sonnet-4-6"},
		{name: "valid max length 200", headerVal: maxLenModel, want: maxLenModel},
		{name: "empty", headerVal: "", want: ""},
		{name: "whitespace only", headerVal: "   \t ", want: ""},
		{name: "exceeds max length", headerVal: strings.Repeat("m", 201), want: ""},
		{name: "internal space", headerVal: "openai/gpt 4o", want: ""},
		{name: "internal tab", headerVal: "openai/\tgpt-4o", want: ""},
		{name: "null control char", headerVal: "openai/gpt-4o\x00", want: ""},
		{name: "unit separator control char", headerVal: "openai/gpt-4o\x1f", want: ""},
		{name: "crlf injection", headerVal: "openai/gpt-4o\r\nX-Injected: 1", want: ""},
		{name: "del char 127", headerVal: "openai/gpt-4o\x7f", want: ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotModel, gotAPIKey string
			var gotModelValues []string
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotAPIKey = r.Header.Get("X-API-Key")
				gotModel = r.Header.Get("X-Threadify-Agent-Model")
				gotModelValues = append([]string(nil), r.Header.Values("X-Threadify-Agent-Model")...)
				w.WriteHeader(http.StatusOK)
			}))
			defer upstream.Close()

			req := httptest.NewRequest(http.MethodPost, "/api/harnest/responses", strings.NewReader(`{"input":"Hello"}`))
			req.Header.Set("X-API-Key", "tfcli_valid-key")
			if tc.headerVal != "" {
				req.Header["X-Threadify-Agent-Model"] = []string{tc.headerVal}
			}
			w := httptest.NewRecorder()
			agentProxy(upstream.URL).ServeHTTP(w, req)
			require.Equal(t, http.StatusOK, w.Code)
			require.Equal(t, "tfcli_valid-key", gotAPIKey)
			require.Equal(t, tc.want, gotModel)
			if tc.want == "" {
				require.Empty(t, gotModelValues)
			}
		})
	}
}

func TestAgentIdentityClientSurfaceAndAuthDual(t *testing.T) {
	gin.SetMode(gin.TestMode)
	loader, err := rbac.NewEmbeddedLoader()
	require.NoError(t, err)

	newRouter := func(authSvc domain.AuthService) *gin.Engine {
		r := gin.New()
		r.GET("/v1/agent/identity",
			middleware.AuthMiddleware(authSvc, middleware.AuthDual),
			managementPermission(loader, "agent.use"),
			agentIdentity(loader),
		)
		return r
	}

	t.Run("CLI API key with user role includes client_surface cli", func(t *testing.T) {
		router := newRouter(&stubDualAuth{
			apiKeyUser: &domain.UserInfo{
				OwnerID:   "user-cli",
				CompanyID: "company-1",
				Roles:     []string{"member"},
			},
		})
		req := httptest.NewRequest(http.MethodGet, "/v1/agent/identity", nil)
		req.Header.Set("X-API-Key", "valid-api-key")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code)
		var body map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		require.Equal(t, "user-cli", body["user_id"])
		require.Equal(t, "company-1", body["company_id"])
		require.Equal(t, "cli", body["client_surface"])
		require.Contains(t, body["permissions"], "agent.use")
	})

	t.Run("service account API key without agent.use is rejected", func(t *testing.T) {
		router := newRouter(&stubDualAuth{
			apiKeyUser: &domain.UserInfo{
				OwnerID:   "sa-1",
				CompanyID: "company-1",
				Roles:     []string{"standard_service"},
			},
		})
		req := httptest.NewRequest(http.MethodGet, "/v1/agent/identity", nil)
		req.Header.Set("X-API-Key", "valid-api-key")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		require.Equal(t, http.StatusForbidden, w.Code)
	})

	t.Run("Bearer session omits client_surface", func(t *testing.T) {
		router := newRouter(&stubDualAuth{
			tokenClaims: &sharedauth.TokenClaims{
				UserID:    "user-web",
				CompanyID: "company-1",
				Roles:     []string{"viewer"},
			},
		})
		req := httptest.NewRequest(http.MethodGet, "/v1/agent/identity", nil)
		req.Header.Set("Authorization", "Bearer session-token")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code)
		var body map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		require.Equal(t, "user-web", body["user_id"])
		require.Equal(t, "company-1", body["company_id"])
		_, hasSurface := body["client_surface"]
		require.False(t, hasSurface)
	})

	t.Run("session auth ignores stray X-API-Key header for client_surface", func(t *testing.T) {
		r := gin.New()
		r.GET("/identity", func(c *gin.Context) {
			c.Set(sharedauth.CtxUserID, "user-web")
			c.Set(sharedauth.CtxCompanyID, "company-1")
			c.Set(sharedauth.CtxSessionAuth, true)
			agentIdentity(nil)(c)
		})
		req := httptest.NewRequest(http.MethodGet, "/identity", nil)
		req.Header.Set("X-API-Key", "tfcli_stray")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code)
		require.JSONEq(t, `{"user_id":"user-web","company_id":"company-1","permissions":[]}`, w.Body.String())
	})

	t.Run("OAuth access token is rejected on /v1/agent/identity", func(t *testing.T) {
		router := newRouter(&stubDualAuth{
			tokenClaims: &sharedauth.TokenClaims{
				UserID:      "user-oauth",
				CompanyID:   "company-1",
				Roles:       []string{"admin"},
				OAuthAccess: true,
				OAuthScopes: []string{"query.execution.read"},
			},
		})
		req := httptest.NewRequest(http.MethodGet, "/v1/agent/identity", nil)
		req.Header.Set("Authorization", "Bearer toat_token")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		require.Equal(t, http.StatusUnauthorized, w.Code)
	})
}

func TestAgentGatewayDefaultsPropagateCLIModel(t *testing.T) {
	cfg := &config.Config{AI: &config.AIConfig{}}
	cfg.AI.Gateway.Auth = "custom"
	cfg.AI.Gateway.BaseURL = "https://gateway.test/v1"
	cfg.AI.Gateway.Model = "org/web-model"
	cfg.AI.Gateway.CLIModel = "org/cli-model"

	defaults := buildAIGatewayDefaults(cfg, "inst-1", "local")
	require.Equal(t, "org/cli-model", defaults.CLIModel)

	bundle := toBundleGateway(sharedauth.EffectiveAIGateway{
		Enabled:  true,
		Auth:     defaults.Auth,
		BaseURL:  defaults.BaseURL,
		Model:    defaults.Model,
		CLIModel: defaults.CLIModel,
	})
	require.Equal(t, "org/cli-model", bundle.CLIModel)
}
