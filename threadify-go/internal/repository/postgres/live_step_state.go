package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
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

// CommitCodeRulebookStep atomically commits a code-rulebook step in ONE single
// PostgreSQL round-trip: appends to thread_live_steps, upserts thread_live_step_states,
// bumps threads.state_version/success_order, publishes the waitFor result (clearing
// the pending barrier and consuming any active grant), and sends a tagged pg_notify.
func (r *LiveStepStateRepository) CommitCodeRulebookStep(
	ctx context.Context,
	params domain.ValidateStepParams,
	ruleStep rulebook.Step,
	waitResult domain.WaitResult,
	clearBarrier bool,
) (*domain.StepStateResult, error) {
	ts := time.Now().UTC()
	if params.Timestamp != "" {
		if parsed, parseErr := time.Parse(time.RFC3339Nano, params.Timestamp); parseErr == nil {
			ts = parsed.UTC()
		}
	}

	hasCritical := false
	for _, v := range params.ExistingViolations {
		if v.Severity == "critical" {
			hasCritical = true
			break
		}
	}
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

	err = r.pool.QueryRow(ctx, `
		WITH t AS (
			SELECT id, status, success_order, last_step_key, state_version
			FROM threads
			WHERE id = $1
			FOR UPDATE
		),
		step_log AS (
			INSERT INTO thread_live_steps (thread_id, step_json)
			SELECT t.id, $10::jsonb
			FROM t
			WHERE t.status NOT IN ('completed', 'cancelled', 'closed', 'failed')
			RETURNING seq
		),
		ins AS (
			INSERT INTO thread_live_step_states (
				thread_id, step_name, idempotency_key, latest_step_id, status,
				retry_count, first_seen_at, last_updated_at, previous_step, actor
			)
			SELECT t.id, $2::varchar, $3::varchar, $4::varchar, $5::varchar, 0, $6, $6, t.last_step_key, $7::varchar
			FROM t
			WHERE t.status NOT IN ('completed', 'cancelled', 'closed', 'failed')
			ON CONFLICT (thread_id, step_name, idempotency_key) DO UPDATE SET
				latest_step_id = EXCLUDED.latest_step_id,
				status = EXCLUDED.status,
				retry_count = thread_live_step_states.retry_count + 1,
				last_updated_at = EXCLUDED.last_updated_at,
				previous_step = EXCLUDED.previous_step,
				actor = EXCLUDED.actor
			RETURNING retry_count, first_seen_at, previous_step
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
			  AND t.status NOT IN ('completed', 'cancelled', 'closed', 'failed')
			RETURNING threads.success_order, threads.state_version
		),
		val AS (
			INSERT INTO thread_step_validations (
				thread_id, step_id, step_name, invocation_id, decision, payload, pending_state, created_at, updated_at
			)
			SELECT t.id, $4::varchar, $2::varchar, NULLIF($11::varchar, ''), $12::varchar, $13::jsonb, $14::varchar, NOW(), NOW()
			FROM t
			WHERE t.status NOT IN ('completed', 'cancelled', 'closed', 'failed')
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
			WHERE t.status NOT IN ('completed', 'cancelled', 'closed', 'failed')
			  AND $15::boolean
			  AND $11::varchar <> ''
			  AND thread_step_grants.thread_id = $1
			  AND thread_step_grants.invocation_id = $11::varchar
			  AND thread_step_grants.decision = 'allowed'
		),
		wf AS (
			INSERT INTO workflow_runs (`+WorkflowRunInsertColumns+`)
			SELECT rs.* FROM (`+WorkflowRunRecordsetSQL("$18::jsonb")+`) rs
			WHERE EXISTS (SELECT 1 FROM t WHERE t.status NOT IN ('completed', 'cancelled', 'closed', 'failed'))
			ON CONFLICT (company_id, workflow_name, trigger_event_id) DO NOTHING
		)
		SELECT t.status,
		       COALESCE((SELECT retry_count FROM ins), 0),
		       COALESCE((SELECT first_seen_at FROM ins), $6),
		       COALESCE((SELECT previous_step FROM ins), ''),
		       COALESCE((SELECT success_order FROM upd), 0),
		       COALESCE((SELECT state_version FROM upd), t.state_version),
		       COALESCE((SELECT seq FROM step_log), 0),
		       CASE WHEN t.status NOT IN ('completed', 'cancelled', 'closed', 'failed') THEN pg_notify($16, $17) END
		FROM t`,
		params.ThreadID, params.StepName, params.IdempotencyKey, params.StepID,
		finalStatus, ts, params.Actor, nowMicro, stepKey,
		stepJSON, waitResult.InvocationID, waitResult.Decision, waitJSON, pendingState,
		clearBarrier, waitChangesChannel, notifyPayload, workflowRunsParam(params.WorkflowRunsJSON),
	).Scan(&threadStatus, &retryCount, &firstSeen, &prevStep, &newSuccessOrder, &newStateVer, &stepSeq, new(interface{}))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("thread not found: %s", params.ThreadID)
	}
	if err != nil {
		return nil, err
	}
	if isLiveTerminalStatus(threadStatus) {
		return &domain.StepStateResult{
			Status:               "violated",
			HasCriticalViolation: true,
			Violations: []domain.Violation{{
				Type:     "thread_already_terminal",
				Severity: "critical",
				Message:  fmt.Sprintf("Thread is already %s; cannot accept new step %q", threadStatus, params.StepName),
			}},
		}, nil
	}

	if r.mirror != nil {
		r.mirror.AppendStep(params.ThreadID, stepSeq, ruleStep, newStateVer)
		r.mirror.RecordSeenKey(params.ThreadID, params.StepName, params.IdempotencyKey)
	}
	if r.notifier != nil {
		r.notifier.NotifyLocal(params.ThreadID)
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


func (r *LiveStepStateRepository) ValidateAndUpdateStepState(
	ctx context.Context,
	params domain.ValidateStepParams,
) (*domain.StepStateResult, error) {
	ts := time.Now().UTC()
	if params.Timestamp != "" {
		if parsed, parseErr := time.Parse(time.RFC3339Nano, params.Timestamp); parseErr == nil {
			ts = parsed.UTC()
		}
	}

	// Fast single-round-trip CTE path for open graphs (code rulebooks):
	// atomically locks the thread row, checks terminal status, upserts live step state,
	// and updates thread success metadata in 1 PostgreSQL round-trip.
	if len(params.TransitionsMap) == 0 && len(params.RequiredSteps) == 0 && params.MaxRetries == 0 {
		hasCritical := false
		for _, v := range params.ExistingViolations {
			if v.Severity == "critical" {
				hasCritical = true
				break
			}
		}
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
				SELECT id, status, success_order, last_step_key
				FROM threads
				WHERE id = $1
				FOR UPDATE
			),
			ins AS (
				INSERT INTO thread_live_step_states (
					thread_id, step_name, idempotency_key, latest_step_id, status,
					retry_count, first_seen_at, last_updated_at, previous_step, actor
				)
				SELECT t.id, $2::varchar, $3::varchar, $4::varchar, $5::varchar, 0, $6, $6, t.last_step_key, $7::varchar
				FROM t
				WHERE t.status NOT IN ('completed', 'cancelled', 'closed', 'failed')
				ON CONFLICT (thread_id, step_name, idempotency_key) DO UPDATE SET
					latest_step_id = EXCLUDED.latest_step_id,
					status = EXCLUDED.status,
					retry_count = thread_live_step_states.retry_count + 1,
					last_updated_at = EXCLUDED.last_updated_at,
					previous_step = EXCLUDED.previous_step,
					actor = EXCLUDED.actor
				RETURNING retry_count, first_seen_at, previous_step
			),
			upd AS (
				UPDATE threads
				SET success_order = GREATEST(threads.success_order + 1, $8::bigint),
				    last_validated_success = GREATEST(threads.success_order + 1, $8::bigint),
				    last_step_key = $9::varchar,
				    updated_at = NOW()
				FROM t
				WHERE threads.id = t.id
				  AND t.status NOT IN ('completed', 'cancelled', 'closed', 'failed')
				  AND $5::varchar = 'success'
				RETURNING threads.success_order
			)
			SELECT t.status,
			       COALESCE((SELECT retry_count FROM ins), 0),
			       COALESCE((SELECT first_seen_at FROM ins), $6),
			       COALESCE((SELECT previous_step FROM ins), ''),
			       COALESCE((SELECT success_order FROM upd), 0)
			FROM t`,
			params.ThreadID, params.StepName, params.IdempotencyKey, params.StepID,
			finalStatus, ts, params.Actor, nowMicro, stepKey,
		).Scan(&threadStatus, &retryCount, &firstSeen, &prevStep, &newSuccessOrder)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("thread not found: %s", params.ThreadID)
		}
		if err != nil {
			return nil, err
		}
		if isLiveTerminalStatus(threadStatus) {
			return &domain.StepStateResult{
				Status:               "violated",
				HasCriticalViolation: true,
				Violations: []domain.Violation{{
					Type:     "thread_already_terminal",
					Severity: "critical",
					Message:  fmt.Sprintf("Thread is already %s; cannot accept new step %q", threadStatus, params.StepName),
				}},
			}, nil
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

	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	var threadStatus, lastStepKey string
	var successOrder int64
	err = tx.QueryRow(ctx, `
		SELECT status, success_order, last_step_key
		FROM threads
		WHERE id = $1
		FOR UPDATE`,
		params.ThreadID,
	).Scan(&threadStatus, &successOrder, &lastStepKey)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("thread not found: %s", params.ThreadID)
	}
	if err != nil {
		return nil, err
	}

	if isLiveTerminalStatus(threadStatus) {
		return &domain.StepStateResult{
			Status:               "violated",
			HasCriticalViolation: true,
			Violations: []domain.Violation{{
				Type:     "thread_already_terminal",
				Severity: "critical",
				Message:  fmt.Sprintf("Thread is already %s; cannot accept new step %q", threadStatus, params.StepName),
			}},
		}, nil
	}

	// Read existing step state for retry tracking and firstSeenAt preservation.
	var prevRetryCount int
	var existingFirstSeen time.Time
	var existingStatus string
	stepExists := true
	err = tx.QueryRow(ctx, `
		SELECT status, retry_count, first_seen_at
		FROM thread_live_step_states
		WHERE thread_id = $1 AND step_name = $2 AND idempotency_key = $3`,
		params.ThreadID, params.StepName, params.IdempotencyKey,
	).Scan(&existingStatus, &prevRetryCount, &existingFirstSeen)
	if errors.Is(err, pgx.ErrNoRows) {
		stepExists = false
		existingFirstSeen = ts
	} else if err != nil {
		return nil, err
	}

	retryCount := prevRetryCount
	if stepExists {
		retryCount++
	}

	var violations []domain.Violation
	hasCritical := false
	for _, v := range params.ExistingViolations {
		if v.Severity == "critical" {
			hasCritical = true
		}
	}

	if params.MaxRetries > 0 && retryCount > params.MaxRetries {
		hasCritical = true
		violations = append(violations, domain.Violation{
			Type:     "retry_limit_exceeded",
			Severity: "critical",
			Message:  fmt.Sprintf("Step %q exceeded maximum retries (%d)", params.StepName, params.MaxRetries),
		})
	}

	// Transition and prerequisite checks only run when graph constraints are populated.
	if len(params.TransitionsMap) > 0 && lastStepKey != "" {
		prevStepName := lastStepKey
		if idx := indexColon(lastStepKey); idx > 0 {
			prevStepName = lastStepKey[:idx]
		}
		if allowed, ok := params.TransitionsMap[prevStepName]; ok && !slices.Contains(allowed, params.StepName) {
			hasCritical = true
			violations = append(violations, domain.Violation{
				Type:     "invalid_transition",
				Severity: "critical",
				Message:  fmt.Sprintf("Invalid transition from %q to %q", prevStepName, params.StepName),
			})
		}
	}

	if len(params.RequiredSteps) > 0 {
		rows, err := tx.Query(ctx, `
			SELECT step_name FROM thread_successful_contexts WHERE thread_id = $1`,
			params.ThreadID,
		)
		if err != nil {
			return nil, err
		}
		done := make(map[string]bool)
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				rows.Close()
				return nil, err
			}
			done[s] = true
		}
		rows.Close()
		for _, req := range params.RequiredSteps {
			if !done[req] {
				hasCritical = true
				violations = append(violations, domain.Violation{
					Type:     "missing_prerequisite",
					Severity: "critical",
					Message:  fmt.Sprintf("Step %q requires completed step %q", params.StepName, req),
				})
			}
		}
	}

	finalStatus := params.Status
	if hasCritical {
		finalStatus = "violated"
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO thread_live_step_states (
			thread_id, step_name, idempotency_key, latest_step_id, status,
			retry_count, first_seen_at, last_updated_at, previous_step, actor
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
		ON CONFLICT (thread_id, step_name, idempotency_key) DO UPDATE SET
			latest_step_id = EXCLUDED.latest_step_id,
			status = EXCLUDED.status,
			retry_count = EXCLUDED.retry_count,
			last_updated_at = EXCLUDED.last_updated_at,
			previous_step = EXCLUDED.previous_step,
			actor = EXCLUDED.actor`,
		params.ThreadID, params.StepName, params.IdempotencyKey, params.StepID,
		finalStatus, retryCount, existingFirstSeen, ts, lastStepKey, params.Actor,
	); err != nil {
		return nil, fmt.Errorf("upsert live step state: %w", err)
	}

	var newSuccessOrder int64
	if finalStatus == "success" && !hasCritical {
		newSuccessOrder = time.Now().UnixMicro()
		if successOrder+1 > newSuccessOrder {
			newSuccessOrder = successOrder + 1
		}
		stepKey := params.StepName + ":" + params.IdempotencyKey
		if _, err := tx.Exec(ctx, `
			UPDATE threads
			SET success_order = $2, last_validated_success = $2, last_step_key = $3, updated_at = NOW()
			WHERE id = $1`,
			params.ThreadID, newSuccessOrder, stepKey,
		); err != nil {
			return nil, fmt.Errorf("update thread success order: %w", err)
		}
		if params.RawContext != "" {
			if _, err := tx.Exec(ctx, `
				INSERT INTO thread_successful_contexts (
					thread_id, step_name, step_id, validation_order, context
				) VALUES ($1,$2,$3,$4,$5::jsonb)
				ON CONFLICT (thread_id, step_name) DO UPDATE SET
					step_id = EXCLUDED.step_id,
					validation_order = EXCLUDED.validation_order,
					context = EXCLUDED.context`,
				params.ThreadID, params.StepName, params.StepID, newSuccessOrder, params.RawContext,
			); err != nil {
				return nil, fmt.Errorf("upsert successful context: %w", err)
			}
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	return &domain.StepStateResult{
		SuccessOrder:         newSuccessOrder,
		Status:               finalStatus,
		Violations:           violations,
		RetryCount:           retryCount,
		HasCriticalViolation: hasCritical,
		FirstSeenAt:          existingFirstSeen.Format(time.RFC3339Nano),
		PreviousStep:         lastStepKey,
	}, nil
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
	steps, err := r.postgresRepo.GetStepsWithPermissionCheck(ctx, threadID, companyID, stepName, idempotencyKey, status)
	if err != nil {
		return nil, err
	}
	if !permCheck.HasFullRead && permCheck.HasOwnRead {
		owned := make([]*domain.StepStateInfo, 0, len(steps))
		for _, s := range steps {
			if s.Actor == userID {
				owned = append(owned, s)
			}
		}
		return owned, nil
	}
	return steps, nil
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

// workflowRunsParam passes queued workflow runs to the step-commit CTE as a
// jsonb array, or NULL (no rows) when the rule evaluation triggered nothing.
func workflowRunsParam(raw []byte) *string {
	if len(raw) == 0 {
		return nil
	}
	v := string(raw)
	return &v
}
