package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/threadify/engine/internal/domain"
)

// DeliveryOutcomeTrend counts current outcomes by UTC creation day. EXISTS avoids
// Archived timestamps are stored as UTC TIMESTAMP WITHOUT TIME ZONE.
// This avoids session-timezone casts when filtering or bucketing them.
// EXISTS avoids counting a thread twice when multiple profile reference keys match it.
// DeliveryOutcomeTrendQuery builds the SQL, UTC window, and named params for daily delivery outcomes
// so callers like DeliveryHealth can pipeline it alongside system metrics in a single batch.
func (r *MetricsRepository) DeliveryOutcomeTrendQuery(ctx context.Context, companyID, ref string, keys []string, days int, end time.Time) (string, time.Time, time.Time, map[string]any, error) {
	if companyID == "" || ref == "" || len(keys) == 0 {
		return "", time.Time{}, time.Time{}, nil, fmt.Errorf("delivery trend requires company and entity scope")
	}
	if days != 7 && days != 30 && days != 90 {
		return "", time.Time{}, time.Time{}, nil, fmt.Errorf("unsupported delivery trend range")
	}
	end = end.UTC()
	start := time.Date(end.Year(), end.Month(), end.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -(days - 1))
	_, hasExplicitTeam := metricTeamIDsFromContext(ctx)
	scope := TeamScopeFromContext(ctx)
	teamClause := ""
	if hasExplicitTeam || !scope.All {
		teamClause = "\n    AND EXISTS (SELECT 1 FROM thread_teams _tt WHERE _tt.thread_id = t.id AND _tt.team_id = ANY(@team_ids))"
	}
	sqlQuery := `
WITH days AS (
  SELECT generate_series((@start_time::timestamptz AT TIME ZONE 'UTC')::date,
    (@end_time::timestamptz AT TIME ZONE 'UTC')::date, interval '1 day')::date AS day
), outcomes AS (
  SELECT t.created_at::date AS day,
    COUNT(*) FILTER (WHERE t.status = ` + domain.SQLThreadStatusCompleted + `) AS completed,
    COUNT(*) FILTER (WHERE t.status IN (` + domain.SQLThreadStatusFailedOrCancelledList + `)) AS failed,
    COUNT(*) AS total
  FROM threads t
  WHERE t.company_id = @company_id
    AND t.created_at >= (@start_time::timestamptz AT TIME ZONE 'UTC')
    AND t.created_at <= (@end_time::timestamptz AT TIME ZONE 'UTC')
    AND EXISTS (SELECT 1 FROM thread_refs tr WHERE tr.thread_id = t.id
      AND tr.ref_value = @ref_value AND tr.ref_key = ANY(@ref_keys))` + teamClause + `
  GROUP BY 1
)
SELECT to_char(days.day, 'YYYY-MM-DD') AS date,
  COALESCE(outcomes.completed, 0) AS completed,
  COALESCE(outcomes.failed, 0) AS failed,
  COALESCE(outcomes.total, 0) AS total
FROM days LEFT JOIN outcomes USING (day) ORDER BY days.day`
	return sqlQuery, start, end, map[string]any{"company_id": companyID}, nil
}

func (r *MetricsRepository) DeliveryOutcomeTrend(ctx context.Context, companyID, ref string, keys []string, days int, end time.Time) ([]map[string]interface{}, error) {
	sqlQuery, start, utcEnd, params, err := r.DeliveryOutcomeTrendQuery(ctx, companyID, ref, keys, days, end)
	if err != nil {
		return nil, err
	}
	return r.evaluateEntityMetric(ctx, sqlQuery, ref, keys, start, utcEnd, params)
}
