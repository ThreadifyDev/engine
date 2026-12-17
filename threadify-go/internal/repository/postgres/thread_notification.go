package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/threadify/engine/internal/domain"
)

// ThreadNotificationRepository handles queries for thread notifications
// Now reads from thread_activities table where activity_type='validation_result'
type ThreadNotificationRepository struct {
	pool *pgxpool.Pool
}

// NewThreadNotificationRepository creates a new repository instance
func NewThreadNotificationRepository(pool *pgxpool.Pool) *ThreadNotificationRepository {
	return &ThreadNotificationRepository{pool: pool}
}

// GetThreadNotifications retrieves notifications for a thread with optional filters
// Reads from thread_activities table where activity_type='validation_result'
func (r *ThreadNotificationRepository) GetThreadNotifications(
	ctx context.Context,
	threadID string,
	options *domain.ThreadNotificationQueryOptions,
) ([]*domain.ThreadNotification, error) {
	query, args := buildThreadNotificationsQuery(threadID, options)

	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to query thread notifications: %w", err)
	}
	defer rows.Close()

	return scanThreadNotificationRows(rows, "notification", "notifications")
}

func buildThreadNotificationsQuery(
	threadID string,
	options *domain.ThreadNotificationQueryOptions,
) (string, []interface{}) {
	query := `
		SELECT 
			COALESCE(payload->>'notificationId', payload->>'notification_id') as notification_id,
			thread_id,
			step_id,
			SPLIT_PART(step_id, ':', 1) as step_name,
			COALESCE(
				NULLIF(payload->>'idempotencyKey', ''),
				NULLIF(payload->>'idempotency_key', ''),
				CASE WHEN POSITION(':' IN step_id) > 0 THEN SUBSTRING(step_id FROM POSITION(':' IN step_id) + 1) ELSE '' END
			) as idempotency_key,
			payload->>'source' as source,
			COALESCE(payload->>'notificationType', payload->>'notification_type') as notification_type,
			COALESCE(payload->>'stepStatus', payload->>'step_status') as step_status,
			status as validation_status,
			COALESCE(payload->>'violationType', payload->>'violation_type') as violation_type,
			payload->>'severity' as severity,
			payload->>'message' as message,
			payload->>'details' as details,
			recorded_at as timestamp
		FROM thread_activities 
		WHERE thread_id = $1 AND activity_type = 'validation_result'
	`

	args := []interface{}{threadID}
	argIndex := 2

	if options != nil {
		filters := []struct {
			clause string
			val    string
		}{
			{" AND step_id = $%d", options.StepID},
			{" AND SPLIT_PART(step_id, ':', 1) = $%d", options.StepName},
			{" AND payload->>'source' = $%d", options.Source},
			{" AND COALESCE(payload->>'notificationType', payload->>'notification_type') = $%d", options.NotificationType},
		}
		for _, f := range filters {
			if f.val != "" {
				query += fmt.Sprintf(f.clause, argIndex)
				args = append(args, f.val)
				argIndex++
			}
		}
		query, args, argIndex = appendSeverityInFilter(query, args, argIndex, "payload->>'severity'", options.Severity)
	}

	// Order by timestamp descending (newest first)
	query += " ORDER BY recorded_at DESC"

	if options == nil {
		query += " LIMIT 100"
		return query, args
	}
	query, args = appendNotificationPagination(query, args, argIndex, options.Limit, options.Offset)
	return query, args
}

func appendSeverityInFilter(query string, args []interface{}, argIndex int, expr string, severity []string) (string, []interface{}, int) {
	if len(severity) == 0 {
		return query, args, argIndex
	}
	placeholders := make([]string, len(severity))
	for i, sev := range severity {
		placeholders[i] = fmt.Sprintf("$%d", argIndex)
		args = append(args, sev)
		argIndex++
	}
	query += fmt.Sprintf(" AND %s IN (%s)", expr, strings.Join(placeholders, ","))
	return query, args, argIndex
}

func appendNotificationPagination(query string, args []interface{}, argIndex, limit, offset int) (string, []interface{}) {
	effectiveLimit := limit
	if effectiveLimit <= 0 {
		effectiveLimit = 100
	}
	query += fmt.Sprintf(" LIMIT $%d", argIndex)
	args = append(args, effectiveLimit)
	argIndex++

	if offset > 0 {
		query += fmt.Sprintf(" OFFSET $%d", argIndex)
		args = append(args, offset)
	}
	return query, args
}

func scanThreadNotificationRows(rows pgx.Rows, singularLabel, pluralLabel string) ([]*domain.ThreadNotification, error) {
	var notifications []*domain.ThreadNotification
	for rows.Next() {
		notif, err := scanThreadNotificationRow(rows, singularLabel)
		if err != nil {
			return nil, err
		}
		notifications = append(notifications, notif)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating %s: %w", pluralLabel, err)
	}
	return notifications, nil
}

func scanThreadNotificationRow(rows pgx.Rows, label string) (*domain.ThreadNotification, error) {
	var notif domain.ThreadNotification
	var detailsStr *string
	var idempotencyKey, stepStatus, validationStatus, violationType, severity *string

	err := rows.Scan(
		&notif.NotificationID,
		&notif.ThreadID,
		&notif.StepID,
		&notif.StepName,
		&idempotencyKey,
		&notif.Source,
		&notif.NotificationType,
		&stepStatus,
		&validationStatus,
		&violationType,
		&severity,
		&notif.Message,
		&detailsStr,
		&notif.Timestamp,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to scan %s: %w", label, err)
	}

	notif.IdempotencyKey = derefString(idempotencyKey)
	notif.StepStatus = derefString(stepStatus)
	notif.ValidationStatus = derefString(validationStatus)
	notif.ViolationType = derefString(violationType)
	notif.Severity = derefString(severity)

	if detailsStr != nil && *detailsStr != "" {
		if err := json.Unmarshal([]byte(*detailsStr), &notif.Details); err != nil {
			return nil, fmt.Errorf("failed to parse details JSON: %w", err)
		}
	}

	return &notif, nil
}

func derefString(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// GetNotificationSummary retrieves aggregated counts for a thread (lightweight query)
// Reads from thread_activities table where activity_type='validation_result'
// Note: All archived notifications are validation source (execution is ephemeral)
func (r *ThreadNotificationRepository) GetNotificationSummary(
	ctx context.Context,
	threadID string,
) (*domain.NotificationSummary, error) {
	query := `
		SELECT 
			COUNT(*) as total_notifications,
			COUNT(*) FILTER (WHERE payload->>'severity' = 'critical') as critical_count,
			COUNT(*) FILTER (WHERE payload->>'severity' = 'warning') as warning_count,
			COUNT(*) FILTER (WHERE payload->>'severity' = 'major') as major_count,
			COUNT(*) FILTER (WHERE payload->>'severity' = 'minor') as minor_count,
			COUNT(*) FILTER (WHERE payload->>'severity' = 'info') as info_count
		FROM thread_activities 
		WHERE thread_id = $1 AND activity_type = 'validation_result'
	`

	var summary domain.NotificationSummary
	err := r.pool.QueryRow(ctx, query, threadID).Scan(
		&summary.TotalNotifications,
		&summary.CriticalCount,
		&summary.WarningCount,
		&summary.MajorCount,
		&summary.MinorCount,
		&summary.InfoCount,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to query notification summary: %w", err)
	}

	// Set boolean flags (major violations are higher severity than warning, so surface them too)
	summary.HasCritical = summary.CriticalCount > 0
	summary.HasWarnings = summary.WarningCount > 0 || summary.MajorCount > 0

	// All archived notifications are validation source (execution is ephemeral)
	summary.ValidationCount = summary.TotalNotifications
	summary.ExecutionCount = 0

	return &summary, nil
}

// GetGlobalNotifications retrieves cross-thread notifications with optional filters.
func (r *ThreadNotificationRepository) GetGlobalNotifications(
	ctx context.Context,
	companyID string,
	rulebookName *string,
	refKey *string,
	refValue *string,
	severity []string,
	startedAfter *string,
	startedBefore *string,
	limit int,
	offset int,
) ([]*domain.ThreadNotification, error) {
	query, args := buildGlobalNotificationsQuery(ctx, companyID, rulebookName, refKey, refValue, severity, startedAfter, startedBefore, limit, offset)

	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to query global notifications: %w", err)
	}
	defer rows.Close()

	return scanThreadNotificationRows(rows, "global notification", "global notifications")
}

func buildGlobalNotificationsQuery(
	ctx context.Context,
	companyID string,
	rulebookName, refKey, refValue *string,
	severity []string,
	startedAfter, startedBefore *string,
	limit, offset int,
) (string, []interface{}) {
	query := `
		SELECT 
			a.notification_id,
			a.thread_id,
			a.step_id,
			a.step_name,
			a.idempotency_key,
			a.source,
			a.notification_type,
			a.step_status,
			a.validation_status,
			a.violation_type,
			a.severity,
			a.message,
			a.details::text as details,
			a.timestamp
		FROM thread_notifications a
		JOIN threads t ON a.thread_id = t.id
	`

	if derefString(refKey) != "" || derefString(refValue) != "" {
		query += ` JOIN thread_refs r ON a.thread_id = r.thread_id`
	}

	query += ` WHERE t.company_id = $1`

	args := []interface{}{companyID}
	argIndex := 2

	if clause, scopeArgs, ok := TeamScopeFromContext(ctx).ThreadClauses("t", argIndex); ok {
		query += " AND " + clause
		args = append(args, scopeArgs...)
		argIndex += len(scopeArgs)
	}

	optionalFilters := []struct {
		clause string
		val    *string
	}{
		{" AND t.rulebook_name = $%d", rulebookName},
		{" AND r.ref_key = $%d", refKey},
		{" AND r.ref_value = $%d", refValue},
		{" AND a.timestamp >= $%d", startedAfter},
		{" AND a.timestamp <= $%d", startedBefore},
	}
	for _, f := range optionalFilters {
		if v := derefString(f.val); v != "" {
			query += fmt.Sprintf(f.clause, argIndex)
			args = append(args, v)
			argIndex++
		}
	}

	query, args, argIndex = appendSeverityInFilter(query, args, argIndex, "a.severity", severity)
	query += " ORDER BY a.timestamp DESC"
	return appendNotificationPagination(query, args, argIndex, limit, offset)
}
