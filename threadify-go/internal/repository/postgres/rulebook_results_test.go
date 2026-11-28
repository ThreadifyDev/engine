package postgres

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

func TestRulebookVersionResultsPostgres(t *testing.T) {
	dsn := os.Getenv("THREADIFY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set THREADIFY_TEST_DATABASE_URL to test real PostgreSQL")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, dsn)
	require.NoError(t, err)
	defer admin.Close()
	schema := fmt.Sprintf("rulebook_results_test_%d", time.Now().UnixNano())
	_, err = admin.Exec(ctx, "CREATE SCHEMA "+schema)
	require.NoError(t, err)
	defer func() { _, _ = admin.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE") }()
	config, err := pgxpool.ParseConfig(dsn)
	require.NoError(t, err)
	config.ConnConfig.RuntimeParams["search_path"] = schema
	config.ConnConfig.RuntimeParams["timezone"] = "Pacific/Auckland"
	pool, err := pgxpool.NewWithConfig(ctx, config)
	require.NoError(t, err)
	defer pool.Close()

	_, err = pool.Exec(ctx, `
CREATE TABLE threads (id text, label text, company_id text, contract_name text, contract_version int, status text, created_at timestamp);
CREATE TABLE thread_notifications (notification_id text, thread_id text, step_name text, notification_type text,
  violation_type text, severity text, message text, details jsonb, timestamp timestamp);
INSERT INTO threads VALUES
('clean', 'Refund 1', 'a', 'refunds', 2, 'completed', '2026-11-27T10:00:00'),
('broke', 'Refund 2', 'a', 'refunds', 2, 'completed', '2026-11-27T11:00:00'),
('broke-twice', NULL, 'a', 'refunds', 2, 'failed', '2026-11-27T12:00:00'),
('running', 'Refund 4', 'a', 'refunds', 2, 'active', '2026-11-28T09:00:00'),
('running-broke', 'Refund 5', 'a', 'refunds', 2, 'active', '2026-11-28T09:30:00'),
('failed-clean', 'Refund 6', 'a', 'refunds', 2, 'failed', '2026-11-27T13:00:00'),
('old', 'Refund 0', 'a', 'refunds', 2, 'completed', '2026-09-01T00:00:00'),
('v1', 'Refund v1', 'a', 'refunds', 1, 'completed', '2026-11-27T10:00:00'),
('other-tenant', 'Theirs', 'b', 'refunds', 2, 'completed', '2026-11-27T10:00:00'),
('other-rulebook', 'Payment', 'a', 'payments', 2, 'completed', '2026-11-27T10:00:00');
INSERT INTO thread_notifications VALUES
('n1', 'clean', 'global', 'rule.passed', NULL, 'info', 'all end-of-thread rules passed', '{"rulebook":"refunds"}', '2026-11-27T10:05:00'),
('n2', 'broke', 'refund', 'rule.violated', 'rule_violated', 'warning', 'Refund before approval', '{"rule":"approve-first"}', '2026-11-27T11:05:00'),
('n3', 'broke-twice', 'refund', 'rule.violated', 'rule_violated', 'critical', 'Refund before approval', '{"rule":"approve-first"}', '2026-11-27T12:05:00'),
('n4', 'broke-twice', 'refund', 'rule.violated.timeout', 'timeout', 'warning', 'Took too long', '{}', '2026-11-27T12:10:00'),
('n5', 'running-broke', 'approve', 'rule.violated', 'rule_violated', 'warning', 'Approver is the requester', '{"rule":"four-eyes"}', '2026-11-28T09:35:00'),
('n6', 'broke', 'refund', 'step.success', NULL, NULL, 'Step done', '{}', '2026-11-27T11:04:00'),
('n7', 'v1', 'refund', 'rule.violated', 'rule_violated', 'warning', 'Old version', '{"rule":"approve-first"}', '2026-11-27T10:05:00'),
('n8', 'other-tenant', 'refund', 'rule.violated', 'rule_violated', 'warning', 'Not ours', '{"rule":"approve-first"}', '2026-11-27T10:05:00'),
('n9', 'old', 'refund', 'rule.violated', 'rule_violated', 'warning', 'Too old', '{"rule":"approve-first"}', '2026-09-01T00:05:00');`)
	require.NoError(t, err)

	repo := NewBacktestRepository(pool)
	since := time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)
	out, err := repo.VersionResults(ctx, "a", "refunds", 2, since, 2)
	require.NoError(t, err)

	require.Equal(t, RulebookResultCounts{Total: 6, Violated: 3, Clean: 2, Running: 1, Failed: 2}, out.Threads)

	require.Len(t, out.Rules, 3)
	require.Equal(t, "approve-first", out.Rules[0].Rule)
	require.Equal(t, 2, out.Rules[0].Violations)
	require.Equal(t, 2, out.Rules[0].Threads)
	require.Equal(t, "critical", out.Rules[0].Severity)
	require.Equal(t, time.Date(2026, 11, 27, 12, 5, 0, 0, time.UTC), out.Rules[0].LastAt.UTC())
	ruleNames := []string{out.Rules[1].Rule, out.Rules[2].Rule}
	require.ElementsMatch(t, []string{"four-eyes", "timeout"}, ruleNames)

	require.Len(t, out.Recent, 2)
	require.Equal(t, "running-broke", out.Recent[0].ThreadID)
	require.Equal(t, "Refund 5", out.Recent[0].ThreadLabel)
	require.Equal(t, "four-eyes", out.Recent[0].Rule)
	require.Equal(t, "approve", out.Recent[0].StepName)
	require.Equal(t, "broke-twice", out.Recent[1].ThreadID)
	require.Equal(t, "", out.Recent[1].ThreadLabel)
	require.Equal(t, "timeout", out.Recent[1].Rule)

	// A version nothing ran on is empty, not an error.
	out, err = repo.VersionResults(ctx, "a", "refunds", 3, since, 20)
	require.NoError(t, err)
	require.Equal(t, RulebookResultCounts{}, out.Threads)
	require.Empty(t, out.Rules)
	require.Empty(t, out.Recent)
}
