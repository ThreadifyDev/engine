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
	mgmtdomain "threadify-go/shared/management/domain"
	mgmtdto "threadify-go/shared/management/dto"
	mh "threadify-go/shared/management/handlers"
	ms "threadify-go/shared/management/service"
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
			captured = sharedauth.ContextFromGin(c)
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

type stubSettingsSARepo struct {
	mgmtdomain.ServiceAccountRepository
	accounts []*mgmtdomain.ServiceAccount
}

func (r *stubSettingsSARepo) FindByCompanyID(_ context.Context, _ string) ([]*mgmtdomain.ServiceAccount, error) {
	return r.accounts, nil
}

func (r *stubSettingsSARepo) FindByCompanyAndTeamID(_ context.Context, _, teamID string) ([]*mgmtdomain.ServiceAccount, error) {
	var out []*mgmtdomain.ServiceAccount
	for _, sa := range r.accounts {
		if sa != nil && sa.TeamID == teamID {
			out = append(out, sa)
		}
	}
	return out, nil
}

type stubSettingsAPIKeyRepo struct {
	mgmtdomain.APIKeyRepository
	keys   []*mgmtdomain.APIKey
	saByID map[string]*mgmtdomain.ServiceAccount
}

func (r *stubSettingsAPIKeyRepo) FindByCompanyID(_ context.Context, _ string) ([]*mgmtdomain.APIKey, error) {
	return r.keys, nil
}

func (r *stubSettingsAPIKeyRepo) FindByCompanyAndTeamScope(_ context.Context, _, teamID, userID string) ([]*mgmtdomain.APIKey, error) {
	var out []*mgmtdomain.APIKey
	for _, k := range r.keys {
		if k == nil {
			continue
		}
		if k.ServiceAccountID != nil && *k.ServiceAccountID != "" {
			if sa := r.saByID[*k.ServiceAccountID]; sa != nil && sa.TeamID == teamID {
				out = append(out, k)
			}
		} else if userID != "" && k.UserID != nil && *k.UserID == userID {
			out = append(out, k)
		}
	}
	return out, nil
}

func TestSettingsReadsTeamScopingForServiceAccountsAndAPIKeys(t *testing.T) {
	fs := fstest.MapFS{
		"permissions": {Data: []byte(`{}`)},
		"roles": {Data: []byte(`{
			"app_level": {
				"admin": {"permissions": ["serviceaccount.read", "apikey.read", "team.assign"]},
				"member": {"permissions": ["serviceaccount.read", "apikey.read"]}
			},
			"api_level": {}
		}`)},
	}
	roles, err := rbac.NewLoaderFromFS(fs, "permissions", "roles")
	require.NoError(t, err)

	saA := "sa-a"
	saB := "sa-b"
	userA := "u-a"
	userB := "u-b"

	saRepo := &stubSettingsSARepo{
		accounts: []*mgmtdomain.ServiceAccount{
			{ID: saA, CompanyID: "co-1", TeamID: "team-a", Name: "SA A"},
			{ID: saB, CompanyID: "co-1", TeamID: "team-b", Name: "SA B"},
		},
	}
	keyRepo := &stubSettingsAPIKeyRepo{
		keys: []*mgmtdomain.APIKey{
			{ID: "k-a", CompanyID: "co-1", ServiceAccountID: &saA, Name: "Key A"},
			{ID: "k-b", CompanyID: "co-1", ServiceAccountID: &saB, Name: "Key B"},
			{ID: "k-ua", CompanyID: "co-1", UserID: &userA, Name: "User A Key"},
			{ID: "k-ub", CompanyID: "co-1", UserID: &userB, Name: "User B Key"},
		},
		saByID: map[string]*mgmtdomain.ServiceAccount{
			saA: saRepo.accounts[0],
			saB: saRepo.accounts[1],
		},
	}

	reads := &settingsReads{
		roles: roles,
		mgmt: &managementHandlers{
			account: mh.NewServiceAccountHandler(ms.NewServiceAccountService(zap.NewNop(), saRepo, nil), roles),
			key:     mh.NewAPIKeyHandler(ms.NewAPIKeyService(keyRepo, saRepo, nil, nil, zap.NewNop())),
		},
	}

	// Admin sees all teams' service accounts and API keys.
	adminCtx := context.WithValue(context.Background(), sharedauth.CtxUserID, "admin-1")
	adminCtx = context.WithValue(adminCtx, sharedauth.CtxCompanyID, "co-1")
	adminCtx = context.WithValue(adminCtx, sharedauth.CtxRoles, []string{"admin"})
	adminCtx = context.WithValue(adminCtx, sharedauth.CtxTeamID, "team-default")
	adminCtx = context.WithValue(adminCtx, sharedauth.CtxSeesAllTeams, true)

	gotSA, err := reads.ServiceAccounts(adminCtx)
	require.NoError(t, err)
	require.Len(t, gotSA.(gin.H)["service_accounts"].([]*mgmtdto.ServiceAccount), 2)

	gotKeys, err := reads.APIKeys(adminCtx)
	require.NoError(t, err)
	require.Len(t, gotKeys.(gin.H)["api_keys"].([]*mgmtdto.APIKeyInfo), 4)

	// Non-admin member in team-a only sees team-a service accounts and team-a / own API keys.
	memberCtx := context.WithValue(context.Background(), sharedauth.CtxUserID, userA)
	memberCtx = context.WithValue(memberCtx, sharedauth.CtxCompanyID, "co-1")
	memberCtx = context.WithValue(memberCtx, sharedauth.CtxRoles, []string{"member"})
	memberCtx = context.WithValue(memberCtx, sharedauth.CtxTeamID, "team-a")
	memberCtx = context.WithValue(memberCtx, sharedauth.CtxSeesAllTeams, false)

	gotSA, err = reads.ServiceAccounts(memberCtx)
	require.NoError(t, err)
	sas := gotSA.(gin.H)["service_accounts"].([]*mgmtdto.ServiceAccount)
	require.Len(t, sas, 1)
	require.Equal(t, saA, sas[0].ID)

	gotKeys, err = reads.APIKeys(memberCtx)
	require.NoError(t, err)
	keys := gotKeys.(gin.H)["api_keys"].([]*mgmtdto.APIKeyInfo)
	require.Len(t, keys, 2)
	keyIDs := []string{keys[0].ID, keys[1].ID}
	require.ElementsMatch(t, []string{"k-a", "k-ua"}, keyIDs)

	// Non-admin missing team ID fails closed with empty slices.
	noTeamCtx := context.WithValue(context.Background(), sharedauth.CtxUserID, userA)
	noTeamCtx = context.WithValue(noTeamCtx, sharedauth.CtxCompanyID, "co-1")
	noTeamCtx = context.WithValue(noTeamCtx, sharedauth.CtxRoles, []string{"member"})
	noTeamCtx = context.WithValue(noTeamCtx, sharedauth.CtxSeesAllTeams, false)

	gotSA, err = reads.ServiceAccounts(noTeamCtx)
	require.NoError(t, err)
	require.Empty(t, gotSA.(gin.H)["service_accounts"].([]*mgmtdto.ServiceAccount))

	gotKeys, err = reads.APIKeys(noTeamCtx)
	require.NoError(t, err)
	require.Empty(t, gotKeys.(gin.H)["api_keys"].([]*mgmtdto.APIKeyInfo))
}
