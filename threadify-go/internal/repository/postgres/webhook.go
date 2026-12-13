package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/threadify/engine/internal/domain"
	"threadify-go/shared/teams"
)

type WebhookHandlerRepository struct {
	pool *pgxpool.Pool
}

func NewWebhookHandlerRepository(pool *pgxpool.Pool) *WebhookHandlerRepository {
	return &WebhookHandlerRepository{pool: pool}
}

var _ domain.WebhookHandlerStore = (*WebhookHandlerRepository)(nil)

func (r *WebhookHandlerRepository) ResolveTeam(ctx context.Context, companyID, teamRef string) (*domain.FusedTeamInfo, error) {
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

const selectWebhookHandlerCols = `
	wh.id::text, wh.company_id, wh.team_id, COALESCE(t.name, ''), COALESCE(t.slug, ''),
	wh.name, wh.description, wh.enabled, wh.latest_version, wh.live_version,
	COALESCE(active_v.events, latest_v.events, '[]'::jsonb),
	COALESCE(active_v.declared_steps, latest_v.declared_steps, '[]'::jsonb),
	wh.created_by, wh.updated_by, wh.created_at, wh.updated_at
`

const webhookHandlerJoins = `
	FROM webhook_handlers wh
	LEFT JOIN teams t ON t.id = wh.team_id
	LEFT JOIN webhook_handler_versions active_v ON active_v.handler_id = wh.id AND active_v.version = wh.live_version
	LEFT JOIN webhook_handler_versions latest_v ON latest_v.handler_id = wh.id AND latest_v.version = wh.latest_version
`

func scanWebhookHandler(row pgx.Row) (domain.WebhookHandler, error) {
	var h domain.WebhookHandler
	var eventsRaw, stepsRaw []byte
	err := row.Scan(
		&h.ID, &h.CompanyID, &h.TeamID, &h.TeamName, &h.TeamSlug,
		&h.Name, &h.Description, &h.Enabled, &h.LatestVersion, &h.LiveVersion,
		&eventsRaw, &stepsRaw,
		&h.CreatedBy, &h.UpdatedBy, &h.CreatedAt, &h.UpdatedAt,
	)
	if err != nil {
		return h, err
	}
	h.Events = decodeStringSlice(eventsRaw)
	h.DeclaredSteps = decodeStringSlice(stepsRaw)
	return h, nil
}

const selectWebhookVersionCols = `
	v.id::text, v.handler_id::text, wh.name, v.version, v.status,
	v.events, v.declared_steps, v.source_ts, v.compiled_js, v.content_hash,
	v.origin, v.git_commit, v.created_by, v.published_by, v.published_at, v.created_at
`

func scanWebhookVersion(row pgx.Row) (domain.WebhookHandlerVersion, error) {
	var v domain.WebhookHandlerVersion
	var eventsRaw, stepsRaw []byte
	err := row.Scan(
		&v.ID, &v.HandlerID, &v.HandlerName, &v.Version, &v.Status,
		&eventsRaw, &stepsRaw, &v.SourceTS, &v.CompiledJS, &v.ContentHash,
		&v.Origin, &v.GitCommit, &v.CreatedBy, &v.PublishedBy, &v.PublishedAt, &v.CreatedAt,
	)
	if err != nil {
		return v, err
	}
	v.Events = decodeStringSlice(eventsRaw)
	v.DeclaredSteps = decodeStringSlice(stepsRaw)
	return v, nil
}

func decodeStringSlice(raw []byte) []string {
	if len(raw) == 0 {
		return []string{}
	}
	var out []string
	if json.Unmarshal(raw, &out) != nil || out == nil {
		return []string{}
	}
	return out
}

func (r *WebhookHandlerRepository) ListByTeam(ctx context.Context, companyID, teamID string) ([]domain.WebhookHandler, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT `+selectWebhookHandlerCols+webhookHandlerJoins+`
		 WHERE wh.company_id = $1 AND wh.team_id = $2
		 ORDER BY wh.name ASC`, companyID, teamID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.WebhookHandler{}
	for rows.Next() {
		h, err := scanWebhookHandler(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

func (r *WebhookHandlerRepository) ListByCompany(ctx context.Context, companyID string) ([]domain.WebhookHandler, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT `+selectWebhookHandlerCols+webhookHandlerJoins+`
		 WHERE wh.company_id = $1
		 ORDER BY wh.name ASC`, companyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.WebhookHandler{}
	for rows.Next() {
		h, err := scanWebhookHandler(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

func (r *WebhookHandlerRepository) GetByName(ctx context.Context, companyID, name string) (*domain.WebhookHandler, error) {
	h, err := scanWebhookHandler(r.pool.QueryRow(ctx, `
		SELECT `+selectWebhookHandlerCols+webhookHandlerJoins+`
		 WHERE wh.company_id = $1 AND wh.name = $2`, companyID, strings.TrimSpace(name)))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrWebhookHandlerNotFound
	}
	if err != nil {
		return nil, err
	}
	return &h, nil
}

func (r *WebhookHandlerRepository) GetVersion(ctx context.Context, companyID, name string, version int, wantLive bool) (*domain.WebhookHandler, *domain.WebhookHandlerVersion, error) {
	h, err := r.GetByName(ctx, companyID, name)
	if err != nil {
		return nil, nil, err
	}
	targetVer := version
	if targetVer <= 0 {
		if wantLive {
			if h.LiveVersion == nil || *h.LiveVersion <= 0 {
				return h, nil, domain.ErrWebhookVersionNotFound
			}
			targetVer = *h.LiveVersion
		} else {
			targetVer = h.LatestVersion
		}
	}
	v, err := scanWebhookVersion(r.pool.QueryRow(ctx, `
		SELECT `+selectWebhookVersionCols+`
		  FROM webhook_handler_versions v
		  JOIN webhook_handlers wh ON wh.id = v.handler_id
		 WHERE wh.id = $1::uuid AND v.version = $2`, h.ID, targetVer))
	if errors.Is(err, pgx.ErrNoRows) {
		return h, nil, domain.ErrWebhookVersionNotFound
	}
	if err != nil {
		return h, nil, err
	}
	return h, &v, nil
}

func (r *WebhookHandlerRepository) ListVersions(ctx context.Context, companyID, name string) (*domain.WebhookHandler, []domain.WebhookHandlerVersion, error) {
	h, err := r.GetByName(ctx, companyID, name)
	if err != nil {
		return nil, nil, err
	}
	rows, err := r.pool.Query(ctx, `
		SELECT `+selectWebhookVersionCols+`
		  FROM webhook_handler_versions v
		  JOIN webhook_handlers wh ON wh.id = v.handler_id
		 WHERE wh.id = $1::uuid
		 ORDER BY v.version DESC`, h.ID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	out := []domain.WebhookHandlerVersion{}
	for rows.Next() {
		v, err := scanWebhookVersion(rows)
		if err != nil {
			return nil, nil, err
		}
		out = append(out, v)
	}
	return h, out, rows.Err()
}

func (r *WebhookHandlerRepository) SaveVersion(ctx context.Context, p domain.SaveWebhookVersionParams) (*domain.WebhookHandler, *domain.WebhookHandlerVersion, bool, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, nil, false, err
	}
	defer tx.Rollback(ctx)

	now := time.Now().UTC()
	handlerID, latestVer, liveVer, err := lockOrCreateWebhookHandlerTx(ctx, tx, p, now)
	if err != nil {
		return nil, nil, false, err
	}

	// Idempotent sync: if the latest version already has the exact same content_hash, avoid creating a duplicate version.
	synced, err := tryIdempotentWebhookSyncTx(ctx, tx, handlerID, latestVer, p, now)
	if err != nil {
		return nil, nil, false, err
	}
	if synced {
		if err := tx.Commit(ctx); err != nil {
			return nil, nil, false, err
		}
		h, v, gErr := r.GetVersion(ctx, p.CompanyID, p.Name, latestVer, false)
		return h, v, false, gErr
	}

	nextVer := latestVer + 1
	if err := saveNewWebhookVersionTx(ctx, tx, handlerID, nextVer, liveVer, p, now); err != nil {
		return nil, nil, false, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, nil, false, err
	}
	h, v, err := r.GetVersion(ctx, p.CompanyID, p.Name, nextVer, false)
	return h, v, true, err
}

func lockOrCreateWebhookHandlerTx(
	ctx context.Context,
	tx pgx.Tx,
	p domain.SaveWebhookVersionParams,
	now time.Time,
) (handlerID string, latestVer int, liveVer *int, err error) {
	var existingTeamID string
	err = tx.QueryRow(ctx, `
		SELECT id::text, team_id, latest_version, live_version
		  FROM webhook_handlers
		 WHERE company_id = $1 AND name = $2
		   FOR UPDATE`, p.CompanyID, p.Name).Scan(&handlerID, &existingTeamID, &latestVer, &liveVer)
	if errors.Is(err, pgx.ErrNoRows) {
		handlerID, err = insertWebhookHandlerTx(ctx, tx, p, now)
		return handlerID, 0, nil, err
	}
	if err != nil {
		return "", 0, nil, err
	}
	if p.CreateOnly {
		return "", 0, nil, domain.ErrWebhookHandlerAlreadyExists
	}
	if p.TeamID != "" && existingTeamID != "" && existingTeamID != p.TeamID {
		return "", 0, nil, fmt.Errorf("webhook handler %q belongs to another team", p.Name)
	}
	return handlerID, latestVer, liveVer, nil
}

func insertWebhookHandlerTx(ctx context.Context, tx pgx.Tx, p domain.SaveWebhookVersionParams, now time.Time) (string, error) {
	handlerID := uuid.NewString()
	if id, parseErr := uuid.Parse(p.CreationID); parseErr == nil {
		handlerID = id.String()
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO webhook_handlers (
			id, company_id, team_id, name, description, enabled,
			latest_version, live_version, created_by, updated_by, created_at, updated_at
		) VALUES ($1::uuid, $2, $3, $4, $5, true, 0, NULL, $6, $6, $7, $7)`,
		handlerID, p.CompanyID, p.TeamID, p.Name, p.Description, p.ActorID, now)
	if err != nil {
		var pgErr *pgconn.PgError
		if p.CreateOnly && errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return "", domain.ErrWebhookHandlerAlreadyExists
		}
		return "", err
	}
	return handlerID, nil
}

func tryIdempotentWebhookSyncTx(
	ctx context.Context,
	tx pgx.Tx,
	handlerID string,
	latestVer int,
	p domain.SaveWebhookVersionParams,
	now time.Time,
) (bool, error) {
	if latestVer <= 0 || p.ContentHash == "" {
		return false, nil
	}
	var latestHash, latestStatus string
	hErr := tx.QueryRow(ctx, `
		SELECT content_hash, status
		  FROM webhook_handler_versions
		 WHERE handler_id = $1::uuid AND version = $2`, handlerID, latestVer).Scan(&latestHash, &latestStatus)
	if hErr != nil || latestHash != p.ContentHash {
		return false, nil
	}
	if p.Publish && latestStatus != domain.WebhookVersionStatusLive {
		if _, err := promoteWebhookVersionTx(ctx, tx, handlerID, latestVer, p.ActorID, now); err != nil {
			return false, err
		}
	}
	return true, nil
}

func saveNewWebhookVersionTx(
	ctx context.Context,
	tx pgx.Tx,
	handlerID string,
	nextVer int,
	liveVer *int,
	p domain.SaveWebhookVersionParams,
	now time.Time,
) error {
	verStatus := domain.WebhookVersionStatusDraft
	var pubBy *string
	var pubAt *time.Time
	newLive := liveVer
	if p.Publish {
		verStatus = domain.WebhookVersionStatusLive
		actor := p.ActorID
		pubBy = &actor
		pubAt = &now
		newLive = &nextVer
		if _, err := tx.Exec(ctx, `
			UPDATE webhook_handler_versions
			   SET status = $2
			 WHERE handler_id = $1::uuid AND status = $3`,
			handlerID, domain.WebhookVersionStatusReplaced, domain.WebhookVersionStatusLive); err != nil {
			return err
		}
	}

	eventsJSON, _ := json.Marshal(nonNilStrings(p.Events))
	stepsJSON, _ := json.Marshal(nonNilStrings(p.DeclaredSteps))
	var gitCommit *string
	if gc := strings.TrimSpace(p.GitCommit); gc != "" {
		gitCommit = &gc
	}
	origin := strings.TrimSpace(p.Origin)
	if origin == "" {
		origin = "cli"
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO webhook_handler_versions (
			id, handler_id, version, status, events, declared_steps,
			source_ts, compiled_js, content_hash, origin, git_commit,
			created_by, published_by, published_at, created_at
		) VALUES (
			$1::uuid, $2::uuid, $3, $4, $5::jsonb, $6::jsonb,
			$7, $8, $9, $10, $11,
			$12, $13, $14, $15
		)`,
		uuid.NewString(), handlerID, nextVer, verStatus, eventsJSON, stepsJSON,
		p.SourceTS, p.CompiledJS, p.ContentHash, origin, gitCommit,
		p.ActorID, pubBy, pubAt, now); err != nil {
		return err
	}

	_, err := tx.Exec(ctx, `
		UPDATE webhook_handlers
		   SET description = $2,
		       latest_version = $3,
		       live_version = $4,
		       updated_by = $5,
		       updated_at = $6
		 WHERE id = $1::uuid`,
		handlerID, p.Description, nextVer, newLive, p.ActorID, now)
	return err
}

func promoteWebhookVersionTx(ctx context.Context, tx pgx.Tx, handlerID string, version int, actorID string, now time.Time) (int, error) {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM webhook_handler_versions WHERE handler_id = $1::uuid AND version = $2)`, handlerID, version).Scan(&exists); err != nil {
		return 0, err
	}
	if !exists {
		return 0, domain.ErrWebhookVersionNotFound
	}
	if _, err := tx.Exec(ctx, `
		UPDATE webhook_handler_versions
		   SET status = $2
		 WHERE handler_id = $1::uuid AND status = $3 AND version <> $4`,
		handlerID, domain.WebhookVersionStatusReplaced, domain.WebhookVersionStatusLive, version); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE webhook_handler_versions
		   SET status = $3, published_by = $4, published_at = $5
		 WHERE handler_id = $1::uuid AND version = $2`,
		handlerID, version, domain.WebhookVersionStatusLive, actorID, now); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE webhook_handlers
		   SET live_version = $2, updated_by = $3, updated_at = $4
		 WHERE id = $1::uuid`,
		handlerID, version, actorID, now); err != nil {
		return 0, err
	}
	return version, nil
}

func (r *WebhookHandlerRepository) TransitionVersionStatus(ctx context.Context, companyID, name string, version int, status, actorID string) (*domain.WebhookHandler, *domain.WebhookHandlerVersion, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback(ctx)

	var handlerID string
	var liveVer *int
	err = tx.QueryRow(ctx, `
		SELECT id::text, live_version
		  FROM webhook_handlers
		 WHERE company_id = $1 AND name = $2
		   FOR UPDATE`, companyID, strings.TrimSpace(name)).Scan(&handlerID, &liveVer)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, domain.ErrWebhookHandlerNotFound
	}
	if err != nil {
		return nil, nil, err
	}

	now := time.Now().UTC()
	switch status {
	case domain.WebhookVersionStatusLive:
		if _, err := promoteWebhookVersionTx(ctx, tx, handlerID, version, actorID, now); err != nil {
			return nil, nil, err
		}
	case domain.WebhookVersionStatusArchived:
		if err := archiveWebhookVersionTx(ctx, tx, handlerID, version, liveVer); err != nil {
			return nil, nil, err
		}
	default:
		return nil, nil, fmt.Errorf("unsupported target status %q", status)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, nil, err
	}
	return r.GetVersion(ctx, companyID, name, version, false)
}

func archiveWebhookVersionTx(ctx context.Context, tx pgx.Tx, handlerID string, version int, liveVer *int) error {
	if liveVer != nil && *liveVer == version {
		return errors.New("cannot archive the currently live webhook version")
	}
	tag, err := tx.Exec(ctx, `
		UPDATE webhook_handler_versions
		   SET status = $3
		 WHERE handler_id = $1::uuid AND version = $2`,
		handlerID, version, domain.WebhookVersionStatusArchived)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return domain.ErrWebhookVersionNotFound
	}
	return nil
}

func (r *WebhookHandlerRepository) SetEnabled(ctx context.Context, companyID, teamID, name string, enabled bool, actorID string) (*domain.WebhookHandler, error) {
	tag, err := r.pool.Exec(ctx, `
		UPDATE webhook_handlers
		   SET enabled = $4, updated_by = $5, updated_at = NOW()
		 WHERE company_id = $1 AND ($2 = '' OR team_id = $2) AND name = $3`,
		companyID, teamID, strings.TrimSpace(name), enabled, actorID)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, domain.ErrWebhookHandlerNotFound
	}
	return r.GetByName(ctx, companyID, name)
}

func (r *WebhookHandlerRepository) ListActiveLiveByTeam(ctx context.Context, companyID, teamID string) ([]domain.LiveWebhookRecord, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT `+selectWebhookHandlerCols+`, `+selectWebhookVersionCols+`
		  FROM webhook_handlers wh
		  JOIN webhook_handler_versions v ON v.handler_id = wh.id AND v.version = wh.live_version
		  LEFT JOIN teams t ON t.id = wh.team_id
		  LEFT JOIN webhook_handler_versions active_v ON active_v.handler_id = wh.id AND active_v.version = wh.live_version
		  LEFT JOIN webhook_handler_versions latest_v ON latest_v.handler_id = wh.id AND latest_v.version = wh.latest_version
		 WHERE wh.company_id = $1
		   AND wh.team_id = $2
		   AND wh.enabled = true
		   AND wh.live_version IS NOT NULL
		 ORDER BY wh.name ASC`, companyID, teamID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanLiveWebhookRows(rows)
}

func (r *WebhookHandlerRepository) ListAllActiveLive(ctx context.Context) ([]domain.LiveWebhookRecord, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT `+selectWebhookHandlerCols+`, `+selectWebhookVersionCols+`
		  FROM webhook_handlers wh
		  JOIN webhook_handler_versions v ON v.handler_id = wh.id AND v.version = wh.live_version
		  LEFT JOIN teams t ON t.id = wh.team_id
		  LEFT JOIN webhook_handler_versions active_v ON active_v.handler_id = wh.id AND active_v.version = wh.live_version
		  LEFT JOIN webhook_handler_versions latest_v ON latest_v.handler_id = wh.id AND latest_v.version = wh.latest_version
		 WHERE wh.enabled = true
		   AND wh.live_version IS NOT NULL
		 ORDER BY wh.company_id ASC, wh.team_id ASC, wh.name ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanLiveWebhookRows(rows)
}

func scanLiveWebhookRows(rows pgx.Rows) ([]domain.LiveWebhookRecord, error) {
	var out []domain.LiveWebhookRecord
	for rows.Next() {
		var h domain.WebhookHandler
		var v domain.WebhookHandlerVersion
		var hEvents, hSteps, vEvents, vSteps []byte
		err := rows.Scan(
			&h.ID, &h.CompanyID, &h.TeamID, &h.TeamName, &h.TeamSlug,
			&h.Name, &h.Description, &h.Enabled, &h.LatestVersion, &h.LiveVersion,
			&hEvents, &hSteps,
			&h.CreatedBy, &h.UpdatedBy, &h.CreatedAt, &h.UpdatedAt,
			&v.ID, &v.HandlerID, &v.HandlerName, &v.Version, &v.Status,
			&vEvents, &vSteps, &v.SourceTS, &v.CompiledJS, &v.ContentHash,
			&v.Origin, &v.GitCommit, &v.CreatedBy, &v.PublishedBy, &v.PublishedAt, &v.CreatedAt,
		)
		if err != nil {
			return nil, err
		}
		h.Events = decodeStringSlice(hEvents)
		h.DeclaredSteps = decodeStringSlice(hSteps)
		v.Events = decodeStringSlice(vEvents)
		v.DeclaredSteps = decodeStringSlice(vSteps)
		out = append(out, domain.LiveWebhookRecord{Handler: h, Version: v})
	}
	return out, rows.Err()
}

func nonNilStrings(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}
