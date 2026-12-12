package database_test

import (
	"context"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestLegacyMetricColumnsBeforeRulebookRename(t *testing.T) {
	pool, db := isolatedSchemaPool(t)
	ctx := context.Background()
	require.NoError(t, db.InitSchema(ctx))
	// Existing installations can have the metrics table without the newer columns.
	_, err := pool.Exec(ctx, `ALTER TABLE entity_profile_type_metrics DROP COLUMN query_ast, DROP COLUMN custom_definition`)
	require.NoError(t, err)
	require.NoError(t, db.InitSchema(ctx))
	require.NoError(t, db.InitSchema(ctx))
	var count int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'entity_profile_type_metrics' AND column_name IN ('query_ast', 'custom_definition')`).Scan(&count))
	require.Equal(t, 2, count)
}
