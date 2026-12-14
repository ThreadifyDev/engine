package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/threadify/engine/internal/domain"
	"threadify-go/shared/teams"
)

type FusedRepository struct {
	pool *pgxpool.Pool
}

func NewFusedRepository(pool *pgxpool.Pool) *FusedRepository {
	return &FusedRepository{pool: pool}
}

var _ domain.FusedStore = (*FusedRepository)(nil)

func (r *FusedRepository) ResolveTeam(ctx context.Context, companyID, teamRef string) (*domain.FusedTeamInfo, error) {
	t, err := teams.ResolveActiveOrDefault(ctx, r.pool, companyID, strings.TrimSpace(teamRef), false)
	if err != nil {
		return nil, err
	}
	return &domain.FusedTeamInfo{
		CompanyID: companyID,
		ID:        t.ID,
		Name:      t.Name,
		Slug:      t.Slug,
		IsDefault: t.IsDefault,
	}, nil
}

func (r *FusedRepository) ResolveTeamBySlugPublic(ctx context.Context, teamSlug string) (*domain.FusedTeamInfo, error) {
	teamSlug = strings.TrimSpace(teamSlug)
	if teamSlug == "" {
		return r.ResolveDefaultTeamPublic(ctx)
	}
	var info domain.FusedTeamInfo
	err := r.pool.QueryRow(ctx, `
		SELECT company_id, id, name, slug, is_default
		  FROM teams
		 WHERE (LOWER(slug) = LOWER($1) OR id = $1)
		   AND deleted_at IS NULL
		 LIMIT 1`, teamSlug).Scan(&info.CompanyID, &info.ID, &info.Name, &info.Slug, &info.IsDefault)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, teams.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &info, nil
}

func (r *FusedRepository) ResolveDefaultTeamPublic(ctx context.Context) (*domain.FusedTeamInfo, error) {
	var info domain.FusedTeamInfo
	err := r.pool.QueryRow(ctx, `
		SELECT company_id, id, name, slug, is_default
		  FROM teams
		 WHERE deleted_at IS NULL
		 ORDER BY is_default DESC, created_at ASC
		 LIMIT 1`).Scan(&info.CompanyID, &info.ID, &info.Name, &info.Slug, &info.IsDefault)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, teams.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &info, nil
}

const selectFusedConnectionCols = `
	fc.id::text, fc.company_id, fc.team_id, COALESCE(t.name, ''), COALESCE(t.slug, ''),
	fc.engine_url, fc.grpc_url, fc.app_family_id, fc.app_name,
	fc.active_version_id, fc.active_version_label,
	fc.execution_token_ciphertext, fc.execution_token_preview,
	fc.oauth_client_id, fc.oauth_client_secret_ciphertext,
	fc.oauth_access_token_ciphertext, fc.oauth_refresh_token_ciphertext, fc.oauth_token_expires_at,
	fc.webhook_secret_ciphertext, fc.webhooks_enabled, fc.cached_openapi_json, fc.cached_webhooks_json,
	fc.last_health_status, fc.last_health_error, fc.last_health_checked_at,
	fc.created_by, fc.updated_by, fc.created_at, fc.updated_at
`

func scanFusedConnection(row pgx.Row) (*domain.FusedConnection, error) {
	var c domain.FusedConnection
	var openapiRaw, webhooksRaw []byte
	err := row.Scan(
		&c.ID, &c.CompanyID, &c.TeamID, &c.TeamName, &c.TeamSlug,
		&c.EngineURL, &c.GRPCURL, &c.AppFamilyID, &c.AppName,
		&c.ActiveVersionID, &c.ActiveVersionLabel,
		&c.ExecutionTokenCiphertext, &c.ExecutionTokenPreview,
		&c.OAuthClientID, &c.OAuthClientSecretCipher,
		&c.OAuthAccessTokenCipher, &c.OAuthRefreshTokenCipher, &c.OAuthTokenExpiresAt,
		&c.WebhookSecretCiphertext, &c.WebhooksEnabled, &openapiRaw, &webhooksRaw,
		&c.LastHealthStatus, &c.LastHealthError, &c.LastHealthCheckedAt,
		&c.CreatedBy, &c.UpdatedBy, &c.CreatedAt, &c.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrFusedConnectionNotFound
	}
	if err != nil {
		return nil, err
	}
	if len(openapiRaw) > 0 {
		c.CachedOpenAPIJSON = json.RawMessage(openapiRaw)
	}
	if len(webhooksRaw) > 0 {
		c.CachedWebhooksJSON = json.RawMessage(webhooksRaw)
	}
	return &c, nil
}

func (r *FusedRepository) GetConnection(ctx context.Context, companyID, teamID string) (*domain.FusedConnection, error) {
	row := r.pool.QueryRow(ctx, `
		SELECT `+selectFusedConnectionCols+`
		  FROM fused_connections fc
		  LEFT JOIN teams t ON t.id = fc.team_id
		 WHERE fc.company_id = $1 AND fc.team_id = $2`, companyID, teamID)
	return scanFusedConnection(row)
}

func (r *FusedRepository) ListConnectionsByCompany(ctx context.Context, companyID string) ([]*domain.FusedConnection, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT `+selectFusedConnectionCols+`
		  FROM fused_connections fc
		  LEFT JOIN teams t ON t.id = fc.team_id
		 WHERE fc.company_id = $1
		 ORDER BY fc.created_at ASC`, companyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*domain.FusedConnection
	for rows.Next() {
		c, err := scanFusedConnection(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (r *FusedRepository) ListActiveGRPCWebhookConnections(ctx context.Context) ([]*domain.FusedConnection, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT `+selectFusedConnectionCols+`
		  FROM fused_connections fc
		  LEFT JOIN teams t ON t.id = fc.team_id
		 WHERE fc.webhooks_enabled = true
		   AND fc.grpc_url <> ''
		   AND fc.active_version_id <> ''
		   AND fc.execution_token_ciphertext <> ''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*domain.FusedConnection
	for rows.Next() {
		c, err := scanFusedConnection(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (r *FusedRepository) UpsertConnection(ctx context.Context, conn *domain.FusedConnection) (*domain.FusedConnection, error) {
	return r.upsertConnection(ctx, conn, false)
}

func (r *FusedRepository) UpsertOAuthConnection(ctx context.Context, conn *domain.FusedConnection) (*domain.FusedConnection, error) {
	return r.upsertConnection(ctx, conn, true)
}

func (r *FusedRepository) upsertConnection(ctx context.Context, conn *domain.FusedConnection, preserveSecret bool) (*domain.FusedConnection, error) {
	if conn.ID == "" {
		conn.ID = uuid.NewString()
	}
	var openapiParam, webhooksParam any
	if len(conn.CachedOpenAPIJSON) > 0 {
		openapiParam = []byte(conn.CachedOpenAPIJSON)
	}
	if len(conn.CachedWebhooksJSON) > 0 {
		webhooksParam = []byte(conn.CachedWebhooksJSON)
	}
	now := time.Now().UTC()
	_, err := r.pool.Exec(ctx, `
		INSERT INTO fused_connections (
			id, company_id, team_id, engine_url, grpc_url, app_family_id, app_name,
			active_version_id, active_version_label,
			execution_token_ciphertext, execution_token_preview,
			oauth_client_id, oauth_client_secret_ciphertext,
			oauth_access_token_ciphertext, oauth_refresh_token_ciphertext, oauth_token_expires_at,
			webhook_secret_ciphertext, webhooks_enabled, cached_openapi_json, cached_webhooks_json,
			last_health_status, last_health_error, last_health_checked_at,
			created_by, updated_by, created_at, updated_at
		) VALUES (
			$1::uuid, $2, $3, $4, $5, $6, $7,
			$8, $9,
			$10, $11,
			$12, $13,
			$14, $15, $16,
			$17, $18, $19::jsonb, $20::jsonb,
			$21, $22, $23,
			$24, $25, $26, $26
		)
		ON CONFLICT (company_id, team_id) DO UPDATE SET
			engine_url = EXCLUDED.engine_url,
			grpc_url = EXCLUDED.grpc_url,
			app_family_id = EXCLUDED.app_family_id,
			app_name = EXCLUDED.app_name,
			active_version_id = EXCLUDED.active_version_id,
			active_version_label = EXCLUDED.active_version_label,
			execution_token_ciphertext = EXCLUDED.execution_token_ciphertext,
			execution_token_preview = EXCLUDED.execution_token_preview,
			oauth_client_id = EXCLUDED.oauth_client_id,
			oauth_client_secret_ciphertext = EXCLUDED.oauth_client_secret_ciphertext,
			oauth_access_token_ciphertext = EXCLUDED.oauth_access_token_ciphertext,
			oauth_refresh_token_ciphertext = EXCLUDED.oauth_refresh_token_ciphertext,
			oauth_token_expires_at = EXCLUDED.oauth_token_expires_at,
			webhook_secret_ciphertext = CASE
				WHEN $27 AND fused_connections.webhook_secret_ciphertext <> ''
				THEN fused_connections.webhook_secret_ciphertext
				ELSE EXCLUDED.webhook_secret_ciphertext
			END,
			webhooks_enabled = EXCLUDED.webhooks_enabled,
			cached_openapi_json = EXCLUDED.cached_openapi_json,
			cached_webhooks_json = EXCLUDED.cached_webhooks_json,
			last_health_status = EXCLUDED.last_health_status,
			last_health_error = EXCLUDED.last_health_error,
			last_health_checked_at = EXCLUDED.last_health_checked_at,
			updated_by = EXCLUDED.updated_by,
			updated_at = EXCLUDED.updated_at`,
		conn.ID, conn.CompanyID, conn.TeamID, conn.EngineURL, conn.GRPCURL, conn.AppFamilyID, conn.AppName,
		conn.ActiveVersionID, conn.ActiveVersionLabel,
		conn.ExecutionTokenCiphertext, conn.ExecutionTokenPreview,
		conn.OAuthClientID, conn.OAuthClientSecretCipher,
		conn.OAuthAccessTokenCipher, conn.OAuthRefreshTokenCipher, conn.OAuthTokenExpiresAt,
		conn.WebhookSecretCiphertext, conn.WebhooksEnabled, openapiParam, webhooksParam,
		conn.LastHealthStatus, conn.LastHealthError, conn.LastHealthCheckedAt,
		conn.CreatedBy, conn.UpdatedBy, now, preserveSecret,
	)
	if err != nil {
		return nil, err
	}
	return r.GetConnection(ctx, conn.CompanyID, conn.TeamID)
}

func (r *FusedRepository) UpdateHealthStatus(ctx context.Context, companyID, teamID, status, errMsg string, checkedAt time.Time) error {
	_, err := r.pool.Exec(ctx, `
		UPDATE fused_connections
		   SET last_health_status = $3,
		       last_health_error = $4,
		       last_health_checked_at = $5,
		       updated_at = NOW()
		 WHERE company_id = $1 AND team_id = $2`,
		companyID, teamID, status, errMsg, checkedAt.UTC())
	return err
}

func (r *FusedRepository) DeleteConnection(ctx context.Context, companyID, teamID string) error {
	tag, err := r.pool.Exec(ctx, `DELETE FROM fused_connections WHERE company_id = $1 AND team_id = $2`, companyID, teamID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrFusedConnectionNotFound
	}
	return nil
}

func (r *FusedRepository) CreateOAuthSession(ctx context.Context, sess *domain.FusedOAuthSession) error {
	_, _ = r.pool.Exec(ctx, `DELETE FROM fused_oauth_sessions WHERE expires_at < NOW()`)
	_, err := r.pool.Exec(ctx, `
		INSERT INTO fused_oauth_sessions (
			state, company_id, team_id, user_id, engine_url, client_id,
			client_secret_ciphertext, redirect_uri, code_verifier_ciphertext, expires_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		sess.State, sess.CompanyID, sess.TeamID, sess.UserID, sess.EngineURL, sess.ClientID,
		sess.ClientSecretCiphertext, sess.RedirectURI, sess.CodeVerifierCiphertext, sess.ExpiresAt.UTC(),
	)
	return err
}

func (r *FusedRepository) ConsumeOAuthSession(ctx context.Context, state string, now time.Time) (*domain.FusedOAuthSession, error) {
	var s domain.FusedOAuthSession
	err := r.pool.QueryRow(ctx, `
		DELETE FROM fused_oauth_sessions
		 WHERE state = $1 AND expires_at > $2
		 RETURNING state, company_id, team_id, user_id, engine_url, client_id,
		           client_secret_ciphertext, redirect_uri, code_verifier_ciphertext, expires_at, created_at`,
		state, now.UTC(),
	).Scan(
		&s.State, &s.CompanyID, &s.TeamID, &s.UserID, &s.EngineURL, &s.ClientID,
		&s.ClientSecretCiphertext, &s.RedirectURI, &s.CodeVerifierCiphertext, &s.ExpiresAt, &s.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrFusedOAuthSessionNotFound
	}
	if err != nil {
		return nil, err
	}
	return &s, nil
}

const selectEventMappingCols = `
	m.id::text, m.company_id, m.team_id, COALESCE(t.slug, ''), m.name,
	m.service_slug, m.event_name,
	m.rulebook_name, m.step_name,
	COALESCE(m.thread_ref_key, ''), m.thread_key_path, m.ref_mappings, m.context_mappings, m.status, m.enabled,
	m.created_by, m.updated_by, m.created_at, m.updated_at
`

func scanEventMapping(row pgx.Row) (domain.FusedEventMapping, error) {
	var m domain.FusedEventMapping
	var refsRaw, ctxRaw []byte
	err := row.Scan(
		&m.ID, &m.CompanyID, &m.TeamID, &m.TeamSlug, &m.Name,
		&m.ServiceSlug, &m.EventName,
		&m.RulebookName, &m.StepName,
		&m.ThreadRefKey, &m.ThreadKeyPath, &refsRaw, &ctxRaw, &m.Status, &m.Enabled,
		&m.CreatedBy, &m.UpdatedBy, &m.CreatedAt, &m.UpdatedAt,
	)
	if err != nil {
		return m, err
	}
	m.RefMappings = map[string]string{}
	m.ContextMappings = map[string]string{}
	if len(refsRaw) > 0 {
		_ = json.Unmarshal(refsRaw, &m.RefMappings)
	}
	if len(ctxRaw) > 0 {
		_ = json.Unmarshal(ctxRaw, &m.ContextMappings)
	}
	return m, nil
}

func (r *FusedRepository) ListEventMappings(ctx context.Context, companyID, teamID string) ([]domain.FusedEventMapping, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT `+selectEventMappingCols+`
		  FROM fused_event_mappings m
		  LEFT JOIN teams t ON t.id = m.team_id
		 WHERE m.company_id = $1 AND m.team_id = $2
		 ORDER BY m.created_at ASC, m.name ASC`, companyID, teamID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.FusedEventMapping{}
	for rows.Next() {
		m, err := scanEventMapping(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (r *FusedRepository) ListAllEventMappingsByCompany(ctx context.Context, companyID string) ([]domain.FusedEventMapping, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT `+selectEventMappingCols+`
		  FROM fused_event_mappings m
		  LEFT JOIN teams t ON t.id = m.team_id
		 WHERE m.company_id = $1
		 ORDER BY m.created_at ASC, m.name ASC`, companyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.FusedEventMapping{}
	for rows.Next() {
		m, err := scanEventMapping(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (r *FusedRepository) MatchEventMappings(ctx context.Context, companyID, teamID, serviceSlug, eventName string) ([]domain.FusedEventMapping, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT `+selectEventMappingCols+`
		  FROM fused_event_mappings m
		  LEFT JOIN teams t ON t.id = m.team_id
		 WHERE m.company_id = $1
		   AND m.team_id = $2
		   AND m.enabled = true
		   AND (m.service_slug = '*' OR LOWER(m.service_slug) = LOWER($3))
		   AND (m.event_name = '*' OR LOWER(m.event_name) = LOWER($4))
		 ORDER BY m.created_at ASC, m.name ASC`, companyID, teamID, serviceSlug, eventName)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.FusedEventMapping{}
	for rows.Next() {
		m, err := scanEventMapping(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (r *FusedRepository) SyncEventMappings(ctx context.Context, companyID, teamID, actorID string, mappings []domain.FusedEventMapping, replaceAll bool) ([]domain.FusedEventMapping, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	now := time.Now().UTC()
	names := make([]string, 0, len(mappings))
	for _, m := range mappings {
		names = append(names, m.Name)
		if err := upsertEventMappingTx(ctx, tx, companyID, teamID, actorID, now, m); err != nil {
			return nil, err
		}
	}

	if replaceAll {
		if err := pruneRemovedEventMappingsTx(ctx, tx, companyID, teamID, names); err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return r.ListEventMappings(ctx, companyID, teamID)
}

func upsertEventMappingTx(ctx context.Context, tx pgx.Tx, companyID, teamID, actorID string, now time.Time, m domain.FusedEventMapping) error {
	id := strings.TrimSpace(m.ID)
	refsJSON, _ := json.Marshal(nonNilStringMap(m.RefMappings))
	ctxJSON, _ := json.Marshal(nonNilStringMap(m.ContextMappings))
	status := strings.TrimSpace(m.Status)
	if status == "" {
		status = "success"
	}

	if id != "" {
		tag, err := tx.Exec(ctx, `
			UPDATE fused_event_mappings
			   SET name = $4,
			       service_slug = $5,
			       event_name = $6,
			       rulebook_name = $7,
			       step_name = $8,
			       thread_ref_key = $9,
			       thread_key_path = $10,
			       ref_mappings = $11::jsonb,
			       context_mappings = $12::jsonb,
			       status = $13,
			       enabled = $14,
			       updated_by = $15,
			       updated_at = $16
			 WHERE company_id = $1 AND team_id = $2 AND id::text = $3`,
			companyID, teamID, id, m.Name, m.ServiceSlug, m.EventName,
			m.RulebookName, m.StepName, m.ThreadRefKey, m.ThreadKeyPath,
			refsJSON, ctxJSON, status, m.Enabled, actorID, now,
		)
		if err != nil || tag.RowsAffected() > 0 {
			return err
		}
	}

	if id == "" {
		id = uuid.NewString()
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO fused_event_mappings (
			id, company_id, team_id, name, service_slug, event_name,
			rulebook_name, step_name,
			thread_ref_key, thread_key_path, ref_mappings, context_mappings,
			status, enabled, created_by, updated_by, created_at, updated_at
		) VALUES (
			$1::uuid, $2, $3, $4, $5, $6,
			$7, $8,
			$9, $10, $11::jsonb, $12::jsonb,
			$13, $14, $15, $15, $16, $16
		)
		ON CONFLICT (company_id, team_id, name) DO UPDATE SET
			service_slug = EXCLUDED.service_slug,
			event_name = EXCLUDED.event_name,
			rulebook_name = EXCLUDED.rulebook_name,
			step_name = EXCLUDED.step_name,
			thread_ref_key = EXCLUDED.thread_ref_key,
			thread_key_path = EXCLUDED.thread_key_path,
			ref_mappings = EXCLUDED.ref_mappings,
			context_mappings = EXCLUDED.context_mappings,
			status = EXCLUDED.status,
			enabled = EXCLUDED.enabled,
			updated_by = EXCLUDED.updated_by,
			updated_at = EXCLUDED.updated_at`,
		id, companyID, teamID, m.Name, m.ServiceSlug, m.EventName,
		m.RulebookName, m.StepName,
		m.ThreadRefKey, m.ThreadKeyPath, refsJSON, ctxJSON,
		status, m.Enabled, actorID, now,
	)
	return err
}

func pruneRemovedEventMappingsTx(ctx context.Context, tx pgx.Tx, companyID, teamID string, keepNames []string) error {
	if len(keepNames) == 0 {
		_, err := tx.Exec(ctx, `DELETE FROM fused_event_mappings WHERE company_id = $1 AND team_id = $2`, companyID, teamID)
		return err
	}
	_, err := tx.Exec(ctx, `DELETE FROM fused_event_mappings WHERE company_id = $1 AND team_id = $2 AND NOT (name = ANY($3))`, companyID, teamID, keepNames)
	return err
}

func (r *FusedRepository) DeleteEventMapping(ctx context.Context, companyID, teamID, mappingID string) error {
	mappingID = strings.TrimSpace(mappingID)
	if mappingID == "" {
		return domain.ErrFusedMappingNotFound
	}
	tag, err := r.pool.Exec(ctx, `
		DELETE FROM fused_event_mappings
		 WHERE company_id = $1
		   AND team_id = $2
		   AND (id::text = $3 OR name = $3)`,
		companyID, teamID, mappingID,
	)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrFusedMappingNotFound
	}
	return nil
}

func (r *FusedRepository) ClaimWebhookDelivery(ctx context.Context, delivery *domain.FusedWebhookDelivery) (bool, error) {
	id := delivery.ID
	if id == "" {
		id = uuid.NewString()
	}
	threadsJSON, _ := json.Marshal([]string{})
	tag, err := r.pool.Exec(ctx, `
		INSERT INTO fused_webhook_deliveries (
			id, company_id, team_id, delivery_id, service_slug, event_name, source, matched_mappings, thread_ids, received_at
		) VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, 0, $8::jsonb, NOW())
		ON CONFLICT (company_id, team_id, delivery_id) DO NOTHING`,
		id, delivery.CompanyID, delivery.TeamID, delivery.DeliveryID, delivery.ServiceSlug, delivery.EventName, delivery.Source, threadsJSON,
	)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

func (r *FusedRepository) FinalizeWebhookDelivery(ctx context.Context, companyID, teamID, deliveryID string, matched int, threadIDs []string) error {
	if threadIDs == nil {
		threadIDs = []string{}
	}
	threadsJSON, _ := json.Marshal(threadIDs)
	_, err := r.pool.Exec(ctx, `
		UPDATE fused_webhook_deliveries
		   SET matched_mappings = $4, thread_ids = $5::jsonb
		 WHERE company_id = $1 AND team_id = $2 AND delivery_id = $3`,
		companyID, teamID, deliveryID, matched, threadsJSON,
	)
	return err
}

func (r *FusedRepository) ReleaseWebhookDelivery(ctx context.Context, companyID, teamID, deliveryID string) error {
	_, err := r.pool.Exec(ctx, `
		DELETE FROM fused_webhook_deliveries
		 WHERE company_id = $1 AND team_id = $2 AND delivery_id = $3`,
		companyID, teamID, deliveryID,
	)
	return err
}

func (r *FusedRepository) FindActiveThreadByRef(ctx context.Context, companyID, teamID, rulebookName, refKey, refValue string) (string, error) {
	refKey = strings.TrimSpace(refKey)
	refValue = strings.TrimSpace(refValue)
	if companyID == "" || teamID == "" || refKey == "" || refValue == "" {
		return "", nil
	}
	var threadID string
	err := r.pool.QueryRow(ctx, `
		SELECT t.id
		  FROM thread_refs tr
		  JOIN threads t ON t.id = tr.thread_id
		 WHERE t.company_id = $1
		   AND tr.ref_key = $2
		   AND tr.ref_value = $3
		   AND COALESCE(t.status, `+domain.SQLThreadStatusActive+`) = `+domain.SQLThreadStatusActive+`
		   AND ($4 = '' OR t.rulebook_name = $4)
		   AND EXISTS (
		       SELECT 1 FROM thread_teams tt
		        WHERE tt.thread_id = t.id
		          AND tt.team_id = $5
		          AND tt.source NOT IN ('joined_observer', 'joined_external')
		   )
		 ORDER BY t.updated_at DESC, t.created_at DESC
		 LIMIT 1`,
		companyID, refKey, refValue, strings.TrimSpace(rulebookName), teamID,
	).Scan(&threadID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return threadID, nil
}

func (r *FusedRepository) FindActiveThreadSummaryByRef(ctx context.Context, companyID, teamID, refKey, refValue string) (string, string, string, error) {
	refKey = strings.TrimSpace(refKey)
	refValue = strings.TrimSpace(refValue)
	if companyID == "" || teamID == "" || refKey == "" || refValue == "" {
		return "", "", "", nil
	}
	var threadID, rulebookName, label string
	err := r.pool.QueryRow(ctx, `
		SELECT t.id, COALESCE(t.rulebook_name, ''), COALESCE(t.label, '')
		  FROM thread_refs tr
		  JOIN threads t ON t.id = tr.thread_id
		 WHERE t.company_id = $1
		   AND tr.ref_key = $2
		   AND tr.ref_value = $3
		   AND COALESCE(t.status, `+domain.SQLThreadStatusActive+`) = `+domain.SQLThreadStatusActive+`
		   AND EXISTS (
		       SELECT 1 FROM thread_teams tt
		        WHERE tt.thread_id = t.id
		          AND tt.team_id = $4
		          AND tt.source NOT IN ('joined_observer', 'joined_external')
		   )
		 ORDER BY t.updated_at DESC, t.created_at DESC
		 LIMIT 1`,
		companyID, refKey, refValue, teamID,
	).Scan(&threadID, &rulebookName, &label)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", "", nil
	}
	if err != nil {
		return "", "", "", err
	}
	return threadID, rulebookName, label, nil
}

func (r *FusedRepository) EnsureThreadTeam(ctx context.Context, threadID, teamID string) error {
	if strings.TrimSpace(threadID) == "" || strings.TrimSpace(teamID) == "" {
		return nil
	}
	_, err := r.pool.Exec(ctx, `
		INSERT INTO thread_teams (thread_id, team_id, source)
		VALUES ($1, $2, 'starter')
		ON CONFLICT (thread_id, team_id) DO UPDATE
		   SET source = EXCLUDED.source
		 WHERE thread_teams.source IN ('joined_observer', 'joined_external')`,
		threadID, teamID,
	)
	return err
}

func nonNilStringMap(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}
