package archiver

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// Uses a private schema and the real PostgreSQL ON CONFLICT behavior that mocks
// cannot reproduce. Rejoins must not poison a whole persistence batch.
func TestWriteThreadAccess_RepeatedJoins(t *testing.T) {
	dsn := os.Getenv("THREADIFY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires explicitly supplied test PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	admin, err := pgxpool.New(ctx, dsn)
	require.NoError(t, err)
	defer admin.Close()
	schema := "join_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	_, err = admin.Exec(ctx, "CREATE SCHEMA "+schema)
	require.NoError(t, err)
	defer admin.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
	cfg, err := pgxpool.ParseConfig(dsn)
	require.NoError(t, err)
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	defer pool.Close()
	_, err = pool.Exec(ctx, `CREATE TABLE teams(id text PRIMARY KEY,is_default bool NOT NULL DEFAULT false);
 CREATE TABLE users(id text PRIMARY KEY,team_id text NOT NULL REFERENCES teams(id));
 CREATE TABLE service_accounts(id text PRIMARY KEY,team_id text NOT NULL REFERENCES teams(id));
 CREATE TABLE threads(id text PRIMARY KEY);
 CREATE TABLE thread_access(thread_id text,user_id text,roles jsonb,runtime_role text,permissions text[],granted_by text,granted_at timestamptz,status text, UNIQUE(thread_id,user_id));
 CREATE TABLE thread_teams(thread_id text NOT NULL REFERENCES threads(id) ON DELETE CASCADE,team_id text NOT NULL REFERENCES teams(id),source text NOT NULL DEFAULT 'starter',added_at timestamp NOT NULL DEFAULT NOW(),PRIMARY KEY(thread_id,team_id));
 CREATE OR REPLACE FUNCTION threadify_principal_team(p TEXT) RETURNS TEXT LANGUAGE sql STABLE AS $$ SELECT team_id FROM service_accounts WHERE id = p UNION ALL SELECT team_id FROM users WHERE id = p LIMIT 1 $$;
 INSERT INTO teams VALUES('team-default',true),('team-wh',false),('team-ext',false);
 INSERT INTO service_accounts VALUES('orders','team-default'),('warehouse','team-wh'),('partner','team-ext');
 INSERT INTO threads VALUES('thread-a'),('thread-b');`)
	require.NoError(t, err)
	event := func(thread, user, role, status string) StreamEvent {
		return StreamEvent{Data: map[string]string{"threadId": thread, "userId": user, "roles": "[\"warehouse\"]", "runtime_role": role, "permissions": "[]", "grantedBy": "orders", "grantedAt": time.Now().UTC().Format(time.RFC3339Nano), "status": status}}
	}
	events := []StreamEvent{
		event("thread-a", "orders", "owner", "active"),
		event("thread-a", "warehouse", "observer", "active"),
		event("thread-a", "warehouse", "participant", "active"),
		event("thread-b", "warehouse", "observer", "active"),
		event("thread-b", "partner", "external", "active"),
		event("thread-a", "orders", "owner", "revoked"),
	}
	writer := NewPostgresWriter(pool, zap.NewNop())
	require.NoError(t, writer.WriteThreadAccess(ctx, events))
	// Retrying an acknowledged-late batch must also be idempotent.
	require.NoError(t, writer.WriteThreadAccess(ctx, events))
	var count int
	require.NoError(t, pool.QueryRow(ctx, "SELECT count(*) FROM thread_access").Scan(&count))
	require.Equal(t, 4, count)
	// Revoked access ('thread-a', 'orders') must not be added to thread_teams;
	// active participant/observer/external rows map to joined/joined_observer/joined_external.
	var teamCount int
	require.NoError(t, pool.QueryRow(ctx, "SELECT count(*) FROM thread_teams").Scan(&teamCount))
	require.Equal(t, 3, teamCount)
	for _, want := range []struct{ thread, team, source string }{
		{"thread-a", "team-wh", "joined"},
		{"thread-b", "team-wh", "joined_observer"},
		{"thread-b", "team-ext", "joined_external"},
	} {
		var source string
		require.NoError(t, pool.QueryRow(ctx, "SELECT source FROM thread_teams WHERE thread_id=$1 AND team_id=$2", want.thread, want.team).Scan(&source))
		require.Equal(t, want.source, source)
	}
	// Promoting an observer join to participant upgrades thread_teams.source from joined_observer to joined.
	require.NoError(t, writer.WriteThreadAccess(ctx, []StreamEvent{event("thread-b", "warehouse", "participant", "active")}))
	var upgraded string
	require.NoError(t, pool.QueryRow(ctx, "SELECT source FROM thread_teams WHERE thread_id='thread-b' AND team_id='team-wh'").Scan(&upgraded))
	require.Equal(t, "joined", upgraded)
	for _, want := range []struct{ thread, user, role, status string }{
		{"thread-a", "orders", "owner", "revoked"},
		{"thread-a", "warehouse", "participant", "active"},
		{"thread-b", "warehouse", "participant", "active"},
		{"thread-b", "partner", "external", "active"},
	} {
		var role, status string
		require.NoError(t, pool.QueryRow(ctx, "SELECT runtime_role,status FROM thread_access WHERE thread_id=$1 AND user_id=$2", want.thread, want.user).Scan(&role, &status))
		require.Equal(t, want.role, role)
		require.Equal(t, want.status, status)
	}
}
