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

	"github.com/threadify/engine/internal/domain"
)

var _ domain.AppJobStore = (*JobRepository)(nil)

func (r *JobRepository) SaveRunStepFenced(ctx context.Context, leaseToken string, step domain.JobRunStep, record func(context.Context) error) error {
	if strings.TrimSpace(leaseToken) == "" {
		return domain.ErrJobLeaseMismatch
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin checkpoint save: %w", err)
	}
	defer func() {
		rollbackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(rollbackCtx)
	}()

	// Lock first, then check ownership and database wall-clock time. Checking
	// before waiting for the lock would allow a lease that expired during the wait.
	// Every claim/release/completion updates this row and must take the same lock.
	var id string
	err = tx.QueryRow(ctx, `SELECT id::text FROM job_runs WHERE id = $1::uuid FOR NO KEY UPDATE`, step.RunID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrJobLeaseMismatch
	}
	if err != nil {
		return fmt.Errorf("lock checkpoint run: %w", err)
	}
	var owned bool
	err = tx.QueryRow(ctx, `
		SELECT COALESCE(lease_token = $2::uuid, false)
		   AND status = 'running'
		   AND COALESCE(lease_until > clock_timestamp(), false)
		   AND (deadline_at IS NULL OR deadline_at > clock_timestamp())
		FROM job_runs WHERE id = $1::uuid`, step.RunID, leaseToken).Scan(&owned)
	if err != nil {
		return fmt.Errorf("verify checkpoint lease: %w", err)
	}
	if !owned {
		return domain.ErrJobLeaseMismatch
	}
	if err := record(ctx); err != nil {
		return err
	}
	if err := upsertRunStep(ctx, tx, step); err != nil {
		return fmt.Errorf("save fenced checkpoint: %w", err)
	}
	return tx.Commit(ctx)
}

func (r *JobRepository) MarkRunCompletedWithOutput(ctx context.Context, runID, leaseToken, status, errMsg string, outputJSON json.RawMessage) (bool, error) {
	var outParam any
	if len(outputJSON) > 0 {
		outParam = string(outputJSON)
	}
	if strings.TrimSpace(leaseToken) != "" {
		tag, err := r.pool.Exec(ctx, `
			UPDATE job_runs
			SET status = $3,
			    error = $4,
			    output_json = $5::jsonb,
			    completed_at = NOW(),
			    lease_until = NULL,
			    lease_token = NULL,
			    next_attempt_at = NULL
			WHERE id = $1::uuid
			  AND lease_token = $2::uuid
			  AND status = 'running'`,
			runID, leaseToken, status, errMsg, outParam,
		)
		if err != nil {
			return false, fmt.Errorf("mark run completed fenced: %w", err)
		}
		return tag.RowsAffected() > 0, nil
	}
	tag, err := r.pool.Exec(ctx, `
		UPDATE job_runs
		SET status = $2,
		    error = $3,
		    output_json = $4::jsonb,
		    completed_at = NOW(),
		    lease_until = NULL,
		    lease_token = NULL,
		    next_attempt_at = NULL
		WHERE id = $1::uuid`,
		runID, status, errMsg, outParam,
	)
	if err != nil {
		return false, fmt.Errorf("mark run completed: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

func (r *JobRepository) ScheduleRunRetryFenced(ctx context.Context, runID, leaseToken, errMsg string, next time.Time) (bool, error) {
	if strings.TrimSpace(leaseToken) != "" {
		tag, err := r.pool.Exec(ctx, `
			UPDATE job_runs
			SET status = 'queued',
			    error = $3,
			    next_attempt_at = $4,
			    lease_until = NULL,
			    lease_token = NULL,
			    worker_session_id = ''
			WHERE id = $1::uuid
			  AND lease_token = $2::uuid
			  AND status = 'running'`,
			runID, leaseToken, errMsg, next.UTC(),
		)
		if err != nil {
			return false, fmt.Errorf("schedule run retry fenced: %w", err)
		}
		return tag.RowsAffected() > 0, nil
	}
	tag, err := r.pool.Exec(ctx, `
		UPDATE job_runs
		SET status = 'queued',
		    error = $2,
		    next_attempt_at = $3,
		    lease_until = NULL,
		    lease_token = NULL,
		    worker_session_id = ''
		WHERE id = $1::uuid`,
		runID, errMsg, next.UTC(),
	)
	if err != nil {
		return false, fmt.Errorf("schedule run retry: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

func (r *JobRepository) ReleaseRunWithoutAttempt(ctx context.Context, runID, leaseToken, reason string) (bool, error) {
	if strings.TrimSpace(leaseToken) != "" {
		tag, err := r.pool.Exec(ctx, `
			UPDATE job_runs
			SET status = 'queued',
			    attempt_count = GREATEST(attempt_count - 1, 0),
			    error = CASE WHEN $3 <> '' THEN $3 ELSE error END,
			    next_attempt_at = NOW(),
			    lease_until = NULL,
			    lease_token = NULL,
			    worker_session_id = ''
			WHERE id = $1::uuid
			  AND lease_token = $2::uuid
			  AND status = 'running'`,
			runID, leaseToken, reason,
		)
		if err != nil {
			return false, fmt.Errorf("release run fenced: %w", err)
		}
		return tag.RowsAffected() > 0, nil
	}
	tag, err := r.pool.Exec(ctx, `
		UPDATE job_runs
		SET status = 'queued',
		    attempt_count = GREATEST(attempt_count - 1, 0),
		    error = CASE WHEN $2 <> '' THEN $2 ELSE error END,
		    next_attempt_at = NOW(),
		    lease_until = NULL,
		    lease_token = NULL,
		    worker_session_id = ''
		WHERE id = $1::uuid
		  AND status = 'running'`,
		runID, reason,
	)
	if err != nil {
		return false, fmt.Errorf("release run: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

func (r *JobRepository) ExtendRunLease(ctx context.Context, runID, leaseToken string, lease time.Duration) (bool, error) {
	if strings.TrimSpace(leaseToken) == "" {
		return false, nil
	}
	tag, err := r.pool.Exec(ctx, `
		UPDATE job_runs
		SET lease_until = NOW() + make_interval(secs => $3)
		WHERE id = $1::uuid
		  AND lease_token = $2::uuid
		  AND status = 'running'
		  AND (deadline_at IS NULL OR deadline_at > NOW())`,
		runID, leaseToken, lease.Seconds(),
	)
	if err != nil {
		return false, fmt.Errorf("extend run lease: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

func (r *JobRepository) VerifyRunLease(ctx context.Context, runID, leaseToken string) (*domain.JobRun, error) {
	if strings.TrimSpace(leaseToken) == "" {
		return nil, domain.ErrJobLeaseMismatch
	}
	var run domain.JobRun
	err := scanJobRun(r.pool.QueryRow(ctx, `
		SELECT `+jobRunCols+`
		FROM job_runs
		WHERE id = $1::uuid
		  AND lease_token = $2::uuid
		  AND status = 'running'
		  AND (lease_until IS NULL OR lease_until >= NOW())`,
		runID, leaseToken,
	), &run)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrJobLeaseMismatch
	}
	if err != nil {
		return nil, fmt.Errorf("verify run lease: %w", err)
	}
	return &run, nil
}

func (r *JobRepository) ExpireTimedOutRuns(ctx context.Context, limit int) ([]domain.JobRun, error) {
	if limit <= 0 {
		limit = 32
	}
	rows, err := r.pool.Query(ctx, `
		WITH expired AS (
			SELECT id,
			       (deadline_at IS NOT NULL AND deadline_at <= NOW()) AS is_timeout
			FROM job_runs
			WHERE (status IN ('queued', 'running') AND deadline_at IS NOT NULL AND deadline_at <= NOW())
			   OR (status = 'running' AND lease_until IS NOT NULL AND lease_until < NOW()
			       AND attempt_count >= COALESCE(NULLIF(max_attempts, 0), 5))
			ORDER BY COALESCE(deadline_at, lease_until)
			LIMIT $1
			FOR UPDATE SKIP LOCKED
		)
		UPDATE job_runs w
		SET status = 'failed',
		    error = CASE
		        WHEN expired.is_timeout AND w.error <> '' THEN w.error || ' (run timed out)'
		        WHEN expired.is_timeout THEN 'job run timed out'
		        WHEN w.error <> '' THEN w.error || ' (lease expired after max attempts)'
		        ELSE 'job run lease expired after max attempts'
		    END,
		    completed_at = NOW(),
		    lease_until = NULL,
		    lease_token = NULL,
		    next_attempt_at = NULL,
		    worker_session_id = ''
		FROM expired
		WHERE w.id = expired.id
		RETURNING `+qualifyRunCols("w"),
		limit,
	)
	if err != nil {
		return nil, fmt.Errorf("expire timed out job runs: %w", err)
	}
	defer rows.Close()
	var out []domain.JobRun
	for rows.Next() {
		var run domain.JobRun
		if err := scanJobRun(rows, &run); err != nil {
			return nil, err
		}
		out = append(out, run)
	}
	return out, rows.Err()
}

func (r *JobRepository) ReleaseSessionRuns(ctx context.Context, sessionID string) ([]domain.JobRun, error) {
	if strings.TrimSpace(sessionID) == "" {
		return nil, nil
	}
	rows, err := r.pool.Query(ctx, `
		UPDATE job_runs w
		SET status = CASE
		        WHEN w.attempt_count >= COALESCE(NULLIF(w.max_attempts, 0), 5) THEN 'failed'
		        ELSE 'queued'
		    END,
		    error = CASE
		        WHEN w.attempt_count >= COALESCE(NULLIF(w.max_attempts, 0), 5) THEN
		            CASE WHEN w.error <> '' THEN w.error || ' (worker disconnected after max attempts)' ELSE 'worker disconnected after max attempts' END
		        ELSE w.error
		    END,
		    completed_at = CASE
		        WHEN w.attempt_count >= COALESCE(NULLIF(w.max_attempts, 0), 5) THEN NOW()
		        ELSE NULL
		    END,
		    next_attempt_at = CASE
		        WHEN w.attempt_count >= COALESCE(NULLIF(w.max_attempts, 0), 5) THEN NULL
		        ELSE NOW()
		    END,
		    lease_until = NULL,
		    lease_token = NULL,
		    worker_session_id = ''
		WHERE w.kind = 'app'
		  AND w.status = 'running'
		  AND w.worker_session_id = $1
		RETURNING `+qualifyRunCols("w"),
		sessionID,
	)
	if err != nil {
		return nil, fmt.Errorf("release session runs: %w", err)
	}
	defer rows.Close()
	var out []domain.JobRun
	for rows.Next() {
		var run domain.JobRun
		if err := scanJobRun(rows, &run); err != nil {
			return nil, err
		}
		out = append(out, run)
	}
	return out, rows.Err()
}

const appJobRegCols = `r.id::text, r.company_id, r.team_id, COALESCE(t.name, ''), COALESCE(t.slug, ''),
	r.name, r.description, r.service_name, r.version, r.input_schema_json, r.schema_hash,
	r.timeout_ms, r.retry_attempts, r.retry_backoff_ms, r.first_seen_at, r.last_seen_at`

func scanAppJobReg(row pgx.Row, reg *domain.AppJobRegistration) error {
	return row.Scan(
		&reg.ID, &reg.CompanyID, &reg.TeamID, &reg.TeamName, &reg.TeamSlug,
		&reg.Name, &reg.Description, &reg.ServiceName, &reg.Version,
		&reg.InputSchemaJSON, &reg.SchemaHash,
		&reg.TimeoutMs, &reg.RetryAttempts, &reg.RetryBackoffMs,
		&reg.FirstSeenAt, &reg.LastSeenAt,
	)
}

func (r *JobRepository) UpsertAppJobRegistration(ctx context.Context, reg *domain.AppJobRegistration) (*domain.AppJobRegistration, error) {
	id := reg.ID
	if id == "" {
		id = uuid.NewString()
	}
	var schemaParam any
	if len(reg.InputSchemaJSON) > 0 {
		schemaParam = string(reg.InputSchemaJSON)
	}
	var out domain.AppJobRegistration
	err := scanAppJobReg(r.pool.QueryRow(ctx, `
		WITH upserted AS (
			INSERT INTO app_job_registrations (
				id, company_id, team_id, name, description, service_name, version,
				input_schema_json, schema_hash, timeout_ms, retry_attempts, retry_backoff_ms,
				first_seen_at, last_seen_at
			)
			VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, $8::jsonb, $9, $10, $11, $12, NOW(), NOW())
			ON CONFLICT (company_id, name, service_name) DO UPDATE SET
				team_id = EXCLUDED.team_id,
				description = EXCLUDED.description,
				version = EXCLUDED.version,
				input_schema_json = EXCLUDED.input_schema_json,
				schema_hash = EXCLUDED.schema_hash,
				timeout_ms = EXCLUDED.timeout_ms,
				retry_attempts = EXCLUDED.retry_attempts,
				retry_backoff_ms = EXCLUDED.retry_backoff_ms,
				last_seen_at = NOW()
			RETURNING *
		)
		SELECT `+appJobRegCols+`
		FROM upserted r
		LEFT JOIN teams t ON t.id = r.team_id`,
		id, reg.CompanyID, reg.TeamID, reg.Name, reg.Description, reg.ServiceName, reg.Version,
		schemaParam, reg.SchemaHash, reg.TimeoutMs, reg.RetryAttempts, reg.RetryBackoffMs,
	), &out)
	if err != nil {
		return nil, fmt.Errorf("upsert app job registration: %w", err)
	}
	return &out, nil
}

func (r *JobRepository) ListAppJobRegistrationsByName(ctx context.Context, companyID, name string) ([]domain.AppJobRegistration, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT `+appJobRegCols+`
		FROM app_job_registrations r
		LEFT JOIN teams t ON t.id = r.team_id
		WHERE r.company_id = $1 AND r.name = $2
		ORDER BY r.last_seen_at DESC`,
		companyID, name,
	)
	if err != nil {
		return nil, fmt.Errorf("list app job registrations by name: %w", err)
	}
	defer rows.Close()
	var out []domain.AppJobRegistration
	for rows.Next() {
		var reg domain.AppJobRegistration
		if err := scanAppJobReg(rows, &reg); err != nil {
			return nil, err
		}
		out = append(out, reg)
	}
	return out, rows.Err()
}

func (r *JobRepository) ListAppJobRegistrations(ctx context.Context, companyID string, opts domain.JobListOptions) ([]domain.AppJobRegistration, error) {
	args := []any{companyID}
	where := `r.company_id = $1`
	if clause, arg, ok := TeamScopeFromContext(ctx).RulebookClause("r", len(args)+1); ok {
		where += " AND " + clause
		args = append(args, arg)
	}
	if s := strings.TrimSpace(opts.Search); s != "" {
		args = append(args, "%"+s+"%")
		where += fmt.Sprintf(" AND (r.name ILIKE $%d OR r.description ILIKE $%d OR r.service_name ILIKE $%d)", len(args), len(args), len(args))
	}
	rows, err := r.pool.Query(ctx, `
		SELECT `+appJobRegCols+`
		FROM app_job_registrations r
		LEFT JOIN teams t ON t.id = r.team_id
		WHERE `+where+`
		ORDER BY r.name ASC, r.last_seen_at DESC`,
		args...,
	)
	if err != nil {
		return nil, fmt.Errorf("list app job registrations: %w", err)
	}
	defer rows.Close()
	var out []domain.AppJobRegistration
	for rows.Next() {
		var reg domain.AppJobRegistration
		if err := scanAppJobReg(rows, &reg); err != nil {
			return nil, err
		}
		out = append(out, reg)
	}
	return out, rows.Err()
}

func (r *JobRepository) ClaimAppJobRun(ctx context.Context, runID, workerService, sessionID, workerVersion string, lease time.Duration) (*domain.JobRun, error) {
	var run domain.JobRun
	err := scanClaimedJobRun(r.pool.QueryRow(ctx, `
		WITH prev AS (
			SELECT id, (started_at IS NULL) AS first_start
			FROM job_runs
			WHERE id = $1::uuid
			  AND kind = 'app'
			  AND status = 'queued'
			  AND (next_attempt_at IS NULL OR next_attempt_at <= NOW())
			  AND (deadline_at IS NULL OR deadline_at > NOW())
			FOR UPDATE SKIP LOCKED
		)
		UPDATE job_runs w
		SET status = 'running',
		    attempt_count = w.attempt_count + 1,
		    started_at = COALESCE(w.started_at, NOW()),
		    lease_until = NOW() + make_interval(secs => $5),
		    lease_token = gen_random_uuid(),
		    next_attempt_at = NULL,
		    worker_service = $2::text,
		    worker_session_id = $3::text,
		    version_mismatch = (w.version_mismatch OR (w.worker_version <> '' AND $4::text <> '' AND w.worker_version <> $4::text)),
		    worker_version = $4::text,
		    attempt_history_json = COALESCE(w.attempt_history_json, '[]'::jsonb) || jsonb_build_array(jsonb_build_object(
		        'attempt', w.attempt_count + 1,
		        'service', $2::text,
		        'sessionId', $3::text,
		        'version', $4::text,
		        'startedAt', to_char(NOW() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')
		    ))
		FROM prev
		WHERE w.id = prev.id
		RETURNING `+qualifyRunCols("w")+`, prev.first_start`,
		runID, workerService, sessionID, workerVersion, lease.Seconds(),
	), &run)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("claim app job run: %w", err)
	}
	return &run, nil
}

func (r *JobRepository) ClaimDueAppJobRuns(ctx context.Context, companyID, teamID, jobName, workerService, sessionID, workerVersion string, limit int, lease time.Duration) ([]domain.JobRun, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := r.pool.Query(ctx, `
		WITH due AS (
			SELECT id, (started_at IS NULL) AS first_start
			FROM job_runs
			WHERE kind = 'app'
			  AND company_id = $1
			  AND job_name = $2
			  AND ($3::varchar = '' OR team_id = $3::varchar)
			  AND (deadline_at IS NULL OR deadline_at > NOW())
			  AND ((status = 'queued' AND (next_attempt_at IS NULL OR next_attempt_at <= NOW()))
			    OR (status = 'running' AND lease_until IS NOT NULL AND lease_until < NOW()))
			ORDER BY COALESCE(next_attempt_at, created_at)
			LIMIT $7
			FOR UPDATE SKIP LOCKED
		)
		UPDATE job_runs w
		SET status = 'running',
		    attempt_count = w.attempt_count + 1,
		    started_at = COALESCE(w.started_at, NOW()),
		    lease_until = NOW() + make_interval(secs => $8),
		    lease_token = gen_random_uuid(),
		    next_attempt_at = NULL,
		    worker_service = $4::text,
		    worker_session_id = $5::text,
		    version_mismatch = (w.version_mismatch OR (w.worker_version <> '' AND $6::text <> '' AND w.worker_version <> $6::text)),
		    worker_version = $6::text,
		    attempt_history_json = COALESCE(w.attempt_history_json, '[]'::jsonb) || jsonb_build_array(jsonb_build_object(
		        'attempt', w.attempt_count + 1,
		        'service', $4::text,
		        'sessionId', $5::text,
		        'version', $6::text,
		        'startedAt', to_char(NOW() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')
		    ))
		FROM due
		WHERE w.id = due.id
		RETURNING `+qualifyRunCols("w")+`, due.first_start`,
		companyID, jobName, teamID, workerService, sessionID, workerVersion, limit, lease.Seconds(),
	)
	if err != nil {
		return nil, fmt.Errorf("claim due app job runs: %w", err)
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
