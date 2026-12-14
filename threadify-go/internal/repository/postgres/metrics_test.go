package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	sharedauth "threadify-go/shared/auth"
	"threadify-go/shared/metricbuilder"
)

func TestEvaluateEntityMetricsBatchValidatesTeamScope(t *testing.T) {
	repo := NewMetricsRepository(nil, zap.NewNop())
	now := time.Now().UTC()

	rejectCases := []struct {
		name string
		sql  string
	}{
		{"threads without team_ids", "SELECT COUNT(*) FROM threads t WHERE t.created_at >= @start_time"},
		{"uppercase THREADS without team_ids", "SELECT COUNT(*) FROM THREADS t"},
		{"line comment bypass", "-- @team_ids\nSELECT COUNT(*) FROM threads t"},
		{"block comment bypass", "/* @team_ids */ SELECT COUNT(*) FROM threads t"},
		{"string literal bypass", "SELECT '@team_ids' FROM threads t"},
		{"param prefix spoof", "SELECT COUNT(*) FROM threads t WHERE t.id = @team_ids_extra"},
		{"thread_refs without team_ids", "SELECT COUNT(*) FROM thread_refs tr WHERE tr.ref_value = @ref_value"},
	}
	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			results, errs := repo.EvaluateEntityMetricsBatch(t.Context(), "cust-1", []string{"customer_id"}, []MetricBatchQuery{{
				Key: "count", SQL: tc.sql, StartTime: now.Add(-time.Hour), EndTime: now,
			}})
			require.Empty(t, results)
			require.ErrorIs(t, errs["count"], metricbuilder.ErrMissingTeamScope)
		})
	}

	require.NoError(t, metricbuilder.ValidateSQLTeamScope("SELECT COUNT(*) FROM threads t WHERE threadify_thread_in_teams(t.id, @team_ids)"))
	require.NoError(t, metricbuilder.ValidateSQLTeamScope("SELECT COUNT(*) FROM threads t WHERE EXISTS (SELECT 1 FROM thread_teams tt WHERE tt.thread_id = t.id AND tt.team_id = ANY(@team_ids))"))
	require.NoError(t, metricbuilder.ValidateSQLTeamScope("-- counts threads\nSELECT 1"))
}

func TestEntityMetricsCacheScopedByTeam(t *testing.T) {
	repo := NewMetricsRepository(nil, zap.NewNop())

	ctxTeamA := WithMetricTeamIDs(context.Background(), []string{"team-a"})
	ctxTeamB := WithMetricTeamIDs(context.Background(), []string{"team-b"})
	ctxEmpty := WithMetricTeamIDs(context.Background(), nil)

	repo.CacheEntityMetrics(ctxTeamA, "prof-1", "7d", "v1", map[string]any{"count": 10})

	gotA, found := repo.GetCachedEntityMetrics(ctxTeamA, "prof-1", "7d", "v1")
	require.True(t, found)
	require.EqualValues(t, 10, gotA["count"])

	// Different team must NOT hit team-a's cached entry (e.g. after moving profile type).
	_, found = repo.GetCachedEntityMetrics(ctxTeamB, "prof-1", "7d", "v1")
	require.False(t, found)

	// Explicitly empty team list must not collide with unscoped or team-a entries.
	_, found = repo.GetCachedEntityMetrics(ctxEmpty, "prof-1", "7d", "v1")
	require.False(t, found)

	// ClearCache wipes all entries.
	repo.ClearCache()
	_, found = repo.GetCachedEntityMetrics(ctxTeamA, "prof-1", "7d", "v1")
	require.False(t, found)
}

func TestResolveMetricTeamIDs(t *testing.T) {
	// Explicit WithMetricTeamIDs takes precedence even over admin ctx.
	adminCtx := context.WithValue(context.Background(), sharedauth.CtxTeamID, "default-team")
	adminCtx = context.WithValue(adminCtx, sharedauth.CtxSeesAllTeams, true)
	scoped := WithMetricTeamIDs(adminCtx, []string{"team-payments"})
	require.Equal(t, []string{"team-payments"}, resolveMetricTeamIDs(scoped))

	// Non-admin falls back to CtxTeamID via TeamScopeFromContext.
	memberCtx := context.WithValue(context.Background(), sharedauth.CtxTeamID, "team-a")
	memberCtx = context.WithValue(memberCtx, sharedauth.CtxSeesAllTeams, false)
	require.Equal(t, []string{"team-a"}, resolveMetricTeamIDs(memberCtx))

	// Non-admin missing team ID fails closed with empty slice.
	noTeamMember := context.WithValue(context.Background(), sharedauth.CtxSeesAllTeams, false)
	require.Empty(t, resolveMetricTeamIDs(noTeamMember))
}
