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

func TestResolveActorsIncludesConnectors(t *testing.T) {
	dsn := os.Getenv("THREADIFY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set THREADIFY_TEST_DATABASE_URL to test real PostgreSQL")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, dsn)
	require.NoError(t, err)
	defer admin.Close()
	schema := fmt.Sprintf("actor_test_%d", time.Now().UnixNano())
	_, err = admin.Exec(ctx, "CREATE SCHEMA "+schema)
	require.NoError(t, err)
	defer func() { _, _ = admin.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE") }()
	config, err := pgxpool.ParseConfig(dsn)
	require.NoError(t, err)
	config.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, config)
	require.NoError(t, err)
	defer pool.Close()
	_, err = pool.Exec(ctx, `
CREATE TABLE companies (id text PRIMARY KEY, name text);
CREATE TABLE users (id text PRIMARY KEY, full_name text, email text, company_id text);
CREATE TABLE service_accounts (id text PRIMARY KEY, name text, company_id text);
INSERT INTO companies VALUES ('co-a', 'Team A'), ('co-b', 'Team B');
INSERT INTO users VALUES ('user-a', 'Ada', 'ada@example.com', 'co-a');
INSERT INTO service_accounts VALUES ('service-a', 'Orders', 'co-a'), ('service-b', 'Private', 'co-b');
`)
	require.NoError(t, err)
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
