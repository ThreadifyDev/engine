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

const jobCols = `w.id, w.company_id, w.team_id, COALESCE(t.name, ''), COALESCE(t.slug, ''), w.name, w.description, w.latest_version, w.live_version, w.is_deleted, w.created_by, w.created_at, w.updated_at`
const jobVersionCols = `id, job_id, version, status, source_ts, compiled_js, content_hash, origin, git_commit, declared_steps_json, created_by, published_by, published_at, created_at`

// JobRepository implements domain.JobStore against PostgreSQL.
type JobRepository struct {
	pool *pgxpool.Pool
}

func NewJobRepository(pool *pgxpool.Pool) *JobRepository {
	return &JobRepository{pool: pool}
}

func (r *JobRepository) Pool() *pgxpool.Pool { return r.pool }

func (r *JobRepository) ResolveTeam(ctx context.Context, companyID, idOrSlug string) (*teams.Team, error) {
	return teams.Get(ctx, r.pool, companyID, idOrSlug, true)
}

func scanJob(row pgx.Row, wf *domain.Job) error {
	return row.Scan(
		&wf.ID, &wf.CompanyID, &wf.TeamID, &wf.TeamName, &wf.TeamSlug,
		&wf.Name, &wf.Description, &wf.LatestVersion, &wf.LiveVersion,
		&wf.IsDeleted, &wf.CreatedBy, &wf.CreatedAt, &wf.UpdatedAt,
	)
}

func scanJobVersion(row pgx.Row, v *domain.JobVersion) error {
	return row.Scan(
		&v.ID, &v.JobID, &v.Version, &v.Status, &v.SourceTS, &v.CompiledJS,
		&v.ContentHash, &v.Origin, &v.GitCommit, &v.DeclaredStepsJSON,
		&v.CreatedBy, &v.PublishedBy, &v.PublishedAt, &v.CreatedAt,
	)
}

func releaseConnWithRollback(conn *pgxpool.Conn) {
	if conn.Conn().PgConn().TxStatus() != 'I' {
		rbCtx, rbCancel := context.WithTimeout(context.Background(), 3*time.Second)
		_, _ = conn.Exec(rbCtx, "ROLLBACK")
		rbCancel()
	}
	conn.Release()
}

func validateJobCreateBatch(errBegin, errWF, errVer, errCommit, errClose error, teamFound, teamDeleted bool) error {
	if errBegin != nil {
		return fmt.Errorf("begin job create tx: %w", errBegin)
	}
	if errWF != nil {
		var pgErr *pgconn.PgError
		if errors.As(errWF, &pgErr) && pgErr.Code == pgerrcode.UniqueViolation {
			return domain.ErrJobAlreadyExists
		}
		return fmt.Errorf("insert job: %w", errWF)
	}
	if !teamFound {
		return teams.ErrNotFound
	}
	if teamDeleted {
		return teams.ErrTeamDeleted
	}
	if errVer != nil {
		return fmt.Errorf("insert job version: %w", errVer)
	}
	if errCommit != nil {
		return errCommit
	}
	return errClose
}

func (r *JobRepository) CreateWithVersion(ctx context.Context, wf *domain.Job, ver *domain.JobVersion) error {
	conn, err := r.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire job create conn: %w", err)
	}
	defer releaseConnWithRollback(conn)

	// Pipeline BEGIN + team resolution & job insert + job_version insert + COMMIT in 1 round-trip.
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
			INSERT INTO jobs (id, company_id, team_id, name, description, latest_version, live_version, is_deleted, created_by, created_at, updated_at)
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
		INSERT INTO job_versions (id, job_id, version, status, source_ts, compiled_js, content_hash, origin, git_commit, declared_steps_json, created_by, published_by, published_at, created_at)
		SELECT $1::uuid, $2::uuid, $3, $4, $5, $6, $7, $8, $9, $10::jsonb, $11, $12, $13, $14
		 WHERE EXISTS (SELECT 1 FROM jobs WHERE id = $2::uuid)`,
		ver.ID, ver.JobID, ver.Version, ver.Status, ver.SourceTS, ver.CompiledJS,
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

	if err := validateJobCreateBatch(errBegin, errWF, errVer, errCommit, errClose, teamFound, teamDeleted); err != nil {
		return err
	}
	wf.TeamID = teamID
	wf.TeamName = teamName
	wf.TeamSlug = teamSlug
	return nil
}

func (r *JobRepository) UpdateAndCreateVersion(
	ctx context.Context,
	wfID string,
	expectedLatest int,
	desc string,
	nextVer int,
	liveVer *int,
	ver *domain.JobVersion,
	replacePrevLive bool,
) (*domain.Job, *domain.JobVersion, error) {
	var wf domain.Job
	err := scanJob(r.pool.QueryRow(ctx, `
		WITH upd_wf AS (
			UPDATE jobs
			SET description = $1,
			    latest_version = $2,
			    live_version = COALESCE($3, live_version),
			    updated_at = $4
			WHERE id = $5::uuid AND latest_version = $6 AND is_deleted = false
			RETURNING id, company_id, team_id, name, description, latest_version, live_version, is_deleted, created_by, created_at, updated_at
		),
		rep_live AS (
			UPDATE job_versions
			SET status = 'replaced'
			WHERE $18::boolean
			  AND EXISTS (SELECT 1 FROM upd_wf)
			  AND job_id = $5::uuid
			  AND status = 'live'
			  AND version <> $2
		),
		ins_ver AS (
			INSERT INTO job_versions (
				id, job_id, version, status, source_ts, compiled_js, content_hash,
				origin, git_commit, declared_steps_json, created_by, published_by, published_at, created_at
			)
			SELECT $7::uuid, $5::uuid, $8, $9, $10, $11, $12, $13, $14, $15::jsonb, $16, $17, $19, $4
			FROM upd_wf
		)
		SELECT `+jobCols+`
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
		return nil, nil, fmt.Errorf("update job and create version: %w", err)
	}
	return &wf, ver, nil
}

func (r *JobRepository) SetVersionStatus(
	ctx context.Context,
	wfID string,
	version int,
	status string,
	publishedBy *string,
	publishedAt *time.Time,
	setLive bool,
	prevLive *int,
) (*domain.Job, *domain.JobVersion, error) {
	_ = prevLive
	var wf domain.Job
	var ver domain.JobVersion

	err := r.pool.QueryRow(ctx, `
		WITH upd_ver AS (
			UPDATE job_versions
			SET status = $3,
			    published_by = COALESCE($4, published_by),
			    published_at = COALESCE($5, published_at)
			WHERE job_id = $1::uuid AND version = $2
			RETURNING `+jobVersionCols+`
		),
		rep_live AS (
			UPDATE job_versions
			SET status = 'replaced'
			WHERE $6::boolean
			  AND EXISTS (SELECT 1 FROM upd_ver)
			  AND job_id = $1::uuid
			  AND status = 'live'
			  AND version <> $2
		),
		upd_wf AS (
			UPDATE jobs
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
			FROM jobs
			WHERE NOT $6::boolean
			  AND EXISTS (SELECT 1 FROM upd_ver)
			  AND id = $1::uuid
		)
		SELECT `+jobCols+`,
		       uv.id, uv.job_id, uv.version, uv.status, uv.source_ts, uv.compiled_js,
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
		&ver.ID, &ver.JobID, &ver.Version, &ver.Status, &ver.SourceTS, &ver.CompiledJS,
		&ver.ContentHash, &ver.Origin, &ver.GitCommit, &ver.DeclaredStepsJSON,
		&ver.CreatedBy, &ver.PublishedBy, &ver.PublishedAt, &ver.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, domain.ErrJobNotFound
	}
	if err != nil {
		return nil, nil, fmt.Errorf("update job version status: %w", err)
	}
	ver.JobName = wf.Name
	return &wf, &ver, nil
}

type nullableJobVersionScan struct {
	id         *string
	jobID      *string
	version    *int
	status     *string
	sourceTS   *string
	compiledJS *string
	hash       *string
	origin     *string
	gitCommit  *string
	stepsJSON  []byte
	createdBy  *string
	pubBy      *string
	pubAt      *time.Time
	createdAt  *time.Time
}

func (s *nullableJobVersionScan) toJobVersion(jobName string) *domain.JobVersion {
	if s.id == nil || s.version == nil {
		return nil
	}
	ver := &domain.JobVersion{
		ID:                *s.id,
		JobName:           jobName,
		Version:           *s.version,
		DeclaredStepsJSON: json.RawMessage(s.stepsJSON),
		GitCommit:         s.gitCommit,
		PublishedBy:       s.pubBy,
		PublishedAt:       s.pubAt,
		JobID:             derefStr(s.jobID),
		Status:            derefStr(s.status),
		SourceTS:          derefStr(s.sourceTS),
		CompiledJS:        derefStr(s.compiledJS),
		ContentHash:       derefStr(s.hash),
		Origin:            derefStr(s.origin),
		CreatedBy:         derefStr(s.createdBy),
	}
	if s.createdAt != nil {
		ver.CreatedAt = *s.createdAt
	}
	return ver
}

func derefStr(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// GetJobAndVersionByName loads a job (with owning team) and its requested version
// (version > 0 for explicit, version == -1 for latest, version == 0 for live) in 1 SQL JOIN round-trip.
// If the job exists but the requested version does not, (&wf, nil, ErrJobNotFound) is returned.
func (r *JobRepository) GetJobAndVersionByName(ctx context.Context, name, companyID string, version int) (*domain.Job, *domain.JobVersion, error) {
	var wf domain.Job
	var v nullableJobVersionScan
	err := r.pool.QueryRow(ctx, `
		SELECT `+jobCols+`,
		       wv.id::text, wv.job_id::text, wv.version, wv.status, wv.source_ts, wv.compiled_js,
		       wv.content_hash, wv.origin, wv.git_commit, wv.declared_steps_json,
		       wv.created_by, wv.published_by, wv.published_at, wv.created_at
		FROM jobs w
		LEFT JOIN teams t ON t.id = w.team_id
		LEFT JOIN job_versions wv
			ON wv.job_id = w.id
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
		&v.id, &v.jobID, &v.version, &v.status, &v.sourceTS, &v.compiledJS,
		&v.hash, &v.origin, &v.gitCommit, &v.stepsJSON,
		&v.createdBy, &v.pubBy, &v.pubAt, &v.createdAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, domain.ErrJobNotFound
	}
	if err != nil {
		return nil, nil, fmt.Errorf("get job and version: %w", err)
	}
	ver := v.toJobVersion(wf.Name)
	if ver == nil {
		return &wf, nil, domain.ErrJobNotFound
	}
	return &wf, ver, nil
}

func (r *JobRepository) GetByNameAndCompany(ctx context.Context, name, companyID string) (*domain.Job, error) {
	var wf domain.Job
	err := scanJob(r.pool.QueryRow(ctx, `
		SELECT `+jobCols+`
		FROM jobs w LEFT JOIN teams t ON t.id = w.team_id
		WHERE w.company_id = $1 AND w.name = $2 AND w.is_deleted = false`,
		companyID, name,
	), &wf)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrJobNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get job: %w", err)
	}
	return &wf, nil
}

// GetDispatchBundleByNameAndCompany fetches a job, its live version (if any),
// and optionally the triggering thread's team memberships in a single SQL round-trip.
func (r *JobRepository) GetDispatchBundleByNameAndCompany(
	ctx context.Context,
	name, companyID, threadID string,
) (*domain.Job, *domain.JobVersion, []string, error) {
	var (
		wf          domain.Job
		v           nullableJobVersionScan
		threadTeams []string
	)
	err := r.pool.QueryRow(ctx, `
		SELECT `+jobCols+`,
		       wv.id, wv.job_id, wv.version, wv.status, wv.source_ts, wv.compiled_js,
		       wv.content_hash, wv.origin, wv.git_commit, wv.declared_steps_json,
		       wv.created_by, wv.published_by, wv.published_at, wv.created_at,
		       CASE WHEN $3::varchar = '' THEN ARRAY[]::varchar[]
		            ELSE COALESCE(ARRAY(SELECT tt.team_id FROM thread_teams tt WHERE tt.thread_id = $3), ARRAY[]::varchar[])
		       END
		FROM jobs w
		LEFT JOIN teams t ON t.id = w.team_id
		LEFT JOIN job_versions wv ON wv.job_id = w.id AND wv.version = w.live_version
		WHERE w.company_id = $1 AND w.name = $2 AND w.is_deleted = false`,
		companyID, name, threadID,
	).Scan(
		&wf.ID, &wf.CompanyID, &wf.TeamID, &wf.TeamName, &wf.TeamSlug,
		&wf.Name, &wf.Description, &wf.LatestVersion, &wf.LiveVersion,
		&wf.IsDeleted, &wf.CreatedBy, &wf.CreatedAt, &wf.UpdatedAt,
		&v.id, &v.jobID, &v.version, &v.status, &v.sourceTS, &v.compiledJS,
		&v.hash, &v.origin, &v.gitCommit, &v.stepsJSON,
		&v.createdBy, &v.pubBy, &v.pubAt, &v.createdAt,
		&threadTeams,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, nil, domain.ErrJobNotFound
	}
	if err != nil {
		return nil, nil, nil, fmt.Errorf("get job dispatch bundle: %w", err)
	}
	return &wf, v.toJobVersion(wf.Name), threadTeams, nil
}

func buildListJobsWhere(ctx context.Context, companyID string, search string) (string, []any) {
	args := []any{companyID}
	where := `w.company_id = $1 AND w.is_deleted = false`
	if clause, arg, ok := TeamScopeFromContext(ctx).RulebookClause("w", 2); ok {
		where += " AND " + clause
		args = append(args, arg)
	}
	if q := strings.TrimSpace(search); q != "" {
		idx := len(args) + 1
		where += fmt.Sprintf(" AND (w.name ILIKE $%d OR COALESCE(w.description, '') ILIKE $%d)", idx, idx)
		args = append(args, "%"+q+"%")
	}
	return where, args
}

func appendLimitOffset(query string, args []any, limit, offset int) (string, []any) {
	if limit > 0 {
		query += fmt.Sprintf(" LIMIT $%d", len(args)+1)
		args = append(args, limit)
	}
	if offset > 0 {
		query += fmt.Sprintf(" OFFSET $%d", len(args)+1)
		args = append(args, offset)
	}
	return query, args
}

func (r *JobRepository) ListJobsByCompany(ctx context.Context, companyID string, opts domain.JobListOptions) ([]*domain.Job, int, error) {
	where, args := buildListJobsWhere(ctx, companyID, opts.Search)
	baseQuery := `
		SELECT ` + jobCols + `, COUNT(*) OVER() AS total_count
		FROM jobs w LEFT JOIN teams t ON t.id = w.team_id
		WHERE ` + where + `
		ORDER BY w.name ASC`
	query, listArgs := appendLimitOffset(baseQuery, append([]any{}, args...), opts.Limit, opts.Offset)

	rows, err := r.pool.Query(ctx, query, listArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("list jobs: %w", err)
	}
	defer rows.Close()

	out, total, err := scanJobListRows(rows)
	if err != nil {
		return nil, 0, err
	}
	if len(out) == 0 && opts.Offset > 0 {
		if err := r.pool.QueryRow(ctx, `SELECT COUNT(*) FROM jobs w WHERE `+where, args...).Scan(&total); err != nil {
			return nil, 0, fmt.Errorf("count jobs: %w", err)
		}
	}
	return out, total, nil
}

func scanJobListRows(rows pgx.Rows) ([]*domain.Job, int, error) {
	var out []*domain.Job
	var total int
	for rows.Next() {
		var wf domain.Job
		if err := rows.Scan(
			&wf.ID, &wf.CompanyID, &wf.TeamID, &wf.TeamName, &wf.TeamSlug,
			&wf.Name, &wf.Description, &wf.LatestVersion, &wf.LiveVersion,
			&wf.IsDeleted, &wf.CreatedBy, &wf.CreatedAt, &wf.UpdatedAt, &total,
		); err != nil {
			return nil, 0, err
		}
		out = append(out, &wf)
	}
	return out, total, rows.Err()
}

func (r *JobRepository) GetByNamesAndCompany(ctx context.Context, companyID string, names []string) (map[string]*domain.Job, error) {
	res := make(map[string]*domain.Job, len(names))
	if len(names) == 0 {
		return res, nil
	}
	args := []any{companyID, names}
	where := `w.company_id = $1 AND w.name = ANY($2) AND w.is_deleted = false`
	if clause, arg, ok := TeamScopeFromContext(ctx).RulebookClause("w", 3); ok {
		where += " AND " + clause
		args = append(args, arg)
	}
	rows, err := r.pool.Query(ctx, `
		SELECT `+jobCols+`
		FROM jobs w LEFT JOIN teams t ON t.id = w.team_id
		WHERE `+where+`
		ORDER BY w.name ASC`,
		args...,
	)
	if err != nil {
		return nil, fmt.Errorf("get jobs by names: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var wf domain.Job
		if err := scanJob(rows, &wf); err != nil {
			return nil, err
		}
		res[wf.Name] = &wf
	}
	return res, rows.Err()
}

func (r *JobRepository) GetVersion(ctx context.Context, wfID string, version int) (*domain.JobVersion, error) {
	var v domain.JobVersion
	err := scanJobVersion(r.pool.QueryRow(ctx, `
		SELECT `+jobVersionCols+`
		FROM job_versions WHERE job_id = $1 AND version = $2`,
		wfID, version,
	), &v)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrJobNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get job version: %w", err)
	}
	return &v, nil
}

func (r *JobRepository) ListActiveVersions(ctx context.Context, companyID string, includeDrafts bool) ([]domain.LiveJobRecord, error) {
	if !includeDrafts {
		args := []any{companyID}
		where := `w.company_id = $1 AND w.is_deleted = false AND w.live_version IS NOT NULL AND wv.status = 'live'`
		if clause, arg, ok := TeamScopeFromContext(ctx).RulebookClause("w", 2); ok {
			where += " AND " + clause
			args = append(args, arg)
		}
		rows, err := r.pool.Query(ctx, `
			SELECT `+jobCols+`,
			       wv.id, wv.job_id, wv.version, wv.status, wv.source_ts, wv.compiled_js,
			       wv.content_hash, wv.origin, wv.git_commit, wv.declared_steps_json,
			       wv.created_by, wv.published_by, wv.published_at, wv.created_at
			FROM jobs w
			LEFT JOIN teams t ON t.id = w.team_id
			JOIN job_versions wv ON wv.job_id = w.id AND wv.version = w.live_version
			WHERE `+where+`
			ORDER BY w.name ASC`, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		return scanLiveJobRows(rows)
	}

	args := []any{companyID}
	where := `w.company_id = $1 AND w.is_deleted = false`
	if clause, arg, ok := TeamScopeFromContext(ctx).RulebookClause("w", 2); ok {
		where += " AND " + clause
		args = append(args, arg)
	}
	rows, err := r.pool.Query(ctx, `
		SELECT `+jobCols+`,
		       wv.id, wv.job_id, wv.version, wv.status, wv.source_ts, wv.compiled_js,
		       wv.content_hash, wv.origin, wv.git_commit, wv.declared_steps_json,
		       wv.created_by, wv.published_by, wv.published_at, wv.created_at
		FROM jobs w
		LEFT JOIN teams t ON t.id = w.team_id
		JOIN job_versions wv ON wv.job_id = w.id AND wv.version = w.latest_version
		WHERE `+where+` AND wv.status <> 'archived'
		ORDER BY w.name ASC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanLiveJobRows(rows)
}

func scanLiveJobRows(rows pgx.Rows) ([]domain.LiveJobRecord, error) {
	var out []domain.LiveJobRecord
	for rows.Next() {
		var rec domain.LiveJobRecord
		if err := rows.Scan(
			&rec.Job.ID, &rec.Job.CompanyID, &rec.Job.TeamID, &rec.Job.TeamName, &rec.Job.TeamSlug,
			&rec.Job.Name, &rec.Job.Description, &rec.Job.LatestVersion, &rec.Job.LiveVersion,
			&rec.Job.IsDeleted, &rec.Job.CreatedBy, &rec.Job.CreatedAt, &rec.Job.UpdatedAt,
			&rec.Version.ID, &rec.Version.JobID, &rec.Version.Version, &rec.Version.Status, &rec.Version.SourceTS, &rec.Version.CompiledJS,
			&rec.Version.ContentHash, &rec.Version.Origin, &rec.Version.GitCommit, &rec.Version.DeclaredStepsJSON,
			&rec.Version.CreatedBy, &rec.Version.PublishedBy, &rec.Version.PublishedAt, &rec.Version.CreatedAt,
		); err != nil {
			return nil, err
		}
		rec.Version.JobName = rec.Job.Name
		out = append(out, rec)
	}
	return out, rows.Err()
}

// jobRunCols is the column list scanned by scanJobRun. job_id is
// NULL for skipped and app-job runs.
const jobRunCols = `id, company_id, team_id, kind, COALESCE(job_id::text, ''), job_name, job_version,
	trigger_thread_id, target_thread_id, trigger_type, trigger_event_id,
	trigger_payload_json, trigger_context_json, causation_depth, status, attempt_count,
	max_attempts, retry_backoff_ms, error, output_json, deadline_at,
	next_attempt_at, lease_until, COALESCE(lease_token::text, ''),
	worker_service, worker_session_id, worker_version, version_mismatch, attempt_history_json,
	started_at, completed_at, created_at`

func scanJobRun(row pgx.Row, run *domain.JobRun) error {
	return row.Scan(
		&run.ID, &run.CompanyID, &run.TeamID, &run.Kind, &run.JobID, &run.JobName, &run.JobVersion,
		&run.TriggerThreadID, &run.TargetThreadID, &run.TriggerType, &run.TriggerEventID,
		&run.TriggerPayloadJSON, &run.TriggerContextJSON, &run.CausationDepth, &run.Status, &run.AttemptCount,
		&run.MaxAttempts, &run.RetryBackoffMs, &run.Error, &run.OutputJSON, &run.DeadlineAt,
		&run.NextAttemptAt, &run.LeaseUntil, &run.LeaseToken,
		&run.WorkerService, &run.WorkerSessionID, &run.WorkerVersion, &run.VersionMismatch, &run.AttemptHistoryJSON,
		&run.StartedAt, &run.CompletedAt, &run.CreatedAt,
	)
}

// JobRunInsertRow is the JSON shape of one run inserted by the step-commit
// CTE (jsonb_to_recordset) and by CreateRunIfAbsent.
type JobRunInsertRow struct {
	ID                 string          `json:"id"`
	CompanyID          string          `json:"company_id"`
	TeamID             string          `json:"team_id"`
	Kind               string          `json:"kind"`
	JobID              string          `json:"job_id"`
	JobName            string          `json:"job_name"`
	JobVersion         int             `json:"job_version"`
	TriggerThreadID    string          `json:"trigger_thread_id"`
	TargetThreadID     *string         `json:"target_thread_id,omitempty"`
	TriggerType        string          `json:"trigger_type"`
	TriggerEventID     string          `json:"trigger_event_id"`
	TriggerPayloadJSON json.RawMessage `json:"trigger_payload_json"`
	TriggerContextJSON json.RawMessage `json:"trigger_context_json"`
	CausationDepth     int             `json:"causation_depth"`
	Status             string          `json:"status"`
	MaxAttempts        int             `json:"max_attempts"`
	RetryBackoffMs     int             `json:"retry_backoff_ms"`
	DeadlineAt         *time.Time      `json:"deadline_at,omitempty"`
	Error              string          `json:"error"`
	CreatedAt          time.Time       `json:"created_at"`
}

// JobRunInsertRows converts runs into the JSON array accepted by the
// step-commit CTE. It returns nil when there is nothing to insert.
func JobRunInsertRows(runs []domain.JobRun) ([]byte, error) {
	if len(runs) == 0 {
		return nil, nil
	}
	rows := make([]JobRunInsertRow, 0, len(runs))
	for _, run := range runs {
		rows = append(rows, toJobRunInsertRow(&run))
	}
	return json.Marshal(rows)
}

func toJobRunInsertRow(run *domain.JobRun) JobRunInsertRow {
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
		status = domain.JobRunStatusQueued
	}
	kind := run.Kind
	if kind == "" {
		kind = domain.JobKindHosted
	}
	maxAttempts := run.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = domain.MaxJobRunAttempts
	}
	retryBackoffMs := run.RetryBackoffMs
	if retryBackoffMs <= 0 {
		retryBackoffMs = int(domain.DefaultJobRetryBackoff.Milliseconds())
	}
	return JobRunInsertRow{
		ID: run.ID, CompanyID: run.CompanyID, TeamID: run.TeamID, Kind: kind, JobID: run.JobID,
		JobName: run.JobName, JobVersion: run.JobVersion,
		TriggerThreadID: run.TriggerThreadID, TargetThreadID: run.TargetThreadID,
		TriggerType: run.TriggerType, TriggerEventID: run.TriggerEventID,
		TriggerPayloadJSON: payload, TriggerContextJSON: trigCtx, CausationDepth: run.CausationDepth,
		Status: status, MaxAttempts: maxAttempts, RetryBackoffMs: retryBackoffMs, DeadlineAt: run.DeadlineAt,
		Error: run.Error, CreatedAt: created,
	}
}

// JobRunRecordsetSQL selects JobRunInsertRow values from a jsonb
// array parameter; shared by CreateRunIfAbsent and the step-commit CTE.
func JobRunRecordsetSQL(param string) string {
	return `SELECT r.id::uuid, r.company_id, r.team_id, COALESCE(NULLIF(r.kind, ''), 'hosted'), NULLIF(r.job_id, '')::uuid, r.job_name, r.job_version,
			r.trigger_thread_id, NULLIF(r.target_thread_id, ''), r.trigger_type, r.trigger_event_id,
			COALESCE(r.trigger_payload_json, '{}'::jsonb), COALESCE(r.trigger_context_json, '{}'::jsonb),
			r.causation_depth, r.status, 0,
			COALESCE(NULLIF(r.max_attempts, 0), 5),
			COALESCE(NULLIF(r.retry_backoff_ms, 0), 5000),
			r.deadline_at,
			COALESCE(r.error, ''),
			CASE WHEN r.status = 'skipped' THEN r.created_at END,
			r.created_at
		FROM jsonb_to_recordset(` + param + `) AS r(
			id text, company_id varchar, team_id varchar, kind varchar, job_id text, job_name varchar,
			job_version int, trigger_thread_id varchar, target_thread_id varchar, trigger_type varchar, trigger_event_id varchar,
			trigger_payload_json jsonb, trigger_context_json jsonb, causation_depth int, status varchar,
			max_attempts int, retry_backoff_ms int, deadline_at timestamptz,
			error text, created_at timestamptz)`
}

// JobRunInsertColumns lists the job_runs columns written by JobRunRecordsetSQL.
const JobRunInsertColumns = `id, company_id, team_id, kind, job_id, job_name, job_version,
			trigger_thread_id, target_thread_id, trigger_type, trigger_event_id,
			trigger_payload_json, trigger_context_json, causation_depth, status, attempt_count,
			max_attempts, retry_backoff_ms, deadline_at, error,
			completed_at, created_at`

// CreateRunsIfAbsentBatch inserts multiple job runs in a single jsonb_to_recordset query,
// returning the set of newly created run IDs.
func (r *JobRepository) CreateRunsIfAbsentBatch(ctx context.Context, runs []domain.JobRun) (map[string]bool, error) {
	created := make(map[string]bool, len(runs))
	if len(runs) == 0 {
		return created, nil
	}
	raw, err := JobRunInsertRows(runs)
	if err != nil {
		return nil, fmt.Errorf("encode job runs batch: %w", err)
	}
	rows, err := r.pool.Query(ctx, `
		INSERT INTO job_runs (`+JobRunInsertColumns+`)
		`+JobRunRecordsetSQL("$1::jsonb")+`
		ON CONFLICT (company_id, job_name, trigger_event_id) DO NOTHING
		RETURNING id::text`,
		string(raw),
	)
	if err != nil {
		return nil, fmt.Errorf("create job runs batch: %w", err)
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

func (r *JobRepository) SetRunTargetThread(ctx context.Context, runID, targetThreadID string) error {
	_, err := r.pool.Exec(ctx, `UPDATE job_runs SET target_thread_id = $2 WHERE id = $1`, runID, targetThreadID)
	return err
}

func (r *JobRepository) MarkRunCompleted(ctx context.Context, runID, status, errMsg string) error {
	_, err := r.pool.Exec(ctx, `
		UPDATE job_runs
		SET status = $2, error = $3, completed_at = NOW(), lease_until = NULL, next_attempt_at = NULL
		WHERE id = $1`, runID, status, errMsg)
	return err
}

func (r *JobRepository) GetRun(ctx context.Context, runID string) (*domain.JobRun, error) {
	var run domain.JobRun
	err := scanJobRun(r.pool.QueryRow(ctx, `SELECT `+jobRunCols+` FROM job_runs WHERE id = $1`, runID), &run)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrJobRunNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get job run: %w", err)
	}
	return &run, nil
}

func scanClaimedJobRun(row pgx.Row, run *domain.JobRun) error {
	return row.Scan(
		&run.ID, &run.CompanyID, &run.TeamID, &run.Kind, &run.JobID, &run.JobName, &run.JobVersion,
		&run.TriggerThreadID, &run.TargetThreadID, &run.TriggerType, &run.TriggerEventID,
		&run.TriggerPayloadJSON, &run.TriggerContextJSON, &run.CausationDepth, &run.Status, &run.AttemptCount,
		&run.MaxAttempts, &run.RetryBackoffMs, &run.Error, &run.OutputJSON, &run.DeadlineAt,
		&run.NextAttemptAt, &run.LeaseUntil, &run.LeaseToken,
		&run.WorkerService, &run.WorkerSessionID, &run.WorkerVersion, &run.VersionMismatch, &run.AttemptHistoryJSON,
		&run.StartedAt, &run.CompletedAt, &run.CreatedAt,
		&run.FirstStart,
	)
}

func (r *JobRepository) ClaimRun(ctx context.Context, runID string, lease time.Duration) (*domain.JobRun, error) {
	var run domain.JobRun
	err := scanClaimedJobRun(r.pool.QueryRow(ctx, `
		WITH prev AS (
			SELECT id, (started_at IS NULL) AS first_start
			FROM job_runs
			WHERE id = $1 AND kind = 'hosted' AND status = 'queued' AND (next_attempt_at IS NULL OR next_attempt_at <= NOW())
			FOR UPDATE SKIP LOCKED
		)
		UPDATE job_runs w
		SET status = 'running', attempt_count = w.attempt_count + 1,
		    started_at = COALESCE(w.started_at, NOW()),
		    lease_until = NOW() + make_interval(secs => $2),
		    lease_token = gen_random_uuid(),
		    next_attempt_at = NULL
		FROM prev
		WHERE w.id = prev.id
		RETURNING `+qualifyRunCols("w")+`, prev.first_start`, runID, lease.Seconds()), &run)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("claim job run: %w", err)
	}
	return &run, nil
}

func (r *JobRepository) ClaimDueRuns(ctx context.Context, limit int, lease time.Duration) ([]domain.JobRun, error) {
	if limit <= 0 {
		limit = 32
	}
	rows, err := r.pool.Query(ctx, `
		WITH due AS (
			SELECT id, (started_at IS NULL) AS first_start FROM job_runs
			WHERE kind = 'hosted'
			  AND ((status = 'queued' AND (next_attempt_at IS NULL OR next_attempt_at <= NOW()))
			   OR (status = 'running' AND lease_until IS NOT NULL AND lease_until < NOW()))
			ORDER BY COALESCE(next_attempt_at, created_at)
			LIMIT $1
			FOR UPDATE SKIP LOCKED
		)
		UPDATE job_runs w
		SET status = 'running', attempt_count = w.attempt_count + 1,
		    started_at = COALESCE(w.started_at, NOW()),
		    lease_until = NOW() + make_interval(secs => $2),
		    lease_token = gen_random_uuid(),
		    next_attempt_at = NULL
		FROM due
		WHERE w.id = due.id
		RETURNING `+qualifyRunCols("w")+`, due.first_start`, limit, lease.Seconds())
	if err != nil {
		return nil, fmt.Errorf("claim due job runs: %w", err)
	}
	defer rows.Close()
	var out []domain.JobRun
	for rows.Next() {
		var run domain.JobRun
		if err := scanClaimedJobRun(rows, &run); err != nil {
			return nil, err
		}
		out = append(out, run)
	}
	return out, rows.Err()
}

// qualifyRunCols prefixes jobRunCols with a table alias for UPDATE ... FROM,
// splitting only on top-level commas so function arguments like COALESCE(col, ”) stay intact.
func qualifyRunCols(alias string) string {
	var cols []string
	depth := 0
	start := 0
	for i := 0; i < len(jobRunCols); i++ {
		switch jobRunCols[i] {
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				cols = append(cols, jobRunCols[start:i])
				start = i + 1
			}
		}
	}
	cols = append(cols, jobRunCols[start:])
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

func (r *JobRepository) ScheduleRunRetry(ctx context.Context, runID, errMsg string, next time.Time) error {
	_, err := r.pool.Exec(ctx, `
		UPDATE job_runs
		SET status = 'queued', error = $2, next_attempt_at = $3, lease_until = NULL
		WHERE id = $1`, runID, errMsg, next.UTC())
	return err
}

// RequeueFailedRunScoped validates company + TeamScope visibility and requeues a failed job run
// in a single atomic SQL CTE round-trip (returning priorStatus on 409 non-failed runs).
func (r *JobRepository) RequeueFailedRunScoped(ctx context.Context, companyID, runID string) (*domain.JobRun, string, error) {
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
			SELECT id, status, job_id, kind, created_at, deadline_at
			FROM job_runs
			WHERE id = $1::uuid
			  AND company_id = $2
			  AND ($3::boolean OR COALESCE(team_id, '') = ANY($4::text[]))
		),
		upd AS (
			UPDATE job_runs w
			SET status = 'queued', attempt_count = 0, next_attempt_at = NOW(),
			    lease_until = NULL, lease_token = NULL, completed_at = NULL,
			    output_json = NULL, worker_session_id = '',
			    deadline_at = CASE
			        WHEN cur.deadline_at IS NOT NULL THEN NOW() + GREATEST(cur.deadline_at - cur.created_at, interval '1 minute')
			        ELSE NOW() + interval '15 minutes'
			    END
			FROM cur
			WHERE w.id = cur.id
			  AND cur.status = 'failed'
			  AND (cur.job_id IS NOT NULL OR cur.kind = 'app')
			RETURNING
				w.id::text AS id, w.company_id, w.team_id, w.kind, COALESCE(w.job_id::text, '') AS job_id,
				w.job_name, w.job_version, w.trigger_thread_id, w.target_thread_id,
				w.trigger_type, w.trigger_event_id, w.trigger_payload_json, w.trigger_context_json,
				w.causation_depth, w.status, w.attempt_count, w.max_attempts, w.retry_backoff_ms,
				w.error, w.output_json, w.deadline_at,
				w.next_attempt_at,
				w.lease_until,
				w.worker_service, w.worker_session_id, w.worker_version, w.version_mismatch, w.attempt_history_json,
				w.started_at,
				w.completed_at,
				w.created_at
		)
		SELECT
			EXISTS (SELECT 1 FROM cur),
			COALESCE((SELECT status FROM cur), ''),
			EXISTS (SELECT 1 FROM upd),
			(SELECT to_jsonb(upd.*) FROM upd)`,
		runID, companyID, scope.All, teamIDs,
	).Scan(&visible, &priorStatus, &requeued, &runRaw)
	if err != nil {
		return nil, "", fmt.Errorf("requeue job run scoped: %w", err)
	}
	if !visible {
		return nil, "", domain.ErrJobRunNotFound
	}
	if !requeued {
		return nil, priorStatus, domain.ErrJobRunNotFailed
	}
	var decoded struct {
		ID                 string          `json:"id"`
		CompanyID          string          `json:"company_id"`
		TeamID             string          `json:"team_id"`
		Kind               string          `json:"kind"`
		JobID              string          `json:"job_id"`
		JobName            string          `json:"job_name"`
		JobVersion         int             `json:"job_version"`
		TriggerThreadID    string          `json:"trigger_thread_id"`
		TargetThreadID     *string         `json:"target_thread_id"`
		TriggerType        string          `json:"trigger_type"`
		TriggerEventID     string          `json:"trigger_event_id"`
		TriggerPayloadJSON json.RawMessage `json:"trigger_payload_json"`
		TriggerContextJSON json.RawMessage `json:"trigger_context_json"`
		CausationDepth     int             `json:"causation_depth"`
		Status             string          `json:"status"`
		AttemptCount       int             `json:"attempt_count"`
		MaxAttempts        int             `json:"max_attempts"`
		RetryBackoffMs     int             `json:"retry_backoff_ms"`
		Error              string          `json:"error"`
		OutputJSON         json.RawMessage `json:"output_json"`
		DeadlineAt         *time.Time      `json:"deadline_at"`
		NextAttemptAt      *time.Time      `json:"next_attempt_at"`
		LeaseUntil         *time.Time      `json:"lease_until"`
		WorkerService      string          `json:"worker_service"`
		WorkerSessionID    string          `json:"worker_session_id"`
		WorkerVersion      string          `json:"worker_version"`
		VersionMismatch    bool            `json:"version_mismatch"`
		AttemptHistoryJSON json.RawMessage `json:"attempt_history_json"`
		StartedAt          *time.Time      `json:"started_at"`
		CompletedAt        *time.Time      `json:"completed_at"`
		CreatedAt          time.Time       `json:"created_at"`
	}
	if err := json.Unmarshal(runRaw, &decoded); err != nil {
		return nil, "", fmt.Errorf("decode requeued job run: %w", err)
	}
	return &domain.JobRun{
		ID:                 decoded.ID,
		CompanyID:          decoded.CompanyID,
		TeamID:             decoded.TeamID,
		Kind:               decoded.Kind,
		JobID:              decoded.JobID,
		JobName:            decoded.JobName,
		JobVersion:         decoded.JobVersion,
		TriggerThreadID:    decoded.TriggerThreadID,
		TargetThreadID:     decoded.TargetThreadID,
		TriggerType:        decoded.TriggerType,
		TriggerEventID:     decoded.TriggerEventID,
		TriggerPayloadJSON: decoded.TriggerPayloadJSON,
		TriggerContextJSON: decoded.TriggerContextJSON,
		CausationDepth:     decoded.CausationDepth,
		Status:             decoded.Status,
		AttemptCount:       decoded.AttemptCount,
		MaxAttempts:        decoded.MaxAttempts,
		RetryBackoffMs:     decoded.RetryBackoffMs,
		Error:              decoded.Error,
		OutputJSON:         decoded.OutputJSON,
		DeadlineAt:         decoded.DeadlineAt,
		NextAttemptAt:      decoded.NextAttemptAt,
		LeaseUntil:         decoded.LeaseUntil,
		WorkerService:      decoded.WorkerService,
		WorkerSessionID:    decoded.WorkerSessionID,
		WorkerVersion:      decoded.WorkerVersion,
		VersionMismatch:    decoded.VersionMismatch,
		AttemptHistoryJSON: decoded.AttemptHistoryJSON,
		StartedAt:          decoded.StartedAt,
		CompletedAt:        decoded.CompletedAt,
		CreatedAt:          decoded.CreatedAt,
	}, priorStatus, nil
}

func (r *JobRepository) MaxCausationDepthForThread(ctx context.Context, threadID string) (int, bool, error) {
	var depth *int
	err := r.pool.QueryRow(ctx, `
		SELECT MAX(causation_depth) FROM job_runs WHERE target_thread_id = $1`, threadID).Scan(&depth)
	if err != nil {
		return 0, false, err
	}
	if depth == nil {
		return 0, false, nil
	}
	return *depth, true, nil
}

func (r *JobRepository) DefaultTeamID(ctx context.Context) (string, error) {
	var id string
	err := r.pool.QueryRow(ctx, `SELECT id FROM teams WHERE is_default AND deleted_at IS NULL LIMIT 1`).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return id, err
}

func clampJobRunLimit(limit int) int {
	if limit <= 0 {
		return 50
	}
	if limit > 200 {
		return 200
	}
	return limit
}

func buildListRunsWhere(ctx context.Context, companyID string, filter domain.JobRunFilter) (string, []any, int) {
	where := `company_id = $1`
	args := []any{companyID}
	idx := 2
	if clause, arg, ok := TeamScopeFromContext(ctx).RulebookClause("", idx); ok {
		where += " AND " + clause
		args = append(args, arg)
		idx++
	}
	if v := strings.TrimSpace(filter.JobName); v != "" {
		where += fmt.Sprintf(" AND job_name = $%d", idx)
		args = append(args, v)
		idx++
	}
	if v := strings.TrimSpace(filter.ThreadID); v != "" {
		where += fmt.Sprintf(" AND (trigger_thread_id = $%d OR target_thread_id = $%d)", idx, idx)
		args = append(args, v)
		idx++
	}
	if v := strings.TrimSpace(filter.Status); v != "" {
		where += fmt.Sprintf(" AND status = $%d", idx)
		args = append(args, v)
		idx++
	}
	return where, args, idx
}

func decodeJobRunSteps(stepsRaw []byte) ([]domain.JobRunStep, error) {
	if len(stepsRaw) == 0 {
		return nil, nil
	}
	var encSteps []struct {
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
	if err := json.Unmarshal(stepsRaw, &encSteps); err != nil {
		return nil, fmt.Errorf("decode job run steps: %w", err)
	}
	steps := make([]domain.JobRunStep, 0, len(encSteps))
	for _, es := range encSteps {
		steps = append(steps, domain.JobRunStep{
			RunID:          es.RunID,
			Seq:            es.Seq,
			StepName:       es.StepName,
			IdempotencyKey: es.IdempotencyKey,
			Status:         es.Status,
			OutputJSON:     nonNullRawJSON(es.OutputJSON),
			ContextJSON:    nonNullRawJSON(es.ContextJSON),
			RefsJSON:       nonNullRawJSON(es.RefsJSON),
			Error:          es.Error,
			CreatedAt:      es.CreatedAt,
		})
	}
	return steps, nil
}

func nonNullRawJSON(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	return raw
}

func (r *JobRepository) ListRuns(ctx context.Context, companyID string, filter domain.JobRunFilter) ([]domain.JobRun, error) {
	limit := clampJobRunLimit(filter.Limit)
	where, args, idx := buildListRunsWhere(ctx, companyID, filter)
	args = append(args, limit)

	rows, err := r.pool.Query(ctx, fmt.Sprintf(`
		WITH page AS (
			SELECT id, company_id, team_id, COALESCE(job_id::text, '') AS job_id, job_name, job_version,
			       trigger_thread_id, target_thread_id, trigger_type, trigger_event_id,
			       trigger_payload_json, trigger_context_json, causation_depth, status, attempt_count, error,
			       kind, max_attempts, retry_backoff_ms, output_json, deadline_at,
			       worker_service, worker_session_id, worker_version, version_mismatch, attempt_history_json,
			       next_attempt_at, lease_until, started_at, completed_at, created_at
			FROM job_runs
			WHERE %s
			ORDER BY created_at DESC
			LIMIT $%d
		)
		SELECT p.id, p.company_id, p.team_id, p.job_id, p.job_name, p.job_version,
		       p.trigger_thread_id, p.target_thread_id, p.trigger_type, p.trigger_event_id,
		       p.trigger_payload_json, p.trigger_context_json, p.causation_depth, p.status, p.attempt_count, p.error,
		       p.kind, p.max_attempts, p.retry_backoff_ms, p.output_json, p.deadline_at,
		       p.worker_service, p.worker_session_id, p.worker_version, p.version_mismatch, p.attempt_history_json,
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
		               'created_at', s.created_at
		           ) ORDER BY s.seq ASC)
		           FROM job_run_steps s
		           WHERE s.run_id = p.id::uuid
		       ), '[]'::jsonb) AS steps_json
		FROM page p
		ORDER BY p.created_at DESC`, where, idx), args...)
	if err != nil {
		return nil, fmt.Errorf("list job runs: %w", err)
	}
	defer rows.Close()

	runs := make([]domain.JobRun, 0)
	for rows.Next() {
		var run domain.JobRun
		var stepsRaw []byte
		if err := rows.Scan(
			&run.ID, &run.CompanyID, &run.TeamID, &run.JobID, &run.JobName, &run.JobVersion,
			&run.TriggerThreadID, &run.TargetThreadID, &run.TriggerType, &run.TriggerEventID,
			&run.TriggerPayloadJSON, &run.TriggerContextJSON, &run.CausationDepth, &run.Status, &run.AttemptCount, &run.Error,
			&run.Kind, &run.MaxAttempts, &run.RetryBackoffMs, &run.OutputJSON, &run.DeadlineAt,
			&run.WorkerService, &run.WorkerSessionID, &run.WorkerVersion, &run.VersionMismatch, &run.AttemptHistoryJSON,
			&run.NextAttemptAt, &run.LeaseUntil, &run.StartedAt, &run.CompletedAt, &run.CreatedAt,
			&stepsRaw,
		); err != nil {
			return nil, err
		}
		steps, err := decodeJobRunSteps(stepsRaw)
		if err != nil {
			return nil, err
		}
		run.Steps = steps
		runs = append(runs, run)
	}
	return runs, rows.Err()
}

func (r *JobRepository) GetRunStep(ctx context.Context, runID string, seq int) (*domain.JobRunStep, error) {
	var s domain.JobRunStep
	err := r.pool.QueryRow(ctx, `
		SELECT run_id, seq, step_name, idempotency_key, status, output_json, context_json, refs_json, error, created_at
		FROM job_run_steps WHERE run_id = $1 AND seq = $2`, runID, seq,
	).Scan(&s.RunID, &s.Seq, &s.StepName, &s.IdempotencyKey, &s.Status, &s.OutputJSON, &s.ContextJSON, &s.RefsJSON, &s.Error, &s.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &s, nil
}

func (r *JobRepository) UpsertRunStep(ctx context.Context, step domain.JobRunStep) error {
	return upsertRunStep(ctx, r.pool, step)
}

func upsertRunStep(ctx context.Context, db interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, step domain.JobRunStep) error {
	_, err := db.Exec(ctx, `
		INSERT INTO job_run_steps (run_id, seq, step_name, idempotency_key, status, output_json, context_json, refs_json, error, created_at)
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

func parseLedgerStepContext(source string, rawCtx []byte, payloadCtx *string, metaBytes []byte, requireTASource bool) (bool, json.RawMessage, bool) {
	if source == "ss" && len(rawCtx) > 0 {
		return true, json.RawMessage(rawCtx), false
	}
	if requireTASource && source != "ta" {
		return false, nil, false
	}
	if payloadCtx == nil || *payloadCtx == "" {
		return false, nil, false
	}
	return true, json.RawMessage(*payloadCtx), isWrappedJobMetadata(metaBytes)
}

func isWrappedJobMetadata(metaBytes []byte) bool {
	if len(metaBytes) == 0 {
		return false
	}
	var meta struct {
		Job struct {
			WrappedResult bool `json:"wrappedResult"`
		} `json:"_job"`
	}
	if json.Unmarshal(metaBytes, &meta) != nil {
		return false
	}
	return meta.Job.WrappedResult
}

// LoadCheckpointFromLedgerAndSteps combines LoadStepContextFromLedger (`thread_step_states` + `thread_activities`)
// and `GetRunStep` (`job_run_steps`) into a single SQL CTE round-trip.
func (r *JobRepository) LoadCheckpointFromLedgerAndSteps(
	ctx context.Context,
	threadID, runID string,
	seq int,
	stepName, idempotencyKey string,
) (found bool, ledgerCtx json.RawMessage, wrapped bool, runStep *domain.JobRunStep, err error) {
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
			  FROM job_run_steps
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
		runStep = &domain.JobRunStep{
			RunID:       runID,
			Seq:         seq,
			Status:      rsStatus,
			OutputJSON:  rsOutJSON,
			ContextJSON: rsCtxJSON,
		}
	}
	found, ledgerCtx, wrapped = parseLedgerStepContext(source, rawCtx, payloadCtx, metaBytes, true)
	return found, ledgerCtx, wrapped, runStep, nil
}

// `thread_activities`) by `(thread_id, step_name, idempotency_key)` in a single SQL query.
func (r *JobRepository) LoadStepContextFromLedger(ctx context.Context, threadID, stepName, idempotencyKey string) (bool, json.RawMessage, bool, error) {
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
	found, ledgerCtx, wrapped := parseLedgerStepContext(source, rawCtx, payloadCtx, metaBytes, false)
	return found, ledgerCtx, wrapped, nil
}

// CopyThreadTeams copies team memberships from parentThreadID onto childThreadID in 1 CTE.
func (r *JobRepository) CopyThreadTeams(ctx context.Context, childThreadID, parentThreadID, fallbackTeamID string) error {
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
		SELECT $1, team_id, 'job'
		  FROM chosen
		ON CONFLICT DO NOTHING`,
		childThreadID, parentThreadID, fallbackTeamID,
	)
	return err
}

// ThreadTeamIDs returns the team IDs associated with threadID in thread_teams.
func (r *JobRepository) ThreadTeamIDs(ctx context.Context, threadID string) ([]string, error) {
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
