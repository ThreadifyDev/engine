package archiver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"threadify-go/shared/testutil/natsfixture"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"threadify-go/shared/registry"
)

func TestRegistryProfileLimitPreservesThreadRefs(t *testing.T) {
	dsn := os.Getenv("THREADIFY_REGISTRY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set THREADIFY_REGISTRY_TEST_DATABASE_URL for PostgreSQL integration tests")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, dsn)
	require.NoError(t, err)
	defer admin.Close()
	schema := "profile_registry_" + uuid.New().String()[:8]
	_, err = admin.Exec(ctx, "CREATE SCHEMA "+schema)
	require.NoError(t, err)
	defer admin.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE")
	cfg, err := pgxpool.ParseConfig(dsn)
	require.NoError(t, err)
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	defer pool.Close()
	_, err = pool.Exec(ctx, `CREATE TABLE companies(id text PRIMARY KEY,name text);
 CREATE TABLE threads(id text PRIMARY KEY,company_id text,has_entity_refs boolean DEFAULT false);
 CREATE TABLE thread_teams(thread_id text NOT NULL,team_id text NOT NULL,source text NOT NULL DEFAULT 'starter',PRIMARY KEY(thread_id,team_id));
 CREATE TABLE thread_refs(thread_id text,ref_key text,ref_value text,updated_at timestamptz,UNIQUE(thread_id,ref_key));
 CREATE TABLE entity_profile_type(id text PRIMARY KEY,company_id text,team_id text NOT NULL,type text[],status text DEFAULT 'live',archived_at timestamptz);
 CREATE TABLE entity_profile(id text PRIMARY KEY,company_id text,entity_profile_type_id text,name text,ref_key text,created_at timestamptz,last_active_at timestamptz,UNIQUE(entity_profile_type_id,ref_key));
 INSERT INTO threads(id,company_id) VALUES('thread-a','company'),('thread-b','company'),('thread-other-team','company');
 INSERT INTO thread_teams(thread_id,team_id) VALUES('thread-a','team-a'),('thread-b','team-a'),('thread-other-team','team-b');
 INSERT INTO entity_profile_type(id,company_id,team_id,type) VALUES('customer-type','company','team-a',ARRAY['customer']);`)
	require.NoError(t, err)
	snapshot := registry.Snapshot{AccountID: "account", WorkspaceID: "account", Email: "owner@example.test", HeartbeatIntervalSeconds: 60, GracePeriodSeconds: 300, Entitlements: registry.Entitlements{Revision: "1", EntityProfileLimit: 1}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { require.NoError(t, json.NewEncoder(w).Encode(snapshot)) }))
	defer server.Close()
	licensed, err := registry.Start(ctx, registry.Config{URL: server.URL, LicenseKey: "license", CompanyID: "company"}, pool, natsfixture.New(t))
	require.NoError(t, err)
	defer licensed.Close()
	registry.SetDefault(licensed)
	defer registry.SetDefault(nil)
	writer := NewPostgresWriter(pool, zap.NewNop())
	// A thread in team-b must NOT auto-create a profile under team-a's customer-type.
	otherTeamProfiles, err := writer.WriteThreadRefs(ctx, []StreamEvent{{Data: map[string]string{"threadId": "thread-other-team", "refKey": "customer", "refValue": "other-team-cust"}}})
	require.NoError(t, err)
	require.Empty(t, otherTeamProfiles)
	events := []StreamEvent{{Data: map[string]string{"threadId": "thread-a", "refKey": "customer", "refValue": "a"}}, {Data: map[string]string{"threadId": "thread-b", "refKey": "customer", "refValue": "b"}}}
	profiles, err := writer.WriteThreadRefs(ctx, events)
	require.NoError(t, err)
	require.Len(t, profiles, 1)
	var count int
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM thread_refs`).Scan(&count))
	require.Equal(t, 3, count)
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM entity_profile`).Scan(&count))
	require.Equal(t, 1, count)
	// A mixed batch must not lose references whose metadata arrives on another
	// replica later. No part is committed until all referenced threads exist.
	lateRefs := []StreamEvent{
		{Data: map[string]string{"threadId": "thread-a", "refKey": "late_id", "refValue": "existing"}},
		{Data: map[string]string{"threadId": "thread-late", "refKey": "late_id", "refValue": "late"}},
	}
	_, err = writer.WriteThreadRefs(ctx, lateRefs)
	require.ErrorIs(t, err, ErrThreadNotFound)
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM thread_refs WHERE ref_key='late_id'`).Scan(&count))
	require.Zero(t, count)
	_, err = pool.Exec(ctx, `INSERT INTO threads(id,company_id) VALUES('thread-late','company')`)
	require.NoError(t, err)
	_, err = writer.WriteThreadRefs(ctx, lateRefs)
	require.NoError(t, err)
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM thread_refs WHERE ref_key='late_id'`).Scan(&count))
	require.Equal(t, 2, count)
	// Replay updates the existing profile even at capacity without creating more.
	profiles, err = writer.WriteThreadRefs(ctx, events)
	require.NoError(t, err)
	require.Len(t, profiles, 1)
	require.NoError(t, pool.QueryRow(ctx, `SELECT COUNT(*) FROM entity_profile`).Scan(&count))
	require.Equal(t, 1, count)
}
