package auth

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"time"

	"threadify-go/shared/registry"
	"threadify-go/shared/teams"

	"github.com/jackc/pgx/v5"
)

type verifiedSessionCtxKey struct{}

type verifiedSessionEntry struct {
	tokenHash string
	claims    *TokenClaims
}

// IsVerifiedBrowserUser is true only after BrowserService.Wrap has verified a
// user's dashboard cookie and CSRF protection. A forwarded bearer credential
// authenticates API calls but cannot approve an agent's own resource proposals.
func IsVerifiedBrowserUser(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	entry, ok := ctx.Value(verifiedSessionCtxKey{}).(verifiedSessionEntry)
	return ok && entry.claims != nil && entry.claims.PrincipalType == "user"
}

func withVerifiedBrowserSession(ctx context.Context, token string, claims *TokenClaims) context.Context {
	if ctx == nil || token == "" || claims == nil {
		return ctx
	}
	cp := *claims
	if claims.Roles != nil {
		cp.Roles = append([]string(nil), claims.Roles...)
	}
	return context.WithValue(ctx, verifiedSessionCtxKey{}, verifiedSessionEntry{
		tokenHash: browserHash(token),
		claims:    &cp,
	})
}

// Authenticate resolves current roles and source-key state on every request, so revocation is immediate.
// Within a single HTTP request already authenticated by BrowserService.Wrap, reuses the verified claims.
func (s *BrowserService) Authenticate(ctx context.Context, token string) (*TokenClaims, error) {
	if !strings.HasPrefix(token, sessionPrefix) || len(token) != len(sessionPrefix)+43 {
		return nil, ErrBrowserAuth
	}
	if _, err := s.registry.Snapshot(); err != nil {
		return nil, ErrBrowserAuth
	}
	tokHash := browserHash(token)
	if cached := cachedSessionClaims(ctx, tokHash); cached != nil {
		return cached, nil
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
		WITH sess AS (
			SELECT b.principal_id, b.principal_type, b.expires_at
			  FROM threadify_browser_sessions b
			 WHERE b.token_hash = $1
			   AND b.company_id = $2
			   AND b.installation_id = $3
			   AND b.revoked_at IS NULL
			   AND b.expires_at > $4
			   AND b.auth_generation = $5
			   AND (
			       b.source_key_id IS NULL
			       OR EXISTS (
			           SELECT 1 FROM api_keys k
			            WHERE k.id = b.source_key_id
			              AND k.company_id = b.company_id
			              AND k.is_active
			              AND k.revoked_at IS NULL
			              AND (k.expires_at IS NULL OR k.expires_at > ($4::timestamptz AT TIME ZONE current_setting('TimeZone')))
			       )
			   )
		),
		principal AS (
			SELECT s.principal_id,
			       s.principal_type,
			       s.expires_at,
			       u.email,
			       COALESCE(u.full_name, '') AS full_name,
			       u.email_verified,
			       COALESCE(u.onboarding_completed, false) AS onboarding_completed,
			       COALESCE(u.first_instrumentation_done, false) AS first_instrumentation_done,
			       tm.id AS team_id,
			       tm.name AS team_name,
			       tm.slug AS team_slug,
			       tm.is_default
			  FROM sess s
			  JOIN users u ON s.principal_type = 'user' AND u.id = s.principal_id AND u.company_id = $2 AND u.status = 'active'
			  JOIN teams tm ON tm.id = u.team_id AND tm.deleted_at IS NULL
			UNION ALL
			SELECT s.principal_id,
			       s.principal_type,
			       s.expires_at,
			       ''::varchar AS email,
			       sa.name AS full_name,
			       false AS email_verified,
			       true AS onboarding_completed,
			       true AS first_instrumentation_done,
			       tm.id AS team_id,
			       tm.name AS team_name,
			       tm.slug AS team_slug,
			       tm.is_default
			  FROM sess s
			  JOIN service_accounts sa ON s.principal_type <> 'user' AND sa.id = s.principal_id AND sa.company_id = $2 AND sa.is_active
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
		tokHash, companyID, s.registry.InstallationID(), now, s.signed("generation", "v1"),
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

func cachedSessionClaims(ctx context.Context, tokHash string) *TokenClaims {
	if ctx == nil {
		return nil
	}
	cached, ok := ctx.Value(verifiedSessionCtxKey{}).(verifiedSessionEntry)
	if !ok || cached.tokenHash != tokHash || cached.claims == nil {
		return nil
	}
	cp := *cached.claims
	if cached.claims.Roles != nil {
		cp.Roles = append([]string(nil), cached.claims.Roles...)
	}
	return &cp
}

// PrincipalTeam returns a user or service account's active team ID and default flag
// using the Engine's active BrowserService database pool.
func PrincipalTeam(ctx context.Context, principalID string) (string, bool, error) {
	s := currentBrowser.Load()
	if s == nil || s.pool == nil {
		return "", false, teams.ErrNotFound
	}
	return teams.PrincipalTeam(ctx, s.pool, principalID)
}

// issueSession stores only a token hash and encrypted provider logout capability.
func (s *BrowserService) issueSession(ctx context.Context, tx pgx.Tx, id, kind, source, keyID, logout string, logoutExpiry *time.Time) (string, time.Time, error) {
	token := sessionPrefix + randomBrowserToken()
	expiry := s.now().UTC().Add(8 * time.Hour)
	encrypted := ""
	var err error
	if logout != "" {
		encrypted, err = s.encrypt(logout)
		if err != nil {
			return "", time.Time{}, err
		}
	}
	_, err = tx.Exec(ctx, `INSERT INTO threadify_browser_sessions(token_hash,company_id,installation_id,principal_id,principal_type,source,source_key_id,expires_at,logout_ciphertext,logout_expires_at,auth_generation) VALUES($1,$2,$3,$4,$5,$6,NULLIF($7,''),$8,$9,$10,$11)`, browserHash(token), s.registry.CompanyID(), s.registry.InstallationID(), id, kind, source, keyID, expiry, encrypted, logoutExpiry, s.signed("generation", "v1"))
	return token, expiry, err
}

// ExchangeKey preserves the key's principal; service keys never become account administrators.
func (s *BrowserService) ExchangeKey(ctx context.Context, key string) (string, time.Time, error) {
	if len(key) > 8192 || key == "" {
		return "", time.Time{}, ErrBrowserAuth
	}
	if _, err := s.registry.Snapshot(); err != nil {
		return "", time.Time{}, ErrBrowserAuth
	}
	if !s.registry.IsLicenseKey(key) {
		return s.exchangeAPIKey(ctx, key)
	}
	return s.exchangeLicenseKey(ctx)
}

func (s *BrowserService) exchangeAPIKey(ctx context.Context, key string) (string, time.Time, error) {
	token := sessionPrefix + randomBrowserToken()
	now := s.now().UTC()
	expiry := now.Add(8 * time.Hour)
	var inserted bool
	err := s.pool.QueryRow(ctx, `
		WITH valid_key AS (
			SELECT k.id AS source_key_id,
			       COALESCE(k.service_account_id, k.user_id) AS principal_id,
			       CASE WHEN k.service_account_id IS NOT NULL THEN 'service_account' ELSE 'user' END AS principal_type
			  FROM api_keys k
			 WHERE k.key_hash = $1
			   AND k.company_id = $2
			   AND k.is_active
			   AND k.revoked_at IS NULL
			   AND (k.expires_at IS NULL OR k.expires_at > ($3::timestamptz AT TIME ZONE current_setting('TimeZone')))
			   AND (
			       (k.service_account_id IS NOT NULL AND EXISTS (
			           SELECT 1 FROM service_accounts sa WHERE sa.id = k.service_account_id AND sa.company_id = $2 AND sa.is_active
			       ) AND EXISTS (
			           SELECT 1 FROM user_roles r WHERE r.principal_id = k.service_account_id AND r.principal_type = 'service_account'
			       ))
			       OR
			       (k.service_account_id IS NULL AND k.user_id IS NOT NULL AND EXISTS (
			           SELECT 1 FROM users u WHERE u.id = k.user_id AND u.company_id = $2 AND u.status = 'active'
			       ) AND EXISTS (
			           SELECT 1 FROM user_roles r WHERE r.principal_id = k.user_id AND r.principal_type = 'user'
			       ))
			   )
			 FOR SHARE
		),
		ins AS (
			INSERT INTO threadify_browser_sessions(
				token_hash,company_id,installation_id,principal_id,principal_type,source,source_key_id,expires_at,logout_ciphertext,logout_expires_at,auth_generation
			)
			SELECT $4::text, $2::text, $5::text, vk.principal_id, vk.principal_type, 'api_key_exchange', vk.source_key_id, $6::timestamptz, '', NULL, $7::text
			  FROM valid_key vk
			RETURNING token_hash
		)
		SELECT EXISTS(SELECT 1 FROM ins)`,
		browserHash(key), s.registry.CompanyID(), now,
		browserHash(token), s.registry.InstallationID(), expiry, s.signed("generation", "v1"),
	).Scan(&inserted)
	if err != nil || !inserted {
		return "", time.Time{}, ErrBrowserAuth
	}
	return token, expiry, nil
}

func (s *BrowserService) exchangeLicenseKey(ctx context.Context) (string, time.Time, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", time.Time{}, err
	}
	defer tx.Rollback(ctx)
	if err = s.lockUsers(ctx, tx); err != nil {
		return "", time.Time{}, err
	}
	id, err := s.resolveUser(ctx, tx, s.registry.OwnerEmail(), "", true)
	if err != nil {
		return "", time.Time{}, ErrBrowserAuth
	}
	token, expiry, err := s.issueSession(ctx, tx, id, "user", "license_exchange", "", "", nil)
	if err != nil {
		return "", time.Time{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return "", time.Time{}, err
	}
	return token, expiry, nil
}

// resolveUser activates a pre-created invitation only after Registry has verified the matching identity.
func (s *BrowserService) resolveUser(ctx context.Context, tx pgx.Tx, email, name string, bootstrap bool) (string, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" {
		return "", ErrBrowserAuth
	}
	if err := s.lockUsers(ctx, tx); err != nil {
		return "", err
	}
	owner := strings.EqualFold(email, s.registry.OwnerEmail())
	id, company, status, err := s.findOrBootstrapUserRow(ctx, tx, email, name, owner)
	if err != nil {
		return "", err
	}
	if err := s.validateResolvedUserStatus(company, status, owner, bootstrap); err != nil {
		return "", err
	}
	if owner {
		if err := s.ensureOwnerTeamAndAdminRole(ctx, tx, id); err != nil {
			return "", err
		}
	}
	if err := s.ensureUserHasRoleAndActivate(ctx, tx, id, status); err != nil {
		return "", err
	}
	return id, nil
}

func (s *BrowserService) findOrBootstrapUserRow(ctx context.Context, tx pgx.Tx, email, name string, owner bool) (string, string, string, error) {
	var id, company, status string
	err := tx.QueryRow(ctx, `SELECT id,COALESCE(company_id,''),status FROM users WHERE lower(email)=$1 FOR UPDATE`, email).Scan(&id, &company, &status)
	if !errors.Is(err, pgx.ErrNoRows) {
		return id, company, status, err
	}
	if !owner {
		return "", "", "", ErrBrowserAuth
	}
	defaultTeamID, err := teams.EnsureDefault(ctx, tx, s.registry.CompanyID())
	if err != nil {
		return "", "", "", err
	}
	id = newUserID()
	_, err = tx.Exec(ctx, `INSERT INTO users(id,company_id,email,full_name,status,email_verified,onboarding_completed,first_instrumentation_done,team_id) VALUES($1,$2,$3,$4,'invited',false,true,true,$5)`, id, s.registry.CompanyID(), email, name, defaultTeamID)
	if err != nil {
		return "", "", "", err
	}
	return id, s.registry.CompanyID(), "invited", nil
}

func (s *BrowserService) validateResolvedUserStatus(company, status string, owner, bootstrap bool) error {
	if company != s.registry.CompanyID() || status == "suspended" || status == "archived" {
		return ErrBrowserAuth
	}
	if !owner && (bootstrap || status != "invited") {
		return ErrBrowserAuth
	}
	return nil
}

func (s *BrowserService) ensureOwnerTeamAndAdminRole(ctx context.Context, tx pgx.Tx, id string) error {
	defaultTeamID, err := teams.EnsureDefault(ctx, tx, s.registry.CompanyID())
	if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE users SET team_id=$2 WHERE id=$1 AND team_id IS DISTINCT FROM $2`, id, defaultTeamID); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO user_roles(principal_id,principal_type,role_name,assigned_by) VALUES($1,'user','admin',$1) ON CONFLICT DO NOTHING`, id)
	return err
}

func (s *BrowserService) ensureUserHasRoleAndActivate(ctx context.Context, tx pgx.Tx, id, status string) error {
	var member bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM user_roles WHERE principal_id=$1 AND principal_type='user')`, id).Scan(&member)
	if err != nil || !member {
		return ErrBrowserAuth
	}
	if status != "invited" {
		return nil
	}
	if _, err = tx.Exec(ctx, `UPDATE users SET status='active',email_verified=true WHERE id=$1`, id); err != nil {
		return err
	}
	return s.auditUser(ctx, tx, id, id, "user.activated")
}

func newUserID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	b[6], b[8] = (b[6]&15)|64, (b[8]&63)|128
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// StartLogin persists the verifier encrypted and returns only the browser polling capability.
func (s *BrowserService) StartLogin(ctx context.Context) (map[string]any, error) {
	id, poll, verifier := randomBrowserToken(), randomBrowserToken(), randomBrowserToken()
	remote, err := s.registry.StartIdentity(ctx, verifier, id)
	if err != nil {
		return nil, err
	}
	if remote.TransactionID == "" || strings.ContainsAny(remote.TransactionID, "/\\?#") || !validBrowserURL(remote.VerificationURL, false) || !remote.ExpiresAt.After(s.now().UTC()) || remote.ExpiresAt.After(s.now().UTC().Add(15*time.Minute)) {
		return nil, ErrBrowserAuth
	}
	ciphertext, err := s.encrypt(verifier)
	if err != nil {
		return nil, err
	}
	_, err = s.pool.Exec(ctx, `INSERT INTO threadify_browser_logins(id,registry_id,poll_hash,verifier_ciphertext,company_id,installation_id,expires_at) VALUES($1,$2,$3,$4,$5,$6,$7)`, id, remote.TransactionID, browserHash(poll), ciphertext, s.registry.CompanyID(), s.registry.InstallationID(), remote.ExpiresAt)
	if err != nil {
		return nil, err
	}
	return map[string]any{"transaction_id": id, "poll_token": poll, "verification_url": remote.VerificationURL, "expires_at": remote.ExpiresAt}, nil
}

// PollLogin consumes a browser-bound assertion once, including across concurrent Engine replicas.
func (s *BrowserService) PollLogin(ctx context.Context, id, poll string) (tokenResult string, expiryResult time.Time, resultErr error) {
	stage := "transaction"
	defer func() {
		if resultErr != nil && !errors.Is(resultErr, registry.ErrIdentityPending) {
			resultErr = &managedLoginError{stage: stage, cause: resultErr}
		}
	}()
	if len(id) != 43 || len(poll) != 43 {
		return "", time.Time{}, ErrBrowserAuth
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", time.Time{}, err
	}
	defer tx.Rollback(ctx)

	assertion, err := s.exchangeBrowserLoginAssertion(ctx, tx, id, poll, &stage)
	if err != nil {
		return "", time.Time{}, err
	}
	stage = "membership"
	userID, err := s.resolveManagedIdentityUser(ctx, tx, assertion)
	if err != nil {
		return "", time.Time{}, err
	}
	token, sessionExpiry, err := s.issueManagedLoginSession(ctx, tx, id, userID, assertion, &stage)
	if err != nil {
		return "", time.Time{}, err
	}
	stage = "session"
	if err = tx.Commit(ctx); err != nil {
		return "", time.Time{}, err
	}
	return token, sessionExpiry, nil
}

func (s *BrowserService) exchangeBrowserLoginAssertion(ctx context.Context, tx pgx.Tx, id, poll string, stage *string) (registry.IdentityAssertion, error) {
	var remote, ciphertext string
	var expiry time.Time
	err := tx.QueryRow(ctx, `SELECT registry_id,verifier_ciphertext,expires_at FROM threadify_browser_logins WHERE id=$1 AND poll_hash=$2 AND company_id=$3 AND installation_id=$4 AND expires_at>$5 AND consumed_at IS NULL FOR UPDATE`, id, browserHash(poll), s.registry.CompanyID(), s.registry.InstallationID(), s.now().UTC()).Scan(&remote, &ciphertext, &expiry)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return registry.IdentityAssertion{}, ErrBrowserAuth
		}
		return registry.IdentityAssertion{}, err
	}
	*stage = "verifier"
	verifier, err := s.decrypt(ciphertext)
	if err != nil {
		return registry.IdentityAssertion{}, err
	}
	*stage = "registry_exchange"
	a, err := s.registry.ExchangeIdentity(ctx, remote, verifier)
	if err != nil {
		return registry.IdentityAssertion{}, err
	}
	*stage = "assertion"
	if !s.validAssertion(a, remote, id, expiry) {
		return registry.IdentityAssertion{}, ErrBrowserAuth
	}
	return a, nil
}

func (s *BrowserService) resolveManagedIdentityUser(ctx context.Context, tx pgx.Tx, a registry.IdentityAssertion) (string, error) {
	if err := s.lockUsers(ctx, tx); err != nil {
		return "", err
	}
	var userID string
	err := tx.QueryRow(ctx, `SELECT user_id FROM threadify_managed_identities WHERE company_id=$1 AND issuer=$2 AND subject=$3`, s.registry.CompanyID(), a.Issuer, a.ExternalSubject).Scan(&userID)
	if !errors.Is(err, pgx.ErrNoRows) {
		return userID, err
	}
	userID, err = s.resolveUser(ctx, tx, a.VerifiedEmail, a.DisplayName, false)
	if err != nil {
		return "", err
	}
	_, err = tx.Exec(ctx, `INSERT INTO threadify_managed_identities(company_id,issuer,subject,user_id) VALUES($1,$2,$3,$4)`, s.registry.CompanyID(), a.Issuer, a.ExternalSubject, userID)
	return userID, err
}

func (s *BrowserService) issueManagedLoginSession(ctx context.Context, tx pgx.Tx, loginID, userID string, a registry.IdentityAssertion, stage *string) (string, time.Time, error) {
	// A known provider identity still needs current membership; email alone never restores a removed role.
	token := sessionPrefix + randomBrowserToken()
	now := s.now().UTC()
	sessionExpiry := now.Add(8 * time.Hour)
	encryptedLogout := ""
	if a.LogoutToken != "" {
		*stage = "session"
		var err error
		encryptedLogout, err = s.encrypt(a.LogoutToken)
		if err != nil {
			return "", time.Time{}, err
		}
	}
	var issued bool
	err := tx.QueryRow(ctx, `
		WITH member_ok AS (
			SELECT u.id
			  FROM users u
			 WHERE u.id = $1
			   AND u.company_id = $2
			   AND u.status = 'active'
			   AND EXISTS (SELECT 1 FROM user_roles r WHERE r.principal_id = u.id AND r.principal_type = 'user')
		),
		ins_sess AS (
			INSERT INTO threadify_browser_sessions(
				token_hash,company_id,installation_id,principal_id,principal_type,source,source_key_id,expires_at,logout_ciphertext,logout_expires_at,auth_generation
			)
			SELECT $3::text, $2::text, $4::text, m.id, 'user', 'managed_login', NULL, $5::timestamptz, $6::text, $7::timestamptz, $8::text
			  FROM member_ok m
			RETURNING principal_id
		),
		upd_login AS (
			UPDATE threadify_browser_logins
			   SET consumed_at = $9::timestamptz, verifier_ciphertext = ''
			 WHERE id = $10::text AND EXISTS (SELECT 1 FROM ins_sess)
		),
		upd_user AS (
			UPDATE users
			   SET last_login_at = ($9::timestamptz AT TIME ZONE 'UTC'), email_verified = true
			 WHERE id = $1::text AND EXISTS (SELECT 1 FROM ins_sess)
		)
		SELECT EXISTS(SELECT 1 FROM ins_sess)`,
		userID, s.registry.CompanyID(), browserHash(token), s.registry.InstallationID(),
		sessionExpiry, encryptedLogout, &a.LogoutExpiresAt, s.signed("generation", "v1"), now, loginID,
	).Scan(&issued)
	if err != nil {
		*stage = "session"
		return "", time.Time{}, err
	}
	if !issued {
		return "", time.Time{}, ErrBrowserAuth
	}
	return token, sessionExpiry, nil
}

var validAssertionAuthMethods = map[string]bool{
	"email_code":     true,
	"google":         true,
	"microsoft":      true,
	"enterprise_sso": true,
	"oidc":           true,
}

func isBoundedAssertionField(v string, max int) bool {
	return v != "" && len(v) <= max && strings.TrimSpace(v) == v
}

// validAssertion checks both installation binding and the Registry's bounded identity contract.
func (s *BrowserService) validAssertion(a registry.IdentityAssertion, remote, local string, expiry time.Time) bool {
	now := s.now().UTC()
	return s.validAssertionBinding(a, remote, local) &&
		validAssertionIdentity(a) &&
		validAssertionTimestamps(a, now, expiry) &&
		validAssertionLogout(a, now)
}

func (s *BrowserService) validAssertionBinding(a registry.IdentityAssertion, remote, local string) bool {
	return a.SchemaVersion == 1 &&
		a.TransactionID == remote &&
		a.EnrollmentRef == local &&
		a.AccountID == s.registry.AccountID() &&
		a.InstallationID == s.registry.InstallationID() &&
		a.Purpose == "browser_login" &&
		a.Provider == "logto"
}

func validAssertionIdentity(a registry.IdentityAssertion) bool {
	return validBrowserURL(a.Issuer, false) &&
		isBoundedAssertionField(a.Issuer, 512) &&
		isBoundedAssertionField(a.ExternalSubject, 512) &&
		isBoundedAssertionField(a.VerifiedEmail, 320) &&
		strings.Contains(a.VerifiedEmail, "@") &&
		len(a.DisplayName) <= 256 &&
		validAssertionAuthMethods[a.AuthMethod]
}

func validAssertionTimestamps(a registry.IdentityAssertion, now, expiry time.Time) bool {
	return !a.AuthenticatedAt.IsZero() &&
		!a.AuthenticatedAt.After(now.Add(time.Minute)) &&
		a.AuthenticatedAt.After(now.Add(-15*time.Minute)) &&
		a.ExpiresAt.After(now) &&
		!a.ExpiresAt.After(expiry.Add(time.Second))
}

func validAssertionLogout(a registry.IdentityAssertion, now time.Time) bool {
	if a.LogoutToken == "" {
		return a.LogoutExpiresAt.IsZero()
	}
	return !a.LogoutExpiresAt.IsZero() &&
		isBoundedAssertionField(a.LogoutToken, 256) &&
		a.LogoutExpiresAt.After(now) &&
		!a.LogoutExpiresAt.After(now.Add(24*time.Hour))
}
