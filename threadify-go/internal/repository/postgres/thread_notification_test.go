package postgres

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBuildThreadNotificationsQueryPreservesColonsInIdempotencyKey(t *testing.T) {
	query, args := buildThreadNotificationsQuery("thread-1", nil)
	require.Equal(t, []interface{}{"thread-1"}, args)
	require.NotContains(t, query, "SPLIT_PART(step_id, ':', 2)")
	require.Contains(t, query, "SUBSTRING(step_id FROM POSITION(':' IN step_id) + 1)")
}
