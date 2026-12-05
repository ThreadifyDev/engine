package repository

import (
	"context"
	"net/http"
	"testing"

	sharedauth "threadify-go/shared/auth"
	"threadify-go/shared/domain"
	serror "threadify-go/shared/errors"
	"threadify-go/shared/metricbuilder"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExtractParameters(t *testing.T) {
	tests := []struct {
		name     string
		sql      string
		expected []domain.ParameterDef
	}{
		{
			name: "single parameter fallback to string",
			sql:  "SELECT * FROM table WHERE col = @param1",
			expected: []domain.ParameterDef{
				{Name: "param1", Type: "string"},
			},
		},
		{
			name: "multiple parameters fallback to string",
			sql:  "SELECT * FROM table WHERE col1 = @param1 AND col2 = @param2",
			expected: []domain.ParameterDef{
				{Name: "param1", Type: "string"},
				{Name: "param2", Type: "string"},
			},
		},
		{
			name: "duplicate parameters",
			sql:  "SELECT * FROM table WHERE col1 = @param1 OR col2 = @param1",
			expected: []domain.ParameterDef{
				{Name: "param1", Type: "string"},
			},
		},
		{
			name: "ignores runtime parameters",
			sql:  "SELECT * FROM t WHERE ref_value = @ref_value AND start = @start_time AND x = @custom",
			expected: []domain.ParameterDef{
				{Name: "custom", Type: "string"},
			},
		},
		{
			name:     "no parameters",
			sql:      "SELECT * FROM table",
			expected: []domain.ParameterDef{},
		},
		{
			name: "parameters with underscores and numbers",
			sql:  "SELECT * FROM table WHERE col = @param_1_alt",
			expected: []domain.ParameterDef{
				{Name: "param_1_alt", Type: "string"},
			},
		},
		{
			name: "ignores email addresses",
			sql:  "SELECT * FROM users WHERE email = 'user@example.com' AND id = @user_id",
			expected: []domain.ParameterDef{
				{Name: "user_id", Type: "string"},
			},
		},
		{
			name: "parameter at end of string",
			sql:  "SELECT * FROM table WHERE col = @param",
			expected: []domain.ParameterDef{
				{Name: "param", Type: "string"},
			},
		},
		{
			name: "parameter at start of string",
			sql:  "@param = col",
			expected: []domain.ParameterDef{
				{Name: "param", Type: "string"},
			},
		},
		{
			name:     "empty string",
			sql:      "",
			expected: []domain.ParameterDef{},
		},
		{
			name: "multiline SQL",
			sql:  "SELECT *\nFROM table\nWHERE col = @param1\n  AND col2 = @param2",
			expected: []domain.ParameterDef{
				{Name: "param1", Type: "string"},
				{Name: "param2", Type: "string"},
			},
		},
		{
			name: "enum parameter from comment",
			sql:  "-- @param status enum(active, completed, failed) Thread status\nSELECT * FROM threads WHERE status = @status",
			expected: []domain.ParameterDef{
				{Name: "status", Type: "enum", Values: []string{"active", "completed", "failed"}, Description: "Thread status"},
			},
		},
		{
			name: "number parameter from comment",
			sql:  "-- @param min_amount number Minimum amount\nSELECT * WHERE amount >= @min_amount",
			expected: []domain.ParameterDef{
				{Name: "min_amount", Type: "number", Description: "Minimum amount"},
			},
		},
		{
			name: "boolean parameter from comment",
			sql:  "-- @param include_retries boolean Include retries\nSELECT * WHERE retries = @include_retries",
			expected: []domain.ParameterDef{
				{Name: "include_retries", Type: "boolean", Description: "Include retries"},
			},
		},
		{
			name: "comment order preserved then fallback",
			sql:  "-- @param status enum(active, completed) Status filter\nSELECT * WHERE status = @status AND id = @user_id",
			expected: []domain.ParameterDef{
				{Name: "status", Type: "enum", Values: []string{"active", "completed"}, Description: "Status filter"},
				{Name: "user_id", Type: "string"},
			},
		},
		{
			name: "ignores commented runtime params",
			sql:  "-- @param ref_value enum(a,b) Should be ignored\n-- @param team_ids string Should be ignored\nSELECT * FROM threads t WHERE threadify_thread_in_teams(t.id, @team_ids) AND x = @custom",
			expected: []domain.ParameterDef{
				{Name: "custom", Type: "string"},
			},
		},
		{
			name: "ignores team_ids runtime parameter",
			sql:  "SELECT COUNT(*) FROM threads t WHERE t.created_at >= @start_time AND t.created_at <= @end_time AND threadify_thread_in_teams(t.id, @team_ids) AND t.status = @status",
			expected: []domain.ParameterDef{
				{Name: "status", Type: "string"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			actual := extractParameters(tt.sql)
			assert.Equal(t, tt.expected, actual)
		})
	}
}

func TestValidateMetricsSQLTeamScope(t *testing.T) {
	repo := &EntityProfileTypeRepo{}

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
			err := repo.ValidateMetricsSQL(context.Background(), tc.sql, nil)
			require.Error(t, err)
			de := serror.GetDomainError(err)
			require.NotNil(t, de)
			require.Equal(t, http.StatusBadRequest, de.Code)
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
			require.NoError(t, repo.ValidateMetricsSQL(context.Background(), tc.sql, nil))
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
