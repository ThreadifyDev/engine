package auth

import (
	"context"
	"encoding/hex"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const CLICredentialPrefix = "tfcli_"

func VerifyCLICredential(ctx context.Context, key string) (*TokenClaims, error) {
	s := currentBrowser.Load()
	if s == nil {
		return nil, ErrBrowserAuth
	}
	return s.authenticateCLI(ctx, key)
}

func (s *BrowserService) authenticateCLI(ctx context.Context, key string) (*TokenClaims, error) {
	if !strings.HasPrefix(key, CLICredentialPrefix) || len(key) != len(CLICredentialPrefix)+43 {
		return nil, ErrBrowserAuth
	}
	if _, err := s.registry.Snapshot(); err != nil {
		return nil, ErrBrowserAuth
	}
	companyID := s.registry.CompanyID()
	now := s.now().UTC()
	var (
		id, kind      string
		expiry        time.Time
		email         string
		fullName      string
		emailVerified bool
		onboardDone   bool
		firstInstDone bool
		teamID        string
		teamName      string
		teamSlug      string
		isDefaultTeam bool
		roles         []string
	)
	err := s.pool.QueryRow(ctx, `
		WITH cred AS (
			SELECT c.principal_id, c.principal_type, c.expires_at
			  FROM threadify_cli_credentials c
			 WHERE c.token_hash = $1
			   AND c.company_id = $2
			   AND c.installation_id = $3
			   AND c.expires_at > $4
			   AND c.revoked_at IS NULL
			   AND c.auth_generation = $5
			   AND (
			       c.source_key_id IS NULL
			       OR EXISTS (
			           SELECT 1 FROM api_keys k
			            WHERE k.id = c.source_key_id
			              AND k.company_id = c.company_id
			              AND k.is_active
			              AND k.revoked_at IS NULL
			              AND (k.expires_at IS NULL OR k.expires_at > ($4::timestamptz AT TIME ZONE current_setting('TimeZone')))
			       )
			   )
		),
		principal AS (
			SELECT c.principal_id,
			       c.principal_type,
			       c.expires_at,
			       u.email,
			       COALESCE(u.full_name, '') AS full_name,
			       u.email_verified,
			       COALESCE(u.onboarding_completed, false) AS onboarding_completed,
			       COALESCE(u.first_instrumentation_done, false) AS first_instrumentation_done,
			       tm.id AS team_id,
			       tm.name AS team_name,
			       tm.slug AS team_slug,
			       tm.is_default
			  FROM cred c
			  JOIN users u ON c.principal_type = 'user' AND u.id = c.principal_id AND u.company_id = $2 AND u.status = 'active'
			  JOIN teams tm ON tm.id = u.team_id AND tm.deleted_at IS NULL
			UNION ALL
			SELECT c.principal_id,
			       c.principal_type,
			       c.expires_at,
			       ''::varchar AS email,
			       sa.name AS full_name,
			       false AS email_verified,
			       true AS onboarding_completed,
			       true AS first_instrumentation_done,
			       tm.id AS team_id,
			       tm.name AS team_name,
			       tm.slug AS team_slug,
			       tm.is_default
			  FROM cred c
			  JOIN service_accounts sa ON c.principal_type <> 'user' AND sa.id = c.principal_id AND sa.company_id = $2 AND sa.is_active
			  JOIN teams tm ON tm.id = sa.team_id AND tm.deleted_at IS NULL
		)
		SELECT p.principal_id,
		       p.principal_type,
		       p.expires_at,
		       p.email,
		       p.full_name,
		       p.email_verified,
		       p.onboarding_completed,
		       p.first_instrumentation_done,
		       p.team_id,
		       p.team_name,
		       p.team_slug,
		       p.is_default,
		       ARRAY(
		           SELECT r.role_name
		             FROM user_roles r
		            WHERE r.principal_id = p.principal_id
		              AND r.principal_type = p.principal_type
		       )
		  FROM principal p`,
		browserHash(key), companyID, s.registry.InstallationID(), now, s.signed("generation", "v1"),
	).Scan(&id, &kind, &expiry, &email, &fullName, &emailVerified, &onboardDone, &firstInstDone, &teamID, &teamName, &teamSlug, &isDefaultTeam, &roles)
	if err != nil || len(roles) == 0 {
		return nil, ErrBrowserAuth
	}
	return &TokenClaims{
		UserID:                   id,
		Sub:                      id,
		CompanyID:                companyID,
		Email:                    email,
		FullName:                 fullName,
		EmailVerified:            emailVerified,
		OnboardingCompleted:      onboardDone,
		FirstInstrumentationDone: firstInstDone,
		Roles:                    roles,
		ExpiresAt:                expiry,
		PrincipalType:            kind,
		TeamID:                   teamID,
		TeamName:                 teamName,
		TeamSlug:                 teamSlug,
		IsDefaultTeam:            isDefaultTeam,
		SeesAllTeams:             SeesAllTeams(roles),
		ProfileLoaded:            true,
	}, nil
}

// Enrollment separates the browser approval capability from the CLI polling
// capability. Only the locally generated credential hash reaches the Engine.
func (s *BrowserService) handleCLIAuth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.Path == "/auth/cli/whoami" && r.Method == http.MethodGet {
		s.handleCLIWhoami(w, r)
		return
	}
	if r.Method != http.MethodPost {
		browserError(w, 405, "method_not_allowed")
		return
	}
	if !s.allowAuthRequest(r) {
		browserError(w, 429, "rate_limited")
		return
	}
	if _, err := s.registry.Snapshot(); err != nil {
		browserError(w, 503, "license_unavailable")
		return
	}
	switch r.URL.Path {
	case "/auth/cli/start":
		s.handleCLIStart(w, r)
	case "/auth/cli/poll":
		s.handleCLIPoll(w, r)
	case "/auth/cli/approve":
		s.handleCLIApprove(w, r)
	case "/auth/cli/revoke":
		s.handleCLIRevoke(w, r)
	default:
		browserError(w, 404, "not_found")
	}
}

func (s *BrowserService) handleCLIWhoami(w http.ResponseWriter, r *http.Request) {
	apiKey := r.Header.Get("X-API-Key")
	claims, err := s.AuthenticateAPIKey(r.Context(), apiKey)
	if err != nil {
		browserError(w, 401, "authentication_required")
		return
	}
	var expiresAt any
	if strings.HasPrefix(apiKey, CLICredentialPrefix) {
		expiresAt = claims.ExpiresAt
	}
	browserJSON(w, 200, map[string]any{"user": s.profile(r, claims), "expires_at": expiresAt})
}

func (s *BrowserService) handleCLIStart(w http.ResponseWriter, r *http.Request) {
	// Browser-origin enrollment is forbidden: the local CLI owns the credential.
	if r.Header.Get("Origin") != "" || r.Header.Get("Cookie") != "" {
		browserError(w, 403, "CLI_request_required")
		return
	}
	var body struct {
		Hash string `json:"credential_hash"`
	}
	if !decodeBrowserBody(w, r, &body) {
		browserError(w, 400, "invalid_request")
		return
	}
	decoded, err := hex.DecodeString(body.Hash)
	if err != nil || len(decoded) != 32 {
		browserError(w, 400, "invalid_credential_hash")
		return
	}
	origin := s.requestOrigin(r)
	if !validBrowserURL(origin, true) {
		browserError(w, 503, "browser_origin_required")
		return
	}
	id, poll, browser := randomBrowserToken(), randomBrowserToken(), randomBrowserToken()
	expiry := s.now().UTC().Add(5 * time.Minute)
	_, err = s.pool.Exec(r.Context(), `INSERT INTO threadify_cli_logins(id,poll_hash,browser_hash,credential_hash,company_id,installation_id,expires_at) VALUES($1,$2,$3,$4,$5,$6,$7)`, id, browserHash(poll), browserHash(browser), strings.ToLower(body.Hash), s.registry.CompanyID(), s.registry.InstallationID(), expiry)
	if err != nil {
		browserError(w, 500, "could_not_start_login")
		return
	}
	link := origin + "/login?next=cli-login#" + url.Values{"transaction_id": {id}, "browser_token": {browser}}.Encode()
	browserJSON(w, 201, map[string]any{"transaction_id": id, "poll_token": poll, "verification_url": link, "expires_at": expiry})
}

func (s *BrowserService) handleCLIPoll(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Origin") != "" || r.Header.Get("Cookie") != "" {
		browserError(w, 403, "CLI_request_required")
		return
	}
	var body struct {
		ID    string `json:"transaction_id"`
		Token string `json:"poll_token"`
	}
	if !decodeBrowserBody(w, r, &body) {
		browserError(w, 400, "invalid_request")
		return
	}
	var credentialID *string
	var expiry *time.Time
	err := s.pool.QueryRow(r.Context(), `SELECT l.credential_id,c.expires_at FROM threadify_cli_logins l LEFT JOIN threadify_cli_credentials c ON c.id=l.credential_id AND c.revoked_at IS NULL WHERE l.id=$1 AND l.poll_hash=$2 AND l.company_id=$3 AND l.installation_id=$4 AND l.expires_at>$5`, body.ID, browserHash(body.Token), s.registry.CompanyID(), s.registry.InstallationID(), s.now().UTC()).Scan(&credentialID, &expiry)
	if err != nil {
		browserError(w, 403, "login_expired_or_denied")
		return
	}
	if credentialID == nil {
		browserJSON(w, 202, map[string]string{"status": "pending"})
		return
	}
	if expiry == nil {
		browserError(w, 403, "credential_revoked")
		return
	}
	browserJSON(w, 200, map[string]any{"status": "authenticated", "credential_id": *credentialID, "expires_at": *expiry})
}

func (s *BrowserService) handleCLIApprove(w http.ResponseWriter, r *http.Request) {
	token := oneBrowserCookie(r, s.cookieName(r, "session"))
	if !s.validCSRF(r, token) {
		browserError(w, 403, "csrf_denied")
		return
	}
	var body struct {
		ID    string `json:"transaction_id"`
		Token string `json:"browser_token"`
	}
	if !decodeBrowserBody(w, r, &body) {
		browserError(w, 400, "invalid_request")
		return
	}
	claims, err := s.Authenticate(r.Context(), token)
	if err != nil {
		browserError(w, 401, "authentication_required")
		return
	}
	loginFound, sessFound, err := s.approveCLILogin(r.Context(), claims, token, body.ID, body.Token)
	if err != nil {
		browserError(w, 500, "approval_failed")
		return
	}
	if !sessFound {
		browserError(w, 401, "authentication_required")
		return
	}
	if !loginFound {
		browserError(w, 403, "login_expired_or_denied")
		return
	}
	browserJSON(w, 200, map[string]string{"status": "approved"})
}

func (s *BrowserService) approveCLILogin(ctx context.Context, claims *TokenClaims, sessionToken, loginID, browserToken string) (bool, bool, error) {
	id := randomBrowserToken()
	now := s.now().UTC()
	expiry := now.Add(30 * 24 * time.Hour)
	var loginFound, sessFound bool
	err := s.pool.QueryRow(ctx, `
		WITH _lock AS (
			SELECT pg_advisory_xact_lock(hashtextextended($12, 0))
		),
		login_row AS (
			SELECT id, credential_hash
			  FROM threadify_cli_logins
			 WHERE EXISTS (SELECT 1 FROM _lock)
			   AND id = $1
			   AND browser_hash = $2
			   AND company_id = $3
			   AND installation_id = $4
			   AND expires_at > $5
			   AND credential_id IS NULL
			 FOR UPDATE
		),
		sess_row AS (
			SELECT source_key_id
			  FROM threadify_browser_sessions
			 WHERE EXISTS (SELECT 1 FROM _lock)
			   AND token_hash = $6
			   AND revoked_at IS NULL
			   AND expires_at > $5
			   AND EXISTS (
			       SELECT 1 FROM user_roles r
			        WHERE r.principal_id = $8 AND r.principal_type = $9
			   )
			   AND (
			       ($9 = 'user' AND EXISTS (SELECT 1 FROM users u WHERE u.id = $8 AND u.company_id = $3 AND u.status = 'active'))
			       OR ($9 <> 'user' AND EXISTS (SELECT 1 FROM service_accounts sa WHERE sa.id = $8 AND sa.company_id = $3 AND sa.is_active))
			   )
			 FOR SHARE
		),
		ins_cred AS (
			INSERT INTO threadify_cli_credentials (
				id, token_hash, company_id, installation_id, principal_id, principal_type, source_key_id, auth_generation, expires_at
			)
			SELECT $7::text, l.credential_hash, $3::text, $4::text, $8::text, $9::text, s.source_key_id, $10::text, $11::timestamptz
			  FROM login_row l, sess_row s
			RETURNING id
		),
		upd_login AS (
			UPDATE threadify_cli_logins
			   SET credential_id = (SELECT id FROM ins_cred)
			 WHERE id = $1
			   AND EXISTS (SELECT 1 FROM ins_cred)
		)
		SELECT EXISTS(SELECT 1 FROM login_row), EXISTS(SELECT 1 FROM sess_row)`,
		loginID, browserHash(browserToken), claims.CompanyID, s.registry.InstallationID(), now,
		browserHash(sessionToken), id, claims.UserID, claims.PrincipalType, s.signed("generation", "v1"), expiry,
		claims.CompanyID+":browser-users",
	).Scan(&loginFound, &sessFound)
	return loginFound, sessFound, err
}

func (s *BrowserService) handleCLIRevoke(w http.ResponseWriter, r *http.Request) {
	key := r.Header.Get("X-API-Key")
	if r.Header.Get("Origin") != "" || !strings.HasPrefix(key, CLICredentialPrefix) {
		browserError(w, 403, "CLI_credential_required")
		return
	}
	// Idempotent revoke also permits cleaning up an expired or suspended login.
	result, err := s.pool.Exec(r.Context(), `UPDATE threadify_cli_credentials SET revoked_at=COALESCE(revoked_at,$4) WHERE token_hash=$1 AND company_id=$2 AND installation_id=$3`, browserHash(key), s.registry.CompanyID(), s.registry.InstallationID(), s.now().UTC())
	if err != nil {
		browserError(w, 500, "revocation_failed")
		return
	}
	if result.RowsAffected() == 0 {
		browserError(w, 401, "unknown_credential")
		return
	}
	browserJSON(w, 200, map[string]bool{"revoked": true})
}
