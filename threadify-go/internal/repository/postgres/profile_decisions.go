package postgres

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"threadify-go/shared/metricbuilder"
)

// DefaultDecisionMetricTimeout bounds synchronous rulebook profile metric reads
// so slow queries fail closed into an `unavailable` decision rather than stalling `can`.
const DefaultDecisionMetricTimeout = 250 * time.Millisecond

// ErrDecisionMetricInvalidResult is returned when a decision metric query does not
// yield a single scalar numeric value.
var ErrDecisionMetricInvalidResult = errors.New("decision metric query must return exactly one scalar numeric value")

// DecisionMetricQuery describes one scalar profile metric query to resolve inside
// a single consistent PostgreSQL decision snapshot.
type DecisionMetricQuery struct {
	Key       string
	SQL       string
	RefValue  string
	RefKeys   []string
	TeamIDs   []string
	StartTime *time.Time // nil for .allTime()
	EndTime   time.Time  // decision asOf timestamp
	Params    map[string]any
}

// DecisionEvalOptions controls timeout for decision metric snapshot batches.
type DecisionEvalOptions struct {
	Timeout time.Duration
}

// EvaluateDecisionMetricsBatch executes every query in a single pipelined
// REPEATABLE READ READ ONLY transaction with a tight decision deadline, bypassing
// dashboard caches and failing closed on any error or timeout.
func (r *MetricsRepository) EvaluateDecisionMetricsBatch(
	ctx context.Context,
	queries []DecisionMetricQuery,
	opts DecisionEvalOptions,
) (map[string]int64, error) {
	if len(queries) == 0 {
		return map[string]int64{}, nil
	}
	if r == nil || r.db == nil {
		return nil, errors.New("metrics repository database pool is not available")
	}
	if err := validateDecisionMetricQueries(queries); err != nil {
		return nil, err
	}

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultDecisionMetricTimeout
	}
	timeoutCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	if err := r.acquireMetricSemaphore(timeoutCtx); err != nil {
		return nil, fmt.Errorf("decision metric concurrency limit: %w", err)
	}
	defer func() { <-r.sem }()

	conn, err := r.db.Acquire(timeoutCtx)
	if err != nil {
		return nil, fmt.Errorf("acquire connection for decision metrics: %w", err)
	}
	defer releaseMetricConn(conn)

	br := conn.SendBatch(timeoutCtx, decisionMetricBatch(queries, timeout))
	defer br.Close()
	return readDecisionMetricBatch(br, queries)
}

func decisionMetricBatch(queries []DecisionMetricQuery, timeout time.Duration) *pgx.Batch {
	stmtTimeoutMs := max(timeout.Milliseconds(), int64(1))
	batch := &pgx.Batch{}
	batch.Queue("BEGIN TRANSACTION ISOLATION LEVEL REPEATABLE READ READ ONLY")
	// The same metric can match a handful of threads or most of a team.
	// Plan for the actual ref and time range, scoped to this read-only batch.
	batch.Queue("SET LOCAL plan_cache_mode = force_custom_plan")
	batch.Queue(fmt.Sprintf("SET LOCAL statement_timeout = '%dms'", stmtTimeoutMs))
	for _, q := range queries {
		batch.Queue(strings.TrimSpace(strings.ReplaceAll(q.SQL, ";", "")), decisionMetricArgs(q))
	}
	batch.Queue("COMMIT")
	return batch
}

func readDecisionMetricBatch(br pgx.BatchResults, queries []DecisionMetricQuery) (map[string]int64, error) {
	out := make(map[string]int64, len(queries))
	if _, err := br.Exec(); err != nil {
		return nil, fmt.Errorf("begin decision snapshot: %w", err)
	}
	if _, err := br.Exec(); err != nil {
		return nil, fmt.Errorf("set decision query planning: %w", err)
	}
	if _, err := br.Exec(); err != nil {
		return nil, fmt.Errorf("set decision statement timeout: %w", err)
	}
	for _, q := range queries {
		val, err := readDecisionScalarCount(br)
		if err != nil {
			return nil, fmt.Errorf("decision metric %q: %w", q.Key, err)
		}
		out[q.Key] = val
	}
	if _, err := br.Exec(); err != nil {
		return nil, fmt.Errorf("commit decision snapshot: %w", err)
	}
	return out, nil
}

func validateDecisionMetricQueries(queries []DecisionMetricQuery) error {
	seen := make(map[string]bool, len(queries))
	for _, q := range queries {
		if strings.TrimSpace(q.Key) == "" || seen[q.Key] {
			return fmt.Errorf("invalid or duplicate decision metric key %q", q.Key)
		}
		seen[q.Key] = true
		if err := metricbuilder.ValidateSQLTeamScope(q.SQL); err != nil {
			return fmt.Errorf("decision metric %q: %w", q.Key, err)
		}
		if !q.hasDecisionScope() {
			return fmt.Errorf("decision metric %q: refValue, refKeys, teamIDs, and endTime are required", q.Key)
		}
		if q.StartTime != nil && q.StartTime.After(q.EndTime) {
			return fmt.Errorf("decision metric %q: start time cannot be after end time", q.Key)
		}
	}
	return nil
}

func (q DecisionMetricQuery) hasDecisionScope() bool {
	return strings.TrimSpace(q.RefValue) != "" && len(q.RefKeys) > 0 && len(q.TeamIDs) > 0 && !q.EndTime.IsZero()
}

func decisionMetricArgs(q DecisionMetricQuery) pgx.NamedArgs {
	args := pgx.NamedArgs{
		"end_time":  q.EndTime.UTC(),
		"ref_value": q.RefValue,
		"ref_keys":  q.RefKeys,
		"team_ids":  q.TeamIDs,
	}
	if q.StartTime != nil {
		args["start_time"] = q.StartTime.UTC()
	}
	for k, v := range q.Params {
		if _, exists := args[k]; !exists {
			args[k] = normalizeMetricParam(v)
		}
	}
	return args
}

func readDecisionScalarCount(br pgx.BatchResults) (int64, error) {
	rows, err := br.Query()
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return 0, err
		}
		return 0, fmt.Errorf("%w: zero rows returned", ErrDecisionMetricInvalidResult)
	}
	vals, err := rows.Values()
	if err != nil {
		return 0, err
	}
	if len(vals) != 1 || rows.Next() {
		return 0, ErrDecisionMetricInvalidResult
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	return decisionScalarCount(vals[0])
}

func decisionScalarCount(value any) (int64, error) {
	switch n := value.(type) {
	case int64:
		return n, nil
	case int32:
		return int64(n), nil
	case int16:
		return int64(n), nil
	case int:
		return int64(n), nil
	case float64:
		if !math.IsNaN(n) && !math.IsInf(n, 0) && math.Trunc(n) == n {
			return int64(n), nil
		}
	}
	return 0, fmt.Errorf("%w: got %T", ErrDecisionMetricInvalidResult, value)
}
