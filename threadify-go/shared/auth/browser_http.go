package auth

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"threadify-go/shared/rbac"
	"threadify-go/shared/registry"
	"threadify-go/shared/teams"

	"github.com/jackc/pgx/v5"
)

// Wrap uses cookies only for browsers; SDK/API keys keep their existing transport and permissions.
func (s *BrowserService) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.handleBrowserCORS(w, r) {
			return
		}
		if s.handleSpecialBrowserRoute(w, r) {
			return
		}
		cookie := oneBrowserCookie(r, s.cookieName(r, "session"))
		if cookie != "" {
			nextReq, handled := s.applyBrowserCookieAuth(w, r, cookie)
			if handled {
				return
			}
			r = nextReq
		}
		next.ServeHTTP(w, r)
	})
}

func (s *BrowserService) handleBrowserCORS(w http.ResponseWriter, r *http.Request) bool {
	origin := s.requestOrigin(r)
	if r.Header.Get("Origin") != origin || !validBrowserURL(origin, true) {
		return false
	}
	w.Header().Set("Access-Control-Allow-Origin", origin)
	w.Header().Set("Access-Control-Allow-Credentials", "true")
	w.Header().Add("Vary", "Origin")
	if r.Method != http.MethodOptions {
		return false
	}
	w.Header().Set("Access-Control-Allow-Methods", "GET,POST,PUT,PATCH,DELETE,OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type,Authorization,X-API-Key,X-Threadify-CSRF")
	w.WriteHeader(http.StatusNoContent)
	return true
}

func (s *BrowserService) handleSpecialBrowserRoute(w http.ResponseWriter, r *http.Request) bool {
	switch {
	case r.URL.Path == "/v1/browser-tokens":
		s.handleBrowserCapability(w, r)
		return true
	case strings.HasPrefix(r.URL.Path, "/auth/"):
		s.handleAuth(w, r)
		return true
	case strings.HasPrefix(r.URL.Path, "/api/auth/") || r.URL.Path == "/api/team" || strings.HasPrefix(r.URL.Path, "/api/team/"):
		browserError(w, http.StatusGone, "Use Engine /auth and /v1/users endpoints")
		return true
	default:
		return false
	}
}

func (s *BrowserService) applyBrowserCookieAuth(w http.ResponseWriter, r *http.Request, cookie string) (*http.Request, bool) {
	if r.Header.Get("Authorization") != "" || r.Header.Get("X-API-Key") != "" {
		browserError(w, 401, "ambiguous_credentials")
		return nil, true
	}
	if !s.validCSRF(r, cookie) {
		browserError(w, 403, "csrf_denied")
		return nil, true
	}
	claims, err := s.Authenticate(r.Context(), cookie)
	if err != nil {
		s.clearSession(w, r)
		browserError(w, 401, "authentication_required")
		return nil, true
	}
	// Service principals can inspect their own session without impersonating a
	// human profile. On the Engine that's the userProfile GraphQL query.
	if claims.PrincipalType == "service_account" && r.URL.Path == "/api/user/profile" && r.Method == http.MethodGet {
		browserJSON(w, 200, map[string]any{"user": s.profile(r, claims)})
		return nil, true
	}
	ctx := withVerifiedBrowserSession(r.Context(), cookie, claims)
	// People using the dashboard aren't rate limited alongside integrations.
	// Sessions opened with an API key stay metered like the key itself.
	if claims.PrincipalType == "user" {
		ctx = registry.WithDashboardSession(ctx)
	}
	cloned := r.Clone(ctx)
	cloned.Header.Set("Authorization", "Bearer "+cookie)
	return cloned, false
}
func (s *BrowserService) validCSRF(r *http.Request, token string) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions {
		return true
	}
	expected := s.signed("csrf", token)
	return s.sameOrigin(r) && equalBrowser(r.Header.Get(BrowserCSRFHeader), expected) && equalBrowser(oneBrowserCookie(r, s.cookieName(r, "csrf")), expected)
}
func decodeBrowserBody(w http.ResponseWriter, r *http.Request, out any) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	d.DisallowUnknownFields()
	if d.Decode(out) != nil {
		return false
	}
	return errors.Is(d.Decode(&struct{}{}), io.EOF)
}

// allowAuthRequest bounds abuse in PostgreSQL, including requests spread across replicas.
func (s *BrowserService) allowAuthRequest(r *http.Request) bool {
	ip, _, e := net.SplitHostPort(r.RemoteAddr)
	if e != nil {
		ip = r.RemoteAddr
	}
	limit := 20
	if r.URL.Path == "/auth/managed/poll" || r.URL.Path == "/auth/cli/poll" {
		limit = 120
	}
	now := s.now().UTC().Truncate(time.Minute)
	var count int
	err := s.pool.QueryRow(r.Context(), `INSERT INTO threadify_browser_rate_limits(bucket,window_start,count) VALUES($1,$2,1) ON CONFLICT(bucket) DO UPDATE SET count=CASE WHEN threadify_browser_rate_limits.window_start=$2 THEN threadify_browser_rate_limits.count+1 ELSE 1 END,window_start=$2 RETURNING count`, browserHash(ip+":"+r.URL.Path), now).Scan(&count)
	return err == nil && count <= limit
}

var lastAuthPruneUnix atomic.Int64

func (s *BrowserService) profile(r *http.Request, c *TokenClaims) map[string]any {
	return s.profileFor(r.Context(), c)
}
func (s *BrowserService) profileFor(ctx context.Context, c *TokenClaims) map[string]any {
	name, onboard, first, tm := s.loadProfileSummary(ctx, c)
	out := map[string]any{
		"id":                         c.UserID,
		"company_id":                 c.CompanyID,
		"email":                      c.Email,
		"full_name":                  name,
		"email_verified":             c.EmailVerified,
		"onboarding_completed":       onboard,
		"first_instrumentation_done": first,
		"roles":                      c.Roles,
		"permissions":                effectivePermissionsForRoles(c.Roles),
		"principal_type":             c.PrincipalType,
		"team_id":                    c.TeamID,
	}
	if tm != nil {
		out["team"] = tm.SummaryMap()
	}
	return out
}

func (s *BrowserService) loadProfileSummary(ctx context.Context, c *TokenClaims) (string, bool, bool, *teams.Team) {
	if c.ProfileLoaded {
		onboard, first := true, true
		if c.PrincipalType == "user" {
			onboard, first = c.OnboardingCompleted, c.FirstInstrumentationDone
		}
		var tm *teams.Team
		if c.TeamID != "" && c.TeamName != "" && c.TeamSlug != "" {
			tm = &teams.Team{ID: c.TeamID, Name: c.TeamName, Slug: c.TeamSlug, IsDefault: c.IsDefaultTeam}
		}
		return c.FullName, onboard, first, tm
	}
	if s.pool == nil {
		return c.Email, true, true, nil
	}
	return s.queryProfileSummary(ctx, c)
}

func (s *BrowserService) queryProfileSummary(ctx context.Context, c *TokenClaims) (string, bool, bool, *teams.Team) {
	name := c.Email
	onboard, first := true, true
	var tmID, tmName, tmSlug *string
	var tmDefault *bool
	if c.PrincipalType == "user" {
		_ = s.pool.QueryRow(ctx, `
			SELECT COALESCE(u.full_name, ''),
			       COALESCE(u.onboarding_completed, false),
			       COALESCE(u.first_instrumentation_done, false),
			       tm.id, tm.name, tm.slug, tm.is_default
			  FROM users u
			  LEFT JOIN teams tm ON tm.id = $2 AND tm.company_id = $3 AND tm.deleted_at IS NULL
			 WHERE u.id = $1`,
			c.UserID, c.TeamID, c.CompanyID,
		).Scan(&name, &onboard, &first, &tmID, &tmName, &tmSlug, &tmDefault)
	} else {
		_ = s.pool.QueryRow(ctx, `
			SELECT sa.name,
			       tm.id, tm.name, tm.slug, tm.is_default
			  FROM service_accounts sa
			  LEFT JOIN teams tm ON tm.id = $2 AND tm.company_id = $3 AND tm.deleted_at IS NULL
			 WHERE sa.id = $1`,
			c.UserID, c.TeamID, c.CompanyID,
		).Scan(&name, &tmID, &tmName, &tmSlug, &tmDefault)
	}
	if tmID != nil && tmName != nil && tmSlug != nil && tmDefault != nil {
		return name, onboard, first, &teams.Team{ID: *tmID, Name: *tmName, Slug: *tmSlug, IsDefault: *tmDefault}
	}
	return name, onboard, first, nil
}

func effectivePermissionsForRoles(roles []string) []string {
	if loader := rbac.DefaultEmbeddedLoader(); loader != nil {
		if perms := loader.EffectivePermissions(roles); perms != nil {
			return perms
		}
	}
	return []string{}
}

func (s *BrowserService) handleAuth(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/auth/cli/") {
		s.handleCLIAuth(w, r)
		return
	}
	if r.URL.Path == "/auth/session" && r.Method == http.MethodGet {
		s.handleAuthSession(w, r)
		return
	}
	if !s.validateAuthPostRequest(w, r) {
		return
	}
	s.maybePruneAuthTables(r.Context())
	switch r.URL.Path {
	case "/auth/session/verify":
		s.handleSessionVerify(w, r)
	case "/auth/api-key/exchange", "/auth/license/exchange":
		s.handleKeyExchange(w, r)
	case "/auth/managed/start":
		s.handleManagedStart(w, r)
	case "/auth/managed/poll":
		s.handleManagedPoll(w, r)
	case "/auth/logout":
		s.handleAuthLogout(w, r)
	default:
		browserError(w, 404, "not_found")
	}
}

func (s *BrowserService) handleAuthSession(w http.ResponseWriter, r *http.Request) {
	token := oneBrowserCookie(r, s.cookieName(r, "session"))
	c, err := s.Authenticate(r.Context(), token)
	if err != nil {
		s.clearSession(w, r)
		browserJSON(w, 200, map[string]bool{"authenticated": false})
		return
	}
	s.cookie(w, r, "csrf", s.signed("csrf", token), c.ExpiresAt, false)
	browserJSON(w, 200, map[string]any{"authenticated": true, "subject_kind": c.PrincipalType, "user": s.profile(r, c)})
}

func (s *BrowserService) validateAuthPostRequest(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodPost {
		browserError(w, 405, "method_not_allowed")
		return false
	}
	if !s.sameOrigin(r) {
		browserError(w, 403, "origin_denied")
		return false
	}
	if !s.allowAuthRequest(r) {
		w.Header().Set("Retry-After", "60")
		browserError(w, 429, "rate_limited")
		return false
	}
	return true
}

// maybePruneAuthTables prunes expired rows at most once per minute instead of every auth request.
func (s *BrowserService) maybePruneAuthTables(ctx context.Context) {
	nowUnix := s.now().Unix()
	last := lastAuthPruneUnix.Load()
	if nowUnix-last < 60 || !lastAuthPruneUnix.CompareAndSwap(last, nowUnix) {
		return
	}
	_, _ = s.pool.Exec(ctx, `
		WITH d1 AS (DELETE FROM threadify_browser_logins WHERE expires_at < NOW() - interval '1 day'),
		     d2 AS (DELETE FROM threadify_browser_sessions WHERE expires_at < NOW() - interval '1 day')
		DELETE FROM threadify_browser_rate_limits WHERE window_start < NOW() - interval '1 day'`)
}

func (s *BrowserService) handleSessionVerify(w http.ResponseWriter, r *http.Request) {
	token := oneBrowserCookie(r, s.cookieName(r, "session"))
	if !s.validCSRF(r, token) {
		browserError(w, 403, "csrf_denied")
		return
	}
	claims, err := s.Authenticate(r.Context(), token)
	if err != nil {
		browserError(w, 401, "authentication_required")
		return
	}
	browserJSON(w, 200, map[string]any{"authenticated": true, "user": s.profile(r, claims)})
}

func (s *BrowserService) handleKeyExchange(w http.ResponseWriter, r *http.Request) {
	var body struct {
		APIKey     string `json:"api_key"`
		LicenseKey string `json:"license_key"`
	}
	if !decodeBrowserBody(w, r, &body) || (body.APIKey != "" && body.LicenseKey != "") {
		browserError(w, 400, "invalid_request")
		return
	}
	key := body.APIKey
	if key == "" {
		key = body.LicenseKey
	}
	token, expiry, err := s.ExchangeKey(r.Context(), strings.TrimSpace(key))
	if err != nil {
		browserError(w, 401, "api_key_denied")
		return
	}
	s.setSession(w, r, token, expiry)
	browserJSON(w, 200, map[string]string{"status": "authenticated"})
}

func (s *BrowserService) handleManagedStart(w http.ResponseWriter, r *http.Request) {
	var body struct{}
	if !decodeBrowserBody(w, r, &body) {
		browserError(w, 400, "invalid_request")
		return
	}
	result, err := s.StartLogin(r.Context())
	if err != nil {
		browserError(w, 503, "managed_login_unavailable")
		return
	}
	id, poll := result["transaction_id"].(string), result["poll_token"].(string)
	s.cookie(w, r, "login", s.signed("login", id+":"+poll), result["expires_at"].(time.Time), true)
	browserJSON(w, 201, result)
}

func (s *BrowserService) handleManagedPoll(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID   string `json:"transaction_id"`
		Poll string `json:"poll_token"`
	}
	if !decodeBrowserBody(w, r, &body) {
		browserError(w, 400, "invalid_request")
		return
	}
	if !equalBrowser(oneBrowserCookie(r, s.cookieName(r, "login")), s.signed("login", body.ID+":"+body.Poll)) {
		browserError(w, 403, "managed_login_binding_denied")
		return
	}
	token, expiry, err := s.PollLogin(r.Context(), body.ID, body.Poll)
	if errors.Is(err, registry.ErrIdentityPending) {
		browserJSON(w, 202, map[string]string{"status": "pending"})
		return
	}
	if err != nil {
		status, code, stage := managedLoginFailure(err)
		slog.WarnContext(r.Context(), "Managed sign-in failed", "code", code, "stage", stage)
		browserError(w, status, code)
		return
	}
	s.cookie(w, r, "login", "", time.Unix(1, 0), true)
	s.setSession(w, r, token, expiry)
	browserJSON(w, 200, map[string]string{"status": "authenticated"})
}

func (s *BrowserService) handleAuthLogout(w http.ResponseWriter, r *http.Request) {
	token := oneBrowserCookie(r, s.cookieName(r, "session"))
	if !s.validCSRF(r, token) {
		browserError(w, 403, "csrf_denied")
		return
	}
	var encrypted string
	var logoutExpiry *time.Time
	err := s.pool.QueryRow(r.Context(), `UPDATE threadify_browser_sessions SET revoked_at=$2 WHERE token_hash=$1 AND revoked_at IS NULL AND company_id=$3 AND installation_id=$4 RETURNING logout_ciphertext,logout_expires_at`, browserHash(token), s.now().UTC(), s.registry.CompanyID(), s.registry.InstallationID()).Scan(&encrypted, &logoutExpiry)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		browserError(w, 503, "logout_unavailable")
		return
	}
	s.clearSession(w, r)
	logoutURL := s.resolveIdentityLogoutURL(r, encrypted, logoutExpiry)
	browserJSON(w, 200, map[string]string{"status": "logged_out", "logout_url": logoutURL})
}

func (s *BrowserService) resolveIdentityLogoutURL(r *http.Request, encrypted string, logoutExpiry *time.Time) string {
	if encrypted == "" || logoutExpiry == nil || !logoutExpiry.After(s.now().UTC()) {
		return ""
	}
	raw, err := s.decrypt(encrypted)
	if err != nil {
		return ""
	}
	u, err := s.registry.LogoutIdentity(r.Context(), raw, s.requestOrigin(r)+"/login")
	if err != nil || !validBrowserURL(u, false) {
		return ""
	}
	return u
}
