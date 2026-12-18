package postgres

import "time"

// DeliveryHealthQueries returns the built-in profile metrics for a time range.
// The batch evaluator binds the entity references and team IDs for each query.
func DeliveryHealthQueries(start, end time.Time) []MetricBatchQuery {
	const threadScope = `
FROM thread_refs tr
JOIN threads t ON t.id = tr.thread_id
WHERE tr.ref_value = @ref_value
  AND tr.ref_key = ANY(@ref_keys)
  AND t.created_at >= @start_time
  AND t.created_at <= @end_time
  AND EXISTS (SELECT 1 FROM thread_teams _tt WHERE _tt.thread_id = t.id AND _tt.team_id = ANY(@team_ids))`
	queries := []MetricBatchQuery{
		{
			Key:         "total_thread_count",
			Description: "Volume of activity for this entity over time. Simple count of all threads.",
			SQL:         `SELECT COUNT(*) AS value` + threadScope,
		},
		{
			Key:         "overall_failure_rate",
			Description: "Proportion of threads that failed or were cancelled. Represents delivery failures.",
			SQL: `SELECT
    ROUND(
        (COUNT(CASE WHEN t.status IN ('failed', 'cancelled') THEN 1 END)::numeric / NULLIF(COUNT(*), 0)) * 100,
        2
    ) AS value` + threadScope,
		},
		{
			Key:         "success_rate",
			Description: "Proportion of threads that completed successfully.",
			SQL: `SELECT
    ROUND(
        (COUNT(CASE WHEN t.status = 'completed' THEN 1 END)::numeric / NULLIF(COUNT(*), 0)) * 100,
        2
    ) AS value` + threadScope,
		},
		{
			Key:         "average_thread_duration",
			Description: "How long delivery typically takes for this entity (completed threads only).",
			SQL: `SELECT
    ROUND(AVG(EXTRACT(EPOCH FROM (t.completed_at - t.created_at)) * 1000)::numeric, 2) AS value` + threadScope + ` AND t.status = 'completed'`,
		},
		{
			Key:         "error_rate",
			Description: "System errors specifically, separate from business logic failures. Signals infrastructure problems.",
			SQL: `SELECT
    ROUND(
        (COUNT(CASE WHEN t.error IS NOT NULL AND t.error != '' THEN 1 END)::numeric / NULLIF(COUNT(*), 0)) * 100,
        2
    ) AS value` + threadScope,
		},
		{
			Key:         "recovery_rate",
			Description: "When delivery fails for this entity, how often do they eventually succeed on retry.",
			SQL: `WITH failed_threads AS (
    SELECT t.id, t.rulebook_name, t.created_at
    FROM thread_refs tr
    JOIN threads t ON t.id = tr.thread_id
    WHERE tr.ref_value = @ref_value
      AND tr.ref_key = ANY(@ref_keys)
      AND t.status IN ('failed', 'error')
      AND t.created_at >= @start_time
      AND t.created_at <= @end_time
      AND EXISTS (SELECT 1 FROM thread_teams _tt WHERE _tt.thread_id = t.id AND _tt.team_id = ANY(@team_ids))
),
recovered_threads AS (
    SELECT DISTINCT ft.id
    FROM failed_threads ft
    JOIN thread_refs tr_rec ON tr_rec.ref_value = @ref_value AND tr_rec.ref_key = ANY(@ref_keys)
    JOIN threads t_rec ON t_rec.id = tr_rec.thread_id
    WHERE t_rec.status = 'completed'
      AND t_rec.rulebook_name = ft.rulebook_name
      AND t_rec.created_at > ft.created_at
      AND EXISTS (SELECT 1 FROM thread_teams _tt_rec WHERE _tt_rec.thread_id = t_rec.id AND _tt_rec.team_id = ANY(@team_ids))
)
SELECT
    ROUND(
        (COUNT(rt.id)::numeric / NULLIF(COUNT(ft.id), 0)) * 100,
        2
    ) AS value
FROM failed_threads ft
LEFT JOIN recovered_threads rt ON ft.id = rt.id`,
		},
		{
			Key:         "most_common_errors",
			Description: "Which error messages surface most frequently for this entity.",
			SQL: `SELECT t.error AS error_message, COUNT(*) AS count` + threadScope + `
  AND t.error IS NOT NULL AND t.error != ''
GROUP BY t.error
ORDER BY count DESC, t.error
LIMIT 5`,
		},
		{
			Key:         "step_failure_breadth",
			Description: "How widespread failures are across this entity's process. High ratio = failures spreading.",
			SQL: `WITH step_stats AS (
    SELECT
        COUNT(DISTINCT CASE WHEN tss.status IN ('failed', 'error') THEN tss.step_name END) as failed_steps,
        COUNT(DISTINCT tss.step_name) as total_steps
    FROM thread_refs tr
    JOIN threads t ON t.id = tr.thread_id
    JOIN thread_step_states tss ON t.id = tss.thread_id AND NOT tss.validation_pending
    WHERE tr.ref_value = @ref_value
      AND tr.ref_key = ANY(@ref_keys)
      AND t.created_at >= @start_time
      AND t.created_at <= @end_time
      AND EXISTS (SELECT 1 FROM thread_teams _tt WHERE _tt.thread_id = t.id AND _tt.team_id = ANY(@team_ids))
)
SELECT
    ROUND(
        (failed_steps::numeric / NULLIF(total_steps, 0)) * 100,
        2
    ) AS value
FROM step_stats`,
		},
	}
	for i := range queries {
		queries[i].StartTime = start
		queries[i].EndTime = end
	}
	return queries
}
