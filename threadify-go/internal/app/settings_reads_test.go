package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/threadify/engine/internal/config"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/middleware"
	sharedauth "threadify-go/shared/auth"
	"threadify-go/shared/rbac"
)

type stubDualAuth struct {
	apiKeyUser  *domain.UserInfo
	tokenClaims *sharedauth.TokenClaims
}

func (s *stubDualAuth) ValidateApiKey(apiKey string) (*domain.UserInfo, error) {
	if apiKey == "valid-api-key" && s.apiKeyUser != nil {
		return s.apiKeyUser, nil
	}
	return nil, http.ErrNoCookie
}

func (s *stubDualAuth) VerifyToken(_ context.Context, token string) (*sharedauth.TokenClaims, error) {
	if s.tokenClaims != nil && token != "" {
		return s.tokenClaims, nil
	}
	return nil, http.ErrNoCookie
}

func (s *stubDualAuth) GetUserRoles(context.Context, string, string, time.Time) ([]string, error) {
	return nil, nil
}

func newTestRBAC(t *testing.T) *rbac.Loader {
	t.Helper()
	fs := fstest.MapFS{
		"permissions": {Data: []byte(`{}`)},
		"roles": {Data: []byte(`{
			"app_level": {
				"admin": {"permissions": ["*"]},
				"viewer": {"permissions": ["entity_profile_type.read"]}
			},
			"api_level": {
				"service": {"permissions": ["apikey.read"]}
			}
		}`)},
	}
	loader, err := rbac.NewLoaderFromFS(fs, "permissions", "roles")
	require.NoError(t, err)
	return loader
}

func runAuthAndGraphQLContext(t *testing.T, authSvc domain.AuthService, req *http.Request) (int, context.Context) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	var captured context.Context
	r := gin.New()
	r.POST("/graphql",
		middleware.AuthMiddleware(authSvc, middleware.AuthDual),
		func(c *gin.Context) {
			ctx := c.Request.Context()
			for _, key := range []any{
				sharedauth.CtxUserID,
				sharedauth.CtxCompanyID,
				sharedauth.CtxRoles,
				sharedauth.CtxAuthUserID,
				sharedauth.CtxEmail,
				sharedauth.CtxAuthSub,
				sharedauth.CtxClaims,
				sharedauth.CtxOAuthAccess,
				sharedauth.CtxSessionAuth,
			} {
				if v, ok := c.Get(key.(string)); ok {
					ctx = context.WithValue(ctx, key, v)
				}
			}
			captured = ctx
			c.Status(http.StatusOK)
		},
	)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w.Code, captured
}

func TestSettingsReadsAgentStatusUsesContextNotRawHeaders(t *testing.T) {
	agent := newAgentConnection(&config.Config{}, zap.NewNop())
	reads := &settingsReads{agent: agent}

	authSvc := &stubDualAuth{
		apiKeyUser: &domain.UserInfo{
			OwnerID:   "sa-1",
			CompanyID: "co-1",
			Roles:     []string{"admin"},
			Claims: &sharedauth.TokenClaims{
				UserID:        "sa-1",
				CompanyID:     "co-1",
				Roles:         []string{"admin"},
				PrincipalType: "service_account",
			},
		},
		tokenClaims: &sharedauth.TokenClaims{
			UserID:        "user-1",
			CompanyID:     "co-1",
			Roles:         []string{"admin"},
			PrincipalType: "user",
		},
	}

	t.Run("API key with spoofed Authorization header cannot read agentStatus", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/graphql", strings.NewReader(`{"query":"{ agentStatus }"}`))
		req.Header.Set("X-API-Key", "valid-api-key")
		req.Header.Set("Authorization", "Bearer spoofed")
		code, ctx := runAuthAndGraphQLContext(t, authSvc, req)
		require.Equal(t, http.StatusOK, code)

		_, err := reads.AgentStatus(ctx)
		var refused *sharedauth.ReadError
		require.ErrorAs(t, err, &refused)
		require.Equal(t, http.StatusUnauthorized, refused.Status)

		// Context still carries the API key claims for actor-based reads.
		actor, err := reads.actor(ctx)
		require.NoError(t, err)
		require.Equal(t, "sa-1", actor.UserID)
		require.Equal(t, "service_account", actor.PrincipalType)
	})

	t.Run("API key alone cannot read agentStatus", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/graphql", strings.NewReader(`{"query":"{ agentStatus }"}`))
		req.Header.Set("X-API-Key", "valid-api-key")
		code, ctx := runAuthAndGraphQLContext(t, authSvc, req)
		require.Equal(t, http.StatusOK, code)

		_, err := reads.AgentStatus(ctx)
		var refused *sharedauth.ReadError
		require.ErrorAs(t, err, &refused)
		require.Equal(t, http.StatusUnauthorized, refused.Status)
	})

	t.Run("session bearer token can read agentStatus", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/graphql", strings.NewReader(`{"query":"{ agentStatus }"}`))
		req.Header.Set("Authorization", "Bearer session-token")
		code, ctx := runAuthAndGraphQLContext(t, authSvc, req)
		require.Equal(t, http.StatusOK, code)

		status, err := reads.AgentStatus(ctx)
		require.NoError(t, err)
		require.Equal(t, agentStatus{Enabled: false, Status: "disabled", Mode: "none"}, status)

		actor, err := reads.actor(ctx)
		require.NoError(t, err)
		require.Equal(t, "user-1", actor.UserID)
	})
}

func TestSettingsReadsOAuthDeniedAndPermissions(t *testing.T) {
	agent := newAgentConnection(&config.Config{}, zap.NewNop())
	reads := &settingsReads{
		agent: agent,
		roles: newTestRBAC(t),
	}

	t.Run("OAuth access token is refused on all settings reads", func(t *testing.T) {
		ctx := context.WithValue(context.Background(), sharedauth.CtxOAuthAccess, true)
		ctx = context.WithValue(ctx, sharedauth.CtxSessionAuth, true)
		ctx = context.WithValue(ctx, sharedauth.CtxClaims, &sharedauth.TokenClaims{UserID: "u1", CompanyID: "co1", Roles: []string{"admin"}})
		ctx = context.WithValue(ctx, sharedauth.CtxUserID, "u1")
		ctx = context.WithValue(ctx, sharedauth.CtxCompanyID, "co1")
		ctx = context.WithValue(ctx, sharedauth.CtxRoles, []string{"admin"})

		for name, call := range map[string]func() (any, error){
			"engineSettings":         func() (any, error) { return reads.EngineSettings(ctx) },
			"aiSettings":             func() (any, error) { return reads.AISettings(ctx) },
			"ingestionRules":         func() (any, error) { return reads.IngestionRules(ctx) },
			"browserActionMappings":  func() (any, error) { return reads.BrowserActionMappings(ctx) },
			"observedBrowserActions": func() (any, error) { return reads.ObservedBrowserActions(ctx) },
			"engineUsers":            func() (any, error) { return reads.EngineUsers(ctx) },
			"userProfile":            func() (any, error) { return reads.UserProfile(ctx, false) },
			"serviceAccounts":        func() (any, error) { return reads.ServiceAccounts(ctx) },
			"roles":                  func() (any, error) { return reads.Roles(ctx, "app_level") },
			"apiKeys":                func() (any, error) { return reads.APIKeys(ctx) },
			"codeSamples":            func() (any, error) { return reads.CodeSamples(ctx, "") },
			"billingPlan":            func() (any, error) { return reads.BillingPlan(ctx) },
			"entityProfileView":      func() (any, error) { return reads.EntityProfileView(ctx, "id") },
			"entityProfileTypes":     func() (any, error) { return reads.EntityProfileTypes(ctx) },
			"metricsTemplates":       func() (any, error) { return reads.MetricsTemplates(ctx) },
			"agentStatus":            func() (any, error) { return reads.AgentStatus(ctx) },
		} {
			t.Run(name, func(t *testing.T) {
				_, err := call()
				var refused *sharedauth.ReadError
				require.ErrorAs(t, err, &refused)
				require.Equal(t, http.StatusUnauthorized, refused.Status)
				require.Contains(t, refused.Error(), "OAuth scope")
			})
		}
	})

	t.Run("missing claims returns 401 authentication_required", func(t *testing.T) {
		_, err := reads.actor(context.Background())
		var refused *sharedauth.ReadError
		require.ErrorAs(t, err, &refused)
		require.Equal(t, http.StatusUnauthorized, refused.Status)
		require.Equal(t, "authentication_required", refused.Fields["error"])
	})

	t.Run("missing permission returns 403 with required permission", func(t *testing.T) {
		ctx := context.WithValue(context.Background(), sharedauth.CtxUserID, "u1")
		ctx = context.WithValue(ctx, sharedauth.CtxCompanyID, "co1")
		ctx = context.WithValue(ctx, sharedauth.CtxRoles, []string{"viewer"})

		_, err := reads.APIKeys(ctx)
		var refused *sharedauth.ReadError
		require.ErrorAs(t, err, &refused)
		require.Equal(t, http.StatusForbidden, refused.Status)
		require.Equal(t, "apikey.read", refused.Fields["required"])
	})

	t.Run("codeSamples defaults and rejects unknown types", func(t *testing.T) {
		ctx := context.Background()
		got, err := reads.CodeSamples(ctx, "")
		require.NoError(t, err)
		doc, ok := got.(gin.H)
		require.True(t, ok)
		require.Equal(t, "basic_instrumentation", doc["code_type"])

		_, err = reads.CodeSamples(ctx, "no_such_sample")
		var refused *sharedauth.ReadError
		require.ErrorAs(t, err, &refused)
		require.Equal(t, http.StatusNotFound, refused.Status)
		require.Equal(t, "unknown_code_type", refused.Fields["error"])
	})
}
