package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"threadify-go/shared/teams"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/threadify/engine/internal/domain"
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
	conn, err := r.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire workflow create conn: %w", err)
	}
	defer func() {
		if conn.Conn().PgConn().TxStatus() != 'I' {
			rbCtx, rbCancel := context.WithTimeout(context.Background(), 3*time.Second)
			_, _ = conn.Exec(rbCtx, "ROLLBACK")
			rbCancel()
		}
		conn.Release()
	}()

	// Pipeline BEGIN + team resolution & workflow insert + workflow_version insert + COMMIT in 1 round-trip.
	batch := &pgx.Batch{}
	batch.Queue("BEGIN")
	batch.Queue(`
		WITH chosen_team AS (
			SELECT id, name, slug, deleted_at
			  FROM teams
			 WHERE company_id = $2
			   AND (
			       ($3::varchar <> '' AND id = $3)
			       OR ($3::varchar = '' AND is_default = true AND deleted_at IS NULL)
			   )
			 LIMIT 1
		),
		ins_wf AS (
			INSERT INTO workflows (id, company_id, team_id, name, description, latest_version, live_version, is_deleted, created_by, created_at, updated_at)
			SELECT $1::uuid, $2, ct.id, $4, $5, $6, $7, false, $8, $9, $10
			  FROM chosen_team ct
			 WHERE ct.deleted_at IS NULL
			RETURNING team_id
		)
		SELECT
			EXISTS (SELECT 1 FROM chosen_team),
			COALESCE((SELECT deleted_at IS NOT NULL FROM chosen_team), false),
			COALESCE((SELECT id FROM chosen_team), ''),
			COALESCE((SELECT name FROM chosen_team), ''),
			COALESCE((SELECT slug FROM chosen_team), '')`,
		wf.ID, wf.CompanyID, wf.TeamID, wf.Name, wf.Description, wf.LatestVersion, wf.LiveVersion, wf.CreatedBy, wf.CreatedAt, wf.UpdatedAt,
	)
	batch.Queue(`
		INSERT INTO workflow_versions (id, workflow_id, version, status, source_ts, compiled_js, content_hash, origin, git_commit, declared_steps_json, created_by, published_by, published_at, created_at)
		SELECT $1::uuid, $2::uuid, $3, $4, $5, $6, $7, $8, $9, $10::jsonb, $11, $12, $13, $14
		 WHERE EXISTS (SELECT 1 FROM workflows WHERE id = $2::uuid)`,
		ver.ID, ver.WorkflowID, ver.Version, ver.Status, ver.SourceTS, ver.CompiledJS,
		ver.ContentHash, ver.Origin, ver.GitCommit, defaultJSONArray(ver.DeclaredStepsJSON),
		ver.CreatedBy, ver.PublishedBy, ver.PublishedAt, ver.CreatedAt,
	)
	batch.Queue("COMMIT")

	br := conn.SendBatch(ctx, batch)
	_, errBegin := br.Exec()
	var (
		teamFound   bool
		teamDeleted bool
		teamID      string
		teamName    string
		teamSlug    string
	)
	errWF := br.QueryRow().Scan(&teamFound, &teamDeleted, &teamID, &teamName, &teamSlug)
	_, errVer := br.Exec()
	_, errCommit := br.Exec()
	errClose := br.Close()

	if errBegin != nil {
		return fmt.Errorf("begin workflow create tx: %w", errBegin)
	}
	if errWF != nil {
		var pgErr *pgconn.PgError
		if errors.As(errWF, &pgErr) && pgErr.Code == pgerrcode.UniqueViolation {
			return domain.ErrWorkflowAlreadyExists
		}
		return fmt.Errorf("insert workflow: %w", errWF)
	}
	if !teamFound {
		return teams.ErrNotFound
	}
	if teamDeleted {
		return teams.ErrTeamDeleted
	}
	if errVer != nil {
		return fmt.Errorf("insert workflow version: %w", errVer)
	}
	if errCommit != nil {
		return errCommit
	}
	if errClose != nil {
		return errClose
	}
	wf.TeamID = teamID
	wf.TeamName = teamName
	wf.TeamSlug = teamSlug
	return nil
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
	var wf domain.Workflow
	err := scanWorkflow(r.pool.QueryRow(ctx, `
		WITH upd_wf AS (
			UPDATE workflows
			SET description = $1,
			    latest_version = $2,
			    live_version = COALESCE($3, live_version),
			    updated_at = $4
			WHERE id = $5::uuid AND latest_version = $6 AND is_deleted = false
			RETURNING id, company_id, team_id, name, description, latest_version, live_version, is_deleted, created_by, created_at, updated_at
		),
		rep_live AS (
			UPDATE workflow_versions
			SET status = 'replaced'
			WHERE $18::boolean
			  AND EXISTS (SELECT 1 FROM upd_wf)
			  AND workflow_id = $5::uuid
			  AND status = 'live'
			  AND version <> $2
		),
		ins_ver AS (
			INSERT INTO workflow_versions (
				id, workflow_id, version, status, source_ts, compiled_js, content_hash,
				origin, git_commit, declared_steps_json, created_by, published_by, published_at, created_at
			)
			SELECT $7::uuid, $5::uuid, $8, $9, $10, $11, $12, $13, $14, $15::jsonb, $16, $17, $19, $4
			FROM upd_wf
		)
		SELECT `+workflowCols+`
		FROM upd_wf w
		LEFT JOIN teams t ON t.id = w.team_id`,
		desc, nextVer, liveVer, ver.CreatedAt, wfID, expectedLatest,
		ver.ID, ver.Version, ver.Status, ver.SourceTS, ver.CompiledJS, ver.ContentHash,
		ver.Origin, ver.GitCommit, defaultJSONArray(ver.DeclaredStepsJSON), ver.CreatedBy, ver.PublishedBy,
		replacePrevLive, ver.PublishedAt,
	), &wf)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, errors.New("concurrent update detected: version mismatch")
	}
	if err != nil {
		return nil, nil, fmt.Errorf("update workflow and create version: %w", err)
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
	_ = prevLive
	var wf domain.Workflow
	var ver domain.WorkflowVersion

	err := r.pool.QueryRow(ctx, `
		WITH upd_ver AS (
			UPDATE workflow_versions
			SET status = $3,
			    published_by = COALESCE($4, published_by),
			    published_at = COALESCE($5, published_at)
			WHERE workflow_id = $1::uuid AND version = $2
			RETURNING `+workflowVersionCols+`
		),
		rep_live AS (
			UPDATE workflow_versions
			SET status = 'replaced'
			WHERE $6::boolean
			  AND EXISTS (SELECT 1 FROM upd_ver)
			  AND workflow_id = $1::uuid
			  AND status = 'live'
			  AND version <> $2
		),
		upd_wf AS (
			UPDATE workflows
			SET live_version = $2, updated_at = NOW()
			WHERE $6::boolean
			  AND EXISTS (SELECT 1 FROM upd_ver)
			  AND id = $1::uuid
			RETURNING id, company_id, team_id, name, description, latest_version, live_version, is_deleted, created_by, created_at, updated_at
		),
		cur_wf AS (
			SELECT id, company_id, team_id, name, description, latest_version, live_version, is_deleted, created_by, created_at, updated_at
			FROM upd_wf
			UNION ALL
			SELECT id, company_id, team_id, name, description, latest_version, live_version, is_deleted, created_by, created_at, updated_at
			FROM workflows
			WHERE NOT $6::boolean
			  AND EXISTS (SELECT 1 FROM upd_ver)
			  AND id = $1::uuid
		)
		SELECT `+workflowCols+`,
		       uv.id, uv.workflow_id, uv.version, uv.status, uv.source_ts, uv.compiled_js,
		       uv.content_hash, uv.origin, uv.git_commit, uv.declared_steps_json,
		       uv.created_by, uv.published_by, uv.published_at, uv.created_at
		FROM cur_wf w
		JOIN upd_ver uv ON true
		LEFT JOIN teams t ON t.id = w.team_id`,
		wfID, version, status, publishedBy, publishedAt, setLive,
	).Scan(
		&wf.ID, &wf.CompanyID, &wf.TeamID, &wf.TeamName, &wf.TeamSlug,
		&wf.Name, &wf.Description, &wf.LatestVersion, &wf.LiveVersion,
		&wf.IsDeleted, &wf.CreatedBy, &wf.CreatedAt, &wf.UpdatedAt,
		&ver.ID, &ver.WorkflowID, &ver.Version, &ver.Status, &ver.SourceTS, &ver.CompiledJS,
		&ver.ContentHash, &ver.Origin, &ver.GitCommit, &ver.DeclaredStepsJSON,
		&ver.CreatedBy, &ver.PublishedBy, &ver.PublishedAt, &ver.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, domain.ErrWorkflowNotFound
	}
	if err != nil {
		return nil, nil, fmt.Errorf("update workflow version status: %w", err)
	}
	ver.WorkflowName = wf.Name
	return &wf, &ver, nil
}

// GetWorkflowAndVersionByName loads a workflow (with owning team) and its requested version
// (version > 0 for explicit, version == -1 for latest, version == 0 for live) in 1 SQL JOIN round-trip.
// If the workflow exists but the requested version does not, (&wf, nil, ErrWorkflowNotFound) is returned.
func (r *WorkflowRepository) GetWorkflowAndVersionByName(ctx context.Context, name, companyID string, version int) (*domain.Workflow, *domain.WorkflowVersion, error) {
	var (
		wf         domain.Workflow
		vID        *string
		vWfID      *string
		vNum       *int
		vStatus    *string
		vSource    *string
		vCompiled  *string
		vHash      *string
		vOrigin    *string
		vGitCommit *string
		vStepsJSON []byte
		vCreatedBy *string
		vPubBy     *string
		vPubAt     *time.Time
		vCreatedAt *time.Time
	)
	err := r.pool.QueryRow(ctx, `
		SELECT `+workflowCols+`,
		       wv.id::text, wv.workflow_id::text, wv.version, wv.status, wv.source_ts, wv.compiled_js,
		       wv.content_hash, wv.origin, wv.git_commit, wv.declared_steps_json,
		       wv.created_by, wv.published_by, wv.published_at, wv.created_at
		FROM workflows w
		LEFT JOIN teams t ON t.id = w.team_id
		LEFT JOIN workflow_versions wv
			ON wv.workflow_id = w.id
			AND wv.version = CASE
				WHEN $3 > 0 THEN $3
				WHEN $3 = -1 THEN w.latest_version
				ELSE w.live_version
			END
		WHERE w.company_id = $1 AND w.name = $2 AND w.is_deleted = false`,
		companyID, name, version,
	).Scan(
		&wf.ID, &wf.CompanyID, &wf.TeamID, &wf.TeamName, &wf.TeamSlug,
		&wf.Name, &wf.Description, &wf.LatestVersion, &wf.LiveVersion,
		&wf.IsDeleted, &wf.CreatedBy, &wf.CreatedAt, &wf.UpdatedAt,
		&vID, &vWfID, &vNum, &vStatus, &vSource, &vCompiled,
		&vHash, &vOrigin, &vGitCommit, &vStepsJSON,
		&vCreatedBy, &vPubBy, &vPubAt, &vCreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, domain.ErrWorkflowNotFound
	}
	if err != nil {
		return nil, nil, fmt.Errorf("get workflow and version: %w", err)
	}
	if vID == nil || vNum == nil {
		return &wf, nil, domain.ErrWorkflowNotFound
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
	return &wf, ver, nil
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

func (r *WorkflowRepository) ListWorkflowsByCompany(ctx context.Context, companyID string, opts domain.WorkflowListOptions) ([]*domain.Workflow, int, error) {
	args := []any{companyID}
	where := `w.company_id = $1 AND w.is_deleted = false`
	if clause, arg, ok := TeamScopeFromContext(ctx).ContractClause("w", 2); ok {
		where += " AND " + clause
		args = append(args, arg)
	}
	if q := strings.TrimSpace(opts.Search); q != "" {
		idx := len(args) + 1
		where += fmt.Sprintf(" AND (w.name ILIKE $%d OR COALESCE(w.description, '') ILIKE $%d)", idx, idx)
		args = append(args, "%"+q+"%")
	}

	query := `
		SELECT ` + workflowCols + `, COUNT(*) OVER() AS total_count
		FROM workflows w LEFT JOIN teams t ON t.id = w.team_id
		WHERE ` + where + `
		ORDER BY w.name ASC`
	listArgs := append([]any{}, args...)
	if opts.Limit > 0 {
		query += fmt.Sprintf(" LIMIT $%d", len(listArgs)+1)
		listArgs = append(listArgs, opts.Limit)
	}
	if opts.Offset > 0 {
		query += fmt.Sprintf(" OFFSET $%d", len(listArgs)+1)
		listArgs = append(listArgs, opts.Offset)
	}

	rows, err := r.pool.Query(ctx, query, listArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("list workflows: %w", err)
	}
	defer rows.Close()

	var out []*domain.Workflow
	var total int
	for rows.Next() {
		var wf domain.Workflow
		if err := rows.Scan(
			&wf.ID, &wf.CompanyID, &wf.TeamID, &wf.TeamName, &wf.TeamSlug,
			&wf.Name, &wf.Description, &wf.LatestVersion, &wf.LiveVersion,
			&wf.IsDeleted, &wf.CreatedBy, &wf.CreatedAt, &wf.UpdatedAt, &total,
		); err != nil {
			return nil, 0, err
		}
		out = append(out, &wf)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	if len(out) == 0 && opts.Offset > 0 {
		if err := r.pool.QueryRow(ctx, `SELECT COUNT(*) FROM workflows w WHERE `+where, args...).Scan(&total); err != nil {
			return nil, 0, fmt.Errorf("count workflows: %w", err)
		}
	}
	return out, total, nil
}

func (r *WorkflowRepository) GetByNamesAndCompany(ctx context.Context, companyID string, names []string) (map[string]*domain.Workflow, error) {
	res := make(map[string]*domain.Workflow, len(names))
	if len(names) == 0 {
		return res, nil
	}
	args := []any{companyID, names}
	where := `w.company_id = $1 AND w.name = ANY($2) AND w.is_deleted = false`
	if clause, arg, ok := TeamScopeFromContext(ctx).ContractClause("w", 3); ok {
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
		return nil, fmt.Errorf("get workflows by names: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var wf domain.Workflow
		if err := scanWorkflow(rows, &wf); err != nil {
			return nil, err
		}
		res[wf.Name] = &wf
	}
	return res, rows.Err()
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

// CreateRunsIfAbsentBatch inserts multiple workflow runs in a single jsonb_to_recordset query,
// returning the set of newly created run IDs.
func (r *WorkflowRepository) CreateRunsIfAbsentBatch(ctx context.Context, runs []domain.WorkflowRun) (map[string]bool, error) {
	created := make(map[string]bool, len(runs))
	if len(runs) == 0 {
		return created, nil
	}
	raw, err := WorkflowRunInsertRows(runs)
	if err != nil {
		return nil, fmt.Errorf("encode workflow runs batch: %w", err)
	}
	rows, err := r.pool.Query(ctx, `
		INSERT INTO workflow_runs (`+WorkflowRunInsertColumns+`)
		`+WorkflowRunRecordsetSQL("$1::jsonb")+`
		ON CONFLICT (company_id, workflow_name, trigger_event_id) DO NOTHING
		RETURNING id::text`,
		string(raw),
	)
	if err != nil {
		return nil, fmt.Errorf("create workflow runs batch: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		created[id] = true
	}
	return created, rows.Err()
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

// qualifyRunCols prefixes workflowRunCols with a table alias for UPDATE ... FROM,
// splitting only on top-level commas so function arguments like COALESCE(col, '') stay intact.
func qualifyRunCols(alias string) string {
	var cols []string
	depth := 0
	start := 0
	for i := 0; i < len(workflowRunCols); i++ {
		switch workflowRunCols[i] {
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				cols = append(cols, workflowRunCols[start:i])
				start = i + 1
			}
		}
	}
	cols = append(cols, workflowRunCols[start:])
	for i, c := range cols {
		c = strings.TrimSpace(c)
		if strings.HasPrefix(c, "COALESCE(") {
			c = strings.Replace(c, "COALESCE(", "COALESCE("+alias+".", 1)
		} else {
			c = alias + "." + c
		}
		cols[i] = c
	}
	return strings.Join(cols, ", ")
}

func (r *WorkflowRepository) ScheduleRunRetry(ctx context.Context, runID, errMsg string, next time.Time) error {
	_, err := r.pool.Exec(ctx, `
		UPDATE workflow_runs
		SET status = 'queued', error = $2, next_attempt_at = $3, lease_until = NULL
		WHERE id = $1`, runID, errMsg, next.UTC())
	return err
}

// RequeueFailedRunScoped validates company + TeamScope visibility and requeues a failed workflow run
// in a single atomic SQL CTE round-trip (returning priorStatus on 409 non-failed runs).
func (r *WorkflowRepository) RequeueFailedRunScoped(ctx context.Context, companyID, runID string) (*domain.WorkflowRun, string, error) {
	scope := TeamScopeFromContext(ctx)
	teamIDs := scope.TeamIDs
	if teamIDs == nil {
		teamIDs = []string{}
	}
	var (
		visible     bool
		priorStatus string
		requeued    bool
		runRaw      []byte
	)
	err := r.pool.QueryRow(ctx, `
		WITH cur AS (
			SELECT id, status, workflow_id
			FROM workflow_runs
			WHERE id = $1::uuid
			  AND company_id = $2
			  AND ($3::boolean OR COALESCE(team_id, '') = ANY($4::text[]))
		),
		upd AS (
			UPDATE workflow_runs w
			SET status = 'queued', attempt_count = 0, next_attempt_at = NOW(), lease_until = NULL, completed_at = NULL
			FROM cur
			WHERE w.id = cur.id
			  AND cur.status = 'failed'
			  AND cur.workflow_id IS NOT NULL
			RETURNING
				w.id::text AS id, w.company_id, w.team_id, COALESCE(w.workflow_id::text, '') AS workflow_id,
				w.workflow_name, w.workflow_version, w.trigger_thread_id, w.target_thread_id,
				w.trigger_type, w.trigger_event_id, w.trigger_payload_json, w.trigger_context_json,
				w.causation_depth, w.status, w.attempt_count, w.error,
				(w.next_attempt_at AT TIME ZONE 'UTC') AS next_attempt_at,
				(w.lease_until AT TIME ZONE 'UTC') AS lease_until,
				(w.started_at AT TIME ZONE 'UTC') AS started_at,
				(w.completed_at AT TIME ZONE 'UTC') AS completed_at,
				(w.created_at AT TIME ZONE 'UTC') AS created_at
		)
		SELECT
			EXISTS (SELECT 1 FROM cur),
			COALESCE((SELECT status FROM cur), ''),
			EXISTS (SELECT 1 FROM upd),
			(SELECT to_jsonb(upd.*) FROM upd)`,
		runID, companyID, scope.All, teamIDs,
	).Scan(&visible, &priorStatus, &requeued, &runRaw)
	if err != nil {
		return nil, "", fmt.Errorf("requeue workflow run scoped: %w", err)
	}
	if !visible {
		return nil, "", domain.ErrWorkflowRunNotFound
	}
	if !requeued {
		return nil, priorStatus, domain.ErrWorkflowRunNotFailed
	}
	var decoded struct {
		ID                 string          `json:"id"`
		CompanyID          string          `json:"company_id"`
		TeamID             string          `json:"team_id"`
		WorkflowID         string          `json:"workflow_id"`
		WorkflowName       string          `json:"workflow_name"`
		WorkflowVersion    int             `json:"workflow_version"`
		TriggerThreadID    string          `json:"trigger_thread_id"`
		TargetThreadID     *string         `json:"target_thread_id"`
		TriggerType        string          `json:"trigger_type"`
		TriggerEventID     string          `json:"trigger_event_id"`
		TriggerPayloadJSON json.RawMessage `json:"trigger_payload_json"`
		TriggerContextJSON json.RawMessage `json:"trigger_context_json"`
		CausationDepth     int             `json:"causation_depth"`
		Status             string          `json:"status"`
		AttemptCount       int             `json:"attempt_count"`
		Error              string          `json:"error"`
		NextAttemptAt      *time.Time      `json:"next_attempt_at"`
		LeaseUntil         *time.Time      `json:"lease_until"`
		StartedAt          *time.Time      `json:"started_at"`
		CompletedAt        *time.Time      `json:"completed_at"`
		CreatedAt          time.Time       `json:"created_at"`
	}
	if err := json.Unmarshal(runRaw, &decoded); err != nil {
		return nil, "", fmt.Errorf("decode requeued workflow run: %w", err)
	}
	return &domain.WorkflowRun{
		ID:                 decoded.ID,
		CompanyID:          decoded.CompanyID,
		TeamID:             decoded.TeamID,
		WorkflowID:         decoded.WorkflowID,
		WorkflowName:       decoded.WorkflowName,
		WorkflowVersion:    decoded.WorkflowVersion,
		TriggerThreadID:    decoded.TriggerThreadID,
		TargetThreadID:     decoded.TargetThreadID,
		TriggerType:        decoded.TriggerType,
		TriggerEventID:     decoded.TriggerEventID,
		TriggerPayloadJSON: decoded.TriggerPayloadJSON,
		TriggerContextJSON: decoded.TriggerContextJSON,
		CausationDepth:     decoded.CausationDepth,
		Status:             decoded.Status,
		AttemptCount:       decoded.AttemptCount,
		Error:              decoded.Error,
		NextAttemptAt:      decoded.NextAttemptAt,
		LeaseUntil:         decoded.LeaseUntil,
		StartedAt:          decoded.StartedAt,
		CompletedAt:        decoded.CompletedAt,
		CreatedAt:          decoded.CreatedAt,
	}, priorStatus, nil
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
		WITH page AS (
			SELECT id, company_id, team_id, COALESCE(workflow_id::text, '') AS workflow_id, workflow_name, workflow_version,
			       trigger_thread_id, target_thread_id, trigger_type, trigger_event_id,
			       trigger_payload_json, trigger_context_json, causation_depth, status, attempt_count, error,
			       next_attempt_at, lease_until, started_at, completed_at, created_at
			FROM workflow_runs
			WHERE %s
			ORDER BY created_at DESC
			LIMIT $%d
		)
		SELECT p.id, p.company_id, p.team_id, p.workflow_id, p.workflow_name, p.workflow_version,
		       p.trigger_thread_id, p.target_thread_id, p.trigger_type, p.trigger_event_id,
		       p.trigger_payload_json, p.trigger_context_json, p.causation_depth, p.status, p.attempt_count, p.error,
		       p.next_attempt_at, p.lease_until, p.started_at, p.completed_at, p.created_at,
		       COALESCE((
		           SELECT jsonb_agg(jsonb_build_object(
		               'run_id', s.run_id::text,
		               'seq', s.seq,
		               'step_name', s.step_name,
		               'idempotency_key', s.idempotency_key,
		               'status', s.status,
		               'output_json', s.output_json,
		               'context_json', s.context_json,
		               'refs_json', s.refs_json,
		               'error', s.error,
		               'created_at', (s.created_at AT TIME ZONE 'UTC')
		           ) ORDER BY s.seq ASC)
		           FROM workflow_run_steps s
		           WHERE s.run_id = p.id::uuid
		       ), '[]'::jsonb) AS steps_json
		FROM page p
		ORDER BY p.created_at DESC`, where, idx), args...)
	if err != nil {
		return nil, fmt.Errorf("list workflow runs: %w", err)
	}
	defer rows.Close()

	type encodedRunStep struct {
		RunID          string          `json:"run_id"`
		Seq            int             `json:"seq"`
		StepName       string          `json:"step_name"`
		IdempotencyKey string          `json:"idempotency_key"`
		Status         string          `json:"status"`
		OutputJSON     json.RawMessage `json:"output_json"`
		ContextJSON    json.RawMessage `json:"context_json"`
		RefsJSON       json.RawMessage `json:"refs_json"`
		Error          string          `json:"error"`
		CreatedAt      time.Time       `json:"created_at"`
	}

	runs := make([]domain.WorkflowRun, 0)
	for rows.Next() {
		var run domain.WorkflowRun
		var stepsRaw []byte
		if err := rows.Scan(
			&run.ID, &run.CompanyID, &run.TeamID, &run.WorkflowID, &run.WorkflowName, &run.WorkflowVersion,
			&run.TriggerThreadID, &run.TargetThreadID, &run.TriggerType, &run.TriggerEventID,
			&run.TriggerPayloadJSON, &run.TriggerContextJSON, &run.CausationDepth, &run.Status, &run.AttemptCount, &run.Error,
			&run.NextAttemptAt, &run.LeaseUntil, &run.StartedAt, &run.CompletedAt, &run.CreatedAt,
			&stepsRaw,
		); err != nil {
			return nil, err
		}
		var encSteps []encodedRunStep
		if len(stepsRaw) > 0 {
			if err := json.Unmarshal(stepsRaw, &encSteps); err != nil {
				return nil, fmt.Errorf("decode workflow run steps: %w", err)
			}
		}
		for _, es := range encSteps {
			runStep := domain.WorkflowRunStep{
				RunID:          es.RunID,
				Seq:            es.Seq,
				StepName:       es.StepName,
				IdempotencyKey: es.IdempotencyKey,
				Status:         es.Status,
				Error:          es.Error,
				CreatedAt:      es.CreatedAt,
			}
			if len(es.OutputJSON) > 0 && string(es.OutputJSON) != "null" {
				runStep.OutputJSON = es.OutputJSON
			}
			if len(es.ContextJSON) > 0 && string(es.ContextJSON) != "null" {
				runStep.ContextJSON = es.ContextJSON
			}
			if len(es.RefsJSON) > 0 && string(es.RefsJSON) != "null" {
				runStep.RefsJSON = es.RefsJSON
			}
			run.Steps = append(run.Steps, runStep)
		}
		runs = append(runs, run)
	}
	return runs, rows.Err()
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

// LoadCheckpointFromLedgerAndSteps combines LoadStepContextFromLedger (`thread_step_states` + `thread_activities`)
// and `GetRunStep` (`workflow_run_steps`) into a single SQL CTE round-trip.
func (r *WorkflowRepository) LoadCheckpointFromLedgerAndSteps(
	ctx context.Context,
	threadID, runID string,
	seq int,
	stepName, idempotencyKey string,
) (found bool, ledgerCtx json.RawMessage, wrapped bool, runStep *domain.WorkflowRunStep, err error) {
	if r == nil || r.pool == nil {
		return false, nil, false, nil, nil
	}
	var (
		source     string
		rawCtx     []byte
		payloadCtx *string
		metaBytes  []byte
		hasRS      bool
		rsStatus   string
		rsOutJSON  []byte
		rsCtxJSON  []byte
	)
	err = r.pool.QueryRow(ctx, `
		WITH ss AS (
			SELECT latest_context
			  FROM thread_step_states
			 WHERE $1::text <> ''
			   AND thread_id = $1 AND step_name = $2 AND idempotency_key = $3 AND status = 'success'
			   AND latest_context IS NOT NULL
			 LIMIT 1
		),
		ta AS (
			SELECT payload->>'context' AS ctx_str, metadata
			  FROM thread_activities
			 WHERE $1::text <> ''
			   AND NOT EXISTS (SELECT 1 FROM ss)
			   AND thread_id = $1
			   AND activity_type = 'step_recorded'
			   AND payload->>'step_name' = $2
			   AND payload->>'idempotency_key' = $3
			   AND status = 'success'
			 ORDER BY recorded_at DESC
			 LIMIT 1
		),
		led AS (
			SELECT 'ss'::text AS src, latest_context AS raw_ctx, NULL::text AS ctx_str, NULL::jsonb AS meta FROM ss
			UNION ALL
			SELECT 'ta'::text AS src, NULL::jsonb AS raw_ctx, ctx_str, metadata AS meta FROM ta
			LIMIT 1
		),
		rs AS (
			SELECT status, output_json, context_json
			  FROM workflow_run_steps
			 WHERE $4::text <> ''
			   AND run_id = $4::uuid
			   AND seq = $5
			 LIMIT 1
		)
		SELECT
			COALESCE((SELECT src FROM led), ''),
			(SELECT raw_ctx FROM led),
			(SELECT ctx_str FROM led),
			(SELECT meta FROM led),
			EXISTS (SELECT 1 FROM rs),
			COALESCE((SELECT status FROM rs), ''),
			(SELECT output_json FROM rs),
			(SELECT context_json FROM rs)`,
		threadID, stepName, idempotencyKey, runID, seq,
	).Scan(&source, &rawCtx, &payloadCtx, &metaBytes, &hasRS, &rsStatus, &rsOutJSON, &rsCtxJSON)
	if err != nil {
		return false, nil, false, nil, err
	}
	if hasRS {
		runStep = &domain.WorkflowRunStep{
			RunID:       runID,
			Seq:         seq,
			Status:      rsStatus,
			OutputJSON:  rsOutJSON,
			ContextJSON: rsCtxJSON,
		}
	}
	if source == "ss" && len(rawCtx) > 0 {
		return true, json.RawMessage(rawCtx), false, runStep, nil
	}
	if source == "ta" && payloadCtx != nil && *payloadCtx != "" {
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
		return true, json.RawMessage(*payloadCtx), wrapped, runStep, nil
	}
	return false, nil, false, runStep, nil
}

// `thread_activities`) by `(thread_id, step_name, idempotency_key)` in a single SQL query.
func (r *WorkflowRepository) LoadStepContextFromLedger(ctx context.Context, threadID, stepName, idempotencyKey string) (bool, json.RawMessage, bool, error) {
	if r == nil || r.pool == nil || threadID == "" {
		return false, nil, false, nil
	}
	var source string
	var rawCtx []byte
	var payloadCtx *string
	var metaBytes []byte

	err := r.pool.QueryRow(ctx, `
		WITH ss AS (
			SELECT latest_context
			  FROM thread_step_states
			 WHERE thread_id = $1 AND step_name = $2 AND idempotency_key = $3 AND status = 'success'
			   AND latest_context IS NOT NULL
			 LIMIT 1
		),
		ta AS (
			SELECT payload->>'context' AS ctx_str, metadata
			  FROM thread_activities
			 WHERE NOT EXISTS (SELECT 1 FROM ss)
			   AND thread_id = $1
			   AND activity_type = 'step_recorded'
			   AND payload->>'step_name' = $2
			   AND payload->>'idempotency_key' = $3
			   AND status = 'success'
			 ORDER BY recorded_at DESC
			 LIMIT 1
		)
		SELECT 'ss'::text, latest_context, NULL::text, NULL::jsonb FROM ss
		UNION ALL
		SELECT 'ta'::text, NULL::jsonb, ctx_str, metadata FROM ta
		LIMIT 1`,
		threadID, stepName, idempotencyKey,
	).Scan(&source, &rawCtx, &payloadCtx, &metaBytes)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil, false, nil
	}
	if err != nil {
		return false, nil, false, err
	}
	if source == "ss" && len(rawCtx) > 0 {
		return true, json.RawMessage(rawCtx), false, nil
	}
	if payloadCtx != nil && *payloadCtx != "" {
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
		return true, json.RawMessage(*payloadCtx), wrapped, nil
	}
	return false, nil, false, nil
}

// CopyThreadTeams copies team memberships from parentThreadID onto childThreadID in 1 CTE.
func (r *WorkflowRepository) CopyThreadTeams(ctx context.Context, childThreadID, parentThreadID, fallbackTeamID string) error {
	if r == nil || r.pool == nil {
		return nil
	}
	_, err := r.pool.Exec(ctx, `
		WITH parent_teams AS (
			SELECT team_id FROM thread_teams WHERE thread_id = $2
		),
		chosen AS (
			SELECT team_id FROM parent_teams
			UNION ALL
			SELECT $3::varchar
			 WHERE $3::varchar <> ''
			   AND NOT EXISTS (SELECT 1 FROM parent_teams)
		)
		INSERT INTO thread_teams (thread_id, team_id, source)
		SELECT $1, team_id, 'workflow'
		  FROM chosen
		ON CONFLICT DO NOTHING`,
		childThreadID, parentThreadID, fallbackTeamID,
	)
	return err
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
