package auth

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"threadify-go/shared/oauthprovider"
	"threadify-go/shared/rbac"

	"github.com/Usefused/fused-open-core/oauthserver"
)

type oauthRuntime struct {
	store  *oauthprovider.PostgresStore
	policy *oauthprovider.Policy
}

var currentOAuth atomic.Pointer[oauthRuntime]

type oauthRevisionSink struct{}

func (oauthRevisionSink) SetRevision(int64) bool { return true }

// OAuthServer mounts Threadify's shared-protocol OAuth endpoints outside the
// browser cookie wrapper, so a native consent form can use same-origin checks.
func (s *BrowserService) OAuthServer(ctx context.Context, loader *rbac.Loader, publicURL string, next http.Handler) (http.Handler, error) {
	store, err := oauthprovider.NewPostgresStore(ctx, s.pool, s.registry.CompanyID(), s.registry.InstallationID())
	if err != nil {
		return nil, err
	}
	roles, err := oauthprovider.DatabaseRoleSource(s.pool, s.registry.CompanyID())
	if err != nil {
		return nil, err
	}
	policy, err := oauthprovider.NewPolicy(loader, roles, oauthprovider.PilotScopes())
	if err != nil {
		return nil, err
	}
	service, err := oauthprovider.NewService(store, oauthRevisionSink{}, policy)
	if err != nil {
		return nil, err
	}
	if err := service.ConfigureDynamicRegistration(oauthprovider.DynamicRegistrationConfig()); err != nil {
		return nil, err
	}
	server := &oauthprovider.HTTPServer{
		Service:      service,
		Store:        store,
		Policy:       policy,
		PublicURL:    publicURL,
		AllowRequest: s.allowAuthRequest,
		Browser:      s.resolveOAuthBrowserActor,
		SameOrigin:   s.sameOrigin,
		ValidCSRF:    func(r *http.Request) bool { return s.validCSRF(r, oneBrowserCookie(r, s.cookieName(r, "session"))) },
	}
	currentOAuth.Store(&oauthRuntime{store: store, policy: policy})
	return server.Wrap(next), nil
}

func (s *BrowserService) resolveOAuthBrowserActor(r *http.Request) (oauthprovider.BrowserActor, error) {
	cookie := oneBrowserCookie(r, s.cookieName(r, "session"))
	if cookie == "" || r.Header.Get("Authorization") != "" || r.Header.Get("X-API-Key") != "" {
		return oauthprovider.BrowserActor{}, ErrBrowserAuth
	}
	claims, err := s.Authenticate(r.Context(), cookie)
	if err != nil || claims.PrincipalType != "user" {
		return oauthprovider.BrowserActor{}, ErrBrowserAuth
	}
	return oauthprovider.BrowserActor{
		UserID:         claims.UserID,
		CredentialHash: browserHash(cookie),
		Admin:          actorHasPermission(claims, "oauth_client.manage"),
		Roles:          claims.Roles,
	}, nil
}

// VerifyOAuthAccess resolves a live token row and current user membership in 1 SQL query.
// Route permissions must still be checked with OAuthCanUse.
func VerifyOAuthAccess(ctx context.Context, token string) (*TokenClaims, error) {
	runtime := currentOAuth.Load()
	browser := currentBrowser.Load()
	if runtime == nil || browser == nil || !strings.HasPrefix(token, oauthprovider.Prefixes.AccessToken) {
		return nil, oauthserver.ErrInvalidGrant
	}
	grant, err := runtime.store.AccessGrantPrincipal(ctx, token)
	if err != nil {
		return nil, oauthserver.ErrInvalidGrant
	}
	return &TokenClaims{
		UserID:        grant.UserID,
		Sub:           grant.UserID,
		CompanyID:     browser.registry.CompanyID(),
		Email:         grant.Email,
		EmailVerified: grant.EmailVerified,
		Roles:         grant.Roles,
		ExpiresAt:     time.Now().Add(time.Hour),
		PrincipalType: "user",
		TeamID:        grant.TeamID,
		IsDefaultTeam: grant.IsDefaultTeam,
		SeesAllTeams:  SeesAllTeams(grant.Roles),
		OAuthAccess:   true,
		OAuthScopes:   grant.Scopes,
	}, nil
}

func OAuthCanUse(ctx context.Context, claims *TokenClaims, permission string) bool {
	runtime := currentOAuth.Load()
	if runtime == nil || claims == nil || len(claims.OAuthScopes) == 0 {
		return false
	}
	if len(claims.Roles) > 0 {
		return runtime.policy.CanUseWithRoles(claims.Roles, claims.OAuthScopes, permission)
	}
	return runtime.policy.CanUse(ctx, claims.UserID, claims.OAuthScopes, permission)
}
