package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/threadify/engine/pkg/rulebook"
)

const liveMaxStoredDenials = 500

// RecordOmittedStep atomically increments the thread's capped omitted_steps
// JSONB counter map in PostgreSQL (at most rulebook.MaxOmittedStepKeys distinct
// step names; overflow rolls into rulebook.OmittedStepsOverflowKey) and updates
// the local mirror.
func (r *LiveRuleStepRepository) RecordOmittedStep(ctx context.Context, threadID, stepName string) (map[string]int64, error) {
	if r == nil || r.pool == nil {
		return nil, errors.New("rule step repository pool unavailable")
	}
	key := strings.TrimSpace(stepName)
	if key == "" {
		key = rulebook.OmittedStepsOverflowKey
	}
	startEpoch := r.mirror.Epoch()
	var raw []byte
	err := r.pool.QueryRow(ctx, `
		UPDATE threads
		SET omitted_steps = CASE
			WHEN COALESCE(omitted_steps, '{}'::jsonb) ? $2 THEN
				jsonb_set(
					COALESCE(omitted_steps, '{}'::jsonb),
					ARRAY[$2],
					to_jsonb(COALESCE((omitted_steps->>$2)::bigint, 0) + 1),
					true
				)
			WHEN $2 <> $4 AND (
				SELECT count(*)
				FROM jsonb_object_keys(COALESCE(omitted_steps, '{}'::jsonb)) k
				WHERE k <> $4
			) >= $3 THEN
				jsonb_set(
					COALESCE(omitted_steps, '{}'::jsonb),
					ARRAY[$4],
					to_jsonb(COALESCE((omitted_steps->>$4)::bigint, 0) + 1),
					true
				)
			ELSE
				jsonb_set(
					COALESCE(omitted_steps, '{}'::jsonb),
					ARRAY[$2],
					'1'::jsonb,
					true
				)
		END,
		updated_at = NOW()
		WHERE id = $1
		RETURNING omitted_steps`,
		threadID, key, rulebook.MaxOmittedStepKeys, rulebook.OmittedStepsOverflowKey,
	).Scan(&raw)
	if err != nil {
		return nil, fmt.Errorf("record omitted step: %w", err)
	}
	out := map[string]int64{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, fmt.Errorf("decode omitted steps: %w", err)
		}
	}
	r.mirror.StoreOmittedSteps(threadID, out, startEpoch)
	return out, nil
}

// GetOmittedSteps returns the thread's capped omitted_steps counter map.
// Steady-state reads hit the clean local mirror with zero DB queries.
func (r *LiveRuleStepRepository) GetOmittedSteps(ctx context.Context, threadID string) (map[string]int64, error) {
	if cached, ok := r.mirror.GetCleanOmittedSteps(threadID); ok {
		return cached, nil
	}
	if r == nil || r.pool == nil {
		return map[string]int64{}, nil
	}
	startEpoch := r.mirror.Epoch()
	var raw []byte
	err := r.pool.QueryRow(ctx,
		`SELECT COALESCE(omitted_steps, '{}'::jsonb) FROM threads WHERE id = $1`,
		threadID,
	).Scan(&raw)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return map[string]int64{}, nil
		}
		return nil, fmt.Errorf("get omitted steps: %w", err)
	}
	out := map[string]int64{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, fmt.Errorf("decode omitted steps: %w", err)
		}
	}
	r.mirror.StoreOmittedSteps(threadID, out, startEpoch)
	return out, nil
}

// RecordDenial appends a denied `can` / disallowed step attempt to thread_denials,
// coalescing consecutive identical (step_name, rule_name, actor) attempts into
// one row (bumping count and last_at) so looping agents cannot bloat the table.
// It returns inserted=true when a new denial row was created (rather than coalesced).
func (r *LiveRuleStepRepository) RecordDenial(ctx context.Context, threadID string, denial rulebook.StepDenial) (bool, error) {
	if r == nil || r.pool == nil {
		return false, errors.New("rule step repository pool unavailable")
	}
	at := time.Now().UTC()
	if denial.LastAt != "" {
		if parsed, err := time.Parse(time.RFC3339Nano, denial.LastAt); err == nil {
			at = parsed.UTC()
		}
	} else if denial.FirstAt != "" {
		if parsed, err := time.Parse(time.RFC3339Nano, denial.FirstAt); err == nil {
			at = parsed.UTC()
		}
	}
	atStr := at.Format(time.RFC3339Nano)
	if denial.FirstAt == "" {
		denial.FirstAt = atStr
	}
	denial.LastAt = atStr
	if denial.Count <= 0 {
		denial.Count = 1
	}

	// Single atomic CTE: if the latest denial row for this thread matches
	// (step_name, rule_name, actor), bump its count & last_at; otherwise insert
	// a new row.
	var inserted bool
	err := r.pool.QueryRow(ctx, `
		WITH latest AS (
			SELECT seq, step_name, rule_name, actor
			FROM thread_denials
			WHERE thread_id = $1
			ORDER BY seq DESC
			LIMIT 1
			FOR UPDATE
		),
		updated AS (
			UPDATE thread_denials d
			SET count = d.count + $6,
			    message = CASE WHEN $4 <> '' THEN $4 ELSE d.message END,
			    last_at = $7
			FROM latest l
			WHERE d.thread_id = $1
			  AND d.seq = l.seq
			  AND l.step_name = $2
			  AND l.rule_name = $3
			  AND l.actor = $5
			RETURNING d.seq
		),
		ins AS (
			INSERT INTO thread_denials (thread_id, step_name, rule_name, message, actor, count, first_at, last_at)
			SELECT $1, $2, $3, $4, $5, $6, $7, $7
			WHERE NOT EXISTS (SELECT 1 FROM updated)
			RETURNING seq
		)
		SELECT EXISTS(SELECT 1 FROM ins)`,
		threadID, denial.Step, denial.Rule, denial.Message, denial.Actor, denial.Count, at,
	).Scan(&inserted)
	if err != nil {
		return false, fmt.Errorf("record denial: %w", err)
	}
	r.mirror.ApplyLocalDenial(threadID, denial, liveMaxStoredDenials)
	return inserted, nil
}

// ListDenials returns the thread's coalesced denied attempts oldest first
// (bounded to the most recent liveMaxStoredDenials entries).
func (r *LiveRuleStepRepository) ListDenials(ctx context.Context, threadID string) ([]rulebook.StepDenial, error) {
	if cached, ok := r.mirror.GetCleanDenials(threadID); ok {
		return cached, nil
	}
	if r == nil || r.pool == nil {
		return []rulebook.StepDenial{}, nil
	}
	startEpoch := r.mirror.Epoch()
	rows, err := r.pool.Query(ctx, `
		SELECT step_name, rule_name, message, actor, count, first_at, last_at
		FROM (
			SELECT seq, step_name, rule_name, message, actor, count, first_at, last_at
			FROM thread_denials
			WHERE thread_id = $1
			ORDER BY seq DESC
			LIMIT $2
		) recent
		ORDER BY seq ASC`,
		threadID, liveMaxStoredDenials,
	)
	if err != nil {
		return nil, fmt.Errorf("list denials: %w", err)
	}
	defer rows.Close()

	out := make([]rulebook.StepDenial, 0)
	for rows.Next() {
		var (
			d       rulebook.StepDenial
			firstAt time.Time
			lastAt  time.Time
		)
		if err := rows.Scan(&d.Step, &d.Rule, &d.Message, &d.Actor, &d.Count, &firstAt, &lastAt); err != nil {
			return nil, fmt.Errorf("scan denial: %w", err)
		}
		d.FirstAt = firstAt.UTC().Format(time.RFC3339Nano)
		d.LastAt = lastAt.UTC().Format(time.RFC3339Nano)
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate denials: %w", err)
	}
	r.mirror.StoreDenials(threadID, out, startEpoch)
	cp := make([]rulebook.StepDenial, len(out))
	copy(cp, out)
	return cp, nil
}

// SetNextSteps persists the thread's active next-step expectations to
// threads.next_steps and updates the local mirror.
func (r *LiveRuleStepRepository) SetNextSteps(ctx context.Context, threadID string, next []rulebook.NextStepExpectation) error {
	if r == nil || r.pool == nil {
		return errors.New("rule step repository pool unavailable")
	}
	if next == nil {
		next = []rulebook.NextStepExpectation{}
	}
	raw, err := json.Marshal(next)
	if err != nil {
		return fmt.Errorf("encode next steps: %w", err)
	}
	startEpoch := r.mirror.Epoch()
	_, err = r.pool.Exec(ctx,
		`UPDATE threads SET next_steps = $2::jsonb, updated_at = NOW() WHERE id = $1`,
		threadID, raw,
	)
	if err != nil {
		return fmt.Errorf("set next steps: %w", err)
	}
	r.mirror.StoreNextSteps(threadID, next, startEpoch)
	return nil
}

// GetNextSteps returns the thread's active next-step expectations.
// Steady-state reads hit the clean local mirror with zero DB queries.
func (r *LiveRuleStepRepository) GetNextSteps(ctx context.Context, threadID string) ([]rulebook.NextStepExpectation, error) {
	if cached, ok := r.mirror.GetCleanNextSteps(threadID); ok {
		return cached, nil
	}
	if r == nil || r.pool == nil {
		return []rulebook.NextStepExpectation{}, nil
	}
	startEpoch := r.mirror.Epoch()
	var raw []byte
	err := r.pool.QueryRow(ctx,
		`SELECT COALESCE(next_steps, '[]'::jsonb) FROM threads WHERE id = $1`,
		threadID,
	).Scan(&raw)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return []rulebook.NextStepExpectation{}, nil
		}
		return nil, fmt.Errorf("get next steps: %w", err)
	}
	out := make([]rulebook.NextStepExpectation, 0)
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, fmt.Errorf("decode next steps: %w", err)
		}
	}
	r.mirror.StoreNextSteps(threadID, out, startEpoch)
	cp := make([]rulebook.NextStepExpectation, len(out))
	copy(cp, out)
	return cp, nil
}
