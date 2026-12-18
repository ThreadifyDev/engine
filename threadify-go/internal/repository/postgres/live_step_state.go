package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/pkg/rulebook"
	"go.uber.org/zap"
)

// LiveStepStateRepository implements domain.StepStateRepository (and GraphQL
// step-state read queries) directly against PostgreSQL.
type LiveStepStateRepository struct {
	pool         *pgxpool.Pool
	postgresRepo *StepStateRepository
	mirror       *ThreadMirrorStore
	notifier     *LiveNotifier
	logger       *zap.Logger
}

func NewLiveStepStateRepository(
	pool *pgxpool.Pool,
	postgresRepo *StepStateRepository,
	mirror *ThreadMirrorStore,
	notifier *LiveNotifier,
	logger *zap.Logger,
) *LiveStepStateRepository {
	if logger == nil {
		logger = zap.NewNop()
	}
	if postgresRepo == nil {
		postgresRepo = NewStepStateRepository(pool)
	}
	return &LiveStepStateRepository{
		pool:         pool,
		postgresRepo: postgresRepo,
		mirror:       mirror,
		notifier:     notifier,
		logger:       logger,
	}
}

func parseStepTimestamp(raw string) time.Time {
	if raw != "" {
		if parsed, err := time.Parse(time.RFC3339Nano, raw); err == nil {
			return parsed.UTC()
		}
	}
	return time.Now().UTC()
}

func hasCriticalViolation(violations []domain.Violation) bool {
	for _, v := range violations {
		if v.Severity == "critical" {
			return true
		}
	}
	return false
}

func terminalThreadStepResult(threadStatus, stepName string) *domain.StepStateResult {
	return &domain.StepStateResult{
		Status:               "violated",
		HasCriticalViolation: true,
		Violations: []domain.Violation{{
			Type:     "thread_already_terminal",
			Severity: "critical",
			Message:  fmt.Sprintf("Thread is already %s; cannot accept new step %q", threadStatus, stepName),
		}},
	}
}

// CommitCodeRulebookStep atomically commits a code-rulebook step in ONE single
// PostgreSQL round-trip: appends to thread_live_steps, upserts thread_step_states,
// bumps threads.state_version/success_order, publishes the waitFor result (clearing
// the pending barrier and consuming any active grant), and sends a tagged pg_notify.
func (r *LiveStepStateRepository) CommitCodeRulebookStep(
	ctx context.Context,
	params domain.ValidateStepParams,
	ruleStep rulebook.Step,
	waitResult domain.WaitResult,
	clearBarrier bool,
) (*domain.StepStateResult, error) {
	for attempt := 0; ; attempt++ {
		result, err := r.commitCodeRulebookStep(ctx, params, ruleStep, waitResult, clearBarrier)
		if err == nil || !retryStepWrite(ctx, err, attempt) {
			return result, err
		}
	}
}

func (r *LiveStepStateRepository) commitCodeRulebookStep(
	ctx context.Context, params domain.ValidateStepParams, ruleStep rulebook.Step,
	waitResult domain.WaitResult, clearBarrier bool,
) (*domain.StepStateResult, error) {
	ts := parseStepTimestamp(params.Timestamp)
	hasCritical := hasCriticalViolation(params.ExistingViolations)
	finalStatus := params.Status
	if hasCritical {
		finalStatus = "violated"
	}

	stepJSON, err := json.Marshal(ruleStep)
	if err != nil {
		return nil, fmt.Errorf("encode rule step: %w", err)
	}

	waitResult.Action = "waitFor"
	waitResult.Status = "success"
	waitJSON, err := json.Marshal(waitResult)
	if err != nil {
		return nil, fmt.Errorf("encode wait result: %w", err)
	}
	var pendingState *string
	if !clearBarrier {
		s := "unavailable"
		pendingState = &s
	}

	nowMicro := time.Now().UnixMicro()
	stepKey := params.StepName + ":" + params.IdempotencyKey
	notifyPayload := r.notifier.Payload(params.ThreadID)

	var threadStatus, prevStep string
	var retryCount int
	var firstSeen time.Time
	var newSuccessOrder, newStateVer, stepSeq int64
	var grantRequirements []rulebook.RequiredStep

	err = r.pool.QueryRow(ctx, `
		WITH t AS (
			SELECT id, COALESCE(status, `+domain.SQLThreadStatusActive+`) AS status, success_order, last_step_key, state_version
			FROM threads
			WHERE id = $1
			FOR NO KEY UPDATE
		),
		ins AS (
			INSERT INTO thread_step_states (
				id, thread_id, step_name, idempotency_key, status,
				retry_count, first_seen_at, last_updated_at, started_at, finished_at,
				previous_step, previous_step_key, actor, actor_service, latest_context, required_steps, validation_pending
			)
			SELECT $4::varchar, t.id, $2::varchar, $3::varchar, $5::varchar, 0, $6, $6, $21, $22,
			       CASE WHEN POSITION(':' IN COALESCE(t.last_step_key, '')) > 1
			            THEN SPLIT_PART(t.last_step_key, ':', 1)
			            ELSE COALESCE(t.last_step_key, '')
			       END,
			       COALESCE(t.last_step_key, ''), $7::varchar, NULLIF($19::varchar, ''), NULLIF($24::text, '')::jsonb, $23::jsonb, false
			FROM t
			WHERE t.status = `+domain.SQLThreadStatusActive+`
			ON CONFLICT (thread_id, step_name, idempotency_key) DO UPDATE SET
				id = EXCLUDED.id,
				status = EXCLUDED.status,
				validation_pending = false,
				retry_count = thread_step_states.retry_count +
					CASE WHEN thread_step_states.id = EXCLUDED.id THEN 0 ELSE 1 END,
				last_updated_at = EXCLUDED.last_updated_at,
				started_at = COALESCE(EXCLUDED.started_at, thread_step_states.started_at),
				finished_at = COALESCE(EXCLUDED.finished_at, thread_step_states.finished_at),
				previous_step = EXCLUDED.previous_step,
				previous_step_key = EXCLUDED.previous_step_key,
				actor = EXCLUDED.actor,
				actor_service = COALESCE(NULLIF(EXCLUDED.actor_service, ''), thread_step_states.actor_service),
				latest_context = COALESCE(EXCLUDED.latest_context, thread_step_states.latest_context),
				required_steps = COALESCE(EXCLUDED.required_steps, thread_step_states.required_steps)
			WHERE thread_step_states.validation_pending
			   OR thread_step_states.id <> EXCLUDED.id
			RETURNING retry_count, first_seen_at, previous_step_key
		),
		step_log AS (
			INSERT INTO thread_live_steps (thread_id, step_json)
			SELECT t.id, $10::jsonb
			FROM t
			WHERE EXISTS (SELECT 1 FROM ins)
			RETURNING seq
		),
		upd AS (
			UPDATE threads
			SET state_version = threads.state_version + 1,
			    success_order = CASE WHEN $5::varchar = 'success' THEN GREATEST(threads.success_order + 1, $8::bigint) ELSE threads.success_order END,
			    last_validated_success = CASE WHEN $5::varchar = 'success' THEN GREATEST(threads.success_order + 1, $8::bigint) ELSE threads.last_validated_success END,
			    last_step_key = CASE WHEN $5::varchar = 'success' THEN $9::varchar ELSE threads.last_step_key END,
			    updated_at = NOW()
			FROM t
			WHERE threads.id = t.id
			  AND EXISTS (SELECT 1 FROM ins)
			RETURNING threads.success_order, threads.state_version
		),
		val AS (
			INSERT INTO thread_step_validations (
				thread_id, step_id, step_name, invocation_id, decision, payload, pending_state, created_at, updated_at
			)
			SELECT t.id, $4::varchar, $2::varchar, NULLIF($11::varchar, ''), $12::varchar, $13::jsonb, $14::varchar, NOW(), NOW()
			FROM t
			WHERE EXISTS (SELECT 1 FROM ins)
			ON CONFLICT (thread_id, step_id) DO UPDATE SET
				decision = EXCLUDED.decision,
				payload = EXCLUDED.payload,
				pending_state = EXCLUDED.pending_state,
				updated_at = NOW()
		),
		gr AS (
			UPDATE thread_step_grants
			SET decision = 'consumed', updated_at = NOW()
			FROM t
			WHERE EXISTS (SELECT 1 FROM ins)
			  AND $15::boolean
			  AND $11::varchar <> ''
			  AND thread_step_grants.thread_id = $1
			  AND thread_step_grants.invocation_id = $11::varchar
			  AND thread_step_grants.decision = 'allowed'
 RETURNING thread_step_grants.required_steps
		),
		wf AS (
			INSERT INTO job_runs (`+JobRunInsertColumns+`)
			SELECT rs.* FROM (`+JobRunRecordsetSQL("$18::jsonb")+`) rs
			WHERE EXISTS (SELECT 1 FROM ins)
			ON CONFLICT (company_id, job_name, trigger_event_id) DO NOTHING
		),
		ins_ctx AS (
			INSERT INTO thread_successful_contexts (
				thread_id, step_name, step_id, validation_order, context
			)
			SELECT t.id, $2::varchar, $4::varchar, (SELECT success_order FROM upd), NULLIF($20::text, '')::jsonb
			FROM t
			WHERE EXISTS (SELECT 1 FROM upd)
			  AND $5::varchar = 'success'
			  AND $20::text <> ''
			ON CONFLICT (thread_id, step_name) DO UPDATE SET
				step_id          = EXCLUDED.step_id,
				validation_order = EXCLUDED.validation_order,
				context          = EXCLUDED.context
			WHERE (EXCLUDED.validation_order, EXCLUDED.step_id) > (thread_successful_contexts.validation_order, thread_successful_contexts.step_id)
		)
		SELECT t.status,
		       COALESCE((SELECT retry_count FROM ins), 0),
		       COALESCE((SELECT first_seen_at FROM ins), $6),
		       COALESCE((SELECT previous_step_key FROM ins), ''),
		       COALESCE((SELECT success_order FROM upd), 0),
		       COALESCE((SELECT state_version FROM upd), t.state_version),
		       COALESCE((SELECT seq FROM step_log), 0),
		       (SELECT required_steps FROM gr),
		       CASE WHEN EXISTS (SELECT 1 FROM ins) THEN pg_notify($16, $17) END
		FROM t`,
		params.ThreadID, params.StepName, params.IdempotencyKey, params.StepID,
		finalStatus, ts, params.Actor, nowMicro, stepKey,
		stepJSON, waitResult.InvocationID, waitResult.Decision, waitJSON, pendingState,
		clearBarrier, waitChangesChannel, notifyPayload, jobRunsParam(params.JobRunsJSON),
		params.ActorService, params.RawContext, params.StartedAt, params.FinishedAt, jobRunsParam(params.RequiredStepsJSON), params.LatestContext,
	).Scan(&threadStatus, &retryCount, &firstSeen, &prevStep, &newSuccessOrder, &newStateVer, &stepSeq, &grantRequirements, new(interface{}))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("thread not found: %s", params.ThreadID)
	}
	if err != nil {
		return nil, err
	}
	if !domain.NormalizeThreadStatus(threadStatus).AcceptsSteps() {
		return terminalThreadStepResult(threadStatus, params.StepName), nil
	}

	if stepSeq == 0 {
		return &domain.StepStateResult{AlreadyCommitted: true}, nil
	}
	r.notifyStepCommitted(params, stepSeq, ruleStep, newStateVer)

	return &domain.StepStateResult{
		GrantRequirements:    grantRequirements,
		SuccessOrder:         newSuccessOrder,
		Status:               finalStatus,
		RetryCount:           retryCount,
		HasCriticalViolation: hasCritical,
		FirstSeenAt:          firstSeen.Format(time.RFC3339Nano),
		PreviousStep:         prevStep,
	}, nil
}

func (r *LiveStepStateRepository) notifyStepCommitted(params domain.ValidateStepParams, stepSeq int64, ruleStep rulebook.Step, newStateVer int64) {
	if r.mirror != nil {
		r.mirror.AppendStep(params.ThreadID, stepSeq, ruleStep, newStateVer)
		r.mirror.RecordSeenKey(params.ThreadID, params.StepName, params.IdempotencyKey)
	}
	if r.notifier != nil {
		r.notifier.NotifyLocal(params.ThreadID)
	}
}

// Retry only failures for which PostgreSQL aborted the statement or pgx
// knows nothing was sent. An ambiguous commit must never replay side effects.
func retryStepWrite(ctx context.Context, err error, attempt int) bool {
	if attempt >= 2 || ctx.Err() != nil {
		return false
	}
	var dbErr *pgconn.PgError
	if !pgconn.SafeToRetry(err) && !(errors.As(err, &dbErr) && (dbErr.Code == "40001" || dbErr.Code == "40P01")) {
		return false
	}
	timer := time.NewTimer((5 << attempt) * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (r *LiveStepStateRepository) ValidateAndUpdateStepState(
	ctx context.Context,
	params domain.ValidateStepParams,
) (*domain.StepStateResult, error) {
	ts := parseStepTimestamp(params.Timestamp)
	if len(params.TransitionsMap) == 0 && len(params.RequiredSteps) == 0 && params.MaxRetries == 0 {
		return r.validateOpenGraphStepState(ctx, params, ts)
	}
	return r.validateGraphConstrainedStepState(ctx, params, ts)
}

// Fast single-round-trip CTE path for open graphs (code rulebooks):
// atomically locks the thread row, checks terminal status, upserts live step state,
// and updates thread success metadata in 1 PostgreSQL round-trip.
func (r *LiveStepStateRepository) validateOpenGraphStepState(
	ctx context.Context,
	params domain.ValidateStepParams,
	ts time.Time,
) (*domain.StepStateResult, error) {
	hasCritical := hasCriticalViolation(params.ExistingViolations)
	finalStatus := params.Status
	if hasCritical {
		finalStatus = "violated"
	}
	nowMicro := time.Now().UnixMicro()
	stepKey := params.StepName + ":" + params.IdempotencyKey

	var threadStatus, prevStep string
	var retryCount int
	var firstSeen time.Time
	var newSuccessOrder int64
	err := r.pool.QueryRow(ctx, `
		WITH t AS (
			SELECT id, COALESCE(status, `+domain.SQLThreadStatusActive+`) AS status, success_order, last_step_key
			FROM threads
			WHERE id = $1
			FOR NO KEY UPDATE
		),
		ins AS (
			INSERT INTO thread_step_states (
				id, thread_id, step_name, idempotency_key, status,
				retry_count, first_seen_at, last_updated_at, started_at, finished_at,
				previous_step, previous_step_key, actor, actor_service, latest_context, required_steps, validation_pending
			)
			SELECT $4::varchar, t.id, $2::varchar, $3::varchar, $5::varchar, 0, $6, $6, $12, $13,
			       CASE WHEN POSITION(':' IN COALESCE(t.last_step_key, '')) > 1
			            THEN SPLIT_PART(t.last_step_key, ':', 1)
			            ELSE COALESCE(t.last_step_key, '')
			       END,
			       COALESCE(t.last_step_key, ''), $7::varchar, NULLIF($10::varchar, ''), NULLIF($15::text, '')::jsonb, $14::jsonb, false
			FROM t
			WHERE t.status = `+domain.SQLThreadStatusActive+`
			ON CONFLICT (thread_id, step_name, idempotency_key) DO UPDATE SET
				id = EXCLUDED.id,
				status = EXCLUDED.status,
				validation_pending = false,
				retry_count = thread_step_states.retry_count +
					CASE WHEN thread_step_states.id = EXCLUDED.id THEN 0 ELSE 1 END,
				last_updated_at = EXCLUDED.last_updated_at,
				started_at = COALESCE(EXCLUDED.started_at, thread_step_states.started_at),
				finished_at = COALESCE(EXCLUDED.finished_at, thread_step_states.finished_at),
				previous_step = EXCLUDED.previous_step,
				previous_step_key = EXCLUDED.previous_step_key,
				actor = EXCLUDED.actor,
				actor_service = COALESCE(NULLIF(EXCLUDED.actor_service, ''), thread_step_states.actor_service),
				latest_context = COALESCE(EXCLUDED.latest_context, thread_step_states.latest_context),
				required_steps = COALESCE(EXCLUDED.required_steps, thread_step_states.required_steps)
			RETURNING retry_count, first_seen_at, previous_step_key
		),
		upd AS (
			UPDATE threads
			SET success_order = GREATEST(threads.success_order + 1, $8::bigint),
			    last_validated_success = GREATEST(threads.success_order + 1, $8::bigint),
			    last_step_key = $9::varchar,
			    updated_at = NOW()
			FROM t
			WHERE threads.id = t.id
			  AND t.status = `+domain.SQLThreadStatusActive+`
			  AND $5::varchar = 'success'
			RETURNING threads.success_order
		),
		ins_ctx AS (
			INSERT INTO thread_successful_contexts (
				thread_id, step_name, step_id, validation_order, context
			)
			SELECT t.id, $2::varchar, $4::varchar, (SELECT success_order FROM upd), NULLIF($11::text, '')::jsonb
			FROM t
			WHERE EXISTS (SELECT 1 FROM upd)
			  AND $5::varchar = 'success'
			  AND $11::text <> ''
			ON CONFLICT (thread_id, step_name) DO UPDATE SET
				step_id          = EXCLUDED.step_id,
				validation_order = EXCLUDED.validation_order,
				context          = EXCLUDED.context
			WHERE (EXCLUDED.validation_order, EXCLUDED.step_id) > (thread_successful_contexts.validation_order, thread_successful_contexts.step_id)
		)
		SELECT t.status,
		       COALESCE((SELECT retry_count FROM ins), 0),
		       COALESCE((SELECT first_seen_at FROM ins), $6),
		       COALESCE((SELECT previous_step_key FROM ins), ''),
		       COALESCE((SELECT success_order FROM upd), 0)
		FROM t`,
		params.ThreadID, params.StepName, params.IdempotencyKey, params.StepID,
		finalStatus, ts, params.Actor, nowMicro, stepKey,
		params.ActorService, params.RawContext, params.StartedAt, params.FinishedAt, jobRunsParam(params.RequiredStepsJSON), params.LatestContext,
	).Scan(&threadStatus, &retryCount, &firstSeen, &prevStep, &newSuccessOrder)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("thread not found: %s", params.ThreadID)
	}
	if err != nil {
		return nil, err
	}
	if !domain.NormalizeThreadStatus(threadStatus).AcceptsSteps() {
		return terminalThreadStepResult(threadStatus, params.StepName), nil
	}
	return &domain.StepStateResult{
		SuccessOrder:         newSuccessOrder,
		Status:               finalStatus,
		RetryCount:           retryCount,
		HasCriticalViolation: hasCritical,
		FirstSeenAt:          firstSeen.Format(time.RFC3339Nano),
		PreviousStep:         prevStep,
	}, nil
}

func disallowedTransitionSources(transitions map[string][]string, stepName string) []string {
	var disallowed []string
	for fromStep, allowed := range transitions {
		if !slices.Contains(allowed, stepName) {
			disallowed = append(disallowed, fromStep)
		}
	}
	return disallowed
}

func buildGraphStepViolations(
	params domain.ValidateStepParams,
	prevStepName string,
	retryExceeded, invalidTransition bool,
	missingReqs []string,
) []domain.Violation {
	var violations []domain.Violation
	if retryExceeded {
		violations = append(violations, domain.Violation{
			Type:     "retry_limit_exceeded",
			Severity: "critical",
			Message:  fmt.Sprintf("Step %q exceeded maximum retries (%d)", params.StepName, params.MaxRetries),
		})
	}
	if invalidTransition {
		violations = append(violations, domain.Violation{
			Type:     "invalid_transition",
			Severity: "critical",
			Message:  fmt.Sprintf("Invalid transition from %q to %q", prevStepName, params.StepName),
		})
	}
	for _, req := range missingReqs {
		violations = append(violations, domain.Violation{
			Type:     "missing_prerequisite",
			Severity: "critical",
			Message:  fmt.Sprintf("Step %q requires completed step %q", params.StepName, req),
		})
	}
	return violations
}

// Single-round-trip CTE path for graph-constrained step state validation & persistence.
func (r *LiveStepStateRepository) validateGraphConstrainedStepState(
	ctx context.Context,
	params domain.ValidateStepParams,
	ts time.Time,
) (*domain.StepStateResult, error) {
	baseHasCritical := hasCriticalViolation(params.ExistingViolations)
	disallowedFromSteps := disallowedTransitionSources(params.TransitionsMap, params.StepName)
	nowMicro := time.Now().UnixMicro()
	stepKey := params.StepName + ":" + params.IdempotencyKey

	var (
		threadStatus      string
		lastStepKey       string
		prevStepName      string
		retryCount        int
		existingFirstSeen time.Time
		retryExceeded     bool
		invalidTransition bool
		missingReqs       []string
		hasCritical       bool
		finalStatus       string
		newSuccessOrder   int64
	)

	err := r.pool.QueryRow(ctx, `
		WITH t AS (
			SELECT id,
			       COALESCE(status, `+domain.SQLThreadStatusActive+`) AS status,
			       success_order,
			       COALESCE(last_step_key, '') AS last_step_key,
			       CASE
			           WHEN POSITION(':' IN COALESCE(last_step_key, '')) > 1
			               THEN SPLIT_PART(last_step_key, ':', 1)
			           ELSE COALESCE(last_step_key, '')
			       END AS prev_step_name
			FROM threads
			WHERE id = $1
			FOR NO KEY UPDATE
		),
		ex AS (
			SELECT id, retry_count, first_seen_at
			FROM thread_step_states
			WHERE thread_id = $1 AND step_name = $2 AND idempotency_key = $3
		),
		missing_reqs AS (
			SELECT r.req
			FROM unnest($12::text[]) WITH ORDINALITY AS r(req, ord)
			WHERE NOT EXISTS (
				SELECT 1 FROM thread_successful_contexts sc
				WHERE sc.thread_id = $1 AND sc.step_name = r.req
			)
			ORDER BY r.ord
		),
		eval AS (
			SELECT
				t.id,
				t.status AS thread_status,
				t.last_step_key,
				t.prev_step_name,
				CASE WHEN EXISTS (SELECT 1 FROM ex)
					THEN (SELECT retry_count FROM ex) + CASE WHEN (SELECT id FROM ex) = $4::varchar THEN 0 ELSE 1 END
					ELSE 0
				END AS retry_cnt,
				COALESCE((SELECT first_seen_at FROM ex), $6::timestamptz) AS first_seen,
				($10::int > 0 AND (CASE WHEN EXISTS (SELECT 1 FROM ex) THEN (SELECT retry_count FROM ex) + CASE WHEN (SELECT id FROM ex) = $4::varchar THEN 0 ELSE 1 END ELSE 0 END) > $10::int) AS retry_exceeded,
				(t.last_step_key <> '' AND t.prev_step_name = ANY($11::text[])) AS bad_transition,
				EXISTS (SELECT 1 FROM missing_reqs) AS has_missing,
				GREATEST(t.success_order + 1, $8::bigint) AS next_ord
			FROM t
		),
		decided AS (
			SELECT
				eval.*,
				($13::boolean OR eval.retry_exceeded OR eval.bad_transition OR eval.has_missing) AS has_crit,
				CASE
					WHEN ($13::boolean OR eval.retry_exceeded OR eval.bad_transition OR eval.has_missing) THEN 'violated'
					ELSE $5::varchar
				END AS final_status
			FROM eval
		),
		ins_state AS (
			INSERT INTO thread_step_states (
				id, thread_id, step_name, idempotency_key, status,
				retry_count, first_seen_at, last_updated_at, started_at, finished_at,
				previous_step, previous_step_key, actor, actor_service, latest_context, required_steps, validation_pending
			)
			SELECT
				$4::varchar, d.id, $2::varchar, $3::varchar, d.final_status,
				d.retry_cnt, d.first_seen, $6::timestamptz, $16, $17,
				d.prev_step_name, d.last_step_key, $7::varchar, NULLIF($15::varchar, ''), NULLIF($19::text, '')::jsonb, $18::jsonb, false
			FROM decided d
			WHERE d.thread_status = `+domain.SQLThreadStatusActive+`
			ON CONFLICT (thread_id, step_name, idempotency_key) DO UPDATE SET
				id                = EXCLUDED.id,
				status            = EXCLUDED.status,
				validation_pending = false,
				retry_count       = EXCLUDED.retry_count,
				last_updated_at   = EXCLUDED.last_updated_at,
				started_at        = COALESCE(EXCLUDED.started_at, thread_step_states.started_at),
				finished_at       = COALESCE(EXCLUDED.finished_at, thread_step_states.finished_at),
				previous_step     = EXCLUDED.previous_step,
				previous_step_key = EXCLUDED.previous_step_key,
				actor             = EXCLUDED.actor,
				actor_service     = COALESCE(NULLIF(EXCLUDED.actor_service, ''), thread_step_states.actor_service),
				latest_context    = COALESCE(EXCLUDED.latest_context, thread_step_states.latest_context),
				required_steps    = COALESCE(EXCLUDED.required_steps, thread_step_states.required_steps)
		),
		upd_thread AS (
			UPDATE threads
			SET success_order          = d.next_ord,
			    last_validated_success = d.next_ord,
			    last_step_key          = $9::varchar,
			    updated_at             = NOW()
			FROM decided d
			WHERE threads.id = d.id
			  AND d.thread_status = `+domain.SQLThreadStatusActive+`
			  AND d.final_status = 'success'
			  AND NOT d.has_crit
			RETURNING threads.success_order
		),
		ins_ctx AS (
			INSERT INTO thread_successful_contexts (
				thread_id, step_name, step_id, validation_order, context
			)
			SELECT d.id, $2::varchar, $4::varchar, d.next_ord, NULLIF($14::text, '')::jsonb
			FROM decided d
			WHERE d.thread_status = `+domain.SQLThreadStatusActive+`
			  AND d.final_status = 'success'
			  AND NOT d.has_crit
			  AND $14::text <> ''
			ON CONFLICT (thread_id, step_name) DO UPDATE SET
				step_id          = EXCLUDED.step_id,
				validation_order = EXCLUDED.validation_order,
				context          = EXCLUDED.context
		)
		SELECT
			d.thread_status,
			d.last_step_key,
			d.prev_step_name,
			d.retry_cnt,
			d.first_seen,
			d.retry_exceeded,
			d.bad_transition,
			COALESCE((SELECT array_agg(req) FROM missing_reqs), '{}'::text[]),
			d.has_crit,
			d.final_status,
			COALESCE((SELECT success_order FROM upd_thread), 0)
		FROM decided d`,
		params.ThreadID, params.StepName, params.IdempotencyKey, params.StepID,
		params.Status, ts, params.Actor, nowMicro, stepKey,
		params.MaxRetries, disallowedFromSteps, params.RequiredSteps, baseHasCritical, params.RawContext,
		params.ActorService, params.StartedAt, params.FinishedAt, jobRunsParam(params.RequiredStepsJSON), params.LatestContext,
	).Scan(
		&threadStatus, &lastStepKey, &prevStepName, &retryCount, &existingFirstSeen,
		&retryExceeded, &invalidTransition, &missingReqs, &hasCritical, &finalStatus, &newSuccessOrder,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("thread not found: %s", params.ThreadID)
	}
	if err != nil {
		return nil, fmt.Errorf("validate and update step state: %w", err)
	}
	if !domain.NormalizeThreadStatus(threadStatus).AcceptsSteps() {
		return terminalThreadStepResult(threadStatus, params.StepName), nil
	}

	return &domain.StepStateResult{
		SuccessOrder:         newSuccessOrder,
		Status:               finalStatus,
		Violations:           buildGraphStepViolations(params, prevStepName, retryExceeded, invalidTransition, missingReqs),
		RetryCount:           retryCount,
		HasCriticalViolation: hasCritical,
		FirstSeenAt:          existingFirstSeen.Format(time.RFC3339Nano),
		PreviousStep:         lastStepKey,
	}, nil
}

// UpdateStepRequiredSteps persists merged grant+request required steps on a committed step.
func (r *LiveStepStateRepository) UpdateStepRequiredSteps(
	ctx context.Context, threadID, stepName, idempotencyKey string, requiredSteps []rulebook.RequiredStep,
) error {
	if len(requiredSteps) == 0 {
		return nil
	}
	raw, err := json.Marshal(requiredSteps)
	if err != nil {
		return err
	}
	_, err = r.pool.Exec(ctx, `
		UPDATE thread_step_states
		SET required_steps = $4::jsonb
		WHERE thread_id = $1 AND step_name = $2 AND idempotency_key = $3`,
		threadID, stepName, idempotencyKey, string(raw),
	)
	return err
}

// GetStepsWithPermissionCheck delegates to PostgreSQL step states with actor
// filtering for thread.read.own permissions (used by GraphQL).
func (r *LiveStepStateRepository) GetStepsWithPermissionCheck(
	ctx context.Context,
	threadID, userID, companyID string,
	permCheck *domain.PermissionCheckResult,
	stepName, idempotencyKey, status *string,
) ([]*domain.StepStateInfo, error) {
	if permCheck == nil || !permCheck.HasAccess {
		return []*domain.StepStateInfo{}, nil
	}
	var actorFilter *string
	if !permCheck.HasFullRead && permCheck.HasOwnRead {
		actorFilter = &userID
	}
	return r.postgresRepo.GetStepsWithPermissionCheck(ctx, threadID, companyID, stepName, idempotencyKey, status, actorFilter)
}

func (r *LiveStepStateRepository) GetStepHistoryWithPermissionCheck(
	ctx context.Context,
	threadID, userID, stepIdentifier string,
	limit, offset int,
	startAt, endAt, activityType, actorFilter *string,
) ([]domain.StepHistory, error) {
	return r.postgresRepo.GetStepHistoryWithPermissionCheck(ctx, threadID, userID, stepIdentifier, limit, offset, startAt, endAt, activityType, actorFilter)
}

func indexColon(s string) int {
	for i := 0; i < len(s); i++ {
		if s[i] == ':' {
			return i
		}
	}
	return -1
}

// jobRunsParam passes queued job runs to the step-commit CTE as a
// jsonb array, or NULL (no rows) when the rule evaluation triggered nothing.
func jobRunsParam(raw []byte) *string {
	if len(raw) == 0 {
		return nil
	}
	v := string(raw)
	return &v
}
