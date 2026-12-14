package database_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestProfileMetricSchema(t *testing.T) {
	pool, db := isolatedSchemaPool(t)
	ctx := context.Background()
	require.NoError(t, db.InitSchema(ctx))
	require.NoError(t, db.InitSchema(ctx))
	var columns []string
	require.NoError(t, pool.QueryRow(ctx, `SELECT array_agg(column_name::text ORDER BY column_name)
	FROM information_schema.columns WHERE table_schema = current_schema()
	AND table_name = 'entity_profile_type_metrics'`).Scan(&columns))
	require.Equal(t, []string{"bound_params", "compiled_sql", "created_at", "entity_profile_type_id", "id", "metric_key", "name", "query_ast", "unit"}, columns)
}
