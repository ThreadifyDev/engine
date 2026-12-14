package postgres

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/internal/domain"
)

func actorTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("THREADIFY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set THREADIFY_TEST_DATABASE_URL to test real PostgreSQL")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, dsn)
	require.NoError(t, err)
	t.Cleanup(admin.Close)
	schema := fmt.Sprintf("actor_test_%d", time.Now().UnixNano())
	_, err = admin.Exec(ctx, "CREATE SCHEMA "+schema)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = admin.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE") })
	config, err := pgxpool.ParseConfig(dsn)
	require.NoError(t, err)
	config.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, config)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	_, err = pool.Exec(ctx, `
CREATE TABLE companies (id text PRIMARY KEY, name text);
CREATE TABLE users (id text PRIMARY KEY, full_name text, email text, company_id text);
CREATE TABLE service_accounts (id text PRIMARY KEY, name text, company_id text);
INSERT INTO companies VALUES ('co-a', 'Team A'), ('co-b', 'Team B');
INSERT INTO users VALUES ('user-a', 'Ada', 'ada@example.com', 'co-a');
INSERT INTO service_accounts VALUES ('service-a', 'Orders', 'co-a'), ('service-b', 'Private', 'co-b');
`)
	require.NoError(t, err)
	return pool
}

func TestResolveActorsIncludesConnectors(t *testing.T) {
	ctx := context.Background()
	pool := actorTestPool(t)
	repo := NewActorRepository(pool)
	actors, err := repo.ResolveActorsInCompany(ctx, "co-a", []string{
		"nango:nango", "fused:hubspot", "fused:webhook", "nango:nango",
		"user-a", "service-a", "service-b", "unknown", "unknown:service", "nango:",
	})
	require.NoError(t, err)
	companyName := "Team A"
	require.ElementsMatch(t, []*domain.ActorInfo{
		{ID: "nango:nango", Name: "Nango webhook", Type: "connector"},
		{ID: "fused:hubspot", Name: "Fused webhook (hubspot)", Type: "connector"},
		{ID: "fused:webhook", Name: "Fused webhook", Type: "connector"},
		{ID: "user-a", Name: "Ada", Type: "user", CompanyName: &companyName},
		{ID: "service-a", Name: "Orders", Type: "service_account", CompanyName: &companyName},
	}, actors)
	actors, err = repo.ResolveActorsInCompany(ctx, "co-a", nil)
	require.NoError(t, err)
	require.Empty(t, actors)
}

func TestThreadCreatorNames(t *testing.T) {
	ctx := context.Background()
	pool := actorTestPool(t)
	_, err := pool.Exec(ctx, `
CREATE TABLE threads (id text PRIMARY KEY, company_id text, owner_id text);
CREATE TABLE thread_activities (thread_id text, actor text, activity_type text, actor_service text, recorded_at int);
INSERT INTO users VALUES ('email-only', '  ', 'email@example.com', 'co-a');
INSERT INTO threads VALUES ('1','co-a','user-a'), ('2','co-a','service-a'), ('3','co-a','removed'),
  ('4','co-b','service-b'), ('5','co-a','service-b'), ('6','co-a','email-only'), ('7','co-a','removed');
INSERT INTO thread_activities VALUES ('2','service-a','thread_created','Service alias',1),
  ('3','removed','step_recorded','Other service',1), ('3','user-a','thread_created','Another actor',2),
  ('3','removed','thread_created','Checkout',3), ('7','removed','thread_created','Unrequested',1);
`)
	require.NoError(t, err)
	repo := NewActorRepository(pool)
	names, err := repo.ThreadCreatorNames(ctx, "co-a", []string{"1", "2", "3", "4", "5", "6"})
	require.NoError(t, err)
	require.Equal(t, map[string]string{"1": "Ada", "2": "Orders", "3": "Checkout", "6": "email@example.com"}, names)
}
