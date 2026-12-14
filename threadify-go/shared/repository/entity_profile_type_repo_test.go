package repository

import (
	"context"
	"testing"

	"encoding/json"
	sharedauth "threadify-go/shared/auth"
	"threadify-go/shared/metricbuilder"

	"github.com/stretchr/testify/require"
)

func TestPublishedMetricBindingsAreInternal(t *testing.T) {
	metrics, err := decodeEPTMetrics([]byte(`[{"id":"a","key":"refunds","name":"Refunds","sql":"SELECT @p1","params":{"p1":"secret"},"groupBy":["period"]}]`))
	require.NoError(t, err)
	require.Len(t, metrics, 1)
	require.Equal(t, "SELECT @p1", metrics[0].SQL)
	require.Equal(t, "secret", metrics[0].Params["p1"])
	raw, err := json.Marshal(metrics)
	require.NoError(t, err)
	require.JSONEq(t, `[{"id":"a","key":"refunds","name":"Refunds","unit":"","groupBy":["period"]}]`, string(raw))
}

func TestValidateMetricsSQLTeamScope(t *testing.T) {
	rejectCases := []struct {
		name string
		sql  string
	}{
		{"threads without team_ids", "SELECT COUNT(*) FROM threads t WHERE t.created_at >= @start_time"},
		{"uppercase THREADS without team_ids", "SELECT COUNT(*) FROM THREADS t"},
		{"line comment bypass attempt", "-- @team_ids\nSELECT COUNT(*) FROM threads t"},
		{"block comment bypass attempt", "/* @team_ids */ SELECT COUNT(*) FROM threads t"},
		{"string literal bypass attempt", "SELECT '@team_ids' FROM threads t"},
		{"prefix param spoof", "SELECT COUNT(*) FROM threads t WHERE t.id = @team_ids_fake"},
		{"child table thread_refs without team_ids", "SELECT COUNT(*) FROM thread_refs tr WHERE tr.ref_value = @ref_value"},
	}
	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			err := metricbuilder.ValidateSQLTeamScope(tc.sql)
			require.Error(t, err)
			require.Contains(t, err.Error(), "@team_ids")
		})
	}

	allowCases := []struct {
		name string
		sql  string
	}{
		{"threads with inline EXISTS team_ids", "SELECT COUNT(*) FROM threads t WHERE EXISTS (SELECT 1 FROM thread_teams _tt WHERE _tt.thread_id = t.id AND _tt.team_id = ANY(@team_ids))"},
		{"non-thread table", "SELECT COUNT(*) FROM teams"},
		{"threads mentioned only in comment", "-- counts threads\nSELECT 1"},
	}
	for _, tc := range allowCases {
		t.Run(tc.name, func(t *testing.T) {
			require.NoError(t, metricbuilder.ValidateSQLTeamScope(tc.sql))
		})
	}
}

func TestCallerTeamScope(t *testing.T) {
	team, scoped := sharedauth.CallerTeamScope(context.Background())
	require.False(t, scoped)
	require.Empty(t, team)

	adminCtx := context.WithValue(context.Background(), sharedauth.CtxTeamID, "default-team")
	adminCtx = context.WithValue(adminCtx, sharedauth.CtxSeesAllTeams, true)
	team, scoped = sharedauth.CallerTeamScope(adminCtx)
	require.False(t, scoped)
	require.Equal(t, "default-team", team)

	adminRoleCtx := context.WithValue(context.Background(), sharedauth.CtxTeamID, "default-team")
	adminRoleCtx = context.WithValue(adminRoleCtx, sharedauth.CtxRoles, []string{"admin"})
	team, scoped = sharedauth.CallerTeamScope(adminRoleCtx)
	require.False(t, scoped)
	require.Equal(t, "default-team", team)

	memberCtx := context.WithValue(context.Background(), sharedauth.CtxTeamID, "team-a")
	memberCtx = context.WithValue(memberCtx, sharedauth.CtxSeesAllTeams, false)
	team, scoped = sharedauth.CallerTeamScope(memberCtx)
	require.True(t, scoped)
	require.Equal(t, "team-a", team)

	failClosedCtx := context.WithValue(context.Background(), sharedauth.CtxSeesAllTeams, false)
	team, scoped = sharedauth.CallerTeamScope(failClosedCtx)
	require.True(t, scoped)
	require.Empty(t, team)
}
