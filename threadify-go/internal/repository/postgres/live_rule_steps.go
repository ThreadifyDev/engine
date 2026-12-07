package postgres

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/threadify/engine/pkg/rulebook"
)

const liveMaxRuleSteps = 2000

// LiveRuleStepRepository stores each thread's ordered rulebook step log in
// PostgreSQL (thread_live_steps) backed by the shared Engine-local
// ThreadMirrorStore.
//
// Steady-state same-Engine reads do ZERO database queries.
// Cross-Engine mutations mark stepsDirty via LISTEN/NOTIFY and trigger a
// minimal PK range scan (WHERE thread_id = $1 AND seq > $2).
type LiveRuleStepRepository struct {
	pool   *pgxpool.Pool
	mirror *ThreadMirrorStore
}

func NewLiveRuleStepRepository(pool *pgxpool.Pool, mirror *ThreadMirrorStore) *LiveRuleStepRepository {
	if mirror == nil {
		mirror = NewThreadMirrorStore()
	}
	return &LiveRuleStepRepository{
		pool:   pool,
		mirror: mirror,
	}
}

// Append adds a step to the end of the thread's live step log and updates the
// local mirror without needing a follow-up read.
func (r *LiveRuleStepRepository) Append(ctx context.Context, threadID string, step rulebook.Step) error {
	raw, err := json.Marshal(step)
	if err != nil {
		return fmt.Errorf("encode rule step: %w", err)
	}
	var seq int64
	err = r.pool.QueryRow(ctx,
		`INSERT INTO thread_live_steps (thread_id, step_json) VALUES ($1, $2::jsonb) RETURNING seq`,
		threadID, raw,
	).Scan(&seq)
	if err != nil {
		return fmt.Errorf("append rule step: %w", err)
	}
	r.mirror.AppendStep(threadID, seq, step, 0)
	return nil
}

// List returns the thread's steps oldest first.
// Zero DB queries when this Engine's mirror is clean; delta-fetch only on miss or remote change.
func (r *LiveRuleStepRepository) List(ctx context.Context, threadID string) ([]rulebook.Step, error) {
	if steps, ok := r.mirror.GetCleanSteps(threadID); ok {
		return steps, nil
	}

	startEpoch := r.mirror.Epoch()
	sinceSeq, base := r.mirror.GetStepsWatermark(threadID)

	rows, err := r.pool.Query(ctx, `
		SELECT seq, step_json
		FROM (
			SELECT seq, step_json
			FROM thread_live_steps
			WHERE thread_id = $1 AND seq > $2
			ORDER BY seq DESC
			LIMIT $3
		) recent
		ORDER BY seq ASC`,
		threadID, sinceSeq, liveMaxRuleSteps,
	)
	if err != nil {
		return nil, fmt.Errorf("list rule steps: %w", err)
	}
	defer rows.Close()

	newLastSeq := sinceSeq
	var delta []rulebook.Step
	for rows.Next() {
		var seq int64
		var raw []byte
		if err := rows.Scan(&seq, &raw); err != nil {
			return nil, fmt.Errorf("scan rule step: %w", err)
		}
		var step rulebook.Step
		if err := json.Unmarshal(raw, &step); err != nil {
			return nil, fmt.Errorf("decode rule step: %w", err)
		}
		delta = append(delta, step)
		if seq > newLastSeq {
			newLastSeq = seq
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate rule steps: %w", err)
	}

	combined := append(base, delta...)
	if combined == nil {
		combined = []rulebook.Step{}
	}
	if len(combined) > liveMaxRuleSteps {
		combined = combined[len(combined)-liveMaxRuleSteps:]
	}

	r.mirror.StoreSteps(threadID, newLastSeq, combined, startEpoch)

	out := make([]rulebook.Step, len(combined))
	copy(out, combined)
	return out, nil
}
