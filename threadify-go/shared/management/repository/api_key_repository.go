package repository

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	serror "threadify-go/shared/errors"
	"threadify-go/shared/management/domain"
	"threadify-go/shared/teams"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type apiKeyRepository struct {
	pool *pgxpool.Pool
}

func NewAPIKeyRepository(pool *pgxpool.Pool) domain.APIKeyRepository {
	return &apiKeyRepository{pool: pool}
}

func (r *apiKeyRepository) FindByCompanyID(ctx context.Context, companyID string) ([]*domain.APIKey, error) {
	query := `
		SELECT id, key_hash, key_prefix, name, user_id, service_account_id, company_id,
			last_used_at, expires_at, created_at, revoked_at
		FROM api_keys
		WHERE company_id = $1 AND revoked_at IS NULL
		ORDER BY created_at DESC
	`
	rows, err := r.pool.Query(ctx, query, companyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var keys []*domain.APIKey
	for rows.Next() {
		key := &domain.APIKey{}
		err := rows.Scan(
			&key.ID, &key.KeyHash, &key.KeyPrefix, &key.Name,
			&key.UserID, &key.ServiceAccountID, &key.CompanyID,
			&key.LastUsedAt, &key.ExpiresAt, &key.CreatedAt, &key.RevokedAt,
		)
		if err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, rows.Err()
}

func (r *apiKeyRepository) FindByCompanyAndTeamScope(ctx context.Context, companyID, teamID, userID string) ([]*domain.APIKey, error) {
	if teamID == "" {
		return []*domain.APIKey{}, nil
	}
	query := `
		SELECT k.id, k.key_hash, k.key_prefix, k.name, k.user_id, k.service_account_id, k.company_id,
			k.last_used_at, k.expires_at, k.created_at, k.revoked_at
		FROM api_keys k
		LEFT JOIN service_accounts sa ON sa.id = k.service_account_id
		WHERE k.company_id = $1
		  AND k.revoked_at IS NULL
		  AND (
			(k.service_account_id IS NOT NULL AND k.service_account_id <> '' AND sa.team_id = $2)
			OR ((k.service_account_id IS NULL OR k.service_account_id = '') AND $3 <> '' AND k.user_id = $3)
		  )
		ORDER BY k.created_at DESC
	`
	rows, err := r.pool.Query(ctx, query, companyID, teamID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var keys []*domain.APIKey
	for rows.Next() {
		key := &domain.APIKey{}
		if err := rows.Scan(
			&key.ID, &key.KeyHash, &key.KeyPrefix, &key.Name,
			&key.UserID, &key.ServiceAccountID, &key.CompanyID,
			&key.LastUsedAt, &key.ExpiresAt, &key.CreatedAt, &key.RevokedAt,
		); err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, rows.Err()
}

func (r *apiKeyRepository) UpdateLastUsed(ctx context.Context, id string) error {
	query := `UPDATE api_keys SET last_used_at = NOW() WHERE id = $1`
	_, err := r.pool.Exec(ctx, query, id)
	return err
}

func (r *apiKeyRepository) DeleteExpired(ctx context.Context) error {
	query := `DELETE FROM api_keys WHERE expires_at < NOW()`
	_, err := r.pool.Exec(ctx, query)
	return err
}

// CreateForExistingServiceAccount validates service account existence, company ownership, and caller
// team scope and inserts the API key in a single atomic SQL CTE round-trip.
func (r *apiKeyRepository) CreateForExistingServiceAccount(
	ctx context.Context,
	apiKey *domain.APIKey,
	restricted bool,
	callerTeam string,
) error {
	saID := ""
	if apiKey.ServiceAccountID != nil {
		saID = *apiKey.ServiceAccountID
	}
	callerTeam = strings.TrimSpace(callerTeam)
	var (
		saFound  bool
		saComp   string
		saTeam   string
		inserted bool
	)
	err := r.pool.QueryRow(ctx, `
		WITH sa AS (
			SELECT id, company_id, COALESCE(BTRIM(team_id), '') AS team_id
			  FROM service_accounts
			 WHERE id = $6
		),
		ins AS (
			INSERT INTO api_keys (id, key_hash, key_prefix, name, user_id, service_account_id, company_id, expires_at, created_at)
			SELECT $1::varchar, $2::varchar, $3::varchar, $4::varchar, $5::varchar, sa.id, sa.company_id, $8::timestamp, NOW()
			  FROM sa
			 WHERE sa.company_id = $7::text
			   AND (NOT $9::boolean OR ($10::text <> '' AND sa.team_id <> '' AND sa.team_id = $10::text))
			RETURNING id
		)
		SELECT EXISTS(SELECT 1 FROM sa),
		       COALESCE((SELECT company_id FROM sa), ''),
		       COALESCE((SELECT team_id FROM sa), ''),
		       EXISTS(SELECT 1 FROM ins)`,
		apiKey.ID, apiKey.KeyHash, apiKey.KeyPrefix, apiKey.Name,
		apiKey.UserID, saID, apiKey.CompanyID, apiKey.ExpiresAt,
		restricted, callerTeam,
	).Scan(&saFound, &saComp, &saTeam, &inserted)
	if err != nil {
		return err
	}
	if !saFound {
		return serror.ErrServiceAccountNotFound
	}
	if saComp != apiKey.CompanyID {
		return serror.ErrUnauthorizedCompany
	}
	if !inserted {
		return serror.ErrForbidden
	}
	return nil
}

// CreateWithNewServiceAccountAndRole pipelines team resolution, service account + role creation,
// and API key insertion in a single network round-trip.
func (r *apiKeyRepository) CreateWithNewServiceAccountAndRole(
	ctx context.Context,
	sa *domain.ServiceAccount,
	roleName, assignedBy string,
	apiKey *domain.APIKey,
) error {
	conn, err := r.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer func() {
		if conn.Conn().PgConn().TxStatus() != 'I' {
			rbCtx, rbCancel := context.WithTimeout(context.Background(), 3*time.Second)
			_, _ = conn.Exec(rbCtx, "ROLLBACK")
			rbCancel()
		}
		conn.Release()
	}()

	teamRef := strings.TrimSpace(sa.TeamID)
	batch := &pgx.Batch{}
	batch.Queue("BEGIN")
	batch.Queue(`
		WITH resolved_team AS (
			SELECT id, (deleted_at IS NOT NULL) AS deleted
			  FROM teams
			 WHERE (
			     ($2::text <> '' AND company_id = $1 AND (id = $2 OR slug = $2))
			     OR ($2::text = '' AND is_default = true AND ($1::text = '' OR company_id = $1))
			 )
			 ORDER BY (id = $2) DESC, (deleted_at IS NULL) DESC, deleted_at DESC NULLS FIRST
			 LIMIT 1
			 FOR KEY SHARE
		),
		ins_sa AS (
			INSERT INTO service_accounts (id, company_id, team_id, name, description, is_active, created_by, created_at, updated_at)
			SELECT $3, $1, rt.id, $4, $5, $6, $7, $8, $9
			  FROM resolved_team rt
			 WHERE NOT rt.deleted
			RETURNING id, team_id
		),
		ins_role AS (
			INSERT INTO user_roles (principal_id, principal_type, role_name, assigned_by)
			SELECT s.id, 'service_account', $10, $11
			  FROM ins_sa s
			ON CONFLICT (principal_id, role_name) DO NOTHING
		)
		SELECT EXISTS(SELECT 1 FROM resolved_team),
		       COALESCE((SELECT deleted FROM resolved_team), false),
		       COALESCE((SELECT team_id FROM ins_sa), '')`,
		sa.CompanyID, teamRef,
		sa.ID, sa.Name, sa.Description, sa.IsActive, sa.CreatedBy, sa.CreatedAt, sa.UpdatedAt,
		roleName, assignedBy,
	)
	batch.Queue(`
		INSERT INTO api_keys (id, key_hash, key_prefix, name, user_id, service_account_id, company_id, expires_at, created_at)
		SELECT $1::varchar, $2::varchar, $3::varchar, $4::varchar, $5::varchar, $6::varchar, $7::varchar, $8::timestamp, NOW()
		 WHERE EXISTS (SELECT 1 FROM service_accounts WHERE id = $6::varchar)`,
		apiKey.ID, apiKey.KeyHash, apiKey.KeyPrefix, apiKey.Name,
		apiKey.UserID, sa.ID, apiKey.CompanyID, apiKey.ExpiresAt,
	)
	batch.Queue("COMMIT")

	br := conn.SendBatch(ctx, batch)
	_, errBegin := br.Exec()
	var (
		teamFound      bool
		teamDeleted    bool
		resolvedTeamID string
	)
	errSA := br.QueryRow().Scan(&teamFound, &teamDeleted, &resolvedTeamID)
	_, errKey := br.Exec()
	_, errCommit := br.Exec()
	errClose := br.Close()

	if errBegin != nil {
		return errBegin
	}
	if errSA != nil {
		return errSA
	}
	if !teamFound {
		return teams.ErrNotFound
	}
	if teamDeleted {
		return teams.ErrTeamDeleted
	}
	if errKey != nil {
		return errKey
	}
	if errCommit != nil {
		return errCommit
	}
	if errClose != nil {
		return errClose
	}
	sa.TeamID = resolvedTeamID
	return nil
}

// RevokeScoped validates key existence, company ownership, and caller team/personal-key scope
// and revokes the API key in a single atomic SQL CTE round-trip.
func (r *apiKeyRepository) RevokeScoped(
	ctx context.Context,
	keyID, companyID string,
	restricted bool,
	callerTeam, callerUserID string,
) error {
	callerTeam = strings.TrimSpace(callerTeam)
	var (
		keyFound bool
		keyComp  string
		revoked  bool
	)
	err := r.pool.QueryRow(ctx, `
		WITH target AS (
			SELECT k.id,
			       k.company_id,
			       k.user_id,
			       k.service_account_id,
			       sa.company_id AS sa_company_id,
			       COALESCE(BTRIM(sa.team_id), '') AS sa_team_id
			  FROM api_keys k
			  LEFT JOIN service_accounts sa ON sa.id = k.service_account_id
			 WHERE k.id = $1
		),
		upd AS (
			UPDATE api_keys ak
			   SET revoked_at = NOW()
			  FROM target t
			 WHERE ak.id = t.id
			   AND t.company_id = $2
			   AND (
			       NOT $3::boolean
			       OR (
			           $4::text <> ''
			           AND (
			               (t.service_account_id IS NOT NULL AND t.service_account_id <> '' AND t.sa_company_id = $2 AND t.sa_team_id = $4)
			               OR ((t.service_account_id IS NULL OR t.service_account_id = '') AND $5::text <> '' AND t.user_id = $5)
			           )
			       )
			   )
			RETURNING ak.id
		)
		SELECT EXISTS(SELECT 1 FROM target),
		       COALESCE((SELECT company_id FROM target), ''),
		       EXISTS(SELECT 1 FROM upd)`,
		keyID, companyID, restricted, callerTeam, callerUserID,
	).Scan(&keyFound, &keyComp, &revoked)
	if err != nil {
		return err
	}
	if !keyFound {
		return serror.ErrApiKeyNotFound
	}
	if keyComp != companyID {
		return serror.ErrUnauthorized
	}
	if !revoked {
		return serror.ErrForbidden
	}
	return nil
}

// FindByHashWithUserStatus loads an API key and (for personal user keys) whether the owning user
// is currently active in a single SQL query.
func (r *apiKeyRepository) FindByHashWithUserStatus(ctx context.Context, keyHash string) (*domain.APIKey, bool, error) {
	key := &domain.APIKey{}
	var userActive bool
	err := r.pool.QueryRow(ctx, `
		SELECT k.id, k.key_hash, k.key_prefix, k.name, k.user_id, k.service_account_id, k.company_id,
		       k.last_used_at, k.expires_at, k.created_at, k.revoked_at,
		       CASE
		           WHEN k.user_id IS NOT NULL AND k.service_account_id IS NULL THEN
		               EXISTS(SELECT 1 FROM users u WHERE u.id = k.user_id AND u.company_id = k.company_id AND u.status = 'active')
		           ELSE true
		       END AS user_active
		  FROM api_keys k
		 WHERE k.key_hash = $1`,
		keyHash,
	).Scan(
		&key.ID, &key.KeyHash, &key.KeyPrefix, &key.Name,
		&key.UserID, &key.ServiceAccountID, &key.CompanyID,
		&key.LastUsedAt, &key.ExpiresAt, &key.CreatedAt, &key.RevokedAt,
		&userActive,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, sql.ErrNoRows) {
			return nil, false, serror.ErrApiKeyNotFound
		}
		return nil, false, err
	}
	return key, userActive, nil
}
