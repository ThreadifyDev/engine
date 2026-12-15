package postgres

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/pkg/rulebook"
)

type stubRuleStepLister struct {
	steps map[string][]rulebook.Step
}

func (s *stubRuleStepLister) List(_ context.Context, threadID string) ([]rulebook.Step, error) {
	return s.steps[threadID], nil
}

func TestThreadRelationsPostgresLiveAndBacktest(t *testing.T) {
	dsn := os.Getenv("THREADIFY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set THREADIFY_TEST_DATABASE_URL to test real PostgreSQL")
	}

	ctx := context.Background()
	admin, err := pgxpool.New(ctx, dsn)
	require.NoError(t, err)
	defer admin.Close()

	schema := fmt.Sprintf("thread_relations_test_%d", time.Now().UnixNano())
	_, err = admin.Exec(ctx, "CREATE SCHEMA "+schema)
	require.NoError(t, err)
	defer func() { _, _ = admin.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE") }()

	cfg, err := pgxpool.ParseConfig(dsn)
	require.NoError(t, err)
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	defer pool.Close()

	_, err = pool.Exec(ctx, `
CREATE TABLE threads (
  id text PRIMARY KEY,
  label text,
  rulebook_id text,
  rulebook_name text,
  rulebook_version int,
  owner_id text,
  company_id text NOT NULL,
  status text,
  error text,
  created_at timestamptz NOT NULL,
  updated_at timestamptz NOT NULL,
  completed_at timestamptz
);
CREATE TABLE thread_tags (
  thread_id text NOT NULL,
  tag text NOT NULL
);
CREATE TABLE thread_refs (
  thread_id text NOT NULL,
  ref_key text NOT NULL,
  ref_value text NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE thread_activities (
  thread_id text NOT NULL,
  activity_type text NOT NULL,
  actor text,
  actor_service text,
  status text,
  payload jsonb,
  recorded_at timestamp NOT NULL
);

INSERT INTO threads (id, label, rulebook_name, rulebook_version, company_id, status, created_at, updated_at, completed_at) VALUES
  ('parent-1', 'Order 1', 'order', 1, 'co-a', 'completed', '2026-11-28T10:00:00Z', '2026-11-28T10:20:00Z', '2026-11-28T10:20:00Z'),
  ('child-ship', 'Ship 1', 'shipment', 1, 'co-a', 'active', '2026-11-28T10:05:00Z', '2026-11-28T10:06:00Z', NULL),
  ('child-refund', 'Refund 1', 'refund', 1, 'co-a', 'completed', '2026-11-28T10:15:00Z', '2026-11-28T10:18:00Z', '2026-11-28T10:18:00Z'),
  ('child-other-tenant', 'Leak', 'shipment', 1, 'co-b', 'active', '2026-11-28T10:07:00Z', '2026-11-28T10:07:00Z', NULL),
  ('rev-parent', 'Reverse Parent', 'order', 1, 'co-a', 'active', '2026-11-28T10:00:00Z', '2026-11-28T10:01:00Z', NULL),
  ('rev-child', 'Reverse Child', 'shipment', 1, 'co-a', 'active', '2026-11-28T10:02:00Z', '2026-11-28T10:02:00Z', NULL);

INSERT INTO thread_tags (thread_id, tag) VALUES ('parent-1', 'vip');

INSERT INTO thread_refs (thread_id, ref_key, ref_value, created_at) VALUES
  ('child-ship', 'linkedThread:parent', 'parent-1', '2026-11-28T10:05:00Z'),
  ('child-refund', 'linkedThread:parent', 'parent-1', '2026-11-28T10:15:00Z'),
  ('child-other-tenant', 'linkedThread:parent', 'parent-1', '2026-11-28T10:07:00Z'),
  ('rev-parent', 'linkedThread:child', 'rev-child', '2026-11-28T10:02:00Z');

INSERT INTO thread_activities (thread_id, activity_type, actor, actor_service, payload, recorded_at) VALUES
  ('parent-1', 'step_recorded', 'svc-pay', 'payments', '{"step_name":"payment_captured","status":"success","context":{"amount":100},"timestamp":"2026-11-28T10:01:00Z"}', '2026-11-28T10:01:00Z'),
  ('parent-1', 'step_recorded', 'svc-ord', 'orders', '{"step_name":"order_closed","status":"success","context":{},"timestamp":"2026-11-28T10:19:00Z"}', '2026-11-28T10:19:00Z'),
  ('child-refund', 'step_recorded', 'svc-pay', 'payments', '{"step_name":"refund_issued","status":"success","context":{},"timestamp":"2026-11-28T10:16:00Z"}', '2026-11-28T10:16:00Z');
INSERT INTO thread_activities (thread_id, activity_type, actor, actor_service, status, payload, recorded_at) VALUES
  ('child-ship', 'step_recorded', 'svc-ship', 'shipping', 'failed', '{"step_name":"label_created","idempotency_key":"label-1","context":{}}', '2026-11-28T10:06:00Z');
`)
	require.NoError(t, err)

	// 1. Live provider: prefers RuleStepLister and falls back to thread_activities.
	lister := &stubRuleStepLister{
		steps: map[string][]rulebook.Step{
			"child-ship": {{Name: "label_created_live", Status: "success", At: "2026-11-28T10:06:00Z"}},
		},
	}
	live := NewLiveThreadRelationProvider(pool, lister).ForCompany("co-a")
	require.NotNil(t, live)

	parent, err := live.Parent(ctx, "child-ship", map[string]string{"linkedThread:parent": "parent-1"})
	require.NoError(t, err)
	require.NotNil(t, parent)
	require.Equal(t, "parent-1", parent.ID)
	require.Equal(t, "completed", parent.Status)
	require.Equal(t, []string{"vip"}, parent.Tags)
	require.Len(t, parent.Steps, 2) // fell back to thread_activities
	require.Equal(t, "payment_captured", parent.Steps[0].Name)

	// Reverse parent resolution when only parent stored linkedThread:child.
	revParent, err := live.Parent(ctx, "rev-child", map[string]string{})
	require.NoError(t, err)
	require.NotNil(t, revParent)
	require.Equal(t, "rev-parent", revParent.ID)

	// Children: oldest-first, tenant-isolated (co-b excluded), live mirror preferred.
	children, err := live.Children(ctx, "parent-1", map[string]string{}, "")
	require.NoError(t, err)
	require.Len(t, children, 2)
	require.Equal(t, "child-ship", children[0].ID)
	require.Equal(t, "label_created_live", children[0].Steps[0].Name)
	require.Equal(t, "child-refund", children[1].ID)

	// Rulebook filter.
	shipOnly, err := live.Children(ctx, "parent-1", map[string]string{}, "shipment")
	require.NoError(t, err)
	require.Len(t, shipOnly, 1)
	require.Equal(t, "child-ship", shipOnly[0].ID)

	// Direct linkedThread:child resolution on parent.
	revChildren, err := live.Children(ctx, "rev-parent", map[string]string{"linkedThread:child": "rev-child"}, "")
	require.NoError(t, err)
	require.Len(t, revChildren, 1)
	require.Equal(t, "rev-child", revChildren[0].ID)

	// Tenant isolation: co-b cannot read co-a parent.
	otherTenant := NewLiveThreadRelationProvider(pool, lister).ForCompany("co-b")
	leaked, err := otherTenant.Parent(ctx, "child-other-tenant", map[string]string{"linkedThread:parent": "parent-1"})
	require.NoError(t, err)
	require.Nil(t, leaked)

	// 2. Backtest resolver at 10:10:00Z:
	// - parent-1 completed at 10:20 -> clamped to ACTIVE, only payment_captured (10:01) visible
	// - child-refund started at 10:15 -> excluded from children
	asOf := time.Date(2026, 11, 28, 10, 10, 0, 0, time.UTC)
	repo := NewBacktestRepository(pool)
	bt := repo.RelationResolver("co-a", asOf)
	btParent, err := bt.Parent(ctx, "child-ship", map[string]string{"linkedThread:parent": "parent-1"})
	require.NoError(t, err)
	require.NotNil(t, btParent)
	require.Equal(t, "active", btParent.Status)
	require.Len(t, btParent.Steps, 1)
	require.Equal(t, "payment_captured", btParent.Steps[0].Name)

	btChildren, err := bt.Children(ctx, "parent-1", map[string]string{}, "")
	require.NoError(t, err)
	require.Len(t, btChildren, 1)
	require.Equal(t, "child-ship", btChildren[0].ID)
	require.Len(t, btChildren[0].Steps, 1)
	require.Equal(t, "label_created", btChildren[0].Steps[0].Name)
	require.Equal(t, "failed", btChildren[0].Steps[0].Status)
	require.Equal(t, "label-1", btChildren[0].Steps[0].IdempotencyKey)

	batch, err := repo.loadStepsBatchBefore(ctx, []string{"child-ship"}, asOf)
	require.NoError(t, err)
	require.Equal(t, btChildren[0].Steps, batch["child-ship"])
}
