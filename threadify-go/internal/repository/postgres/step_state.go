package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/threadify/engine/internal/domain"
)

// StepStateRepository implements step state retrieval from PostgreSQL thread_activities
type StepStateRepository struct {
	pool *pgxpool.Pool
}

// NewStepStateRepository creates a new PostgreSQL step state repository
func NewStepStateRepository(pool *pgxpool.Pool) *StepStateRepository {
	return &StepStateRepository{
		pool: pool,
	}
}

// GetStepState has been removed - use GetStepsBatch() instead
// Step state should always come from thread_step_states table, not thread_activities
// For activity/event history, use GetStepHistoryWithPermissionCheck()

// The archive keeps the predecessor name. Only use the live composite key
// for the same attempt, and never disclose another actor's key on own-only reads.
func stepStateSelect(actorFilter *string) string {
	columns := `SELECT s.id, s.thread_id, s.step_name, s.idempotency_key, s.status,
		s.retry_count, s.first_seen_at, s.last_updated_at, s.started_at, s.finished_at,
		s.previous_step, s.actor, s.actor_service, s.latest_context, `
	if actorFilter != nil {
		return columns + `NULL::text, NULL::jsonb FROM thread_step_states s`
	}
	return columns + `NULLIF(l.previous_step, ''), s.required_steps
		FROM thread_step_states s
		LEFT JOIN thread_live_step_states l
		  ON l.thread_id = s.thread_id AND l.step_name = s.step_name
		  AND l.idempotency_key = s.idempotency_key AND l.latest_step_id = s.id`
}

// GetStepsBatch retrieves steps for multiple threads from thread_step_states table in a single query
// Returns a map of threadID -> list of step states
func (r *StepStateRepository) GetStepsBatch(ctx context.Context, threadIDs []string) (map[string][]*domain.StepStateInfo, error) {
	if len(threadIDs) == 0 {
		return make(map[string][]*domain.StepStateInfo), nil
	}

	query := stepStateSelect(nil) + `
		WHERE s.thread_id = ANY($1)
		ORDER BY s.thread_id, s.first_seen_at ASC
	`

	rows, err := r.pool.Query(ctx, query, threadIDs)
	if err != nil {
		return nil, fmt.Errorf("failed to query steps batch: %w", err)
	}
	defer rows.Close()

	stepsMap := make(map[string][]*domain.StepStateInfo)
	for rows.Next() {
		step, err := scanStepStateRow(rows)
		if err != nil {
			return nil, err
		}
		stepsMap[step.ThreadID] = append(stepsMap[step.ThreadID], step)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rows error: %w", err)
	}

	return stepsMap, nil
}

func scanStepStateRow(rows pgx.Rows) (*domain.StepStateInfo, error) {
	step := &domain.StepStateInfo{}
	var previousStep, actor, actorService, latestContext, startedAt, finishedAt sql.NullString

	err := rows.Scan(
		&step.LatestStepID,
		&step.ThreadID,
		&step.StepName,
		&step.IdempotencyKey,
		&step.Status,
		&step.RetryCount,
		&step.FirstSeenAt,
		&step.LastUpdatedAt,
		&startedAt,
		&finishedAt,
		&previousStep,
		&actor,
		&actorService,
		&latestContext,
		&step.PreviousStepKey,
		&step.RequiredSteps,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to scan step: %w", err)
	}

	step.PreviousStep = previousStep.String
	step.Actor = actor.String
	step.ActorService = actorService.String
	step.LatestContext = latestContext.String
	if startedAt.Valid {
		step.StartedAt = &startedAt.String
	}
	if finishedAt.Valid {
		step.FinishedAt = &finishedAt.String
	}
	return step, nil
}

// GetStepsWithPermissionCheck retrieves steps with SQL-level permission filtering
// MVP: Company-wide access with cross-company sharing support
func (r *StepStateRepository) GetStepsWithPermissionCheck(
	ctx context.Context,
	threadID string,
	companyID string,
	stepName *string,
	idempotencyKey *string,
	status *string,
	actorFilter *string,
) ([]*domain.StepStateInfo, error) {
	query, args := buildStepsWithPermissionQuery(ctx, threadID, companyID, stepName, idempotencyKey, status, actorFilter)

	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to query steps with permission check: %w", err)
	}
	defer rows.Close()

	var steps []*domain.StepStateInfo
	for rows.Next() {
		step, err := scanStepStateRow(rows)
		if err != nil {
			return nil, err
		}
		steps = append(steps, step)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rows error: %w", err)
	}

	return steps, nil
}

func buildStepsWithPermissionQuery(
	ctx context.Context,
	threadID, companyID string,
	stepName, idempotencyKey, status, actorFilter *string,
) (string, []interface{}) {
	// Build query with company-level permission filtering
	// Users can view steps if they have access to the thread (company-wide or cross-company sharing)
	query := stepStateSelect(actorFilter) + `
		INNER JOIN threads t ON s.thread_id = t.id
		WHERE s.thread_id = $1
		  AND t.company_id = $2
	`

	args := []interface{}{threadID, companyID}
	argIdx := 3

	if clause, scopeArgs, ok := TeamScopeFromContext(ctx).ThreadClauses("t", argIdx); ok {
		query += " AND " + clause
		args = append(args, scopeArgs...)
		argIdx += len(scopeArgs)
	}

	filters := []struct {
		column string
		val    *string
	}{
		{"s.step_name", stepName},
		{"s.idempotency_key", idempotencyKey},
		{"s.status", status},
		{"s.actor", actorFilter},
	}
	for _, f := range filters {
		if f.val != nil && *f.val != "" {
			query += fmt.Sprintf(" AND %s = $%d", f.column, argIdx)
			args = append(args, *f.val)
			argIdx++
		}
	}

	query += " ORDER BY s.first_seen_at ASC"
	return query, args
}

// GetStepHistoryWithPermissionCheck retrieves step history with SQL-level permission filtering
// MVP: Company-wide access with cross-company sharing support
func (r *StepStateRepository) GetStepHistoryWithPermissionCheck(
	ctx context.Context,
	threadID string,
	companyID string,
	stepIdentifier string,
	limit int,
	offset int,
	startAt *string,
	endAt *string,
	activityType *string,
	actorFilter *string,
) ([]domain.StepHistory, error) {
	query, params := buildStepHistoryQuery(ctx, threadID, companyID, stepIdentifier, limit, offset, startAt, endAt, activityType, actorFilter)

	rows, err := r.pool.Query(ctx, query, params...)
	if err != nil {
		return nil, fmt.Errorf("failed to query step history with permission check: %w", err)
	}
	defer rows.Close()

	var history []domain.StepHistory
	for rows.Next() {
		item, err := scanStepHistoryRow(rows)
		if err != nil {
			return nil, err
		}
		history = append(history, item)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rows error: %w", err)
	}

	return history, nil
}

func buildStepHistoryQuery(
	ctx context.Context,
	threadID, companyID, stepIdentifier string,
	limit, offset int,
	startAt, endAt, activityType, actorFilter *string,
) (string, []interface{}) {
	if limit <= 0 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}

	whereConditions := []string{
		"ta_activity.thread_id = $1",
	}
	params := []interface{}{threadID}
	paramIndex := 2

	// Handle step identifier (stepName or stepName:idempKey)
	if strings.Contains(stepIdentifier, ":") {
		whereConditions = append(whereConditions, fmt.Sprintf("ta_activity.step_id = $%d", paramIndex))
		params = append(params, stepIdentifier)
	} else {
		whereConditions = append(whereConditions, fmt.Sprintf("ta_activity.step_id LIKE $%d", paramIndex))
		params = append(params, stepIdentifier+":%")
	}
	paramIndex++

	if activityType != nil {
		whereConditions = append(whereConditions, fmt.Sprintf("ta_activity.activity_type = $%d", paramIndex))
		params = append(params, *activityType)
		paramIndex++
	} else {
		whereConditions = append(whereConditions, "ta_activity.activity_type = 'step_recorded'")
	}

	optionalFilters := []struct {
		clause string
		val    *string
	}{
		{"ta_activity.actor = $%d", actorFilter},
		{"ta_activity.recorded_at >= $%d", startAt},
		{"ta_activity.recorded_at <= $%d", endAt},
	}
	for _, f := range optionalFilters {
		if f.val != nil {
			whereConditions = append(whereConditions, fmt.Sprintf(f.clause, paramIndex))
			params = append(params, *f.val)
			paramIndex++
		}
	}

	whereConditions = append(whereConditions, fmt.Sprintf("t.company_id = $%d", paramIndex))
	params = append(params, companyID)
	paramIndex++

	if clause, scopeArgs, ok := TeamScopeFromContext(ctx).ThreadClauses("t", paramIndex); ok {
		whereConditions = append(whereConditions, clause)
		params = append(params, scopeArgs...)
		paramIndex += len(scopeArgs)
	}

	query := fmt.Sprintf(`
		SELECT 
			ta_activity.payload,
			ta_activity.status,
			ta_activity.recorded_at,
			ta_activity.actor,
			ta_activity.actor_service,
			ta_activity.started_at,
			ta_activity.finished_at,
			ta_activity.metadata,
			t.company_id,
			c.name as company_name,
			ROW_NUMBER() OVER (ORDER BY ta_activity.recorded_at ASC) as attempt_number
		FROM thread_activities ta_activity
		INNER JOIN threads t ON ta_activity.thread_id = t.id
		LEFT JOIN companies c ON t.company_id = c.id
		WHERE %s
		ORDER BY ta_activity.recorded_at DESC
		LIMIT $%d OFFSET $%d
	`, strings.Join(whereConditions, " AND "), paramIndex, paramIndex+1)

	params = append(params, limit, offset)
	return query, params
}

func scanStepHistoryRow(rows pgx.Rows) (domain.StepHistory, error) {
	var (
		payload         sql.NullString
		status          sql.NullString
		recordedAt      time.Time
		actorVal        sql.NullString
		actorServiceVal sql.NullString
		startedAtVal    sql.NullTime
		finishedAtVal   sql.NullTime
		metadataVal     sql.NullString
		companyIdVal    sql.NullString
		companyNameVal  sql.NullString
		attemptNumber   int
	)

	err := rows.Scan(&payload, &status, &recordedAt, &actorVal, &actorServiceVal, &startedAtVal, &finishedAtVal, &metadataVal, &companyIdVal, &companyNameVal, &attemptNumber)
	if err != nil {
		return domain.StepHistory{}, fmt.Errorf("failed to scan step history: %w", err)
	}

	contextStr, duration, statusValue := parseStepHistoryPayload(payload)
	if statusValue == "" && status.Valid {
		statusValue = status.String
	}

	return domain.StepHistory{
		Attempt:      attemptNumber,
		Timestamp:    recordedAt.Format(time.RFC3339Nano),
		Status:       statusValue,
		Context:      contextStr,
		Duration:     duration,
		StartedAt:    formatNullTimeRFC3339Nano(startedAtVal),
		FinishedAt:   formatNullTimeRFC3339Nano(finishedAtVal),
		Metadata:     metadataVal.String,
		Actor:        actorVal.String,
		ActorService: actorServiceVal.String,
		CompanyId:    companyIdVal.String,
		CompanyName:  companyNameVal.String,
	}, nil
}

func parseStepHistoryPayload(payload sql.NullString) (contextStr string, duration int, status string) {
	if !payload.Valid {
		return "", 0, ""
	}
	var payloadData map[string]interface{}
	if err := json.Unmarshal([]byte(payload.String), &payloadData); err != nil {
		return "", 0, ""
	}
	if ctxVal, exists := payloadData["context"]; exists {
		if ctxBytes, err := json.Marshal(ctxVal); err == nil {
			contextStr = string(ctxBytes)
		}
	}
	if durFloat, ok := payloadData["duration"].(float64); ok {
		duration = int(durFloat)
	}
	if statusStr, ok := payloadData["status"].(string); ok {
		status = statusStr
	}
	return contextStr, duration, status
}

func formatNullTimeRFC3339Nano(t sql.NullTime) string {
	if !t.Valid {
		return ""
	}
	return t.Time.Format(time.RFC3339Nano)
}
