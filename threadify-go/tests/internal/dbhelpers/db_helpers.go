package dbhelpers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	"threadify-go/shared/teams"
)

type ThreadOption struct {
	Status    string
	Refs      map[string]interface{}
	StartedAt *time.Time
}

type Helpers struct {
	pool *pgxpool.Pool
}

func New(pool *pgxpool.Pool) *Helpers {
	return &Helpers{pool: pool}
}

func (db *Helpers) ensureDefaultTeam(t *testing.T, companyID string) string {
	t.Helper()
	ctx := context.Background()
	if companyID != "" {
		id, err := teams.EnsureDefault(ctx, db.pool, companyID)
		require.NoError(t, err)
		return id
	}
	id, err := teams.DefaultID(ctx, db.pool, "")
	require.NoError(t, err)
	return id
}

func (db *Helpers) ensureThreadTeam(t *testing.T, threadID, ownerID string) {
	t.Helper()
	_, err := db.pool.Exec(context.Background(), `
		INSERT INTO thread_teams (thread_id, team_id, source)
		SELECT $1, tid, 'starter'
		FROM (
			SELECT COALESCE(
				threadify_principal_team($2),
				(SELECT id FROM teams WHERE is_default = true LIMIT 1)
			) AS tid
		) s
		WHERE tid IS NOT NULL
		ON CONFLICT DO NOTHING`,
		threadID, ownerID,
	)
	require.NoError(t, err)
}

func (db *Helpers) CreateTestCompany(t *testing.T, companyID, name string) {
	t.Helper()
	ctx := context.Background()
	_, err := db.pool.Exec(ctx,
		"INSERT INTO companies (id, name) VALUES ($1, $2) ON CONFLICT (id) DO NOTHING",
		companyID, name)
	require.NoError(t, err)
	_, err = teams.EnsureDefault(ctx, db.pool, companyID)
	require.NoError(t, err)
}

func (db *Helpers) CreateTestUser(t *testing.T, userID, email, companyID string) {
	t.Helper()
	teamID := db.ensureDefaultTeam(t, companyID)
	_, err := db.pool.Exec(context.Background(),
		"INSERT INTO users (id, email, company_id, team_id) VALUES ($1, $2, $3, $4) ON CONFLICT (email) DO NOTHING",
		userID, email, companyID, teamID)
	require.NoError(t, err)
}

func (db *Helpers) CreateTestThread(
	t *testing.T,
	threadID, companyID, ownerID, rulebookName string,
	rulebookVersion int,
	opts ...ThreadOption,
) {
	t.Helper()

	var opt ThreadOption
	if len(opts) > 0 {
		opt = opts[0]
	}

	status := opt.Status
	if status == "" {
		status = "active"
	}

	startedAt := time.Now()
	if opt.StartedAt != nil {
		startedAt = *opt.StartedAt
	}

	_, err := db.pool.Exec(context.Background(), `
		INSERT INTO threads (
			id, rulebook_name, rulebook_version, owner_id, company_id, status, created_at, updated_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$7)
		ON CONFLICT (id) DO NOTHING`,
		threadID, rulebookName, rulebookVersion, ownerID, companyID, status, startedAt,
	)
	require.NoError(t, err)
	db.ensureThreadTeam(t, threadID, ownerID)

	for refKey, refValue := range opt.Refs {
		_, err := db.pool.Exec(context.Background(), `
			INSERT INTO thread_refs (thread_id, ref_key, ref_value, created_at, updated_at)
			VALUES ($1, $2, $3, NOW(), NOW())
			ON CONFLICT (thread_id, ref_key) DO UPDATE SET
				ref_value = EXCLUDED.ref_value,
				updated_at = NOW()`,
			threadID, refKey, fmt.Sprintf("%v", refValue),
		)
		require.NoError(t, err)
	}
}

func (db *Helpers) CreateTestServiceAccount(t *testing.T, saID, name, companyID string) {
	t.Helper()
	teamID := db.ensureDefaultTeam(t, companyID)
	_, err := db.pool.Exec(context.Background(),
		"INSERT INTO service_accounts (id, company_id, team_id, name, is_active) VALUES ($1, $2, $3, $4, $5)",
		saID, companyID, teamID, name, true)
	require.NoError(t, err)
}

func (db *Helpers) CreateTestAPIKey(t *testing.T, saID, companyID, apiKeyPrefix string) string {
	apiKey := apiKeyPrefix + uuid.NewString()
	hash := sha256.Sum256([]byte(apiKey))

	_, err := db.pool.Exec(context.Background(),
		"INSERT INTO api_keys (id, service_account_id, company_id, key_hash, key_prefix, is_active) VALUES ($1, $2, $3, $4, $5, $6)",
		uuid.NewString(), saID, companyID, hex.EncodeToString(hash[:]), apiKeyPrefix, true)
	require.NoError(t, err)

	return apiKey
}

func (db *Helpers) AssignRole(t *testing.T, principalID, principalType, roleName string) {
	_, err := db.pool.Exec(context.Background(),
		"INSERT INTO user_roles (principal_id, principal_type, role_name, assigned_by) VALUES ($1, $2, $3, $4) ON CONFLICT DO NOTHING",
		principalID, principalType, roleName, "system")
	require.NoError(t, err)
}

func (db *Helpers) CreateTestThreadWithRefs(t *testing.T, threadID, companyID, ownerID, rulebookName string, rulebookVersion int, refs map[string]interface{}) {
	t.Helper()

	// Create the thread first
	db.CreateTestThread(t, threadID, companyID, ownerID, rulebookName, rulebookVersion)

	// Insert refs into the thread_refs table
	for refKey, refValue := range refs {
		refValueStr := fmt.Sprintf("%v", refValue)
		_, err := db.pool.Exec(context.Background(), `
			INSERT INTO thread_refs (thread_id, ref_key, ref_value, created_at, updated_at)
			VALUES ($1, $2, $3, NOW(), NOW())
			ON CONFLICT (thread_id, ref_key) DO UPDATE SET
				ref_value = EXCLUDED.ref_value,
				updated_at = NOW()`,
			threadID, refKey, refValueStr,
		)
		require.NoError(t, err)
	}
}

func (db *Helpers) CreateTestThreadWithStatus(t *testing.T, threadID, companyID, ownerID, rulebookName string, rulebookVersion int, status string) {
	t.Helper()
	_, err := db.pool.Exec(context.Background(), `
		INSERT INTO threads (
			id, rulebook_name, rulebook_version, owner_id, company_id, status, created_at, updated_at
		) VALUES ($1,$2,$3,$4,$5,$6,NOW(),NOW())
		ON CONFLICT (id) DO NOTHING`,
		threadID, rulebookName, rulebookVersion, ownerID, companyID, status,
	)
	require.NoError(t, err)
	db.ensureThreadTeam(t, threadID, ownerID)
}

func (db *Helpers) CreateTestThreadWithRefsAndStatus(t *testing.T, threadID, companyID, ownerID, rulebookName string, rulebookVersion int, refs map[string]interface{}, status string) {
	t.Helper()
	// Create the thread first (threads.refs column no longer exists; refs live in thread_refs)
	db.CreateTestThreadWithStatus(t, threadID, companyID, ownerID, rulebookName, rulebookVersion, status)

	// Insert refs into the thread_refs table
	for refKey, refValue := range refs {
		refValueStr := fmt.Sprintf("%v", refValue)
		_, err := db.pool.Exec(context.Background(), `
			INSERT INTO thread_refs (thread_id, ref_key, ref_value, created_at, updated_at)
			VALUES ($1, $2, $3, NOW(), NOW())
			ON CONFLICT (thread_id, ref_key) DO UPDATE SET
				ref_value = EXCLUDED.ref_value,
				updated_at = NOW()`,
			threadID, refKey, refValueStr,
		)
		require.NoError(t, err)
	}
}

func (db *Helpers) CreateTestThreadWithRefsAndTimestamp(t *testing.T, threadID, companyID, ownerID, rulebookName string, rulebookVersion int, refs map[string]interface{}, startedAt time.Time) {
	t.Helper()
	// Create thread with a deterministic created_at for date-range filter tests.
	_, err := db.pool.Exec(context.Background(), `
		INSERT INTO threads (
			id, rulebook_name, rulebook_version, owner_id, company_id, status, created_at, updated_at
		) VALUES ($1,$2,$3,$4,$5,'active',$6,$6)
		ON CONFLICT (id) DO NOTHING`,
		threadID, rulebookName, rulebookVersion, ownerID, companyID, startedAt,
	)
	require.NoError(t, err)
	db.ensureThreadTeam(t, threadID, ownerID)

	// Insert refs into the thread_refs table
	for refKey, refValue := range refs {
		refValueStr := fmt.Sprintf("%v", refValue)
		_, err := db.pool.Exec(context.Background(), `
			INSERT INTO thread_refs (thread_id, ref_key, ref_value, created_at, updated_at)
			VALUES ($1, $2, $3, NOW(), NOW())
			ON CONFLICT (thread_id, ref_key) DO UPDATE SET
				ref_value = EXCLUDED.ref_value,
				updated_at = NOW()`,
			threadID, refKey, refValueStr,
		)
		require.NoError(t, err)
	}
}

func (db *Helpers) CreateEntityProfileType(t *testing.T, id, companyID, name string, refKeys []string, slug string) {
	t.Helper()
	teamID := db.ensureDefaultTeam(t, companyID)
	_, err := db.pool.Exec(context.Background(), `
		INSERT INTO entity_profile_type (id, company_id, team_id, name, type, slug, description, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, 'test type', NOW(), NOW())
	`, id, companyID, teamID, name, refKeys, slug)
	require.NoError(t, err)
}

func (db *Helpers) CreateEntityProfile(t *testing.T, id, companyID, profileTypeID, name, refKey string) {
	t.Helper()
	_, err := db.pool.Exec(context.Background(), `
		INSERT INTO entity_profile (id, company_id, entity_profile_type_id, name, ref_key, created_at, last_active_at)
		VALUES ($1, $2, $3, $4, $5, NOW(), NOW())
	`, id, companyID, profileTypeID, name, refKey)
	require.NoError(t, err)
}

func (db *Helpers) CreateEntityProfileWithTimestamp(t *testing.T, id, companyID, profileTypeID, name, refKey string, timestamp time.Time) {
	t.Helper()
	_, err := db.pool.Exec(context.Background(), `
		INSERT INTO entity_profile (id, company_id, entity_profile_type_id, name, ref_key, created_at, last_active_at)
		VALUES ($1, $2, $3, $4, $5, $6, $6)
	`, id, companyID, profileTypeID, name, refKey, timestamp)
	require.NoError(t, err)
}

func (db *Helpers) CreateMetricsTemplate(t *testing.T, id, name, sqlContent string) {
	t.Helper()
	_, err := db.pool.Exec(context.Background(), `
		INSERT INTO metrics_template (id, metrics_name, sql_content, created_at, updated_at)
		VALUES ($1, $2, $3, NOW(), NOW())
	`, id, name, sqlContent)
	require.NoError(t, err)
}

func (db *Helpers) BindMetricsTemplate(t *testing.T, profileTypeID, templateID string, params map[string]interface{}) {
	t.Helper()
	_, err := db.pool.Exec(context.Background(), `
		INSERT INTO entity_profile_type_metrics (entity_profile_type_id, metrics_template_id, parameters)
		VALUES ($1, $2, $3)
	`, profileTypeID, templateID, params)
	require.NoError(t, err)
}
