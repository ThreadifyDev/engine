package metricbuilder

import (
	"errors"
	"strings"
	"testing"

	"threadify-go/shared/domain"
)

func TestBuildSQLCountsViolationsFromNotifications(t *testing.T) {
	def := &domain.MetricDefinition{
		Name:      "Violations by type",
		Target:    "thread",
		Operation: "COUNT",
		Field:     "violations",
		GroupBy:   "violation type",
	}

	sql := mustBuild(t, def)
	assertContains(t, sql,
		"JOIN thread_notifications v ON v.thread_id = t.id",
		"v.notification_type = 'rule.violated'",
		"v.violation_type AS label",
		"COUNT(DISTINCT v.notification_id) AS value",
		"GROUP BY v.violation_type",
	)
	assertNotContains(t, sql, "thread_validations", "v.validation_id")
}

func TestBuildSQLSupportsValidationSeverity(t *testing.T) {
	def := &domain.MetricDefinition{
		Name:      "Critical violations",
		Target:    "thread",
		Operation: "COUNT",
		Field:     "violations",
		Filters: []domain.MetricFilter{
			{Key: "validation severity", Value: "critical"},
		},
		GroupBy: "validation severity",
	}

	sql := mustBuild(t, def)
	assertContains(t, sql,
		"v.severity AS label",
		"v.severity = 'critical'",
		"GROUP BY v.severity",
	)
}

func TestBuildSQLSupportsPeriodGrouping(t *testing.T) {
	def := &domain.MetricDefinition{
		Name:        "Daily activity",
		Target:      "thread",
		Operation:   "COUNT",
		Field:       "threads",
		GroupBy:     "period",
		Granularity: "day",
	}

	sql := mustBuild(t, def)
	assertContains(t, sql,
		"DATE_TRUNC('day', t.created_at) AS period",
		"GROUP BY DATE_TRUNC('day', t.created_at)",
		"ORDER BY period ASC",
	)
}

func TestBuildSQLOutcomeRateUsesFilterAsNumerator(t *testing.T) {
	def := &domain.MetricDefinition{
		Name:      "Failure rate",
		Target:    "thread",
		Operation: "RATE",
		Field:     "outcome",
		Filters: []domain.MetricFilter{
			{Key: "thread outcome", Value: "failed"},
		},
		GroupBy: "none",
	}

	sql := mustBuild(t, def)
	assertContains(t, sql,
		"CASE WHEN t.status = 'failed' THEN t.id END",
		"NULLIF(COUNT(DISTINCT t.id), 0)",
	)
	assertNotContains(t, sql, "WHERE t.status = 'failed'")
}

func TestBuildSQLViolationRatePreservesDenominator(t *testing.T) {
	def := &domain.MetricDefinition{
		Name:      "Critical violation rate",
		Target:    "thread",
		Operation: "RATE",
		Field:     "violations",
		Filters: []domain.MetricFilter{
			{Key: "validation severity", Value: "critical"},
		},
		GroupBy: "none",
	}

	sql := mustBuild(t, def)
	assertContains(t, sql,
		"LEFT JOIN thread_notifications v",
		"v.severity = 'critical'",
		"CASE WHEN v.notification_id IS NOT NULL THEN t.id END",
	)
	assertNotContains(t, sql, "WHERE v.severity")
}

func TestBuildSQLTagListIsEscapedAndDoesNotDuplicateBaseRows(t *testing.T) {
	def := &domain.MetricDefinition{
		Name:      "Tagged threads",
		Target:    "thread",
		Operation: "COUNT",
		Field:     "threads",
		Filters: []domain.MetricFilter{
			{Key: "tags", Value: "priority, joe's account"},
		},
		GroupBy: "none",
	}

	sql := mustBuild(t, def)
	assertContains(t, sql,
		"EXISTS (SELECT 1 FROM thread_tags tf",
		"tf.tag IN ('priority', 'joe''s account')",
	)
	assertNotContains(t, sql, "JOIN thread_tags tt")
}

func TestBuildSQLScopesThreadsByTeamIDsOnBothBranches(t *testing.T) {
	const teamScopePredicate = "EXISTS (SELECT 1 FROM thread_teams _tt WHERE _tt.thread_id = t.id AND _tt.team_id = ANY(@team_ids))"

	threadDef := &domain.MetricDefinition{
		Name:      "Thread count",
		Target:    "thread",
		Operation: "COUNT",
		Field:     "threads",
		GroupBy:   "none",
	}
	threadSQL := mustBuild(t, threadDef)
	assertContains(t, threadSQL, teamScopePredicate)
	assertNotContains(t, threadSQL, "threadify_thread_in_teams")

	stepDef := &domain.MetricDefinition{
		Name:      "Step count",
		Target:    "step",
		StepName:  "charge",
		Operation: "COUNT",
		Field:     "steps",
		GroupBy:   "none",
	}
	stepSQL := mustBuild(t, stepDef)
	assertContains(t, stepSQL,
		"JOIN thread_step_states s ON s.thread_id = t.id",
		teamScopePredicate,
	)
	assertNotContains(t, stepSQL, "threadify_thread_in_teams")
}

func TestValidateSQLTeamScope(t *testing.T) {
	validCases := []struct {
		name string
		sql  string
	}{
		{
			name: "thread query with inline EXISTS team scope",
			sql:  "SELECT COUNT(*) FROM threads t WHERE EXISTS (SELECT 1 FROM thread_teams _tt WHERE _tt.thread_id = t.id AND _tt.team_id = ANY(@team_ids))",
		},
		{
			name: "child thread table with @team_ids",
			sql:  "SELECT COUNT(*) FROM thread_step_states s WHERE EXISTS (SELECT 1 FROM thread_teams _tt WHERE _tt.thread_id = s.thread_id AND _tt.team_id = ANY(@team_ids))",
		},
		{
			name: "non-thread table does not require @team_ids",
			sql:  "SELECT COUNT(*) FROM teams",
		},
		{
			name: "thread table mentioned only in comment",
			sql:  "-- counts threads\nSELECT 1",
		},
		{
			name: "thread table mentioned only in string literal",
			sql:  "SELECT 'threads' AS label",
		},
	}

	for _, tc := range validCases {
		tc := tc
		t.Run("allow/"+tc.name, func(t *testing.T) {
			if err := ValidateSQLTeamScope(tc.sql); err != nil {
				t.Fatalf("ValidateSQLTeamScope(%q) unexpected error: %v", tc.sql, err)
			}
		})
	}

	rejectCases := []struct {
		name string
		sql  string
	}{
		{
			name: "threads missing @team_ids",
			sql:  "SELECT COUNT(*) FROM threads t WHERE t.created_at >= @start_time",
		},
		{
			name: "line comment bypass attempt",
			sql:  "-- @team_ids\nSELECT COUNT(*) FROM threads t",
		},
		{
			name: "block comment bypass attempt",
			sql:  "/* @team_ids */ SELECT COUNT(*) FROM threads t",
		},
		{
			name: "string literal bypass attempt",
			sql:  "SELECT '@team_ids' FROM threads t",
		},
		{
			name: "escaped string literal bypass attempt",
			sql:  "SELECT 'it''s @team_ids' FROM threads t",
		},
		{
			name: "prefix parameter spoof",
			sql:  "SELECT COUNT(*) FROM threads t WHERE t.id = @team_ids_fake",
		},
		{
			name: "child table thread_step_states without @team_ids",
			sql:  "SELECT COUNT(*) FROM thread_step_states WHERE status = 'failed'",
		},
		{
			name: "child table thread_refs without @team_ids",
			sql:  "SELECT COUNT(*) FROM thread_refs WHERE ref_value = @ref_value",
		},
		{
			name: "child table thread_activities without @team_ids",
			sql:  "SELECT COUNT(*) FROM thread_activities WHERE activity_type = 'step'",
		},
		{
			name: "child table step_substeps without @team_ids",
			sql:  "SELECT COUNT(*) FROM step_substeps WHERE status = 'error'",
		},
	}

	for _, tc := range rejectCases {
		tc := tc
		t.Run("reject/"+tc.name, func(t *testing.T) {
			err := ValidateSQLTeamScope(tc.sql)
			if !errors.Is(err, ErrMissingTeamScope) {
				t.Fatalf("ValidateSQLTeamScope(%q) error = %v, want %v", tc.sql, err, ErrMissingTeamScope)
			}
		})
	}
}

func TestBuildSQLRejectsInvalidCombinations(t *testing.T) {
	tests := []domain.MetricDefinition{
		{Name: "Bad field", Target: "thread", Operation: "AVG", Field: "violations", GroupBy: "none"},
		{Name: "Bad target", Target: "thread", Operation: "COUNT", Field: "steps", GroupBy: "none"},
		{Name: "Bad rate grouping", Target: "thread", Operation: "RATE", Field: "violations", GroupBy: "violation type"},
		{Name: "Missing bucket", Target: "thread", Operation: "COUNT", Field: "threads", GroupBy: "period"},
	}

	for _, def := range tests {
		def := def
		t.Run(def.Name, func(t *testing.T) {
			if _, err := BuildSQLFromDefinition(&def); err == nil {
				t.Fatalf("expected definition to be rejected: %+v", def)
			}
		})
	}
}

func mustBuild(t *testing.T, def *domain.MetricDefinition) string {
	t.Helper()
	sql, err := BuildSQLFromDefinition(def)
	if err != nil {
		t.Fatalf("BuildSQLFromDefinition() error = %v", err)
	}
	return sql
}

func assertContains(t *testing.T, value string, fragments ...string) {
	t.Helper()
	for _, fragment := range fragments {
		if !strings.Contains(value, fragment) {
			t.Errorf("SQL did not contain %q:\n%s", fragment, value)
		}
	}
}

func assertNotContains(t *testing.T, value string, fragments ...string) {
	t.Helper()
	for _, fragment := range fragments {
		if strings.Contains(value, fragment) {
			t.Errorf("SQL unexpectedly contained %q:\n%s", fragment, value)
		}
	}
}
