package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
		StepStatus:   req.Status,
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

// Claim answers a `can` request after its `before` rules allowed it: it reserves
// the step for this invocation once earlier events have finished validating and
// no other invocation of the step is outstanding. Recording the step uses it up.
// Latest returns the validation record of the most recent event of stepName on
// the thread, or nil when the step hasn't been reported yet.
func (r *LiveWaitRepository) Latest(ctx context.Context, threadID, stepName string) (*domain.WaitResult, error) {
	var raw []byte
	err := r.pool.QueryRow(ctx, `
		SELECT payload FROM thread_step_validations
		WHERE thread_id = $1 AND step_name = $2
		ORDER BY created_at DESC, step_id DESC
		LIMIT 1`,
		threadID, stepName,
	).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var result domain.WaitResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

func waitCanReply(req domain.WaitRequest, decision, message string) *domain.WaitResult {
	return &domain.WaitResult{
		Action:       domain.WaitActionCan,
		Status:       "success",
		ThreadID:     req.ThreadID,
		StepName:     req.StepName,
		InvocationID: req.InvocationID,
		Decision:     decision,
		Message:      message,
	}
}

func (r *LiveWaitRepository) Claim(ctx context.Context, req domain.WaitRequest, owner string) (*domain.WaitResult, error) {
	if req.Cancel {
		return r.cancelGrant(ctx, req, owner)
	}
	return r.claimGrant(ctx, req, owner, nil)
}

// LookupGrant returns the deterministic decision for an existing invocation grant
// without mutating state, or (nil, nil) if no grant exists yet.
func (r *LiveWaitRepository) LookupGrant(ctx context.Context, req domain.WaitRequest, owner string, requireEvidence bool) (*domain.WaitResult, error) {
	if r == nil || r.pool == nil || req.ThreadID == "" || req.InvocationID == "" {
		return nil, nil
	}
	var s claimGrantScan
	var hasEvidence bool
	err := r.pool.QueryRow(ctx, `
  SELECT g.owner_id, g.step_name, g.decision, COALESCE(g.bound_step_id, ''), COALESCE(t.status, ''),
         NOT $3::boolean OR EXISTS (
             SELECT 1 FROM thread_profile_decisions d
             WHERE d.thread_id=g.thread_id AND d.invocation_id=g.invocation_id
               AND d.actor=g.owner_id AND d.step_name=g.step_name AND d.decision='allowed'
         )
		FROM thread_step_grants g
		JOIN threads t ON t.id = g.thread_id
		WHERE g.thread_id = $1 AND g.invocation_id = $2`,
		req.ThreadID, req.InvocationID, requireEvidence,
	).Scan(&s.egOwner, &s.egStep, &s.egDecision, &s.egBoundStepID, &s.threadStatus, &hasEvidence)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	s.existingGrant = true
	result := evaluateExistingClaimGrant(req, owner, s)
	if result.Decision == "allowed" && !hasEvidence {
		return waitCanReply(req, "unavailable", "Decision storage unavailable"), nil
	}
	return result, nil
}

func (r *LiveWaitRepository) cancelGrant(ctx context.Context, req domain.WaitRequest, owner string) (*domain.WaitResult, error) {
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
		return waitCanReply(req, "denied", "Unknown invocation"), nil
	}
	if err != nil {
		return nil, err
	}
	if cancelled {
		if r.notifier != nil {
			r.notifier.NotifyLocal(req.ThreadID)
		}
		return waitCanReply(req, "cancelled", "Invocation closed"), nil
	}
	return evaluateUncancelledGrant(req, owner, hasGrant, egOwner, egStep, egDecision, egBoundStepID), nil
}

func evaluateUncancelledGrant(
	req domain.WaitRequest,
	owner string,
	hasGrant bool,
	egOwner, egStep, egDecision, egBoundStepID string,
) *domain.WaitResult {
	if !hasGrant {
		return waitCanReply(req, "denied", "Unknown invocation")
	}
	if egOwner != owner || egStep != req.StepName {
		return waitCanReply(req, "denied", "Invocation belongs to another caller or step")
	}
	if egBoundStepID != "" {
		return waitCanReply(req, "denied", "Reported invocation must finish validation before it can be closed")
	}
	return waitCanReply(req, egDecision, "Invocation closed")
}

type claimGrantScan struct {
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
}

// ClaimProfileGrant makes the grant and its evidence visible together.
func (r *LiveWaitRepository) ClaimProfileGrant(ctx context.Context, req domain.WaitRequest, owner string, rec domain.ProfileDecisionRecord) (*domain.WaitResult, error) {
	if req.Cancel || rec.Decision != "allowed" || rec.ThreadID != req.ThreadID || rec.InvocationID != req.InvocationID || rec.StepName != req.StepName || rec.Actor != owner {
		return nil, errors.New("profile decision does not match the grant")
	}
	rec.Message = grantAllowedMessage
	fields, err := decisionFields(rec)
	if err != nil {
		return nil, err
	}
	return r.claimGrant(ctx, req, owner, fields)
}

const grantAllowedMessage = "Allowed; step reserved for this invocation"

// Only a newly inserted grant writes evidence. Never replace the snapshot
// of an existing invocation with the result of a concurrent evaluation.
const claimEvidenceCTE = `, evidence AS (` + profileDecisionInsert + `
 SELECT $1,$2,$3,$4,'allowed',` + profileDecisionFields + ` FROM ins
)`

const claimGrantCTE = `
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
				thread_id, invocation_id, step_name, owner_id, decision, grant_order, required_steps, created_at, updated_at
			)
			SELECT t.id, $2::varchar, $3::varchar, $4::varchar, 'allowed', GREATEST(t.success_order + 1, $5::bigint), $%d::jsonb, NOW(), NOW()
			FROM t, pv
			WHERE COALESCE(t.status, ` + domain.SQLThreadStatusActive + `) = ` + domain.SQLThreadStatusActive + `
				AND NOT EXISTS (SELECT 1 FROM eg)
				AND NOT pv.has_pend
				AND NOT EXISTS (SELECT 1 FROM ag)
			ON CONFLICT DO NOTHING
			RETURNING invocation_id
		)`

const claimGrantResult = `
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
		LEFT JOIN t ON true`

func (r *LiveWaitRepository) claimGrant(ctx context.Context, req domain.WaitRequest, owner string, evidence []any) (*domain.WaitResult, error) {
	query := claimGrantCTE + claimGrantResult
	if evidence != nil {
		query = claimGrantCTE + claimEvidenceCTE + claimGrantResult
	}
	args := append([]any{req.ThreadID, req.InvocationID, req.StepName, owner, time.Now().UnixMicro()}, evidence...)
	// Profile evidence already occupies $6 through $15 when present.
	args = append(args, req.GrantRequirements)
	query = fmt.Sprintf(query, len(args))
	var s claimGrantScan
	err := r.pool.QueryRow(ctx, query, args...).Scan(
		&s.threadExists, &s.threadDeleted, &s.threadStatus, &s.existingGrant,
		&s.egOwner, &s.egStep, &s.egDecision, &s.egBoundStepID,
		&s.hasUnavailable, &s.hasPending, &s.stepActive, &s.inserted,
	)
	if err != nil {
		return nil, err
	}
	if evidence != nil && s.existingGrant {
		// A second caller may have won since the initial lookup.
		existing, err := r.LookupGrant(ctx, req, owner, true)
		if existing == nil && err == nil {
			return nil, errors.New("profile grant disappeared")
		}
		return existing, err
	}
	return evaluateClaimGrantScan(req, owner, s), nil
}

func evaluateClaimGrantScan(req domain.WaitRequest, owner string, s claimGrantScan) *domain.WaitResult {
	if !s.threadExists {
		if s.threadDeleted {
			return waitCanReply(req, "denied", "thread_deleted: Thread deleted")
		}
		return waitCanReply(req, "unavailable", "Live thread state is unavailable")
	}
	if s.inserted {
		return waitCanReply(req, "allowed", grantAllowedMessage)
	}
	if s.existingGrant {
		return evaluateExistingClaimGrant(req, owner, s)
	}
	return evaluateBlockedClaimGrant(req, s)
}

func evaluateExistingClaimGrant(req domain.WaitRequest, owner string, s claimGrantScan) *domain.WaitResult {
	if s.egOwner != owner || s.egStep != req.StepName {
		return waitCanReply(req, "denied", "Invocation belongs to another caller or step")
	}
	if s.egDecision != "allowed" {
		return waitCanReply(req, "denied", "Invocation has already been consumed or cancelled")
	}
	if s.egBoundStepID != "" {
		return waitCanReply(req, "denied", "Invocation has already been reported")
	}
	if s.threadStatus != "active" {
		return waitCanReply(req, "denied", "Thread is not active")
	}
	return waitCanReply(req, "allowed", "Permission already granted to this invocation")
}

func evaluateBlockedClaimGrant(req domain.WaitRequest, s claimGrantScan) *domain.WaitResult {
	if s.threadStatus != "active" {
		return waitCanReply(req, "denied", "Thread is "+s.threadStatus)
	}
	if s.hasUnavailable {
		return waitCanReply(req, "unavailable", "A recorded event could not be validated; reconcile it before requesting permission")
	}
	if s.hasPending {
		return waitCanReply(req, "pending", "Waiting for recorded events to finish validation")
	}
	return waitCanReply(req, "pending", "Another invocation of this step is outstanding")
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
