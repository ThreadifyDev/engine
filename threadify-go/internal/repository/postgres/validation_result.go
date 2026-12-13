package postgres

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/threadify/engine/internal/domain"
)

type ValidationRepository struct {
	pool *pgxpool.Pool
}

func NewValidationRepository(pool *pgxpool.Pool) *ValidationRepository {
	return &ValidationRepository{pool: pool}
}

// GetValidationResults retrieves validation results for a specific step
func (r *ValidationRepository) GetValidationResults(ctx context.Context, threadID, stepName, idempotencyKey string) ([]*domain.ValidationResultInfo, error) {
	stepID := fmt.Sprintf("%s:%s", stepName, idempotencyKey)

	query := `
		SELECT 
			validation_id,
			thread_id,
			step_id,
			step_name,
			idempotency_key,
			timestamp,
			validations,
			overall_status,
			has_critical_violation,
			critical_count,
			warning_count,
			minor_count,
			info_count,
			total_validations
		FROM thread_validations 
		WHERE thread_id = $1 AND step_id = $2
		ORDER BY timestamp ASC
	`

	rows, err := r.pool.Query(ctx, query, threadID, stepID)
	if err != nil {
		return nil, fmt.Errorf("failed to query validation results: %w", err)
	}
	defer rows.Close()

	var results []*domain.ValidationResultInfo
	for rows.Next() {
		var result domain.ValidationResultInfo
		var validationsJSON string

		err := rows.Scan(
			&result.ValidationID,
			&result.ThreadID,
			&result.StepID,
			&result.StepName,
			&result.IdempotencyKey,
			&result.Timestamp,
			&validationsJSON,
			&result.OverallStatus,
			&result.HasCriticalViolation,
			&result.CriticalCount,
			&result.WarningCount,
			&result.MinorCount,
			&result.InfoCount,
			&result.TotalValidations,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan validation result: %w", err)
		}

		// Parse validations JSON array
		if err := json.Unmarshal([]byte(validationsJSON), &result.Validations); err != nil {
			return nil, fmt.Errorf("failed to parse validations JSON: %w", err)
		}

		results = append(results, &result)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating validation results: %w", err)
	}

	return results, nil
}

// ValidationResultExists checks if validation results exist for a step
func (r *ValidationRepository) ValidationResultExists(ctx context.Context, threadID, stepName, idempotencyKey string) (bool, error) {
	stepID := fmt.Sprintf("%s:%s", stepName, idempotencyKey)

	query := `SELECT EXISTS(SELECT 1 FROM thread_validations WHERE thread_id = $1 AND step_id = $2)`

	var exists bool
	err := r.pool.QueryRow(ctx, query, threadID, stepID).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("failed to check validation result existence: %w", err)
	}

	return exists, nil
}

// GetValidationResultsWithPermissionCheck retrieves validation results with SQL-level permission filtering
// MVP: Company-wide access with cross-company sharing support
func (r *ValidationRepository) GetValidationResultsWithPermissionCheck(
	ctx context.Context,
	threadID string,
	companyID string,
	options *domain.ValidationQueryOptions,
) ([]*domain.ValidationResultInfo, error) {
	query, args := buildValidationResultsQuery(ctx, threadID, companyID, options)

	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to query validation results with permission check: %w", err)
	}
	defer rows.Close()

	var results []*domain.ValidationResultInfo
	for rows.Next() {
		result, err := scanValidationResultRow(rows)
		if err != nil {
			return nil, err
		}
		results = append(results, result)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating validation results: %w", err)
	}

	return results, nil
}

func buildValidationResultsQuery(
	ctx context.Context,
	threadID, companyID string,
	options *domain.ValidationQueryOptions,
) (string, []interface{}) {
	args := []interface{}{threadID, companyID}
	argIndex := 3

	hasValidationType := options != nil && options.ValidationType != ""
	validationsExpr := "v.validations::text"
	if hasValidationType {
		validationsExpr = fmt.Sprintf(
			"COALESCE((SELECT jsonb_agg(elem) FROM jsonb_array_elements(v.validations) elem WHERE lower(elem->>'type') = lower($%d)), '[]'::jsonb)::text",
			argIndex,
		)
		args = append(args, options.ValidationType)
		argIndex++
	}

	query := fmt.Sprintf(`
		SELECT 
			v.validation_id,
			v.thread_id,
			v.step_id,
			v.step_name,
			v.idempotency_key,
			v.timestamp,
			%s,
			v.overall_status,
			v.has_critical_violation,
			v.critical_count,
			v.warning_count,
			v.minor_count,
			v.info_count,
			v.total_validations
		FROM thread_validations v
		INNER JOIN threads t ON v.thread_id = t.id
		WHERE v.thread_id = $1
		  AND t.company_id = $2
	`, validationsExpr)

	if hasValidationType {
		// $3 was bound above for options.ValidationType.
		query += " AND EXISTS (SELECT 1 FROM jsonb_array_elements(v.validations) elem WHERE lower(elem->>'type') = lower($3))"
	}

	if clause, scopeArgs, ok := TeamScopeFromContext(ctx).ThreadClauses("t", argIndex); ok {
		query += " AND " + clause
		args = append(args, scopeArgs...)
		argIndex += len(scopeArgs)
	}

	return appendValidationResultOptions(query, args, argIndex, options)
}

func appendValidationResultOptions(
	query string,
	args []interface{},
	argIndex int,
	options *domain.ValidationQueryOptions,
) (string, []interface{}) {
	if options != nil {
		if options.StepID != "" {
			query += fmt.Sprintf(" AND v.step_id = $%d", argIndex)
			args = append(args, options.StepID)
			argIndex++
		}
		if options.StepName != "" {
			query += fmt.Sprintf(" AND v.step_name = $%d", argIndex)
			args = append(args, options.StepName)
			argIndex++
		}
		if options.IdempotencyKey != "" {
			query += fmt.Sprintf(" AND v.idempotency_key = $%d", argIndex)
			args = append(args, options.IdempotencyKey)
			argIndex++
		}
	}

	query += " ORDER BY v.timestamp ASC"

	if options != nil && options.Limit > 0 {
		query += fmt.Sprintf(" LIMIT $%d", argIndex)
		args = append(args, options.Limit)
		argIndex++

		if options.Offset > 0 {
			query += fmt.Sprintf(" OFFSET $%d", argIndex)
			args = append(args, options.Offset)
		}
	}
	return query, args
}

func scanValidationResultRow(rows pgx.Rows) (*domain.ValidationResultInfo, error) {
	var result domain.ValidationResultInfo
	var validationsJSON string

	err := rows.Scan(
		&result.ValidationID,
		&result.ThreadID,
		&result.StepID,
		&result.StepName,
		&result.IdempotencyKey,
		&result.Timestamp,
		&validationsJSON,
		&result.OverallStatus,
		&result.HasCriticalViolation,
		&result.CriticalCount,
		&result.WarningCount,
		&result.MinorCount,
		&result.InfoCount,
		&result.TotalValidations,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to scan validation result: %w", err)
	}

	// Parse validations JSON array
	if err := json.Unmarshal([]byte(validationsJSON), &result.Validations); err != nil {
		return nil, fmt.Errorf("failed to parse validations JSON: %w", err)
	}

	return &result, nil
}
