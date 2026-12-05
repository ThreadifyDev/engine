package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/threadify/engine/internal/domain"
)

// LiveWaitRepository implements domain.WaitRepository using PostgreSQL
// transactions and LISTEN/NOTIFY wakeups.
type LiveWaitRepository struct {
	pool     *pgxpool.Pool
	notifier *LiveNotifier
}

func NewLiveWaitRepository(pool *pgxpool.Pool, notifier *LiveNotifier) *LiveWaitRepository {
	return &LiveWaitRepository{pool: pool, notifier: notifier}
}

func (r *LiveWaitRepository) Begin(ctx context.Context, req *domain.RecordEventCmd, stepID, owner string) error {
	result := domain.WaitResult{
		Action:       "waitFor",
		Status:       "success",
		ThreadID:     req.ThreadID,
		StepName:     req.StepName,
		StepID:       stepID,
		InvocationID: req.InvocationID,
		Decision:     "pending",
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}

	// Fast path: unbound event recording requires only a single atomic upsert (1 round-trip).
	if req.InvocationID == "" {
		_, err := r.pool.Exec(ctx, `
			INSERT INTO thread_step_validations (
				thread_id, step_id, step_name, invocation_id, decision, payload, pending_state, created_at, updated_at
			) VALUES ($1, $2, $3, NULL, 'pending', $4::jsonb, 'pending', NOW(), NOW())
			ON CONFLICT (thread_id, step_id) DO UPDATE SET
				decision = EXCLUDED.decision,
				payload = EXCLUDED.payload,
				pending_state = EXCLUDED.pending_state,
				updated_at = NOW()`,
			req.ThreadID, stepID, req.StepName, raw,
		)
		return err
	}

	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	var grantOwner, grantStep, decision string
	var boundStepID sql.NullString
	err = tx.QueryRow(ctx, `
		SELECT owner_id, step_name, decision, bound_step_id
		FROM thread_step_grants
		WHERE thread_id = $1 AND invocation_id = $2
		FOR UPDATE`,
		req.ThreadID, req.InvocationID,
	).Scan(&grantOwner, &grantStep, &decision, &boundStepID)
	if errors.Is(err, pgx.ErrNoRows) {
		return errors.New("Unknown invocation")
	}
	if err != nil {
		return err
	}
	if grantOwner != owner || grantStep != req.StepName || decision != "allowed" || (boundStepID.Valid && boundStepID.String != "") {
		return errors.New("Invocation is unavailable for this caller")
	}
	if _, err := tx.Exec(ctx, `
		UPDATE thread_step_grants
		SET bound_step_id = $3, updated_at = NOW()
		WHERE thread_id = $1 AND invocation_id = $2`,
		req.ThreadID, req.InvocationID, stepID,
	); err != nil {
		return err
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO thread_step_validations (
			thread_id, step_id, step_name, invocation_id, decision, payload, pending_state, created_at, updated_at
		) VALUES ($1, $2, $3, $4, 'pending', $5::jsonb, 'pending', NOW(), NOW())
		ON CONFLICT (thread_id, step_id) DO UPDATE SET
			decision = EXCLUDED.decision,
			payload = EXCLUDED.payload,
			pending_state = EXCLUDED.pending_state,
			updated_at = NOW()`,
		req.ThreadID, stepID, req.StepName, req.InvocationID, raw,
	); err != nil {
		return err
	}

	return tx.Commit(ctx)
}

func (r *LiveWaitRepository) Complete(ctx context.Context, result domain.WaitResult, clearBarrier bool) error {
	result.Action = "waitFor"
	result.Status = "success"
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}

	var pendingState *string
	if !clearBarrier {
		s := "unavailable"
		pendingState = &s
	}

	// Single atomic CTE: upsert validation result, consume grant (if applicable), and pg_notify in 1 round-trip.
	_, err = r.pool.Exec(ctx, `
		WITH val AS (
			INSERT INTO thread_step_validations (
				thread_id, step_id, step_name, invocation_id, decision, payload, pending_state, created_at, updated_at
			) VALUES ($1, $2, $3, NULLIF($4, ''), $5, $6::jsonb, $7::varchar, NOW(), NOW())
			ON CONFLICT (thread_id, step_id) DO UPDATE SET
				decision = EXCLUDED.decision,
				payload = EXCLUDED.payload,
				pending_state = EXCLUDED.pending_state,
				updated_at = NOW()
		),
		gr AS (
			UPDATE thread_step_grants
			SET decision = 'consumed', updated_at = NOW()
			WHERE $8::boolean
			  AND $4 <> ''
			  AND thread_id = $1
			  AND invocation_id = $4
			  AND decision = 'allowed'
		)
		SELECT pg_notify($9, $10)`,
		result.ThreadID, result.StepID, result.StepName, result.InvocationID,
		result.Decision, raw, pendingState, clearBarrier, waitChangesChannel, r.notifier.Payload(result.ThreadID),
	)
	if err != nil {
		return err
	}
	if r.notifier != nil {
		r.notifier.NotifyLocal(result.ThreadID)
	}
	return nil
}

func (r *LiveWaitRepository) Result(ctx context.Context, threadID, stepID string) (*domain.WaitResult, error) {
	var raw []byte
	err := r.pool.QueryRow(ctx, `
		SELECT payload FROM thread_step_validations
		WHERE thread_id = $1 AND step_id = $2`,
		threadID, stepID,
	).Scan(&raw)
	if err != nil {
		return nil, fmt.Errorf("validation result unavailable or expired")
	}
	var result domain.WaitResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

func (r *LiveWaitRepository) Claim(ctx context.Context, req domain.WaitRequest, owner string, graph *domain.ContractGraph) (*domain.WaitResult, error) {
	reply := func(decision, message string) *domain.WaitResult {
		return &domain.WaitResult{
			Action:       "waitFor",
			Status:       "success",
			ThreadID:     req.ThreadID,
			StepName:     req.StepName,
			InvocationID: req.InvocationID,
			Decision:     decision,
			Message:      message,
		}
	}

	var node domain.GraphNode
	if graph != nil {
		node = graph.Graph.Nodes[req.StepName]
	}
	strict := graph != nil && len(graph.Transitions) > 0
	needsGraphChecks := strict || len(node.DependsOn) > 0 || len(node.FreshDependsOn) > 0 ||
		(graph != nil && !slices.Contains(graph.Graph.EntryPoints, req.StepName))

	// Fast single-round-trip CTE path for open graphs (code rulebooks) on non-cancel claims.
	if !req.Cancel && !needsGraphChecks {
		var threadStatus string
		var existingGrant, hasUnavailable, hasPending, stepActive, inserted bool
		err := r.pool.QueryRow(ctx, `
			WITH t AS (
				SELECT id, status, success_order
				FROM threads
				WHERE id = $1
				FOR UPDATE
			),
			eg AS (
				SELECT 1 AS hit FROM thread_step_grants
				WHERE thread_id = $1 AND invocation_id = $2
			),
			pv AS (
				SELECT
					COALESCE(bool_or(pending_state = 'unavailable'), false) AS has_unavail,
					COUNT(*) > 0 AS has_pend
				FROM thread_step_validations
				WHERE thread_id = $1 AND pending_state IS NOT NULL
			),
			ag AS (
				SELECT 1 AS hit FROM thread_step_grants
				WHERE thread_id = $1 AND step_name = $3 AND decision = 'allowed'
				LIMIT 1
			),
			ins AS (
				INSERT INTO thread_step_grants (
					thread_id, invocation_id, step_name, owner_id, decision, grant_order, created_at, updated_at
				)
				SELECT t.id, $2::varchar, $3::varchar, $4::varchar, 'allowed', GREATEST(t.success_order + 1, $5::bigint), NOW(), NOW()
				FROM t, pv
				WHERE t.status = 'active'
				  AND NOT EXISTS (SELECT 1 FROM eg)
				  AND NOT pv.has_pend
				  AND NOT EXISTS (SELECT 1 FROM ag)
				ON CONFLICT DO NOTHING
				RETURNING invocation_id
			)
			SELECT
				t.status,
				EXISTS (SELECT 1 FROM eg),
				(SELECT has_unavail FROM pv),
				(SELECT has_pend FROM pv),
				EXISTS (SELECT 1 FROM ag),
				EXISTS (SELECT 1 FROM ins)
			FROM t`,
			req.ThreadID, req.InvocationID, req.StepName, owner, time.Now().UnixMicro(),
		).Scan(&threadStatus, &existingGrant, &hasUnavailable, &hasPending, &stepActive, &inserted)
		if errors.Is(err, pgx.ErrNoRows) {
			if r.isThreadDeleted(ctx, req.ThreadID) {
				return reply("denied", "thread_deleted: Thread deleted"), nil
			}
			return reply("unavailable", "Live thread state is unavailable"), nil
		}
		if err != nil {
			return nil, err
		}
		if inserted {
			return reply("allowed", "Flow prerequisites satisfied; invocation claimed"), nil
		}
		if !existingGrant {
			if threadStatus != "active" {
				return reply("denied", "Thread is "+threadStatus), nil
			}
			if hasUnavailable {
				return reply("unavailable", "A recorded event could not be validated; reconcile it before requesting permission"), nil
			}
			if hasPending {
				return reply("pending", "Waiting for recorded events to finish validation"), nil
			}
			if stepActive {
				return reply("pending", "Another invocation of this step is outstanding"), nil
			}
		}
		// Fall through to full transaction path for existing-grant re-reads or races.
	}

	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	var threadStatus string
	var successOrder, lastValidatedSuccess int64
	err = tx.QueryRow(ctx, `
		SELECT status, success_order, last_validated_success
		FROM threads
		WHERE id = $1
		FOR UPDATE`,
		req.ThreadID,
	).Scan(&threadStatus, &successOrder, &lastValidatedSuccess)
	if errors.Is(err, pgx.ErrNoRows) {
		if req.Cancel {
			return reply("denied", "Unknown invocation"), nil
		}
		if r.isThreadDeleted(ctx, req.ThreadID) {
			return reply("denied", "thread_deleted: Thread deleted"), nil
		}
		return reply("unavailable", "Live thread state is unavailable"), nil
	}
	if err != nil {
		return nil, err
	}

	// Check existing grant for this invocation ID.
	var grantOwner, grantStep, grantDecision string
	var boundStepID sql.NullString
	err = tx.QueryRow(ctx, `
		SELECT owner_id, step_name, decision, bound_step_id
		FROM thread_step_grants
		WHERE thread_id = $1 AND invocation_id = $2`,
		req.ThreadID, req.InvocationID,
	).Scan(&grantOwner, &grantStep, &grantDecision, &boundStepID)
	if err == nil {
		if grantOwner != owner || grantStep != req.StepName {
			return reply("denied", "Invocation belongs to another caller or step"), nil
		}
		if req.Cancel {
			if boundStepID.Valid && boundStepID.String != "" {
				return reply("denied", "Reported invocation must finish validation before it can be closed"), nil
			}
			if grantDecision == "allowed" {
				if _, err := tx.Exec(ctx, `
					UPDATE thread_step_grants
					SET decision = 'cancelled', updated_at = NOW()
					WHERE thread_id = $1 AND invocation_id = $2`,
					req.ThreadID, req.InvocationID,
				); err != nil {
					return nil, err
				}
				if r.notifier != nil {
					if err := r.notifier.NotifyTx(ctx, tx, req.ThreadID); err != nil {
						return nil, err
					}
				}
				if err := tx.Commit(ctx); err != nil {
					return nil, err
				}
				if r.notifier != nil {
					r.notifier.NotifyLocal(req.ThreadID)
				}
				return reply("cancelled", "Invocation closed; consumed prerequisites are not restored"), nil
			}
			return reply(grantDecision, "Invocation closed; consumed prerequisites are not restored"), nil
		}
		if grantDecision != "allowed" {
			return reply("denied", "Invocation has already been consumed or cancelled"), nil
		}
		if boundStepID.Valid && boundStepID.String != "" {
			return reply("denied", "Invocation has already been reported"), nil
		}
		if threadStatus != "active" {
			return reply("denied", "Thread is not active"), nil
		}
		return reply("allowed", "Permission already granted to this invocation"), nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}

	if req.Cancel {
		return reply("denied", "Unknown invocation"), nil
	}
	if threadStatus != "active" {
		return reply("denied", "Thread is "+threadStatus), nil
	}

	// Check pending validation barriers.
	rows, err := tx.Query(ctx, `
		SELECT pending_state FROM thread_step_validations
		WHERE thread_id = $1 AND pending_state IS NOT NULL`,
		req.ThreadID,
	)
	if err != nil {
		return nil, err
	}
	hasPending := false
	hasUnavailable := false
	for rows.Next() {
		var state string
		if err := rows.Scan(&state); err != nil {
			rows.Close()
			return nil, err
		}
		hasPending = true
		if state == "unavailable" {
			hasUnavailable = true
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if hasUnavailable {
		return reply("unavailable", "A recorded event could not be validated; reconcile it before requesting permission"), nil
	}
	if hasPending {
		return reply("pending", "Waiting for recorded events to finish validation"), nil
	}

	// Check active grants on this step (or any step in strict mode).
	grantRows, err := tx.Query(ctx, `
		SELECT step_name FROM thread_step_grants
		WHERE thread_id = $1 AND decision = 'allowed'`,
		req.ThreadID,
	)
	if err != nil {
		return nil, err
	}
	activeCount := 0
	stepActive := false
	for grantRows.Next() {
		var s string
		if err := grantRows.Scan(&s); err != nil {
			grantRows.Close()
			return nil, err
		}
		activeCount++
		if s == req.StepName {
			stepActive = true
		}
	}
	grantRows.Close()
	if err := grantRows.Err(); err != nil {
		return nil, err
	}
	if stepActive {
		return reply("pending", "Another invocation of this step is outstanding"), nil
	}
	if strict && activeCount > 0 {
		return reply("pending", "Another guarded transition is outstanding"), nil
	}

	var latestOrder, lastStepOrder int64
	if needsGraphChecks {
		successful := make(map[string]int64)
		var latestStep string
		ctxRows, err := tx.Query(ctx, `
			SELECT step_name, validation_order
			FROM thread_successful_contexts
			WHERE thread_id = $1`,
			req.ThreadID,
		)
		if err != nil {
			return nil, err
		}
		for ctxRows.Next() {
			var sName string
			var ord int64
			if err := ctxRows.Scan(&sName, &ord); err != nil {
				ctxRows.Close()
				return nil, err
			}
			successful[sName] = ord
			if ord > latestOrder {
				latestOrder = ord
				latestStep = sName
			}
		}
		ctxRows.Close()
		if err := ctxRows.Err(); err != nil {
			return nil, err
		}
		if lastValidatedSuccess > latestOrder {
			return reply("unavailable", "Successful validation snapshots are incomplete"), nil
		}
		if latestStep == "" {
			if !slices.Contains(graph.Graph.EntryPoints, req.StepName) {
				return reply("pending", "Waiting for an entry step"), nil
			}
		} else if strict {
			allowed := false
			for _, t := range graph.Transitions {
				if t.From == latestStep && slices.Contains(t.To, req.StepName) {
					allowed = true
					break
				}
			}
			if !allowed {
				return reply("pending", "Waiting for a permitted preceding step"), nil
			}
		}
		for _, dep := range node.DependsOn {
			if successful[dep] == 0 {
				return reply("pending", "Waiting for successful step "+dep), nil
			}
		}
		if len(node.FreshDependsOn) > 0 {
			_ = tx.QueryRow(ctx, `
				SELECT last_order FROM thread_step_invocation_order
				WHERE thread_id = $1 AND step_name = $2`,
				req.ThreadID, req.StepName,
			).Scan(&lastStepOrder)
			for _, dep := range node.FreshDependsOn {
				if successful[dep] <= lastStepOrder {
					return reply("pending", "Waiting for a fresh successful invocation of "+dep), nil
				}
			}
		}
	}

	nextOrder := time.Now().UnixMicro()
	if latestOrder+1 > nextOrder {
		nextOrder = latestOrder + 1
	}
	if lastStepOrder+1 > nextOrder {
		nextOrder = lastStepOrder + 1
	}
	if successOrder+1 > nextOrder {
		nextOrder = successOrder + 1
	}

	if _, err := tx.Exec(ctx, `UPDATE threads SET success_order = $2 WHERE id = $1`, req.ThreadID, nextOrder); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO thread_step_invocation_order (thread_id, step_name, last_order)
		VALUES ($1, $2, $3)
		ON CONFLICT (thread_id, step_name) DO UPDATE SET last_order = EXCLUDED.last_order`,
		req.ThreadID, req.StepName, nextOrder,
	); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO thread_step_grants (
			thread_id, invocation_id, step_name, owner_id, decision, grant_order, created_at, updated_at
		) VALUES ($1, $2, $3, $4, 'allowed', $5, NOW(), NOW())`,
		req.ThreadID, req.InvocationID, req.StepName, owner, nextOrder,
	); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return reply("allowed", "Flow prerequisites satisfied; invocation claimed"), nil
}

func (r *LiveWaitRepository) isThreadDeleted(ctx context.Context, threadID string) bool {
	if r == nil || r.pool == nil || threadID == "" {
		return false
	}
	var deleted bool
	err := r.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM thread_retention_tombstones WHERE thread_id = $1)`, threadID).Scan(&deleted)
	return err == nil && deleted
}

func (r *LiveWaitRepository) Watch(ctx context.Context, threadID string) (<-chan interface{}, func(), error) {
	if r.notifier == nil {
		return nil, nil, errors.New("live notifier unavailable")
	}
	return r.notifier.Watch(ctx, threadID)
}

// CancelThreadWaits resolves any pending validation barriers and open step grants for threadID
// and notifies waiting callers so they unblock immediately instead of waiting for timeout.
func (r *LiveWaitRepository) CancelThreadWaits(ctx context.Context, threadID, decision, message string) error {
	if r == nil || r.pool == nil || threadID == "" {
		return nil
	}
	if decision == "" {
		decision = "cancelled"
	}
	notifyPayload := ""
	if r.notifier != nil {
		notifyPayload = r.notifier.Payload(threadID)
	}
	var count int
	err := r.pool.QueryRow(ctx, `
		WITH upd AS (
			UPDATE thread_step_validations
			SET decision = $2,
			    payload = jsonb_build_object(
			        'action', 'waitFor',
			        'status', 'success',
			        'threadId', thread_id,
			        'stepName', step_name,
			        'stepId', step_id,
			        'invocationId', COALESCE(invocation_id, ''),
			        'decision', $2::text,
			        'message', $3::text
			    ),
			    pending_state = NULL,
			    updated_at = NOW()
			WHERE thread_id = $1 AND pending_state IS NOT NULL
			RETURNING step_id
		),
		gr AS (
			UPDATE thread_step_grants
			SET decision = 'cancelled', updated_at = NOW()
			WHERE thread_id = $1 AND decision = 'allowed'
		)
		SELECT (SELECT count(*) FROM upd), pg_notify($4, $5)`,
		threadID, decision, message, waitChangesChannel, notifyPayload,
	).Scan(&count, new(interface{}))
	if err != nil {
		return err
	}
	if r.notifier != nil {
		r.notifier.NotifyLocal(threadID)
	}
	return nil
}
