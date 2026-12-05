package retention

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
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

// Sweep removes at most one batch of expired terminal threads and their dependent rows.
func (c *Cleaner) Sweep(ctx context.Context, now time.Time) (int, error) {
	if c.pool == nil || c.companyID == "" {
		return 0, fmt.Errorf("invalid thread retention configuration")
	}
	var days int
	if err := c.pool.QueryRow(ctx, `SELECT thread_retention_days FROM companies WHERE id=$1`, c.companyID).Scan(&days); err != nil {
		return 0, fmt.Errorf("read company thread retention: %w", err)
	}
	if days == 0 {
		return 0, nil
	}
	if days < 0 || days > 36500 {
		return 0, fmt.Errorf("invalid company thread retention days: %d", days)
	}
	cutoff := now.UTC().AddDate(0, 0, -days)
	tx, err := c.pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin thread retention sweep: %w", err)
	}
	defer func() {
		rollbackCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(rollbackCtx)
	}()
	rows, err := tx.Query(ctx, `SELECT id FROM threads
		WHERE company_id=$1 AND status IN ('completed','cancelled','closed','failed')
		AND COALESCE(terminal_archived_at,updated_at) < $2
		ORDER BY COALESCE(terminal_archived_at,updated_at),id LIMIT $3 FOR UPDATE SKIP LOCKED`, c.companyID, cutoff, batchSize)
	if err != nil {
		return 0, fmt.Errorf("select expired threads: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, nil
	}
	res, err := PurgeThreadsTx(ctx, tx, c.companyID, ids, PurgeOptions{Reason: "retention"})
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit thread retention sweep: %w", err)
	}
	return res.Deleted, nil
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

// PurgeThreadsTx deletes the specified threads and all associated resources inside tx,
// recording tombstones so delayed archival messages are dropped cleanly.
func PurgeThreadsTx(ctx context.Context, tx pgx.Tx, companyID string, ids []string, opts PurgeOptions) (PurgeResult, error) {
	if len(ids) == 0 {
		return PurgeResult{}, nil
	}
	reason := opts.Reason
	if reason == "" {
		reason = "retention"
	}

	var result PurgeResult
	var err error
	// Only a manual delete prunes entity profiles left with no threads, so only it needs to know
	// which profiles the deleted threads touched. Retention keeps profiles: it runs unattended,
	// and a profile can carry a name someone gave it by hand.
	if opts.PruneOrphanedProfiles {
		profileRows, queryErr := tx.Query(ctx, `
			SELECT DISTINCT ep.id
			FROM thread_refs tr
			JOIN entity_profile_type ept ON ept.company_id = $2 AND tr.ref_key = ANY(ept.type)
			JOIN thread_teams tt ON tt.thread_id = tr.thread_id AND tt.team_id = ept.team_id
			JOIN entity_profile ep ON ep.company_id = $2 AND ep.entity_profile_type_id = ept.id AND ep.ref_key = tr.ref_value
			WHERE tr.thread_id = ANY($1::text[])`,
			ids, companyID,
		)
		if queryErr != nil {
			return result, fmt.Errorf("lookup affected entity profiles: %w", queryErr)
		}
		for profileRows.Next() {
			var pid string
			if scanErr := profileRows.Scan(&pid); scanErr != nil {
				profileRows.Close()
				return result, scanErr
			}
			result.AffectedProfileIDs = append(result.AffectedProfileIDs, pid)
		}
		if rowsErr := profileRows.Err(); rowsErr != nil {
			profileRows.Close()
			return result, rowsErr
		}
		profileRows.Close()
	}

	wasRunning := make([]bool, len(ids))
	for i, id := range ids {
		wasRunning[i] = opts.WasRunning[id]
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO thread_retention_tombstones(thread_id, company_id, deleted_at, deleted_by, reason, was_running)
		SELECT u.id, $2, NOW(), NULLIF($3, ''), $4, u.was_running
		FROM unnest($1::text[], $5::boolean[]) AS u(id, was_running)
		ON CONFLICT(thread_id) DO UPDATE SET
			company_id  = EXCLUDED.company_id,
			deleted_at  = EXCLUDED.deleted_at,
			deleted_by  = EXCLUDED.deleted_by,
			reason      = EXCLUDED.reason,
			was_running = EXCLUDED.was_running`,
		ids, companyID, opts.DeletedBy, reason, wasRunning,
	)
	if err != nil {
		return result, fmt.Errorf("record deleted thread tombstones: %w", err)
	}

	if _, err := tx.Exec(ctx, `
		WITH removed_traces AS (
			DELETE FROM otel_trace_correlations
			WHERE company_id = $2 AND thread_id = ANY($1::text[])
			RETURNING trace_id
		)
		DELETE FROM otel_span_states
		WHERE company_id = $2 AND trace_id IN (SELECT trace_id FROM removed_traces)`,
		ids, companyID,
	); err != nil {
		return result, fmt.Errorf("delete otel correlations: %w", err)
	}

	for _, table := range []string{"thread_validations", "thread_notifications", "thread_step_states", "step_substeps"} {
		if _, err := tx.Exec(ctx, "DELETE FROM "+table+" WHERE thread_id=ANY($1::text[])", ids); err != nil {
			return result, fmt.Errorf("delete %s: %w", table, err)
		}
	}

	tag, err := tx.Exec(ctx, `DELETE FROM threads WHERE id=ANY($1::text[]) AND company_id=$2`, ids, companyID)
	if err != nil {
		return result, fmt.Errorf("delete threads: %w", err)
	}
	result.Deleted = int(tag.RowsAffected())

	if opts.PruneOrphanedProfiles && len(result.AffectedProfileIDs) > 0 {
		if _, err := tx.Exec(ctx, `
			DELETE FROM entity_profile ep
			USING entity_profile_type ept
			WHERE ep.id = ANY($1::text[])
			  AND ep.company_id = $2
			  AND ept.id = ep.entity_profile_type_id
			  AND NOT EXISTS (
				SELECT 1 FROM thread_refs tr
				JOIN threads t ON t.id = tr.thread_id
				JOIN thread_teams tt ON tt.thread_id = tr.thread_id AND tt.team_id = ept.team_id
				WHERE t.company_id = $2
				  AND tr.ref_key = ANY(ept.type)
				  AND tr.ref_value = ep.ref_key
			  )`,
			result.AffectedProfileIDs, companyID,
		); err != nil {
			return result, fmt.Errorf("prune orphaned entity profiles: %w", err)
		}
	}

	return result, nil
}
