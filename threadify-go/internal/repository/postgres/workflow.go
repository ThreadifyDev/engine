package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/threadify/engine/internal/domain"
	"threadify-go/shared/teams"
)

const workflowCols = `w.id, w.company_id, w.team_id, COALESCE(t.name, ''), COALESCE(t.slug, ''), w.name, w.description, w.latest_version, w.live_version, w.is_deleted, w.created_by, w.created_at, w.updated_at`
const workflowVersionCols = `id, workflow_id, version, status, source_ts, compiled_js, content_hash, origin, git_commit, declared_steps_json, created_by, published_by, published_at, created_at`

// WorkflowRepository implements domain.WorkflowStore against PostgreSQL.
type WorkflowRepository struct {
	pool *pgxpool.Pool
}

func NewWorkflowRepository(pool *pgxpool.Pool) *WorkflowRepository {
	return &WorkflowRepository{pool: pool}
}

func (r *WorkflowRepository) Pool() *pgxpool.Pool { return r.pool }

func (r *WorkflowRepository) ResolveTeam(ctx context.Context, companyID, idOrSlug string) (*teams.Team, error) {
	return teams.Get(ctx, r.pool, companyID, idOrSlug, true)
}

func scanWorkflow(row pgx.Row, wf *domain.Workflow) error {
	return row.Scan(
		&wf.ID, &wf.CompanyID, &wf.TeamID, &wf.TeamName, &wf.TeamSlug,
		&wf.Name, &wf.Description, &wf.LatestVersion, &wf.LiveVersion,
		&wf.IsDeleted, &wf.CreatedBy, &wf.CreatedAt, &wf.UpdatedAt,
	)
}

func scanWorkflowVersion(row pgx.Row, v *domain.WorkflowVersion) error {
	return row.Scan(
		&v.ID, &v.WorkflowID, &v.Version, &v.Status, &v.SourceTS, &v.CompiledJS,
		&v.ContentHash, &v.Origin, &v.GitCommit, &v.DeclaredStepsJSON,
		&v.CreatedBy, &v.PublishedBy, &v.PublishedAt, &v.CreatedAt,
	)
}

func (r *WorkflowRepository) CreateWithVersion(ctx context.Context, wf *domain.Workflow, ver *domain.WorkflowVersion) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin workflow create tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	team, err := teams.ResolveActiveOrDefault(ctx, tx, wf.CompanyID, wf.TeamID, true)
	if err != nil {
		return err
	}
	wf.TeamID = team.ID
	wf.TeamName = team.Name
	wf.TeamSlug = team.Slug

	_, err = tx.Exec(ctx, `
		INSERT INTO workflows (id, company_id, team_id, name, description, latest_version, live_version, is_deleted, created_by, created_at, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,false,$8,$9,$10)`,
		wf.ID, wf.CompanyID, wf.TeamID, wf.Name, wf.Description, wf.LatestVersion, wf.LiveVersion, wf.CreatedBy, wf.CreatedAt, wf.UpdatedAt,
	)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == pgerrcode.UniqueViolation {
			return domain.ErrWorkflowAlreadyExists
		}
		return fmt.Errorf("insert workflow: %w", err)
	}

	_, err = tx.Exec(ctx, `
		INSERT INTO workflow_versions (id, workflow_id, version, status, source_ts, compiled_js, content_hash, origin, git_commit, declared_steps_json, created_by, published_by, published_at, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10::jsonb,$11,$12,$13,$14)`,
		ver.ID, ver.WorkflowID, ver.Version, ver.Status, ver.SourceTS, ver.CompiledJS,
		ver.ContentHash, ver.Origin, ver.GitCommit, defaultJSONArray(ver.DeclaredStepsJSON),
		ver.CreatedBy, ver.PublishedBy, ver.PublishedAt, ver.CreatedAt,
	)
	if err != nil {
		return fmt.Errorf("insert workflow version: %w", err)
	}
	return tx.Commit(ctx)
}

func (r *WorkflowRepository) UpdateAndCreateVersion(
	ctx context.Context,
	wfID string,
	expectedLatest int,
	desc string,
	nextVer int,
	liveVer *int,
	ver *domain.WorkflowVersion,
	replacePrevLive bool,
) (*domain.Workflow, *domain.WorkflowVersion, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("begin workflow update tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	tag, err := tx.Exec(ctx, `
		UPDATE workflows
		SET description = $1,
		    latest_version = $2,
		    live_version = COALESCE($3, live_version),
		    updated_at = $4
		WHERE id = $5 AND latest_version = $6 AND is_deleted = false`,
		desc, nextVer, liveVer, ver.CreatedAt, wfID, expectedLatest,
	)
	if err != nil {
		return nil, nil, fmt.Errorf("update workflow: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return nil, nil, errors.New("concurrent update detected: version mismatch")
	}

	if replacePrevLive {
		_, err = tx.Exec(ctx, `
			UPDATE workflow_versions SET status = 'replaced'
			WHERE workflow_id = $1 AND status = 'live' AND version <> $2`,
			wfID, nextVer,
		)
		if err != nil {
			return nil, nil, fmt.Errorf("mark previous live version replaced: %w", err)
		}
	}

	_, err = tx.Exec(ctx, `
		INSERT INTO workflow_versions (id, workflow_id, version, status, source_ts, compiled_js, content_hash, origin, git_commit, declared_steps_json, created_by, published_by, published_at, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10::jsonb,$11,$12,$13,$14)`,
		ver.ID, ver.WorkflowID, ver.Version, ver.Status, ver.SourceTS, ver.CompiledJS,
		ver.ContentHash, ver.Origin, ver.GitCommit, defaultJSONArray(ver.DeclaredStepsJSON),
		ver.CreatedBy, ver.PublishedBy, ver.PublishedAt, ver.CreatedAt,
	)
	if err != nil {
		return nil, nil, fmt.Errorf("insert workflow version: %w", err)
	}

	var wf domain.Workflow
	if err := scanWorkflow(tx.QueryRow(ctx, `SELECT `+workflowCols+` FROM workflows w LEFT JOIN teams t ON t.id = w.team_id WHERE w.id = $1`, wfID), &wf); err != nil {
		return nil, nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, nil, err
	}
	return &wf, ver, nil
}

func (r *WorkflowRepository) SetVersionStatus(
	ctx context.Context,
	wfID string,
	version int,
	status string,
	publishedBy *string,
	publishedAt *time.Time,
	setLive bool,
	prevLive *int,
) (*domain.Workflow, *domain.WorkflowVersion, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("begin workflow status tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var ver domain.WorkflowVersion
	err = scanWorkflowVersion(tx.QueryRow(ctx, `
		UPDATE workflow_versions
		SET status = $3,
		    published_by = COALESCE($4, published_by),
		    published_at = COALESCE($5, published_at)
		WHERE workflow_id = $1 AND version = $2
		RETURNING `+workflowVersionCols,
		wfID, version, status, publishedBy, publishedAt,
	), &ver)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil, domain.ErrWorkflowNotFound
		}
		return nil, nil, fmt.Errorf("update workflow version status: %w", err)
	}

	if setLive {
		if _, err := tx.Exec(ctx, `
			UPDATE workflow_versions SET status = 'replaced'
			WHERE workflow_id = $1 AND status = 'live' AND version <> $2`,
			wfID, version,
		); err != nil {
			return nil, nil, fmt.Errorf("mark previous live replaced: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			UPDATE workflows SET live_version = $2, updated_at = NOW() WHERE id = $1`,
			wfID, version,
		); err != nil {
			return nil, nil, fmt.Errorf("update workflow live_version: %w", err)
		}
	}

	var wf domain.Workflow
	if err := scanWorkflow(tx.QueryRow(ctx, `SELECT `+workflowCols+` FROM workflows w LEFT JOIN teams t ON t.id = w.team_id WHERE w.id = $1`, wfID), &wf); err != nil {
		return nil, nil, err
	}
	_ = prevLive
	if err := tx.Commit(ctx); err != nil {
		return nil, nil, err
	}
	return &wf, &ver, nil
}

func (r *WorkflowRepository) GetByNameAndCompany(ctx context.Context, name, companyID string) (*domain.Workflow, error) {
	var wf domain.Workflow
	err := scanWorkflow(r.pool.QueryRow(ctx, `
		SELECT `+workflowCols+`
		FROM workflows w LEFT JOIN teams t ON t.id = w.team_id
		WHERE w.company_id = $1 AND w.name = $2 AND w.is_deleted = false`,
		companyID, name,
	), &wf)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrWorkflowNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get workflow: %w", err)
	}
	return &wf, nil
}

// GetDispatchBundleByNameAndCompany fetches a workflow, its live version (if any),
// and optionally the triggering thread's team memberships in a single SQL round-trip.
func (r *WorkflowRepository) GetDispatchBundleByNameAndCompany(
	ctx context.Context,
	name, companyID, threadID string,
) (*domain.Workflow, *domain.WorkflowVersion, []string, error) {
	var (
		wf          domain.Workflow
		vID         *string
		vWfID       *string
		vNum        *int
		vStatus     *string
		vSource     *string
		vCompiled   *string
		vHash       *string
		vOrigin     *string
		vGitCommit  *string
		vStepsJSON  []byte
		vCreatedBy  *string
		vPubBy      *string
		vPubAt      *time.Time
		vCreatedAt  *time.Time
		threadTeams []string
	)
	err := r.pool.QueryRow(ctx, `
		SELECT `+workflowCols+`,
		       wv.id, wv.workflow_id, wv.version, wv.status, wv.source_ts, wv.compiled_js,
		       wv.content_hash, wv.origin, wv.git_commit, wv.declared_steps_json,
		       wv.created_by, wv.published_by, wv.published_at, wv.created_at,
		       CASE WHEN $3::varchar = '' THEN ARRAY[]::varchar[]
		            ELSE COALESCE(ARRAY(SELECT tt.team_id FROM thread_teams tt WHERE tt.thread_id = $3), ARRAY[]::varchar[])
		       END
		FROM workflows w
		LEFT JOIN teams t ON t.id = w.team_id
		LEFT JOIN workflow_versions wv ON wv.workflow_id = w.id AND wv.version = w.live_version
		WHERE w.company_id = $1 AND w.name = $2 AND w.is_deleted = false`,
		companyID, name, threadID,
	).Scan(
		&wf.ID, &wf.CompanyID, &wf.TeamID, &wf.TeamName, &wf.TeamSlug,
		&wf.Name, &wf.Description, &wf.LatestVersion, &wf.LiveVersion,
		&wf.IsDeleted, &wf.CreatedBy, &wf.CreatedAt, &wf.UpdatedAt,
		&vID, &vWfID, &vNum, &vStatus, &vSource, &vCompiled,
		&vHash, &vOrigin, &vGitCommit, &vStepsJSON,
		&vCreatedBy, &vPubBy, &vPubAt, &vCreatedAt,
		&threadTeams,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, nil, domain.ErrWorkflowNotFound
	}
	if err != nil {
		return nil, nil, nil, fmt.Errorf("get workflow dispatch bundle: %w", err)
	}
	if vID == nil || vNum == nil {
		return &wf, nil, threadTeams, nil
	}
	ver := &domain.WorkflowVersion{
		ID:                *vID,
		WorkflowName:      wf.Name,
		Version:           *vNum,
		DeclaredStepsJSON: json.RawMessage(vStepsJSON),
		GitCommit:         vGitCommit,
		PublishedBy:       vPubBy,
		PublishedAt:       vPubAt,
	}
	if vWfID != nil {
		ver.WorkflowID = *vWfID
	}
	if vStatus != nil {
		ver.Status = *vStatus
	}
	if vSource != nil {
		ver.SourceTS = *vSource
	}
	if vCompiled != nil {
		ver.CompiledJS = *vCompiled
	}
	if vHash != nil {
		ver.ContentHash = *vHash
	}
	if vOrigin != nil {
		ver.Origin = *vOrigin
	}
	if vCreatedBy != nil {
		ver.CreatedBy = *vCreatedBy
	}
	if vCreatedAt != nil {
		ver.CreatedAt = *vCreatedAt
	}
	return &wf, ver, threadTeams, nil
}

func (r *WorkflowRepository) ListByCompany(ctx context.Context, companyID string) ([]*domain.Workflow, error) {
	args := []any{companyID}
	where := `w.company_id = $1 AND w.is_deleted = false`
	if clause, arg, ok := TeamScopeFromContext(ctx).ContractClause("w", 2); ok {
		where += " AND " + clause
		args = append(args, arg)
	}
	rows, err := r.pool.Query(ctx, `
		SELECT `+workflowCols+`
		FROM workflows w LEFT JOIN teams t ON t.id = w.team_id
		WHERE `+where+`
		ORDER BY w.name ASC`,
		args...,
	)
	if err != nil {
		return nil, fmt.Errorf("list workflows: %w", err)
	}
	defer rows.Close()

	var out []*domain.Workflow
	for rows.Next() {
		var wf domain.Workflow
		if err := scanWorkflow(rows, &wf); err != nil {
			return nil, err
		}
		out = append(out, &wf)
	}
	return out, rows.Err()
}

func (r *WorkflowRepository) GetVersion(ctx context.Context, wfID string, version int) (*domain.WorkflowVersion, error) {
	var v domain.WorkflowVersion
	err := scanWorkflowVersion(r.pool.QueryRow(ctx, `
		SELECT `+workflowVersionCols+`
		FROM workflow_versions WHERE workflow_id = $1 AND version = $2`,
		wfID, version,
	), &v)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrWorkflowNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get workflow version: %w", err)
	}
	return &v, nil
}

func (r *WorkflowRepository) GetLatestVersion(ctx context.Context, wfID string) (*domain.WorkflowVersion, error) {
	var v domain.WorkflowVersion
	err := scanWorkflowVersion(r.pool.QueryRow(ctx, `
		SELECT `+workflowVersionCols+`
		FROM workflow_versions WHERE workflow_id = $1 ORDER BY version DESC LIMIT 1`,
		wfID,
	), &v)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrWorkflowNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get latest workflow version: %w", err)
	}
	return &v, nil
}

func (r *WorkflowRepository) ListActiveVersions(ctx context.Context, companyID string, includeDrafts bool) ([]domain.LiveWorkflowRecord, error) {
	if !includeDrafts {
		args := []any{companyID}
		where := `w.company_id = $1 AND w.is_deleted = false AND w.live_version IS NOT NULL AND wv.status = 'live'`
		if clause, arg, ok := TeamScopeFromContext(ctx).ContractClause("w", 2); ok {
			where += " AND " + clause
			args = append(args, arg)
		}
		rows, err := r.pool.Query(ctx, `
			SELECT `+workflowCols+`,
			       wv.id, wv.workflow_id, wv.version, wv.status, wv.source_ts, wv.compiled_js,
			       wv.content_hash, wv.origin, wv.git_commit, wv.declared_steps_json,
			       wv.created_by, wv.published_by, wv.published_at, wv.created_at
			FROM workflows w
			LEFT JOIN teams t ON t.id = w.team_id
			JOIN workflow_versions wv ON wv.workflow_id = w.id AND wv.version = w.live_version
			WHERE `+where+`
			ORDER BY w.name ASC`, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		return scanLiveWorkflowRows(rows)
	}

	args := []any{companyID}
	where := `w.company_id = $1 AND w.is_deleted = false`
	if clause, arg, ok := TeamScopeFromContext(ctx).ContractClause("w", 2); ok {
		where += " AND " + clause
		args = append(args, arg)
	}
	rows, err := r.pool.Query(ctx, `
		SELECT `+workflowCols+`,
		       wv.id, wv.workflow_id, wv.version, wv.status, wv.source_ts, wv.compiled_js,
		       wv.content_hash, wv.origin, wv.git_commit, wv.declared_steps_json,
		       wv.created_by, wv.published_by, wv.published_at, wv.created_at
		FROM workflows w
		LEFT JOIN teams t ON t.id = w.team_id
		JOIN workflow_versions wv ON wv.workflow_id = w.id AND wv.version = w.latest_version
		WHERE `+where+` AND wv.status <> 'archived'
		ORDER BY w.name ASC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanLiveWorkflowRows(rows)
}

func scanLiveWorkflowRows(rows pgx.Rows) ([]domain.LiveWorkflowRecord, error) {
	var out []domain.LiveWorkflowRecord
	for rows.Next() {
		var rec domain.LiveWorkflowRecord
		if err := rows.Scan(
			&rec.Workflow.ID, &rec.Workflow.CompanyID, &rec.Workflow.TeamID, &rec.Workflow.TeamName, &rec.Workflow.TeamSlug,
			&rec.Workflow.Name, &rec.Workflow.Description, &rec.Workflow.LatestVersion, &rec.Workflow.LiveVersion,
			&rec.Workflow.IsDeleted, &rec.Workflow.CreatedBy, &rec.Workflow.CreatedAt, &rec.Workflow.UpdatedAt,
			&rec.Version.ID, &rec.Version.WorkflowID, &rec.Version.Version, &rec.Version.Status, &rec.Version.SourceTS, &rec.Version.CompiledJS,
			&rec.Version.ContentHash, &rec.Version.Origin, &rec.Version.GitCommit, &rec.Version.DeclaredStepsJSON,
			&rec.Version.CreatedBy, &rec.Version.PublishedBy, &rec.Version.PublishedAt, &rec.Version.CreatedAt,
		); err != nil {
			return nil, err
		}
		rec.Version.WorkflowName = rec.Workflow.Name
		out = append(out, rec)
	}
	return out, rows.Err()
}

// workflowRunCols is the column list scanned by scanWorkflowRun. workflow_id is
// NULL for skipped runs whose workflow doesn't exist.
const workflowRunCols = `id, company_id, team_id, COALESCE(workflow_id::text, ''), workflow_name, workflow_version,
	trigger_thread_id, target_thread_id, trigger_type, trigger_event_id,
	trigger_payload_json, trigger_context_json, causation_depth, status, attempt_count, error,
	next_attempt_at, lease_until, started_at, completed_at, created_at`

func scanWorkflowRun(row pgx.Row, run *domain.WorkflowRun) error {
	return row.Scan(
		&run.ID, &run.CompanyID, &run.TeamID, &run.WorkflowID, &run.WorkflowName, &run.WorkflowVersion,
		&run.TriggerThreadID, &run.TargetThreadID, &run.TriggerType, &run.TriggerEventID,
		&run.TriggerPayloadJSON, &run.TriggerContextJSON, &run.CausationDepth, &run.Status, &run.AttemptCount, &run.Error,
		&run.NextAttemptAt, &run.LeaseUntil, &run.StartedAt, &run.CompletedAt, &run.CreatedAt,
	)
}

// WorkflowRunInsertRow is the JSON shape of one run inserted by the step-commit
// CTE (jsonb_to_recordset) and by CreateRunIfAbsent.
type WorkflowRunInsertRow struct {
	ID                 string          `json:"id"`
	CompanyID          string          `json:"company_id"`
	TeamID             string          `json:"team_id"`
	WorkflowID         string          `json:"workflow_id"`
	WorkflowName       string          `json:"workflow_name"`
	WorkflowVersion    int             `json:"workflow_version"`
	TriggerThreadID    string          `json:"trigger_thread_id"`
	TargetThreadID     *string         `json:"target_thread_id,omitempty"`
	TriggerType        string          `json:"trigger_type"`
	TriggerEventID     string          `json:"trigger_event_id"`
	TriggerPayloadJSON json.RawMessage `json:"trigger_payload_json"`
	TriggerContextJSON json.RawMessage `json:"trigger_context_json"`
	CausationDepth     int             `json:"causation_depth"`
	Status             string          `json:"status"`
	Error              string          `json:"error"`
	CreatedAt          time.Time       `json:"created_at"`
}

// WorkflowRunInsertRows converts runs into the JSON array accepted by the
// step-commit CTE. It returns nil when there is nothing to insert.
func WorkflowRunInsertRows(runs []domain.WorkflowRun) ([]byte, error) {
	if len(runs) == 0 {
		return nil, nil
	}
	rows := make([]WorkflowRunInsertRow, 0, len(runs))
	for _, run := range runs {
		rows = append(rows, toWorkflowRunInsertRow(&run))
	}
	return json.Marshal(rows)
}

func toWorkflowRunInsertRow(run *domain.WorkflowRun) WorkflowRunInsertRow {
	payload := run.TriggerPayloadJSON
	if len(payload) == 0 {
		payload = json.RawMessage(`{}`)
	}
	trigCtx := run.TriggerContextJSON
	if len(trigCtx) == 0 {
		trigCtx = json.RawMessage(`{}`)
	}
	created := run.CreatedAt
	if created.IsZero() {
		created = time.Now().UTC()
	}
	status := run.Status
	if status == "" {
		status = domain.WorkflowRunStatusQueued
	}
	return WorkflowRunInsertRow{
		ID: run.ID, CompanyID: run.CompanyID, TeamID: run.TeamID, WorkflowID: run.WorkflowID,
		WorkflowName: run.WorkflowName, WorkflowVersion: run.WorkflowVersion,
		TriggerThreadID: run.TriggerThreadID, TargetThreadID: run.TargetThreadID,
		TriggerType: run.TriggerType, TriggerEventID: run.TriggerEventID,
		TriggerPayloadJSON: payload, TriggerContextJSON: trigCtx, CausationDepth: run.CausationDepth,
		Status: status, Error: run.Error, CreatedAt: created,
	}
}

// WorkflowRunRecordsetSQL selects WorkflowRunInsertRow values from a jsonb
// array parameter; shared by CreateRunIfAbsent and the step-commit CTE.
func WorkflowRunRecordsetSQL(param string) string {
	return `SELECT r.id::uuid, r.company_id, r.team_id, NULLIF(r.workflow_id, '')::uuid, r.workflow_name, r.workflow_version,
			r.trigger_thread_id, NULLIF(r.target_thread_id, ''), r.trigger_type, r.trigger_event_id,
			COALESCE(r.trigger_payload_json, '{}'::jsonb), COALESCE(r.trigger_context_json, '{}'::jsonb),
			r.causation_depth, r.status, 0, COALESCE(r.error, ''),
			CASE WHEN r.status = 'skipped' THEN r.created_at END,
			r.created_at
		FROM jsonb_to_recordset(` + param + `) AS r(
			id text, company_id varchar, team_id varchar, workflow_id text, workflow_name varchar,
			workflow_version int, trigger_thread_id varchar, target_thread_id varchar, trigger_type varchar, trigger_event_id varchar,
			trigger_payload_json jsonb, trigger_context_json jsonb, causation_depth int, status varchar,
			error text, created_at timestamptz)`
}

// WorkflowRunInsertColumns lists the workflow_runs columns written by WorkflowRunRecordsetSQL.
const WorkflowRunInsertColumns = `id, company_id, team_id, workflow_id, workflow_name, workflow_version,
			trigger_thread_id, target_thread_id, trigger_type, trigger_event_id,
			trigger_payload_json, trigger_context_json, causation_depth, status, attempt_count, error,
			completed_at, created_at`

func (r *WorkflowRepository) CreateRunIfAbsent(ctx context.Context, run *domain.WorkflowRun) (bool, error) {
	raw, err := json.Marshal([]WorkflowRunInsertRow{toWorkflowRunInsertRow(run)})
	if err != nil {
		return false, fmt.Errorf("encode workflow run: %w", err)
	}
	tag, err := r.pool.Exec(ctx, `
		INSERT INTO workflow_runs (`+WorkflowRunInsertColumns+`)
		`+WorkflowRunRecordsetSQL("$1::jsonb")+`
		ON CONFLICT (company_id, workflow_name, trigger_event_id) DO NOTHING`, string(raw))
	if err != nil {
		return false, fmt.Errorf("create workflow run: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

func (r *WorkflowRepository) MarkRunStarted(ctx context.Context, runID string) error {
	_, err := r.pool.Exec(ctx, `
		UPDATE workflow_runs
		SET status = 'running', attempt_count = attempt_count + 1, started_at = COALESCE(started_at, NOW())
		WHERE id = $1`, runID)
	return err
}

func (r *WorkflowRepository) SetRunTargetThread(ctx context.Context, runID, targetThreadID string) error {
	_, err := r.pool.Exec(ctx, `UPDATE workflow_runs SET target_thread_id = $2 WHERE id = $1`, runID, targetThreadID)
	return err
}

func (r *WorkflowRepository) MarkRunCompleted(ctx context.Context, runID, status, errMsg string) error {
	_, err := r.pool.Exec(ctx, `
		UPDATE workflow_runs
		SET status = $2, error = $3, completed_at = NOW(), lease_until = NULL, next_attempt_at = NULL
		WHERE id = $1`, runID, status, errMsg)
	return err
}

func (r *WorkflowRepository) GetRun(ctx context.Context, runID string) (*domain.WorkflowRun, error) {
	var run domain.WorkflowRun
	err := scanWorkflowRun(r.pool.QueryRow(ctx, `SELECT `+workflowRunCols+` FROM workflow_runs WHERE id = $1`, runID), &run)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrWorkflowRunNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get workflow run: %w", err)
	}
	return &run, nil
}

func scanClaimedWorkflowRun(row pgx.Row, run *domain.WorkflowRun) error {
	return row.Scan(
		&run.ID, &run.CompanyID, &run.TeamID, &run.WorkflowID, &run.WorkflowName, &run.WorkflowVersion,
		&run.TriggerThreadID, &run.TargetThreadID, &run.TriggerType, &run.TriggerEventID,
		&run.TriggerPayloadJSON, &run.TriggerContextJSON, &run.CausationDepth, &run.Status, &run.AttemptCount, &run.Error,
		&run.NextAttemptAt, &run.LeaseUntil, &run.StartedAt, &run.CompletedAt, &run.CreatedAt,
		&run.FirstStart,
	)
}

func (r *WorkflowRepository) ClaimRun(ctx context.Context, runID string, lease time.Duration) (*domain.WorkflowRun, error) {
	var run domain.WorkflowRun
	err := scanClaimedWorkflowRun(r.pool.QueryRow(ctx, `
		WITH prev AS (
			SELECT id, (started_at IS NULL) AS first_start
			FROM workflow_runs
			WHERE id = $1 AND status = 'queued' AND (next_attempt_at IS NULL OR next_attempt_at <= NOW())
			FOR UPDATE SKIP LOCKED
		)
		UPDATE workflow_runs w
		SET status = 'running', attempt_count = w.attempt_count + 1,
		    started_at = COALESCE(w.started_at, NOW()),
		    lease_until = NOW() + make_interval(secs => $2), next_attempt_at = NULL
		FROM prev
		WHERE w.id = prev.id
		RETURNING `+qualifyRunCols("w")+`, prev.first_start`, runID, lease.Seconds()), &run)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("claim workflow run: %w", err)
	}
	return &run, nil
}

func (r *WorkflowRepository) ClaimDueRuns(ctx context.Context, limit int, lease time.Duration) ([]domain.WorkflowRun, error) {
	if limit <= 0 {
		limit = 32
	}
	rows, err := r.pool.Query(ctx, `
		WITH due AS (
			SELECT id, (started_at IS NULL) AS first_start FROM workflow_runs
			WHERE (status = 'queued' AND (next_attempt_at IS NULL OR next_attempt_at <= NOW()))
			   OR (status = 'running' AND lease_until IS NOT NULL AND lease_until < NOW())
			ORDER BY COALESCE(next_attempt_at, created_at)
			LIMIT $1
			FOR UPDATE SKIP LOCKED
		)
		UPDATE workflow_runs w
		SET status = 'running', attempt_count = w.attempt_count + 1,
		    started_at = COALESCE(w.started_at, NOW()),
		    lease_until = NOW() + make_interval(secs => $2), next_attempt_at = NULL
		FROM due
		WHERE w.id = due.id
		RETURNING `+qualifyRunCols("w")+`, due.first_start`, limit, lease.Seconds())
	if err != nil {
		return nil, fmt.Errorf("claim due workflow runs: %w", err)
	}
	defer rows.Close()
	var out []domain.WorkflowRun
	for rows.Next() {
		var run domain.WorkflowRun
		if err := scanClaimedWorkflowRun(rows, &run); err != nil {
			return nil, err
		}
		out = append(out, run)
	}
	return out, rows.Err()
}

// qualifyRunCols prefixes workflowRunCols with a table alias for UPDATE ... FROM.
func qualifyRunCols(alias string) string {
	return fmt.Sprintf(`%[1]s.id, %[1]s.company_id, %[1]s.team_id, COALESCE(%[1]s.workflow_id::text, ''), %[1]s.workflow_name, %[1]s.workflow_version,
		%[1]s.trigger_thread_id, %[1]s.target_thread_id, %[1]s.trigger_type, %[1]s.trigger_event_id,
		%[1]s.trigger_payload_json, %[1]s.trigger_context_json, %[1]s.causation_depth, %[1]s.status, %[1]s.attempt_count, %[1]s.error,
		%[1]s.next_attempt_at, %[1]s.lease_until, %[1]s.started_at, %[1]s.completed_at, %[1]s.created_at`, alias)
}

func (r *WorkflowRepository) ScheduleRunRetry(ctx context.Context, runID, errMsg string, next time.Time) error {
	_, err := r.pool.Exec(ctx, `
		UPDATE workflow_runs
		SET status = 'queued', error = $2, next_attempt_at = $3, lease_until = NULL
		WHERE id = $1`, runID, errMsg, next.UTC())
	return err
}

func (r *WorkflowRepository) RequeueFailedRun(ctx context.Context, companyID, runID string) (*domain.WorkflowRun, error) {
	var run domain.WorkflowRun
	err := scanWorkflowRun(r.pool.QueryRow(ctx, `
		UPDATE workflow_runs
		SET status = 'queued', attempt_count = 0, next_attempt_at = NOW(), lease_until = NULL, completed_at = NULL
		WHERE id = $1 AND company_id = $2 AND status = 'failed' AND workflow_id IS NOT NULL
		RETURNING `+workflowRunCols, runID, companyID), &run)
	if errors.Is(err, pgx.ErrNoRows) {
		existing, getErr := r.GetRun(ctx, runID)
		if getErr != nil || existing == nil || existing.CompanyID != companyID {
			return nil, domain.ErrWorkflowRunNotFound
		}
		return nil, domain.ErrWorkflowRunNotFailed
	}
	if err != nil {
		return nil, fmt.Errorf("requeue workflow run: %w", err)
	}
	return &run, nil
}

func (r *WorkflowRepository) MaxCausationDepthForThread(ctx context.Context, threadID string) (int, bool, error) {
	var depth *int
	err := r.pool.QueryRow(ctx, `
		SELECT MAX(causation_depth) FROM workflow_runs WHERE target_thread_id = $1`, threadID).Scan(&depth)
	if err != nil {
		return 0, false, err
	}
	if depth == nil {
		return 0, false, nil
	}
	return *depth, true, nil
}

func (r *WorkflowRepository) DefaultTeamID(ctx context.Context) (string, error) {
	var id string
	err := r.pool.QueryRow(ctx, `SELECT id FROM teams WHERE is_default AND deleted_at IS NULL LIMIT 1`).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return id, err
}

func (r *WorkflowRepository) ListRuns(ctx context.Context, companyID string, filter domain.WorkflowRunFilter) ([]domain.WorkflowRun, error) {
	limit := filter.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}

	where := `company_id = $1`
	args := []any{companyID}
	idx := 2
	if clause, arg, ok := TeamScopeFromContext(ctx).ContractClause("", idx); ok {
		where += " AND " + clause
		args = append(args, arg)
		idx++
	}
	if strings.TrimSpace(filter.WorkflowName) != "" {
		where += fmt.Sprintf(" AND workflow_name = $%d", idx)
		args = append(args, strings.TrimSpace(filter.WorkflowName))
		idx++
	}
	if strings.TrimSpace(filter.ThreadID) != "" {
		where += fmt.Sprintf(" AND (trigger_thread_id = $%d OR target_thread_id = $%d)", idx, idx)
		args = append(args, strings.TrimSpace(filter.ThreadID))
		idx++
	}
	if strings.TrimSpace(filter.Status) != "" {
		where += fmt.Sprintf(" AND status = $%d", idx)
		args = append(args, strings.TrimSpace(filter.Status))
		idx++
	}
	args = append(args, limit)

	rows, err := r.pool.Query(ctx, fmt.Sprintf(`
		SELECT `+workflowRunCols+`
		FROM workflow_runs
		WHERE %s
		ORDER BY created_at DESC
		LIMIT $%d`, where, idx), args...)
	if err != nil {
		return nil, fmt.Errorf("list workflow runs: %w", err)
	}
	defer rows.Close()

	var runs []domain.WorkflowRun
	runIDs := make([]string, 0)
	byID := map[string]int{}
	for rows.Next() {
		var run domain.WorkflowRun
		if err := scanWorkflowRun(rows, &run); err != nil {
			return nil, err
		}
		byID[run.ID] = len(runs)
		runIDs = append(runIDs, run.ID)
		runs = append(runs, run)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(runIDs) == 0 {
		return []domain.WorkflowRun{}, nil
	}

	stepRows, err := r.pool.Query(ctx, `
		SELECT run_id, seq, step_name, idempotency_key, status, output_json, context_json, refs_json, error, created_at
		FROM workflow_run_steps
		WHERE run_id = ANY($1::uuid[])
		ORDER BY seq ASC`, runIDs)
	if err != nil {
		return nil, fmt.Errorf("list workflow run steps: %w", err)
	}
	defer stepRows.Close()
	for stepRows.Next() {
		var s domain.WorkflowRunStep
		if err := stepRows.Scan(&s.RunID, &s.Seq, &s.StepName, &s.IdempotencyKey, &s.Status, &s.OutputJSON, &s.ContextJSON, &s.RefsJSON, &s.Error, &s.CreatedAt); err != nil {
			return nil, err
		}
		if pos, ok := byID[s.RunID]; ok {
			runs[pos].Steps = append(runs[pos].Steps, s)
		}
	}
	return runs, stepRows.Err()
}

func (r *WorkflowRepository) GetRunStep(ctx context.Context, runID string, seq int) (*domain.WorkflowRunStep, error) {
	var s domain.WorkflowRunStep
	err := r.pool.QueryRow(ctx, `
		SELECT run_id, seq, step_name, idempotency_key, status, output_json, context_json, refs_json, error, created_at
		FROM workflow_run_steps WHERE run_id = $1 AND seq = $2`, runID, seq,
	).Scan(&s.RunID, &s.Seq, &s.StepName, &s.IdempotencyKey, &s.Status, &s.OutputJSON, &s.ContextJSON, &s.RefsJSON, &s.Error, &s.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &s, nil
}

func (r *WorkflowRepository) UpsertRunStep(ctx context.Context, step domain.WorkflowRunStep) error {
	_, err := r.pool.Exec(ctx, `
		INSERT INTO workflow_run_steps (run_id, seq, step_name, idempotency_key, status, output_json, context_json, refs_json, error, created_at)
		VALUES ($1,$2,$3,$4,$5,$6::jsonb,$7::jsonb,$8::jsonb,$9,$10)
		ON CONFLICT (run_id, seq) DO UPDATE SET
			status = EXCLUDED.status,
			output_json = EXCLUDED.output_json,
			context_json = EXCLUDED.context_json,
			refs_json = EXCLUDED.refs_json,
			error = EXCLUDED.error`,
		step.RunID, step.Seq, step.StepName, step.IdempotencyKey, step.Status,
		nullableJSON(step.OutputJSON), nullableJSON(step.ContextJSON), nullableJSON(step.RefsJSON),
		step.Error, step.CreatedAt,
	)
	return err
}

// LoadStepContextFromLedger checks the thread ledger (`thread_step_states` and
// `thread_activities`) by `(thread_id, step_name, idempotency_key)` for a
// succeeded step and returns its stored `context` JSON directly off the ledger.
func (r *WorkflowRepository) LoadStepContextFromLedger(ctx context.Context, threadID, stepName, idempotencyKey string) (bool, json.RawMessage, bool, error) {
	if r == nil || r.pool == nil || threadID == "" {
		return false, nil, false, nil
	}
	var rawCtx []byte
	err := r.pool.QueryRow(ctx, `
		SELECT latest_context
		FROM thread_step_states
		WHERE thread_id = $1 AND step_name = $2 AND idempotency_key = $3 AND status = 'success'
		LIMIT 1`,
		threadID, stepName, idempotencyKey,
	).Scan(&rawCtx)
	if err == nil && len(rawCtx) > 0 {
		return true, json.RawMessage(rawCtx), false, nil
	}

	var payloadCtx string
	var metaBytes []byte
	err = r.pool.QueryRow(ctx, `
		SELECT payload->>'context', metadata
		FROM thread_activities
		WHERE thread_id = $1
		  AND activity_type = 'step_recorded'
		  AND payload->>'step_name' = $2
		  AND payload->>'idempotency_key' = $3
		  AND status = 'success'
		ORDER BY recorded_at DESC
		LIMIT 1`,
		threadID, stepName, idempotencyKey,
	).Scan(&payloadCtx, &metaBytes)
	if err == nil && payloadCtx != "" {
		wrapped := false
		if len(metaBytes) > 0 {
			var meta struct {
				Workflow struct {
					WrappedResult bool `json:"wrappedResult"`
				} `json:"_workflow"`
			}
			if json.Unmarshal(metaBytes, &meta) == nil {
				wrapped = meta.Workflow.WrappedResult
			}
		}
		return true, json.RawMessage(payloadCtx), wrapped, nil
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, nil, false, err
	}
	return false, nil, false, nil
}

// CopyThreadTeams copies team memberships from parentThreadID onto childThreadID.
func (r *WorkflowRepository) CopyThreadTeams(ctx context.Context, childThreadID, parentThreadID, fallbackTeamID string) error {
	if r == nil || r.pool == nil {
		return nil
	}
	tag, err := r.pool.Exec(ctx, `
		INSERT INTO thread_teams (thread_id, team_id, source)
		SELECT $1, team_id, 'workflow'
		FROM thread_teams
		WHERE thread_id = $2
		ON CONFLICT DO NOTHING`, childThreadID, parentThreadID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 && fallbackTeamID != "" {
		_, err = r.pool.Exec(ctx, `
			INSERT INTO thread_teams (thread_id, team_id, source)
			VALUES ($1, $2, 'workflow')
			ON CONFLICT DO NOTHING`, childThreadID, fallbackTeamID)
		return err
	}
	return nil
}

// ThreadTeamIDs returns the team IDs associated with threadID in thread_teams.
func (r *WorkflowRepository) ThreadTeamIDs(ctx context.Context, threadID string) ([]string, error) {
	if r == nil || r.pool == nil || threadID == "" {
		return nil, nil
	}
	rows, err := r.pool.Query(ctx, `SELECT team_id FROM thread_teams WHERE thread_id = $1`, threadID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func defaultJSONArray(raw json.RawMessage) string {
	if len(raw) == 0 {
		return "[]"
	}
	return string(raw)
}

func nullableJSON(raw json.RawMessage) any {
	if len(raw) == 0 {
		return nil
	}
	return string(raw)
}
