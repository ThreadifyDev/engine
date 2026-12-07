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

	// Single atomic CTE: lock grant row, bind step_id when eligible, and upsert validation barrier in 1 round-trip.
	var grantExists, bound bool
	err = r.pool.QueryRow(ctx, `
		WITH g AS (
			SELECT owner_id, step_name, decision, COALESCE(bound_step_id, '') AS bound_step_id
			FROM thread_step_grants
			WHERE thread_id = $1 AND invocation_id = $4
			FOR UPDATE
		),
		upd AS (
			UPDATE thread_step_grants
			SET bound_step_id = $2, updated_at = NOW()
			FROM g
			WHERE thread_step_grants.thread_id = $1
			  AND thread_step_grants.invocation_id = $4
			  AND g.owner_id = $6
			  AND g.step_name = $3
			  AND g.decision = 'allowed'
			  AND g.bound_step_id = ''
			RETURNING 1 AS ok
		),
		val AS (
			INSERT INTO thread_step_validations (
				thread_id, step_id, step_name, invocation_id, decision, payload, pending_state, created_at, updated_at
			)
			SELECT $1, $2, $3, $4, 'pending', $5::jsonb, 'pending', NOW(), NOW()
			FROM upd
			ON CONFLICT (thread_id, step_id) DO UPDATE SET
				decision = EXCLUDED.decision,
				payload = EXCLUDED.payload,
				pending_state = EXCLUDED.pending_state,
				updated_at = NOW()
		)
		SELECT EXISTS(SELECT 1 FROM g), EXISTS(SELECT 1 FROM upd)`,
		req.ThreadID, stepID, req.StepName, req.InvocationID, raw, owner,
	).Scan(&grantExists, &bound)
	if err != nil {
		return err
	}
	if !grantExists {
		return errors.New("Unknown invocation")
	}
	if !bound {
		return errors.New("Invocation is unavailable for this caller")
	}
	return nil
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

	// Fast single-round-trip CTE path for Cancel requests (never depends on graph state).
	if req.Cancel {
		notifyPayload := ""
		if r.notifier != nil {
			notifyPayload = r.notifier.Payload(req.ThreadID)
		}
		var (
			hasGrant      bool
			egOwner       string
			egStep        string
			egDecision    string
			egBoundStepID string
			cancelled     bool
		)
		err := r.pool.QueryRow(ctx, `
			WITH t AS (
				SELECT id
				FROM threads
				WHERE id = $1
				FOR NO KEY UPDATE
			),
			eg AS (
				SELECT g.owner_id, g.step_name, g.decision, COALESCE(g.bound_step_id, '') AS bound_step_id
				FROM thread_step_grants g, t
				WHERE g.thread_id = t.id AND g.invocation_id = $2
				FOR UPDATE OF g
			),
			upd AS (
				UPDATE thread_step_grants
				SET decision = 'cancelled', updated_at = NOW()
				FROM eg
				WHERE thread_step_grants.thread_id = $1
				  AND thread_step_grants.invocation_id = $2
				  AND eg.owner_id = $4
				  AND eg.step_name = $3
				  AND eg.bound_step_id = ''
				  AND eg.decision = 'allowed'
				RETURNING 1 AS ok
			)
			SELECT
				EXISTS(SELECT 1 FROM eg),
				COALESCE((SELECT owner_id FROM eg), ''),
				COALESCE((SELECT step_name FROM eg), ''),
				COALESCE((SELECT decision FROM eg), ''),
				COALESCE((SELECT bound_step_id FROM eg), ''),
				EXISTS(SELECT 1 FROM upd),
				CASE WHEN EXISTS(SELECT 1 FROM upd) AND $6 <> '' THEN pg_notify($5, $6) END
			FROM t`,
			req.ThreadID, req.InvocationID, req.StepName, owner, waitChangesChannel, notifyPayload,
		).Scan(&hasGrant, &egOwner, &egStep, &egDecision, &egBoundStepID, &cancelled, new(interface{}))
		if errors.Is(err, pgx.ErrNoRows) {
			return reply("denied", "Unknown invocation"), nil
		}
		if err != nil {
			return nil, err
		}
		if !hasGrant {
			return reply("denied", "Unknown invocation"), nil
		}
		if egOwner != owner || egStep != req.StepName {
			return reply("denied", "Invocation belongs to another caller or step"), nil
		}
		if egBoundStepID != "" {
			return reply("denied", "Reported invocation must finish validation before it can be closed"), nil
		}
		if cancelled {
			if r.notifier != nil {
				r.notifier.NotifyLocal(req.ThreadID)
			}
			return reply("cancelled", "Invocation closed; consumed prerequisites are not restored"), nil
		}
		return reply(egDecision, "Invocation closed; consumed prerequisites are not restored"), nil
	}

	// Fast single-round-trip CTE path for open graphs (code rulebooks) on non-cancel claims.
	if !needsGraphChecks {
		var (
			threadExists   bool
			threadDeleted  bool
			threadStatus   string
			existingGrant  bool
			egOwner        string
			egStep         string
			egDecision     string
			egBoundStepID  string
			hasUnavailable bool
			hasPending     bool
			stepActive     bool
			inserted       bool
		)
		err := r.pool.QueryRow(ctx, `
			WITH t AS (
				SELECT id, status, success_order
				FROM threads
				WHERE id = $1
				FOR NO KEY UPDATE
			),
			eg AS (
				SELECT owner_id, step_name, decision, COALESCE(bound_step_id, '') AS bound_step_id
				FROM thread_step_grants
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
				EXISTS (SELECT 1 FROM t),
				CASE WHEN NOT EXISTS (SELECT 1 FROM t)
				     THEN EXISTS (SELECT 1 FROM thread_retention_tombstones WHERE thread_id = $1)
				     ELSE false
				END,
				COALESCE(t.status, ''),
				EXISTS (SELECT 1 FROM eg),
				COALESCE((SELECT owner_id FROM eg), ''),
				COALESCE((SELECT step_name FROM eg), ''),
				COALESCE((SELECT decision FROM eg), ''),
				COALESCE((SELECT bound_step_id FROM eg), ''),
				(SELECT has_unavail FROM pv),
				(SELECT has_pend FROM pv),
				EXISTS (SELECT 1 FROM ag),
				EXISTS (SELECT 1 FROM ins)
			FROM (SELECT 1) dummy
			LEFT JOIN t ON true`,
			req.ThreadID, req.InvocationID, req.StepName, owner, time.Now().UnixMicro(),
		).Scan(
			&threadExists, &threadDeleted, &threadStatus, &existingGrant, &egOwner, &egStep, &egDecision, &egBoundStepID,
			&hasUnavailable, &hasPending, &stepActive, &inserted,
		)
		if err != nil {
			return nil, err
		}
		if !threadExists {
			if threadDeleted {
				return reply("denied", "thread_deleted: Thread deleted"), nil
			}
			return reply("unavailable", "Live thread state is unavailable"), nil
		}
		if inserted {
			return reply("allowed", "Flow prerequisites satisfied; invocation claimed"), nil
		}
		if existingGrant {
			if egOwner != owner || egStep != req.StepName {
				return reply("denied", "Invocation belongs to another caller or step"), nil
			}
			if egDecision != "allowed" {
				return reply("denied", "Invocation has already been consumed or cancelled"), nil
			}
			if egBoundStepID != "" {
				return reply("denied", "Invocation has already been reported"), nil
			}
			if threadStatus != "active" {
				return reply("denied", "Thread is not active"), nil
			}
			return reply("allowed", "Permission already granted to this invocation"), nil
		}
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
		return reply("pending", "Another invocation of this step is outstanding"), nil
	}

	// Single-round-trip CTE path for graph-constrained non-cancel claims (req.Cancel already handled above).
	isEntryPoint := graph == nil || slices.Contains(graph.Graph.EntryPoints, req.StepName)
	var allowedFromSteps []string
	if strict && graph != nil {
		for _, tr := range graph.Transitions {
			if slices.Contains(tr.To, req.StepName) {
				allowedFromSteps = append(allowedFromSteps, tr.From)
			}
		}
	}

	var (
		threadExists         bool
		threadDeleted        bool
		threadStatus         string
		lastValidatedSuccess int64
		existingGrant        bool
		egOwner              string
		egStep               string
		egDecision           string
		egBoundStepID        string
		hasUnavailable       bool
		hasPending           bool
		stepActive           bool
		activeCount          int
		latestStep           string
		latestOrder          int64
		missingDep           string
		missingFreshDep      string
		inserted             bool
	)
	err := r.pool.QueryRow(ctx, `
		WITH t AS (
			SELECT id, status, success_order, last_validated_success
			FROM threads
			WHERE id = $1
			FOR NO KEY UPDATE
		),
		eg AS (
			SELECT owner_id, step_name, decision, COALESCE(bound_step_id, '') AS bound_step_id
			FROM thread_step_grants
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
			SELECT
				COALESCE(bool_or(step_name = $3), false) AS step_active,
				COUNT(*)::int AS active_cnt
			FROM thread_step_grants
			WHERE thread_id = $1 AND decision = 'allowed'
		),
		sc AS MATERIALIZED (
			SELECT step_name, validation_order
			FROM thread_successful_contexts
			WHERE thread_id = $1
		),
		sc_max AS (
			SELECT
				COALESCE((SELECT step_name FROM sc ORDER BY validation_order DESC LIMIT 1), '') AS latest_step,
				COALESCE((SELECT MAX(validation_order) FROM sc), 0) AS latest_ord
		),
		io AS (
			SELECT COALESCE((
				SELECT last_order FROM thread_step_invocation_order
				WHERE thread_id = $1 AND step_name = $3
			), 0) AS last_step_ord
		),
		missing_dep AS (
			SELECT d.dep
			FROM unnest($6::text[]) WITH ORDINALITY AS d(dep, ord)
			WHERE COALESCE((SELECT sc.validation_order FROM sc WHERE sc.step_name = d.dep), 0) <= 0
			ORDER BY d.ord
			LIMIT 1
		),
		missing_fresh AS (
			SELECT d.dep
			FROM unnest($7::text[]) WITH ORDINALITY AS d(dep, ord), io
			WHERE COALESCE((SELECT sc.validation_order FROM sc WHERE sc.step_name = d.dep), 0) <= io.last_step_ord
			ORDER BY d.ord
			LIMIT 1
		),
		eligible AS (
			SELECT t.id,
			       GREATEST($5::bigint, sc_max.latest_ord + 1, io.last_step_ord + 1, t.success_order + 1) AS next_ord
			FROM t, pv, ag, sc_max, io
			WHERE t.status = 'active'
			  AND NOT EXISTS (SELECT 1 FROM eg)
			  AND NOT pv.has_unavail
			  AND NOT pv.has_pend
			  AND NOT ag.step_active
			  AND (NOT $8::boolean OR ag.active_cnt = 0)
			  AND t.last_validated_success <= sc_max.latest_ord
			  AND (CASE
			           WHEN sc_max.latest_step = '' THEN $9::boolean
			           WHEN $8::boolean THEN sc_max.latest_step = ANY($10::text[])
			           ELSE true
			       END)
			  AND NOT EXISTS (SELECT 1 FROM missing_dep)
			  AND NOT EXISTS (SELECT 1 FROM missing_fresh)
		),
		upd_t AS (
			UPDATE threads
			SET success_order = e.next_ord
			FROM eligible e
			WHERE threads.id = e.id
		),
		ins_io AS (
			INSERT INTO thread_step_invocation_order (thread_id, step_name, last_order)
			SELECT e.id, $3::varchar, e.next_ord
			FROM eligible e
			ON CONFLICT (thread_id, step_name) DO UPDATE SET last_order = EXCLUDED.last_order
		),
		ins_gr AS (
			INSERT INTO thread_step_grants (
				thread_id, invocation_id, step_name, owner_id, decision, grant_order, created_at, updated_at
			)
			SELECT e.id, $2::varchar, $3::varchar, $4::varchar, 'allowed', e.next_ord, NOW(), NOW()
			FROM eligible e
			ON CONFLICT DO NOTHING
			RETURNING invocation_id
		)
		SELECT
			EXISTS (SELECT 1 FROM t),
			CASE WHEN NOT EXISTS (SELECT 1 FROM t)
			     THEN EXISTS (SELECT 1 FROM thread_retention_tombstones WHERE thread_id = $1)
			     ELSE false
			END,
			COALESCE(t.status, ''),
			COALESCE(t.last_validated_success, 0),
			EXISTS (SELECT 1 FROM eg),
			COALESCE((SELECT owner_id FROM eg), ''),
			COALESCE((SELECT step_name FROM eg), ''),
			COALESCE((SELECT decision FROM eg), ''),
			COALESCE((SELECT bound_step_id FROM eg), ''),
			(SELECT has_unavail FROM pv),
			(SELECT has_pend FROM pv),
			(SELECT step_active FROM ag),
			(SELECT active_cnt FROM ag),
			(SELECT latest_step FROM sc_max),
			(SELECT latest_ord FROM sc_max),
			COALESCE((SELECT dep FROM missing_dep), ''),
			COALESCE((SELECT dep FROM missing_fresh), ''),
			EXISTS (SELECT 1 FROM ins_gr)
		FROM (SELECT 1) dummy
		LEFT JOIN t ON true`,
		req.ThreadID, req.InvocationID, req.StepName, owner, time.Now().UnixMicro(),
		node.DependsOn, node.FreshDependsOn, strict, isEntryPoint, allowedFromSteps,
	).Scan(
		&threadExists, &threadDeleted, &threadStatus, &lastValidatedSuccess,
		&existingGrant, &egOwner, &egStep, &egDecision, &egBoundStepID,
		&hasUnavailable, &hasPending, &stepActive, &activeCount,
		&latestStep, &latestOrder, &missingDep, &missingFreshDep, &inserted,
	)
	if err != nil {
		return nil, err
	}
	if !threadExists {
		if threadDeleted {
			return reply("denied", "thread_deleted: Thread deleted"), nil
		}
		return reply("unavailable", "Live thread state is unavailable"), nil
	}
	if inserted {
		return reply("allowed", "Flow prerequisites satisfied; invocation claimed"), nil
	}
	if existingGrant {
		if egOwner != owner || egStep != req.StepName {
			return reply("denied", "Invocation belongs to another caller or step"), nil
		}
		if egDecision != "allowed" {
			return reply("denied", "Invocation has already been consumed or cancelled"), nil
		}
		if egBoundStepID != "" {
			return reply("denied", "Invocation has already been reported"), nil
		}
		if threadStatus != "active" {
			return reply("denied", "Thread is not active"), nil
		}
		return reply("allowed", "Permission already granted to this invocation"), nil
	}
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
	if strict && activeCount > 0 {
		return reply("pending", "Another guarded transition is outstanding"), nil
	}
	if lastValidatedSuccess > latestOrder {
		return reply("unavailable", "Successful validation snapshots are incomplete"), nil
	}
	if latestStep == "" {
		if !isEntryPoint {
			return reply("pending", "Waiting for an entry step"), nil
		}
	} else if strict && !slices.Contains(allowedFromSteps, latestStep) {
		return reply("pending", "Waiting for a permitted preceding step"), nil
	}
	if missingDep != "" {
		return reply("pending", "Waiting for successful step "+missingDep), nil
	}
	if missingFreshDep != "" {
		return reply("pending", "Waiting for a fresh successful invocation of "+missingFreshDep), nil
	}
	return reply("pending", "Another invocation of this step is outstanding"), nil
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
