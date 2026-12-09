package retention

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/threadify/engine/internal/domain"
	"go.uber.org/zap"
)

const batchSize = 100

// Cleaner removes terminal threads for this Engine's single company. A zero
// retention period disables deletion and preserves historical data indefinitely.
type Cleaner struct {
	pool      *pgxpool.Pool
	companyID string
	logger    *zap.Logger
	stop      chan struct{}
	done      chan struct{}
	ctx       context.Context
	cancel    context.CancelFunc
	startOnce sync.Once
	stopOnce  sync.Once
}

func NewCleaner(pool *pgxpool.Pool, companyID string, logger *zap.Logger) *Cleaner {
	if logger == nil {
		logger = zap.NewNop()
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Cleaner{pool: pool, companyID: companyID, logger: logger, stop: make(chan struct{}), done: make(chan struct{}), ctx: ctx, cancel: cancel}
}

func (c *Cleaner) Start() {
	c.startOnce.Do(func() { go c.run() })
}

func (c *Cleaner) Stop(ctx context.Context) error {
	c.Start()
	c.stopOnce.Do(func() { c.cancel(); close(c.stop) })
	select {
	case <-c.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *Cleaner) run() {
	defer close(c.done)
	run := func() {
		ctx, cancel := context.WithTimeout(c.ctx, 5*time.Minute)
		defer cancel()
		for i := 0; i < 10; i++ {
			deleted, err := c.Sweep(ctx, time.Now().UTC())
			if err != nil {
				c.logger.Error("thread retention sweep failed", zap.Error(err))
				return
			}
			if deleted == 0 {
				return
			}
			c.logger.Info("removed expired terminal threads", zap.Int("count", deleted))
			if deleted < batchSize {
				return
			}
		}
	}
	run()
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-c.stop:
			return
		case <-ticker.C:
			run()
		}
	}
}

// Sweep removes at most one batch of expired terminal threads and their dependent rows
// in a single atomic autocommit CTE query.
func (c *Cleaner) Sweep(ctx context.Context, now time.Time) (int, error) {
	if c.pool == nil || c.companyID == "" {
		return 0, fmt.Errorf("invalid thread retention configuration")
	}
	var (
		days    int
		deleted int
	)
	err := c.pool.QueryRow(ctx, `
		WITH co AS (
			SELECT thread_retention_days AS days
			FROM companies
			WHERE id = $1
		),
		expired AS (
			SELECT t.id
			FROM threads t
			JOIN co ON co.days > 0 AND co.days <= 36500
			WHERE t.company_id = $1
			  AND t.status IN (` + domain.SQLThreadStatusTerminalList + `)
			  AND COALESCE(t.terminal_archived_at, t.updated_at) <
			      ((($2::timestamptz AT TIME ZONE 'UTC') - make_interval(days => co.days)) AT TIME ZONE 'UTC')
			ORDER BY COALESCE(t.terminal_archived_at, t.updated_at), t.id
			LIMIT $3
			FOR UPDATE OF t SKIP LOCKED
		),
		ins_tombstones AS (
			INSERT INTO thread_retention_tombstones(thread_id, company_id, deleted_at, deleted_by, reason, was_running)
			SELECT e.id, $1, NOW(), NULL, 'retention', FALSE
			FROM expired e
			ON CONFLICT(thread_id) DO UPDATE SET
				company_id  = EXCLUDED.company_id,
				deleted_at  = EXCLUDED.deleted_at,
				deleted_by  = EXCLUDED.deleted_by,
				reason      = EXCLUDED.reason,
				was_running = EXCLUDED.was_running
		),
		removed_traces AS (
			DELETE FROM otel_trace_correlations
			WHERE company_id = $1 AND thread_id IN (SELECT id FROM expired)
			RETURNING trace_id
		),
		del_spans AS (
			DELETE FROM otel_span_states
			WHERE company_id = $1 AND trace_id IN (SELECT trace_id FROM removed_traces)
		),
		del_validations AS (
			DELETE FROM thread_validations WHERE thread_id IN (SELECT id FROM expired)
		),
		del_notifications AS (
			DELETE FROM thread_notifications WHERE thread_id IN (SELECT id FROM expired)
		),
		del_step_states AS (
			DELETE FROM thread_step_states WHERE thread_id IN (SELECT id FROM expired)
		),
		del_substeps AS (
			DELETE FROM step_substeps WHERE thread_id IN (SELECT id FROM expired)
		),
		del_threads AS (
			DELETE FROM threads
			WHERE company_id = $1 AND id IN (SELECT id FROM expired)
			RETURNING id
		)
		SELECT co.days, (SELECT COUNT(*) FROM del_threads)::int
		FROM co`,
		c.companyID, now.UTC(), batchSize,
	).Scan(&days, &deleted)
	if err != nil {
		return 0, fmt.Errorf("read company thread retention: %w", err)
	}
	if days < 0 || days > 36500 {
		return 0, fmt.Errorf("invalid company thread retention days: %d", days)
	}
	return deleted, nil
}

// PurgeOptions configures how PurgeThreadsTx records tombstones and cleans up related resources.
type PurgeOptions struct {
	DeletedBy             string
	Reason                string
	WasRunning            map[string]bool
	PruneOrphanedProfiles bool
}

// PurgeResult summarizes what PurgeThreadsTx removed.
type PurgeResult struct {
	Deleted            int
	AffectedProfileIDs []string
}

// PurgeThreadsTx deletes the specified threads and all associated resources inside tx
// in a single multi-CTE SQL statement, recording tombstones so delayed archival messages
// are dropped cleanly.
func PurgeThreadsTx(ctx context.Context, tx pgx.Tx, companyID string, ids []string, opts PurgeOptions) (PurgeResult, error) {
	if len(ids) == 0 {
		return PurgeResult{}, nil
	}
	reason := opts.Reason
	if reason == "" {
		reason = "retention"
	}

	wasRunning := make([]bool, len(ids))
	for i, id := range ids {
		wasRunning[i] = opts.WasRunning[id]
	}

	var result PurgeResult
	// Only a manual delete prunes entity profiles left with no threads, so only it resolves
	// affected_profiles and prunes profiles left with zero remaining threads (excluding $1).
	err := tx.QueryRow(ctx, `
		WITH affected_profiles AS (
			SELECT DISTINCT ep.id
			FROM thread_refs tr
			JOIN entity_profile_type ept ON ept.company_id = $2 AND tr.ref_key = ANY(ept.type)
			JOIN thread_teams tt ON tt.thread_id = tr.thread_id AND tt.team_id = ept.team_id
			JOIN entity_profile ep ON ep.company_id = $2 AND ep.entity_profile_type_id = ept.id AND ep.ref_key = tr.ref_value
			WHERE $5::boolean
			  AND tr.thread_id = ANY($1::text[])
		),
		ins_tombstones AS (
			INSERT INTO thread_retention_tombstones(thread_id, company_id, deleted_at, deleted_by, reason, was_running)
			SELECT u.id, $2, NOW(), NULLIF($3, ''), $4, u.was_running
			FROM unnest($1::text[], $6::boolean[]) AS u(id, was_running)
			ON CONFLICT(thread_id) DO UPDATE SET
				company_id  = EXCLUDED.company_id,
				deleted_at  = EXCLUDED.deleted_at,
				deleted_by  = EXCLUDED.deleted_by,
				reason      = EXCLUDED.reason,
				was_running = EXCLUDED.was_running
		),
		removed_traces AS (
			DELETE FROM otel_trace_correlations
			WHERE company_id = $2 AND thread_id = ANY($1::text[])
			RETURNING trace_id
		),
		del_spans AS (
			DELETE FROM otel_span_states
			WHERE company_id = $2 AND trace_id IN (SELECT trace_id FROM removed_traces)
		),
		del_validations AS (
			DELETE FROM thread_validations WHERE thread_id = ANY($1::text[])
		),
		del_notifications AS (
			DELETE FROM thread_notifications WHERE thread_id = ANY($1::text[])
		),
		del_step_states AS (
			DELETE FROM thread_step_states WHERE thread_id = ANY($1::text[])
		),
		del_substeps AS (
			DELETE FROM step_substeps WHERE thread_id = ANY($1::text[])
		),
		del_threads AS (
			DELETE FROM threads
			WHERE id = ANY($1::text[]) AND company_id = $2
			RETURNING id
		),
		prune_profiles AS (
			DELETE FROM entity_profile ep
			USING entity_profile_type ept
			WHERE $5::boolean
			  AND ep.id IN (SELECT id FROM affected_profiles)
			  AND ep.company_id = $2
			  AND ept.id = ep.entity_profile_type_id
			  AND NOT EXISTS (
				SELECT 1 FROM thread_refs tr
				JOIN threads t ON t.id = tr.thread_id
				JOIN thread_teams tt ON tt.thread_id = tr.thread_id AND tt.team_id = ept.team_id
				WHERE t.company_id = $2
				  AND t.id <> ALL($1::text[])
				  AND tr.ref_key = ANY(ept.type)
				  AND tr.ref_value = ep.ref_key
			  )
		)
		SELECT (SELECT COUNT(*) FROM del_threads)::int,
		       COALESCE((SELECT array_agg(id) FROM affected_profiles), '{}'::text[])`,
		ids, companyID, opts.DeletedBy, reason, opts.PruneOrphanedProfiles, wasRunning,
	).Scan(&result.Deleted, &result.AffectedProfileIDs)
	if err != nil {
		return result, fmt.Errorf("purge threads: %w", err)
	}
	if len(result.AffectedProfileIDs) == 0 {
		result.AffectedProfileIDs = nil
	}
	return result, nil
}
