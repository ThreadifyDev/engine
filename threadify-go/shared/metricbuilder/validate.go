package metricbuilder

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	// ErrMissingTeamScope is returned when a metric SQL query reads thread data
	// without referencing the @team_ids scope parameter.
	ErrMissingTeamScope = errors.New("custom metric SQL referencing thread tables must scope rows with @team_ids")

	sqlBlockCommentRe  = regexp.MustCompile(`(?s)/\*.*?\*/`)
	sqlLineCommentRe   = regexp.MustCompile(`(?m)--[^\n]*$`)
	sqlStringLiteralRe = regexp.MustCompile(`'(?:''|[^'])*'`)
	threadTablesRe     = regexp.MustCompile(`(?i)\b(threads|thread_step_states|thread_live_step_states|thread_refs|thread_activities|thread_notifications|thread_tags|thread_validations|step_substeps)\b`)
	teamIDsParamRe     = regexp.MustCompile(`(?i)@team_ids\b`)
)

// ValidateSQLTeamScope verifies that any custom metric SQL reading thread tables
// references @team_ids outside comments and string literals.
func ValidateSQLTeamScope(sqlContent string) error {
	cleaned := sqlBlockCommentRe.ReplaceAllString(sqlContent, " ")
	cleaned = sqlLineCommentRe.ReplaceAllString(cleaned, " ")
	cleaned = sqlStringLiteralRe.ReplaceAllString(cleaned, "''")
	if threadTablesRe.MatchString(cleaned) && !teamIDsParamRe.MatchString(cleaned) {
		return ErrMissingTeamScope
	}
	return nil
}

// ExplainMetricsSQL validates team scoping and runs EXPLAIN against PostgreSQL
// inside a read-only transaction with dummy system parameters.
func ExplainMetricsSQL(ctx context.Context, pool *pgxpool.Pool, sqlContent string, configuredParams map[string]any) error {
	if err := ValidateSQLTeamScope(sqlContent); err != nil {
		return err
	}
	cleanQuery := strings.TrimSpace(strings.TrimRight(strings.TrimSpace(sqlContent), ";"))
	if cleanQuery == "" {
		return errors.New("metric SQL query cannot be empty")
	}

	tx, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return fmt.Errorf("failed to start validation transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, "SET LOCAL statement_timeout = '5s'"); err != nil {
		return fmt.Errorf("failed to set validation timeout: %w", err)
	}

	now := time.Now().UTC()
	namedArgs := pgx.NamedArgs{
		"start_time": now.Add(-24 * time.Hour),
		"end_time":   now,
		"ref_value":  "test_ref_value",
		"ref_keys":   []string{"test_key"},
		"team_ids":   []string{"00000000-0000-0000-0000-000000000000"},
	}
	for k, v := range configuredParams {
		if _, reserved := namedArgs[k]; reserved {
			continue
		}
		namedArgs[k] = v
	}

	explainSQL := fmt.Sprintf("EXPLAIN SELECT * FROM (%s) AS subquery LIMIT 1000", cleanQuery)
	rows, err := tx.Query(ctx, explainSQL, namedArgs)
	if err != nil {
		return fmt.Errorf("SQL validation failed: %w", err)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("SQL validation failed: %w", err)
	}
	return nil
}
