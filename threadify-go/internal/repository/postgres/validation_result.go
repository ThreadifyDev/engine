package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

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

// GetThreadValidationResults retrieves all validation results for a thread
func (r *ValidationRepository) GetThreadValidationResults(ctx context.Context, threadID string, options *domain.ValidationQueryOptions) ([]*domain.ValidationResultInfo, error) {
	// Build query with optional filters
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
		WHERE thread_id = $1
	`

	args := []interface{}{threadID}
	argIndex := 2

	// Add optional filters
	if options != nil {
		if options.StepID != "" {
			query += fmt.Sprintf(" AND step_id = $%d", argIndex)
			args = append(args, options.StepID)
			argIndex++
		}
		if options.StepName != "" {
			query += fmt.Sprintf(" AND step_name = $%d", argIndex)
			args = append(args, options.StepName)
			argIndex++
		}
		if options.IdempotencyKey != "" {
			query += fmt.Sprintf(" AND idempotency_key = $%d", argIndex)
			args = append(args, options.IdempotencyKey)
			argIndex++
		}
	}

	query += " ORDER BY timestamp ASC"

	// Add pagination
	if options != nil && options.Limit > 0 {
		query += fmt.Sprintf(" LIMIT $%d", argIndex)
		args = append(args, options.Limit)
		argIndex++

		if options.Offset > 0 {
			query += fmt.Sprintf(" OFFSET $%d", argIndex)
			args = append(args, options.Offset)
		}
	}

	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to query thread validation results: %w", err)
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

		// Filter by validation type if specified
		if options != nil && options.ValidationType != "" {
			var filteredValidations []domain.ValidationIssue
			for _, validation := range result.Validations {
				if strings.EqualFold(validation.Type, options.ValidationType) {
					filteredValidations = append(filteredValidations, validation)
				}
			}
			result.Validations = filteredValidations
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

	// Build query with company-level permission filtering
	// Users can view validation results if they have access to the thread
	query := `
		SELECT 
			v.validation_id,
			v.thread_id,
			v.step_id,
			v.step_name,
			v.idempotency_key,
			v.timestamp,
			v.validations,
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
	`

	args := []interface{}{threadID, companyID}
	argIndex := 3

	if clause, arg, ok := TeamScopeFromContext(ctx).ThreadClause("t", argIndex); ok {
		query += " AND " + clause
		args = append(args, arg)
		argIndex++
	}

	// Add optional filters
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

	// Add pagination
	if options != nil && options.Limit > 0 {
		query += fmt.Sprintf(" LIMIT $%d", argIndex)
		args = append(args, options.Limit)
		argIndex++

		if options.Offset > 0 {
			query += fmt.Sprintf(" OFFSET $%d", argIndex)
			args = append(args, options.Offset)
		}
	}

	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to query validation results with permission check: %w", err)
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

		// Filter by validation type if specified
		if options != nil && options.ValidationType != "" {
			var filteredValidations []domain.ValidationIssue
			for _, validation := range result.Validations {
				if strings.EqualFold(validation.Type, options.ValidationType) {
					filteredValidations = append(filteredValidations, validation)
				}
			}
			result.Validations = filteredValidations
		}

		results = append(results, &result)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating validation results: %w", err)
	}

	return results, nil
}
