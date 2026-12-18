package database_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/threadify/engine/internal/repository/postgres"
)

func TestProfileMetricSchemaPostgres(t *testing.T) {
	pool, db := isolatedSchemaPool(t)
	ctx := t.Context()
	require.NoError(t, db.InitSchema(ctx))
	require.NoError(t, db.InitSchema(ctx))
	var columns []string
	require.NoError(t, pool.QueryRow(ctx, `SELECT array_agg(column_name::text ORDER BY column_name)
	FROM information_schema.columns WHERE table_schema = current_schema()
	AND table_name = 'entity_profile_type_metrics'`).Scan(&columns))
	require.Equal(t, []string{"bound_params", "compiled_sql", "created_at", "entity_profile_type_id", "id", "metric_key", "name", "query_ast", "unit"}, columns)
}

func TestProfileMetricSchemaLegacyUpgradePostgres(t *testing.T) {
	pool, db := isolatedSchemaPool(t)
	ctx := t.Context()
	require.NoError(t, db.InitSchema(ctx))
	// Simulate an older database whose entity_profile_type_metrics table lacks compiled_sql / bound_params.
	_, err := pool.Exec(ctx, `
		DROP TABLE entity_profile_type_metrics;
		CREATE TABLE entity_profile_type_metrics (
			id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
			entity_profile_type_id VARCHAR(255) NOT NULL REFERENCES entity_profile_type(id) ON DELETE CASCADE,
			metrics_template_id VARCHAR(255),
			name VARCHAR(255),
			parameters JSONB NOT NULL DEFAULT '{}'::jsonb,
			created_at TIMESTAMP NOT NULL DEFAULT NOW(),
			custom_definition JSONB,
			metric_key VARCHAR(120),
			query_ast JSONB,
			unit VARCHAR(64)
		);`)
	require.NoError(t, err)
	require.NoError(t, db.InitSchema(ctx))
	var columns []string
	require.NoError(t, pool.QueryRow(ctx, `SELECT array_agg(column_name::text ORDER BY column_name)
	FROM information_schema.columns WHERE table_schema = current_schema()
	AND table_name = 'entity_profile_type_metrics'`).Scan(&columns))
	require.Equal(t, []string{"bound_params", "compiled_sql", "created_at", "entity_profile_type_id", "id", "metric_key", "name", "query_ast", "unit"}, columns)
}

func TestEntityProfileTypeConstraintsPostgres(t *testing.T) {
	pool, db := isolatedSchemaPool(t)
	ctx := t.Context()
	require.NoError(t, db.InitSchema(ctx))
	_, err := pool.Exec(ctx, `
		INSERT INTO companies(id, name) VALUES ('co', 'Acme');
		INSERT INTO teams(id, company_id, name, slug, is_default)
		VALUES ('a', 'co', 'Support', 'support', true), ('b', 'co', 'Sales', 'sales', false);`)
	require.NoError(t, err)

	create := func(id string, team, slug *string, refs []string) error {
		_, err := pool.Exec(ctx, `INSERT INTO entity_profile_type(id, company_id, team_id, name, slug, type)
			VALUES ($1, 'co', $2, 'Customers', $3, $4)`, id, team, slug, refs)
		return err
	}
	checkViolation := func(err error, code, field string) {
		t.Helper()
		var pgErr *pgconn.PgError
		require.ErrorAs(t, err, &pgErr)
		require.Equal(t, code, pgErr.Code)
		if code == "23502" {
			require.Equal(t, field, pgErr.ColumnName)
		} else {
			require.Equal(t, field, pgErr.ConstraintName)
		}
	}
	a, b, customers, clients := "a", "b", "customers", "clients"
	refs := []string{"customer_id", "crm_id"}
	checkViolation(create("no-team", nil, &customers, refs), "23502", "team_id")
	checkViolation(create("no-slug", &a, nil, refs), "23502", "slug")
	require.NoError(t, create("first", &a, &customers, refs))
	checkViolation(create("dup-slug", &b, &customers, refs), "23505", "entity_profile_type_slug_key")
	checkViolation(create("dup-refs", &a, &clients, refs), "23505", "idx_entity_profile_type_team_type")
	require.NoError(t, create("second", &b, &clients, refs))
	require.NoError(t, db.InitSchema(ctx))

	var stored []string
	require.NoError(t, pool.QueryRow(ctx, `SELECT type FROM entity_profile_type WHERE id='first'`).Scan(&stored))
	require.Equal(t, refs, stored)
	_, err = pool.Exec(ctx, `UPDATE entity_profile_type SET archived_at=NOW() WHERE id='first'`)
	require.NoError(t, err)
	replacement := "replacement"
	require.NoError(t, create("third", &a, &replacement, refs))
}

func TestProfileDeliveryHealthPostgres(t *testing.T) {
	pool, db := isolatedSchemaPool(t)
	ctx := postgres.WithMetricTeamIDs(t.Context(), []string{"a"})
	require.NoError(t, db.InitSchema(ctx))
	// Team B's completion must not count as a recovery for team A's failure.
	_, err := pool.Exec(ctx, `
		INSERT INTO companies(id, name) VALUES ('co', 'Acme');
		INSERT INTO teams(id, company_id, name, slug, is_default)
		VALUES ('a', 'co', 'Support', 'support', true), ('b', 'co', 'Sales', 'sales', false);
		INSERT INTO threads(id, company_id, rulebook_name, status, created_at, error)
		VALUES ('failed', 'co', 'delivery', 'failed', '2026-01-01 01:00', 'timeout'),
		       ('retry', 'co', 'delivery', 'completed', '2026-01-01 02:00', NULL);
		INSERT INTO thread_teams(thread_id, team_id) VALUES ('failed', 'a'), ('retry', 'b');
		INSERT INTO thread_refs(thread_id, ref_key, ref_value) SELECT id, 'customer', 'one' FROM threads;
		INSERT INTO thread_step_states(id, thread_id, step_name, idempotency_key, status, first_seen_at, last_updated_at)
		VALUES ('step', 'failed', 'send', 's1', 'failed', NOW(), NOW());`)
	require.NoError(t, err)

	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	queries := postgres.DeliveryHealthQueries(start, start.Add(24*time.Hour))
	repo := postgres.NewMetricsRepository(pool, zap.NewNop())
	results, errs := repo.EvaluateEntityMetricsBatch(ctx, "one", []string{"customer"}, queries)
	require.Empty(t, errs)
	data, err := json.Marshal(results)
	require.NoError(t, err)
	require.JSONEq(t, `{
		"total_thread_count": [{"value":1}],
		"overall_failure_rate": [{"value":100}],
		"success_rate": [{"value":0}],
		"average_thread_duration": [{"value":null}],
		"error_rate": [{"value":100}],
		"recovery_rate": [{"value":0}],
		"most_common_errors": [{"error_message":"timeout","count":1}],
		"step_failure_breadth": [{"value":100}]
	}`, string(data))
}
