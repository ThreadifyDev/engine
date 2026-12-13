package oauthprovider

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/Usefused/fused-open-core/oauthserver"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PostgresStore is Threadify's durable, installation-scoped implementation of
// the shared OAuth protocol store. The raw credential values never reach it.
type PostgresStore struct {
	pool           *pgxpool.Pool
	companyID      string
	installationID string
}

var _ oauthserver.Store[string] = (*PostgresStore)(nil)

func NewPostgresStore(ctx context.Context, pool *pgxpool.Pool, companyID, installationID string) (*PostgresStore, error) {
	if pool == nil || companyID == "" || installationID == "" {
		return nil, errors.New("invalid Threadify OAuth store configuration")
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('threadify:oauth:schema',0))`); err != nil {
		return nil, err
	}
	_, err = tx.Exec(ctx, `
CREATE SEQUENCE IF NOT EXISTS threadify_oauth_revision_seq;
CREATE TABLE IF NOT EXISTS threadify_oauth_clients (
 id uuid PRIMARY KEY, company_id text NOT NULL, installation_id text NOT NULL,
 client_id text NOT NULL UNIQUE, name text NOT NULL, client_type text NOT NULL CHECK(client_type IN ('public','confidential')),
 client_secret_hash text, redirect_uris text[] NOT NULL, allowed_scopes text[] NOT NULL,
 created_by text NOT NULL, created_at timestamptz NOT NULL DEFAULT now(), revoked_at timestamptz,
 CHECK((client_type='public' AND client_secret_hash IS NULL) OR (client_type='confidential' AND client_secret_hash IS NOT NULL))
);
CREATE TABLE IF NOT EXISTS threadify_oauth_consents (
 client_id uuid NOT NULL REFERENCES threadify_oauth_clients(id) ON DELETE CASCADE,
 subject_id text NOT NULL, granted_scope text[] NOT NULL, granted_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(client_id,subject_id)
);
CREATE TABLE IF NOT EXISTS threadify_oauth_codes (
 id uuid PRIMARY KEY, client_id uuid NOT NULL REFERENCES threadify_oauth_clients(id) ON DELETE CASCADE,
 subject_id text NOT NULL, redirect_uri text NOT NULL, scope text[] NOT NULL,
 code_hash text NOT NULL UNIQUE, code_challenge text NOT NULL,
 expires_at timestamptz NOT NULL, consumed_at timestamptz
);
CREATE INDEX IF NOT EXISTS threadify_oauth_codes_expiry ON threadify_oauth_codes(expires_at);
CREATE TABLE IF NOT EXISTS threadify_oauth_tokens (
 id uuid PRIMARY KEY, client_id uuid NOT NULL REFERENCES threadify_oauth_clients(id) ON DELETE CASCADE,
 subject_id text NOT NULL, family_id uuid NOT NULL, scope text[] NOT NULL,
 access_hash text NOT NULL UNIQUE, refresh_hash text NOT NULL UNIQUE,
 access_expires_at timestamptz NOT NULL, refresh_expires_at timestamptz NOT NULL,
 consumed_at timestamptz, revoked_at timestamptz
);
CREATE INDEX IF NOT EXISTS threadify_oauth_tokens_expiry ON threadify_oauth_tokens(refresh_expires_at);
CREATE INDEX IF NOT EXISTS threadify_oauth_tokens_family ON threadify_oauth_tokens(family_id);

-- Persist the rulebook scope rename before serving OAuth requests. Runtime
-- policy accepts only the current scope; existing grants retain their ceiling.
UPDATE threadify_oauth_clients
 SET allowed_scopes = array_replace(allowed_scopes, 'contract.read.*', 'rulebook.read.*')
 WHERE 'contract.read.*' = ANY(allowed_scopes);
UPDATE threadify_oauth_consents
 SET granted_scope = array_replace(granted_scope, 'contract.read.*', 'rulebook.read.*')
 WHERE 'contract.read.*' = ANY(granted_scope);
UPDATE threadify_oauth_codes
 SET scope = array_replace(scope, 'contract.read.*', 'rulebook.read.*')
 WHERE 'contract.read.*' = ANY(scope);
UPDATE threadify_oauth_tokens
 SET scope = array_replace(scope, 'contract.read.*', 'rulebook.read.*')
 WHERE 'contract.read.*' = ANY(scope);
`)
	if err != nil {
		return nil, fmt.Errorf("initialize Threadify OAuth schema: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &PostgresStore{pool: pool, companyID: companyID, installationID: installationID}, nil
}

func (s *PostgresStore) revision(ctx context.Context, tx pgx.Tx) (int64, error) {
	var revision int64
	err := tx.QueryRow(ctx, `SELECT nextval('threadify_oauth_revision_seq')`).Scan(&revision)
	return revision, err
}

func scanClient(row pgx.Row) (oauthserver.OAuthClient, *string, error) {
	var client oauthserver.OAuthClient
	var secret *string
	err := row.Scan(&client.ID, &client.ClientID, &client.Name, &client.ClientType, &secret, &client.RedirectURIs, &client.AllowedScopes, &client.CreatedAt, &client.RevokedAt)
	client.HasSecret = secret != nil
	return client, secret, err
}

const clientColumns = `id,client_id,name,client_type,client_secret_hash,redirect_uris,allowed_scopes,created_at,revoked_at`

func (s *PostgresStore) CreateOAuthClient(ctx context.Context, input oauthserver.OAuthClientRegistration[string]) (oauthserver.OAuthClientMutationResult, error) {
	if !isValidOAuthClientRegistration(input) {
		return oauthserver.OAuthClientMutationResult{}, oauthserver.ErrInvalidOAuthClient
	}
	id := uuid.New()
	var (
		client oauthserver.OAuthClient
		secret *string
		rev    int64
	)
	err := s.pool.QueryRow(ctx, `INSERT INTO threadify_oauth_clients(id,company_id,installation_id,client_id,name,client_type,client_secret_hash,redirect_uris,allowed_scopes,created_by)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING `+clientColumns+`,nextval('threadify_oauth_revision_seq')`,
		id, s.companyID, s.installationID, input.ClientID, input.Name, input.ClientType, nullable(input.ClientSecretHash), input.RedirectURIs, input.AllowedScopes, input.Actor.SubjectID,
	).Scan(&client.ID, &client.ClientID, &client.Name, &client.ClientType, &secret, &client.RedirectURIs, &client.AllowedScopes, &client.CreatedAt, &client.RevokedAt, &rev)
	if err != nil {
		return oauthserver.OAuthClientMutationResult{}, err
	}
	client.HasSecret = secret != nil
	return oauthserver.OAuthClientMutationResult{Client: client, AuthorizationRevision: rev}, nil
}

func isValidOAuthClientRegistration(input oauthserver.OAuthClientRegistration[string]) bool {
	name := strings.TrimSpace(input.Name)
	if name == "" || len(input.Name) > 120 || input.Actor.SubjectID == "" {
		return false
	}
	if len(input.RedirectURIs) == 0 || len(input.AllowedScopes) == 0 {
		return false
	}
	if input.ClientType != oauthserver.OAuthClientPublic && input.ClientType != oauthserver.OAuthClientConfidential {
		return false
	}
	if (input.ClientType == oauthserver.OAuthClientConfidential) != (input.ClientSecretHash != "") {
		return false
	}
	return strings.HasPrefix(input.ClientID, Prefixes.ClientID) && validRedirects(input.RedirectURIs)
}

func nullable(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func (s *PostgresStore) ListOAuthClients(ctx context.Context) ([]oauthserver.OAuthClient, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+clientColumns+` FROM threadify_oauth_clients WHERE company_id=$1 AND installation_id=$2 ORDER BY created_at DESC`, s.companyID, s.installationID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	clients := []oauthserver.OAuthClient{}
	for rows.Next() {
		c, _, err := scanClient(rows)
		if err != nil {
			return nil, err
		}
		clients = append(clients, c)
	}
	return clients, rows.Err()
}

func (s *PostgresStore) GetOAuthClientByPublicID(ctx context.Context, publicID string) (oauthserver.OAuthClient, string, error) {
	c, hash, err := scanClient(s.pool.QueryRow(ctx, `SELECT `+clientColumns+` FROM threadify_oauth_clients WHERE client_id=$1 AND company_id=$2 AND installation_id=$3 AND revoked_at IS NULL`, publicID, s.companyID, s.installationID))
	if errors.Is(err, pgx.ErrNoRows) {
		return oauthserver.OAuthClient{}, "", oauthserver.ErrOAuthClientNotFound
	}
	if err != nil {
		return oauthserver.OAuthClient{}, "", err
	}
	if hash == nil {
		return c, "", nil
	}
	return c, *hash, nil
}

func (s *PostgresStore) RevokeOAuthClient(ctx context.Context, id uuid.UUID, _ oauthserver.MutationActor[string]) (int64, error) {
	var rev int64
	err := s.pool.QueryRow(ctx, `
		WITH rev_client AS (
			UPDATE threadify_oauth_clients
			   SET revoked_at = now()
			 WHERE id = $1 AND company_id = $2 AND installation_id = $3 AND revoked_at IS NULL
			RETURNING id
		),
		rev_tokens AS (
			UPDATE threadify_oauth_tokens t
			   SET revoked_at = now()
			  FROM rev_client rc
			 WHERE t.client_id = rc.id AND t.revoked_at IS NULL
		)
		SELECT nextval('threadify_oauth_revision_seq')
		  FROM rev_client`,
		id, s.companyID, s.installationID,
	).Scan(&rev)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, oauthserver.ErrOAuthClientNotFound
	}
	if err != nil {
		return 0, err
	}
	return rev, nil
}

func (s *PostgresStore) GetOAuthUserConsent(ctx context.Context, clientID uuid.UUID, subjectID string) (oauthserver.OAuthConsent[string], bool, error) {
	var c oauthserver.OAuthConsent[string]
	err := s.pool.QueryRow(ctx, `SELECT x.client_id,x.subject_id,x.granted_scope,x.granted_at FROM threadify_oauth_consents x JOIN threadify_oauth_clients client ON client.id=x.client_id WHERE x.client_id=$1 AND x.subject_id=$2 AND client.company_id=$3 AND client.installation_id=$4 AND client.revoked_at IS NULL`, clientID, subjectID, s.companyID, s.installationID).Scan(&c.ClientID, &c.SubjectID, &c.GrantedScope, &c.GrantedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return oauthserver.OAuthConsent[string]{}, false, nil
	}
	return c, err == nil, err
}

func (s *PostgresStore) RecordOAuthConsentAndIssueCode(ctx context.Context, consent oauthserver.OAuthConsentGrant[string], code oauthserver.OAuthAuthorizationCodeIssue[string]) error {
	if consent.ClientID != code.ClientID || consent.SubjectID != code.SubjectID || code.CodeHash == "" || code.CodeChallenge == "" {
		return oauthserver.ErrOAuthGrantDenied
	}
	var inserted bool
	err := s.pool.QueryRow(ctx, `
		WITH active_client AS (
			SELECT id
			  FROM threadify_oauth_clients
			 WHERE id = $1 AND company_id = $2 AND installation_id = $3 AND revoked_at IS NULL
			 FOR SHARE
		),
		up_consent AS (
			INSERT INTO threadify_oauth_consents(client_id, subject_id, granted_scope)
			SELECT ac.id, $4, $5
			  FROM active_client ac
			ON CONFLICT(client_id, subject_id) DO UPDATE
			   SET granted_scope = EXCLUDED.granted_scope, granted_at = now()
		),
		ins_code AS (
			INSERT INTO threadify_oauth_codes(id, client_id, subject_id, redirect_uri, scope, code_hash, code_challenge, expires_at)
			SELECT $6, ac.id, $4, $7, $8, $9, $10, $11
			  FROM active_client ac
			RETURNING id
		)
		SELECT EXISTS(SELECT 1 FROM ins_code)`,
		code.ClientID, s.companyID, s.installationID,
		consent.SubjectID, consent.GrantedScope,
		code.ID, code.RedirectURI, code.Scope, code.CodeHash, code.CodeChallenge, code.ExpiresAt,
	).Scan(&inserted)
	if err != nil {
		return err
	}
	if !inserted {
		return oauthserver.ErrOAuthGrantDenied
	}
	return nil
}

func pkceChallengeS256(verifier string) (string, bool) {
	if len(verifier) < 43 || len(verifier) > 128 {
		return "", false
	}
	digest := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(digest[:]), true
}

func validVerifier(challenge, verifier string) bool {
	encoded, ok := pkceChallengeS256(verifier)
	if !ok {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(challenge), []byte(encoded)) == 1
}

func secretHash(value string) string {
	digest := sha256.Sum256([]byte(value))
	return hex.EncodeToString(digest[:])
}

func (s *PostgresStore) ExchangeOAuthAuthorizationCode(ctx context.Context, input oauthserver.OAuthCodeExchange, at time.Time) (oauthserver.OAuthTokenMetadata[string], error) {
	expectedChallenge, ok := pkceChallengeS256(input.CodeVerifier)
	if !ok {
		return oauthserver.OAuthTokenMetadata[string]{}, oauthserver.ErrOAuthGrantDenied
	}
	var m oauthserver.OAuthTokenMetadata[string]
	err := s.pool.QueryRow(ctx, `
		WITH locked_code AS (
			SELECT code.id, code.client_id, code.subject_id, code.scope
			  FROM threadify_oauth_codes code
			  JOIN threadify_oauth_clients client ON client.id = code.client_id AND client.revoked_at IS NULL
			 WHERE code.code_hash = $1
			   AND client.company_id = $2
			   AND client.installation_id = $3
			   AND code.consumed_at IS NULL
			   AND code.expires_at > $4
			   AND code.client_id = $5
			   AND code.redirect_uri = $6
			   AND code.code_challenge = $7
			 FOR UPDATE OF code
		),
		consume_code AS (
			UPDATE threadify_oauth_codes c
			   SET consumed_at = $4
			  FROM locked_code lc
			 WHERE c.id = lc.id AND c.consumed_at IS NULL
			RETURNING lc.client_id, lc.subject_id, lc.scope
		),
		ins_token AS (
			INSERT INTO threadify_oauth_tokens(id, client_id, subject_id, family_id, scope, access_hash, refresh_hash, access_expires_at, refresh_expires_at)
			SELECT $8, cc.client_id, cc.subject_id, $9, cc.scope, $10, $11, $12, $13
			  FROM consume_code cc
			RETURNING id, client_id, subject_id, family_id, scope, access_expires_at, refresh_expires_at
		)
		SELECT id, client_id, subject_id, family_id, scope, access_expires_at, refresh_expires_at,
		       nextval('threadify_oauth_revision_seq')
		  FROM ins_token`,
		input.CodeHash, s.companyID, s.installationID, at, input.ClientID, input.RedirectURI, expectedChallenge,
		uuid.New(), uuid.New(), input.Issue.AccessTokenHash, input.Issue.RefreshTokenHash, input.Issue.AccessExpiresAt, input.Issue.RefreshExpiresAt,
	).Scan(&m.ID, &m.ClientID, &m.SubjectID, &m.TokenFamilyID, &m.Scope, &m.AccessExpiresAt, &m.RefreshExpiresAt, &m.AuthorizationRevision)
	if errors.Is(err, pgx.ErrNoRows) {
		return oauthserver.OAuthTokenMetadata[string]{}, oauthserver.ErrOAuthGrantDenied
	}
	if err != nil {
		return oauthserver.OAuthTokenMetadata[string]{}, err
	}
	return m, nil
}

func (s *PostgresStore) RotateOAuthRefreshToken(ctx context.Context, input oauthserver.OAuthRefreshExchange, at time.Time) (oauthserver.OAuthTokenMetadata[string], error) {
	var m oauthserver.OAuthTokenMetadata[string]
	err := s.pool.QueryRow(ctx, `
		WITH locked_token AS (
			SELECT token.id, token.client_id, token.subject_id, token.family_id, token.scope
			  FROM threadify_oauth_tokens token
			  JOIN threadify_oauth_clients client ON client.id = token.client_id AND client.revoked_at IS NULL
			 WHERE token.refresh_hash = $1
			   AND client.company_id = $2
			   AND client.installation_id = $3
			   AND token.client_id = $4
			   AND token.consumed_at IS NULL
			   AND token.revoked_at IS NULL
			   AND token.refresh_expires_at > $5
			 FOR UPDATE OF token
		),
		consume_token AS (
			UPDATE threadify_oauth_tokens t
			   SET consumed_at = $5
			  FROM locked_token lt
			 WHERE t.id = lt.id AND t.consumed_at IS NULL
			RETURNING lt.client_id, lt.subject_id, lt.family_id, lt.scope
		),
		ins_token AS (
			INSERT INTO threadify_oauth_tokens(id, client_id, subject_id, family_id, scope, access_hash, refresh_hash, access_expires_at, refresh_expires_at)
			SELECT $6, ct.client_id, ct.subject_id, ct.family_id, ct.scope, $7, $8, $9, $10
			  FROM consume_token ct
			RETURNING id, client_id, subject_id, family_id, scope, access_expires_at, refresh_expires_at
		)
		SELECT id, client_id, subject_id, family_id, scope, access_expires_at, refresh_expires_at,
		       nextval('threadify_oauth_revision_seq')
		  FROM ins_token`,
		input.RefreshTokenHash, s.companyID, s.installationID, input.ClientID, at,
		uuid.New(), input.Issue.AccessTokenHash, input.Issue.RefreshTokenHash, input.Issue.AccessExpiresAt, input.Issue.RefreshExpiresAt,
	).Scan(&m.ID, &m.ClientID, &m.SubjectID, &m.TokenFamilyID, &m.Scope, &m.AccessExpiresAt, &m.RefreshExpiresAt, &m.AuthorizationRevision)
	if err == nil {
		return m, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return oauthserver.OAuthTokenMetadata[string]{}, err
	}

	// Slow path: distinguish already-consumed refresh token replay (revoke entire family) from invalid/expired grant.
	var rev int64
	replayErr := s.pool.QueryRow(ctx, `
		WITH reused AS (
			SELECT token.family_id
			  FROM threadify_oauth_tokens token
			  JOIN threadify_oauth_clients client ON client.id = token.client_id AND client.revoked_at IS NULL
			 WHERE token.refresh_hash = $1
			   AND client.company_id = $2
			   AND client.installation_id = $3
			   AND token.client_id = $4
			   AND token.consumed_at IS NOT NULL
			   AND token.revoked_at IS NULL
			   AND token.refresh_expires_at > $5
			 FOR UPDATE OF token
		),
		rev_family AS (
			UPDATE threadify_oauth_tokens t
			   SET revoked_at = $5
			  FROM reused r
			 WHERE t.family_id = r.family_id AND t.revoked_at IS NULL
		)
		SELECT nextval('threadify_oauth_revision_seq')
		  FROM reused`,
		input.RefreshTokenHash, s.companyID, s.installationID, input.ClientID, at,
	).Scan(&rev)
	if replayErr == nil {
		return oauthserver.OAuthTokenMetadata[string]{}, oauthserver.ErrOAuthGrantReuseDetected
	}
	if errors.Is(replayErr, pgx.ErrNoRows) {
		return oauthserver.OAuthTokenMetadata[string]{}, oauthserver.ErrOAuthGrantDenied
	}
	return oauthserver.OAuthTokenMetadata[string]{}, replayErr
}

func (s *PostgresStore) RevokeOAuthTokenByHash(ctx context.Context, clientID uuid.UUID, hash string) (bool, error) {
	var rev int64
	err := s.pool.QueryRow(ctx, `
		WITH target AS (
			SELECT token.family_id
			  FROM threadify_oauth_tokens token
			  JOIN threadify_oauth_clients client ON client.id = token.client_id
			 WHERE token.client_id = $1
			   AND client.company_id = $2
			   AND client.installation_id = $3
			   AND (token.access_hash = $4 OR token.refresh_hash = $4)
			   AND token.revoked_at IS NULL
			 FOR UPDATE OF token
		),
		families AS (
			SELECT DISTINCT family_id FROM target
		),
		rev_family AS (
			UPDATE threadify_oauth_tokens t
			   SET revoked_at = now()
			  FROM families f
			 WHERE t.family_id = f.family_id AND t.revoked_at IS NULL
		)
		SELECT nextval('threadify_oauth_revision_seq')
		  FROM families`,
		clientID, s.companyID, s.installationID, hash,
	).Scan(&rev)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (s *PostgresStore) ListOAuthConnectedApps(ctx context.Context, subjectID string) ([]oauthserver.OAuthConnectedApp, error) {
	rows, err := s.pool.Query(ctx, `SELECT consent.client_id,client.name,consent.granted_scope,consent.granted_at FROM threadify_oauth_consents consent JOIN threadify_oauth_clients client ON client.id=consent.client_id AND client.revoked_at IS NULL WHERE consent.subject_id=$1 AND client.company_id=$2 AND client.installation_id=$3 ORDER BY consent.granted_at DESC`, subjectID, s.companyID, s.installationID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	apps := []oauthserver.OAuthConnectedApp{}
	for rows.Next() {
		var app oauthserver.OAuthConnectedApp
		if err := rows.Scan(&app.ClientID, &app.ClientName, &app.GrantedScope, &app.GrantedAt); err != nil {
			return nil, err
		}
		apps = append(apps, app)
	}
	return apps, rows.Err()
}

func (s *PostgresStore) RevokeOAuthConnectedApp(ctx context.Context, clientID uuid.UUID, subjectID string, _ oauthserver.MutationActor[string]) (int64, error) {
	var rev int64
	err := s.pool.QueryRow(ctx, `
		WITH del_consent AS (
			DELETE FROM threadify_oauth_consents consent
			 USING threadify_oauth_clients client
			 WHERE consent.client_id = client.id
			   AND client.id = $1
			   AND consent.subject_id = $2
			   AND client.company_id = $3
			   AND client.installation_id = $4
			RETURNING consent.client_id
		),
		rev_tokens AS (
			UPDATE threadify_oauth_tokens t
			   SET revoked_at = now()
			  FROM del_consent dc
			 WHERE t.client_id = dc.client_id
			   AND t.subject_id = $2
			   AND t.revoked_at IS NULL
		)
		SELECT nextval('threadify_oauth_revision_seq')
		  FROM del_consent`,
		clientID, subjectID, s.companyID, s.installationID,
	).Scan(&rev)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, oauthserver.ErrOAuthConsentNotFound
	}
	if err != nil {
		return 0, err
	}
	return rev, nil
}

func (s *PostgresStore) ExpireOAuthArtifacts(ctx context.Context, at time.Time, limit int) (int, error) {
	if limit <= 0 {
		return 0, errors.New("positive cleanup limit required")
	}
	var count int
	err := s.pool.QueryRow(ctx, `WITH due_codes AS(SELECT code.id FROM threadify_oauth_codes code JOIN threadify_oauth_clients client ON client.id=code.client_id WHERE client.company_id=$1 AND client.installation_id=$2 AND code.expires_at<=$3 LIMIT $4 FOR UPDATE OF code SKIP LOCKED), deleted_codes AS(DELETE FROM threadify_oauth_codes code USING due_codes d WHERE code.id=d.id RETURNING code.id), due_tokens AS(SELECT token.id FROM threadify_oauth_tokens token JOIN threadify_oauth_clients client ON client.id=token.client_id WHERE client.company_id=$1 AND client.installation_id=$2 AND token.refresh_expires_at<=$3 LIMIT $4 FOR UPDATE OF token SKIP LOCKED), deleted_tokens AS(DELETE FROM threadify_oauth_tokens token USING due_tokens d WHERE token.id=d.id RETURNING token.id) SELECT (SELECT count(*) FROM deleted_codes)+(SELECT count(*) FROM deleted_tokens)`, s.companyID, s.installationID, at, limit).Scan(&count)
	return count, err
}

// VerifiedAccessGrant holds the resolved OAuth token grant + live active user identity in 1 query.
type VerifiedAccessGrant struct {
	UserID        string
	Scopes        []string
	Email         string
	EmailVerified bool
	TeamID        string
	IsDefaultTeam bool
	Roles         []string
}

// AccessGrantPrincipal resolves a live OAuth access token AND the user's active status,
// team, and app roles in a single SQL round-trip.
func (s *PostgresStore) AccessGrantPrincipal(ctx context.Context, rawToken string) (*VerifiedAccessGrant, error) {
	if !strings.HasPrefix(rawToken, Prefixes.AccessToken) || len(rawToken) > 256 {
		return nil, oauthserver.ErrInvalidGrant
	}
	var out VerifiedAccessGrant
	err := s.pool.QueryRow(ctx, `
		SELECT token.subject_id,
		       token.scope,
		       u.email,
		       u.email_verified,
		       tm.id,
		       tm.is_default,
		       ARRAY(
		           SELECT r.role_name
		             FROM user_roles r
		            WHERE r.principal_id = u.id
		              AND r.principal_type = 'user'
		       )
		  FROM threadify_oauth_tokens token
		  JOIN threadify_oauth_clients client ON client.id = token.client_id AND client.revoked_at IS NULL
		  JOIN users u ON u.id = token.subject_id AND u.company_id = client.company_id AND u.status = 'active'
		  JOIN teams tm ON tm.id = u.team_id AND tm.deleted_at IS NULL
		 WHERE token.access_hash = $1
		   AND token.revoked_at IS NULL
		   AND token.access_expires_at > now()
		   AND client.company_id = $2
		   AND client.installation_id = $3`,
		secretHash(rawToken), s.companyID, s.installationID,
	).Scan(&out.UserID, &out.Scopes, &out.Email, &out.EmailVerified, &out.TeamID, &out.IsDefaultTeam, &out.Roles)
	if err != nil || len(out.Roles) == 0 {
		return nil, oauthserver.ErrInvalidGrant
	}
	return &out, nil
}

// AccessGrant checks a presented access token against the live row. Callers
// must then apply Policy.CanUse for the requested API permission.
func (s *PostgresStore) AccessGrant(ctx context.Context, rawToken string) (string, []string, error) {
	if !strings.HasPrefix(rawToken, Prefixes.AccessToken) || len(rawToken) > 256 {
		return "", nil, oauthserver.ErrInvalidGrant
	}
	var userID string
	var scope []string
	err := s.pool.QueryRow(ctx, `SELECT token.subject_id,token.scope FROM threadify_oauth_tokens token JOIN threadify_oauth_clients client ON client.id=token.client_id AND client.revoked_at IS NULL WHERE token.access_hash=$1 AND token.revoked_at IS NULL AND token.access_expires_at>now() AND client.company_id=$2 AND client.installation_id=$3`, secretHash(rawToken), s.companyID, s.installationID).Scan(&userID, &scope)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, oauthserver.ErrInvalidGrant
	}
	return userID, scope, err
}

func validRedirects(values []string) bool {
	seen := make(map[string]bool, len(values))
	for _, raw := range values {
		if seen[raw] || !isValidRedirectURI(raw) {
			return false
		}
		seen[raw] = true
	}
	return len(seen) > 0
}

func isValidRedirectURI(raw string) bool {
	if raw == "" || strings.TrimSpace(raw) != raw {
		return false
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" || parsed.Opaque != "" || parsed.User != nil || parsed.Fragment != "" {
		return false
	}
	if parsed.Scheme == "https" {
		return true
	}
	return parsed.Scheme == "http" && isLoopbackHost(parsed.Hostname())
}

func isLoopbackHost(host string) bool {
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	return host == "localhost"
}
