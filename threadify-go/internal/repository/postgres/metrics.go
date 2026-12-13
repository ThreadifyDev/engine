package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	sharedauth "threadify-go/shared/auth"
	"threadify-go/shared/metricbuilder"
)

type metricTeamIDsCtxKey struct{}

// WithMetricTeamIDs scopes metric SQL evaluation (@team_ids), delivery trend queries,
// and entity metric cache entries in ctx to the provided team IDs (typically the
// profile type's owning team).
func WithMetricTeamIDs(ctx context.Context, teamIDs []string) context.Context {
	cp := make([]string, 0, len(teamIDs))
	for _, id := range teamIDs {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			cp = append(cp, trimmed)
		}
	}
	return context.WithValue(ctx, metricTeamIDsCtxKey{}, cp)
}

func metricTeamIDsFromContext(ctx context.Context) ([]string, bool) {
	if ctx == nil {
		return nil, false
	}
	ids, ok := ctx.Value(metricTeamIDsCtxKey{}).([]string)
	return ids, ok
}

func resolveMetricTeamIDs(ctx context.Context) []string {
	if ids, ok := metricTeamIDsFromContext(ctx); ok {
		return ids
	}
	if scope := TeamScopeFromContext(ctx); !scope.All {
		return scope.TeamIDs
	}
	if teamID := sharedauth.CallerTeamID(ctx); teamID != "" {
		return []string{teamID}
	}
	return []string{}
}

func metricCacheTeamPrefix(ctx context.Context) string {
	ids := resolveMetricTeamIDs(ctx)
	if len(ids) == 0 {
		return "_none:"
	}
	cp := append([]string(nil), ids...)
	sort.Strings(cp)
	return strings.Join(cp, ",") + ":"
}

// maxConcurrentMetricQueries limits the number of metric SQL queries that can
// execute simultaneously, preventing connection-pool exhaustion under load.
const maxConcurrentMetricQueries = 10

type cachedMetricEntry struct {
	data      []byte
	expiresAt time.Time
}

type MetricsTemplate struct {
	ID          string
	MetricsName string
	Description string
	SQLContent  string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

type MetricsRepository struct {
	db              *pgxpool.Pool
	logger          *zap.Logger
	sem             chan struct{} // concurrency limiter for metric queries
	cacheMu         sync.Mutex
	cache           map[string]map[string]cachedMetricEntry
	sysTemplatesMu  sync.RWMutex
	sysTemplatesMap map[string]MetricsTemplate
}

func NewMetricsRepository(db *pgxpool.Pool, logger *zap.Logger) *MetricsRepository {
	return &MetricsRepository{
		db:              db,
		logger:          logger,
		sem:             make(chan struct{}, maxConcurrentMetricQueries),
		cache:           make(map[string]map[string]cachedMetricEntry),
		sysTemplatesMap: make(map[string]MetricsTemplate),
	}
}

// GetMetricsTemplate retrieves a metrics template by ID
func (r *MetricsRepository) GetMetricsTemplate(ctx context.Context, id string) (*MetricsTemplate, error) {
	query := `
		SELECT id, metrics_name, sql_content, created_at, updated_at
		FROM metrics_template
		WHERE id = $1
	`
	var tmpl MetricsTemplate
	err := r.db.QueryRow(ctx, query, id).Scan(
		&tmpl.ID,
		&tmpl.MetricsName,
		&tmpl.SQLContent,
		&tmpl.CreatedAt,
		&tmpl.UpdatedAt,
	)
	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, nil // Not found
		}
		return nil, fmt.Errorf("failed to get metrics template: %w", err)
	}

	return &tmpl, nil
}

// ListMetricsTemplates retrieves all metrics templates
func (r *MetricsRepository) ListMetricsTemplates(ctx context.Context) ([]MetricsTemplate, error) {
	query := `
		SELECT id, metrics_name, description, sql_content, created_at, updated_at
		FROM metrics_template
		WHERE is_system = false
		ORDER BY created_at DESC
	`
	rows, err := r.db.Query(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("failed to list metrics templates: %w", err)
	}
	defer rows.Close()

	var templates []MetricsTemplate
	for rows.Next() {
		var tmpl MetricsTemplate
		var desc sql.NullString
		if err := rows.Scan(
			&tmpl.ID,
			&tmpl.MetricsName,
			&desc,
			&tmpl.SQLContent,
			&tmpl.CreatedAt,
			&tmpl.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("failed to scan metrics template: %w", err)
		}
		if desc.Valid {
			tmpl.Description = desc.String
		}
		templates = append(templates, tmpl)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating metrics templates: %w", err)
	}

	return templates, nil
}

// GetSystemMetricsTemplatesByIDs returns built-in system_* templates using an in-memory cache
// after the first PostgreSQL load.
func (r *MetricsRepository) GetSystemMetricsTemplatesByIDs(ctx context.Context, ids []string) ([]MetricsTemplate, error) {
	if len(ids) == 0 {
		return []MetricsTemplate{}, nil
	}
	r.sysTemplatesMu.RLock()
	cached := make([]MetricsTemplate, 0, len(ids))
	allHit := true
	for _, id := range ids {
		if t, ok := r.sysTemplatesMap[id]; ok {
			cached = append(cached, t)
		} else {
			allHit = false
			break
		}
	}
	r.sysTemplatesMu.RUnlock()
	if allHit {
		return cached, nil
	}

	loaded, err := r.GetMetricsTemplatesByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	if len(loaded) == len(ids) {
		r.sysTemplatesMu.Lock()
		for _, t := range loaded {
			if strings.HasPrefix(t.ID, "system_") {
				r.sysTemplatesMap[t.ID] = t
			}
		}
		r.sysTemplatesMu.Unlock()
	}
	return loaded, nil
}

// GetMetricsTemplatesByIDs retrieves metrics templates by their IDs
func (r *MetricsRepository) GetMetricsTemplatesByIDs(ctx context.Context, ids []string) ([]MetricsTemplate, error) {
	if len(ids) == 0 {
		return []MetricsTemplate{}, nil
	}

	query := `
		SELECT id, metrics_name, description, sql_content, created_at, updated_at
		FROM metrics_template
		WHERE id = ANY($1)
	`
	rows, err := r.db.Query(ctx, query, ids)
	if err != nil {
		return nil, fmt.Errorf("failed to list metrics templates by ids: %w", err)
	}
	defer rows.Close()

	var templates []MetricsTemplate
	for rows.Next() {
		var tmpl MetricsTemplate
		var desc sql.NullString
		if err := rows.Scan(
			&tmpl.ID,
			&tmpl.MetricsName,
			&desc,
			&tmpl.SQLContent,
			&tmpl.CreatedAt,
			&tmpl.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("failed to scan metrics template: %w", err)
		}
		if desc.Valid {
			tmpl.Description = desc.String
		}
		templates = append(templates, tmpl)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating metrics templates: %w", err)
	}

	return templates, nil
}

// MetricBatchQuery describes one metric SQL query to run in a pipelined read-only batch.
type MetricBatchQuery struct {
	Key                     string
	SQL                     string
	StartTime               time.Time
	EndTime                 time.Time
	Params                  map[string]any
	SkipTeamScopeValidation bool
}

// EvaluateEntityMetricsBatch evaluates multiple entity metric queries in a single pipelined
// read-only transaction round-trip (BEGIN READ ONLY + SET LOCAL statement_timeout + N SELECTs + COMMIT).
// If any query fails mid-pipeline (aborting the PostgreSQL transaction), remaining queries fall back
// to individual read-only transactions so one broken metric never fails sibling metrics.
func (r *MetricsRepository) EvaluateEntityMetricsBatch(
	ctx context.Context,
	entityRefValue string,
	entityRefKeys []string,
	queries []MetricBatchQuery,
) (map[string][]map[string]any, map[string]error) {
	resultsOut := make(map[string][]map[string]any, len(queries))
	errsOut := make(map[string]error)
	if len(queries) == 0 {
		return resultsOut, errsOut
	}

	valid := filterValidMetricBatchQueries(queries, errsOut)
	if len(valid) == 0 {
		return resultsOut, errsOut
	}

	teamIDs := resolveMetricTeamIDs(ctx)
	pipelineOK, failedIdx := r.runEntityMetricsBatchPipeline(ctx, entityRefValue, entityRefKeys, teamIDs, valid, resultsOut, errsOut)
	if !pipelineOK && failedIdx >= 0 {
		r.runEntityMetricsFallback(ctx, entityRefValue, entityRefKeys, valid, failedIdx, resultsOut, errsOut)
	}
	return resultsOut, errsOut
}

const maxMetricTimeRange = 92 * 24 * time.Hour

func validateMetricTimeRange(startTime, endTime time.Time) error {
	if startTime.After(endTime) {
		return fmt.Errorf("startTime cannot be after endTime")
	}
	if endTime.Sub(startTime) > maxMetricTimeRange {
		return fmt.Errorf("time range exceeds the maximum allowed 3 months")
	}
	return nil
}

func filterValidMetricBatchQueries(queries []MetricBatchQuery, errsOut map[string]error) []MetricBatchQuery {
	valid := make([]MetricBatchQuery, 0, len(queries))
	for _, q := range queries {
		if !q.SkipTeamScopeValidation {
			if err := metricbuilder.ValidateSQLTeamScope(q.SQL); err != nil {
				errsOut[q.Key] = err
				continue
			}
		}
		if err := validateMetricTimeRange(q.StartTime, q.EndTime); err != nil {
			errsOut[q.Key] = err
			continue
		}
		valid = append(valid, q)
	}
	return valid
}

func buildMetricQueryArgs(
	startTime, endTime time.Time,
	entityRefValue string,
	entityRefKeys, teamIDs []string,
	params map[string]any,
) pgx.NamedArgs {
	args := pgx.NamedArgs{
		"start_time": startTime,
		"end_time":   endTime,
		"ref_value":  entityRefValue,
		"ref_keys":   entityRefKeys,
		"team_ids":   teamIDs,
	}
	for k, v := range params {
		if _, exists := args[k]; !exists {
			args[k] = normalizeMetricParam(v)
		}
	}
	return args
}

func wrapLimitedMetricQuery(sqlQuery string) (cleanQuery, limitedQuery string) {
	// Remove ALL semicolons from the template SQL — they are statement terminators
	// and are invalid inside the subquery wrapper we add for safety.
	cleanQuery = strings.TrimSpace(strings.ReplaceAll(sqlQuery, ";", ""))
	limitedQuery = fmt.Sprintf("SELECT * FROM (%s) AS subquery LIMIT 1000", cleanQuery)
	return cleanQuery, limitedQuery
}

func releaseMetricConn(conn *pgxpool.Conn) {
	if conn.Conn().PgConn().TxStatus() != 'I' {
		rbCtx, rbCancel := context.WithTimeout(context.Background(), 3*time.Second)
		_, _ = conn.Exec(rbCtx, "ROLLBACK")
		rbCancel()
	}
	conn.Release()
}

func (r *MetricsRepository) acquireMetricSemaphore(ctx context.Context) error {
	select {
	case r.sem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *MetricsRepository) runEntityMetricsBatchPipeline(
	ctx context.Context,
	entityRefValue string,
	entityRefKeys, teamIDs []string,
	valid []MetricBatchQuery,
	resultsOut map[string][]map[string]any,
	errsOut map[string]error,
) (bool, int) {
	if err := r.acquireMetricSemaphore(ctx); err != nil {
		for _, q := range valid {
			errsOut[q.Key] = err
		}
		return true, -1
	}
	defer func() { <-r.sem }()

	timeoutCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	conn, err := r.db.Acquire(timeoutCtx)
	if err != nil {
		return false, 0
	}
	defer releaseMetricConn(conn)

	batch := &pgx.Batch{}
	batch.Queue("BEGIN READ ONLY")
	batch.Queue("SET LOCAL statement_timeout = '20s'")
	for _, q := range valid {
		args := buildMetricQueryArgs(q.StartTime, q.EndTime, entityRefValue, entityRefKeys, teamIDs, q.Params)
		_, limitedQuery := wrapLimitedMetricQuery(q.SQL)
		batch.Queue(limitedQuery, args)
	}
	batch.Queue("COMMIT")

	br := conn.SendBatch(timeoutCtx, batch)
	defer br.Close()

	if _, err := br.Exec(); err != nil {
		return false, 0
	}
	if _, err := br.Exec(); err != nil {
		return false, 0
	}
	if ok, nextIdx := collectMetricBatchResults(br, valid, resultsOut, errsOut); !ok {
		return false, nextIdx
	}
	if _, err := br.Exec(); err != nil {
		return false, 0
	}
	return true, -1
}

func collectMetricBatchResults(
	br pgx.BatchResults,
	valid []MetricBatchQuery,
	resultsOut map[string][]map[string]any,
	errsOut map[string]error,
) (bool, int) {
	for i, q := range valid {
		rows, err := br.Query()
		if err != nil {
			errsOut[q.Key] = fmt.Errorf("failed to execute metrics query: %w", err)
			return false, i + 1
		}
		collected, collectErr := pgx.CollectRows(rows, pgx.RowToMap)
		rows.Close()
		if collectErr != nil {
			errsOut[q.Key] = fmt.Errorf("error collecting metrics results: %w", collectErr)
			return false, i + 1
		}
		resultsOut[q.Key] = collected
	}
	return true, -1
}

func (r *MetricsRepository) runEntityMetricsFallback(
	ctx context.Context,
	entityRefValue string,
	entityRefKeys []string,
	valid []MetricBatchQuery,
	startIdx int,
	resultsOut map[string][]map[string]any,
	errsOut map[string]error,
) {
	for i := startIdx; i < len(valid); i++ {
		q := valid[i]
		if _, alreadyDone := resultsOut[q.Key]; alreadyDone {
			continue
		}
		rows, err := r.evaluateEntityMetric(ctx, q.SQL, entityRefValue, entityRefKeys, q.StartTime, q.EndTime, q.Params)
		if err != nil {
			errsOut[q.Key] = err
		} else {
			resultsOut[q.Key] = rows
		}
	}
}

func (r *MetricsRepository) EvaluateEntityMetric(
	ctx context.Context,
	sqlQuery string,
	entityRefValue string,
	entityRefKeys []string,
	startTime time.Time,
	endTime time.Time,
	configuredParams map[string]any,
) ([]map[string]interface{}, error) {
	if err := metricbuilder.ValidateSQLTeamScope(sqlQuery); err != nil {
		return nil, err
	}
	return r.evaluateEntityMetric(ctx, sqlQuery, entityRefValue, entityRefKeys, startTime, endTime, configuredParams)
}

func (r *MetricsRepository) evaluateEntityMetric(
	ctx context.Context,
	sqlQuery string,
	entityRefValue string,
	entityRefKeys []string,
	startTime time.Time,
	endTime time.Time,
	configuredParams map[string]any,
) ([]map[string]interface{}, error) {
	if err := validateMetricTimeRange(startTime, endTime); err != nil {
		return nil, err
	}

	// Acquire semaphore slot to limit concurrent DB connections used by metrics.
	if err := r.acquireMetricSemaphore(ctx); err != nil {
		return nil, err
	}
	defer func() { <-r.sem }()

	args := buildMetricQueryArgs(startTime, endTime, entityRefValue, entityRefKeys, resolveMetricTeamIDs(ctx), configuredParams)
	cleanQuery, limitedQuery := wrapLimitedMetricQuery(sqlQuery)

	timeoutCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	conn, err := r.db.Acquire(timeoutCtx)
	if err != nil {
		return nil, fmt.Errorf("failed to acquire connection for metrics query: %w", err)
	}
	defer releaseMetricConn(conn)

	return r.execSingleMetricBatch(timeoutCtx, conn, cleanQuery, limitedQuery, args)
}

func (r *MetricsRepository) execSingleMetricBatch(
	ctx context.Context,
	conn *pgxpool.Conn,
	cleanQuery, limitedQuery string,
	args pgx.NamedArgs,
) ([]map[string]interface{}, error) {
	// Pipeline BEGIN READ ONLY + SET LOCAL statement_timeout + SELECT + COMMIT in 1 network round-trip.
	batch := &pgx.Batch{}
	batch.Queue("BEGIN READ ONLY")
	batch.Queue("SET LOCAL statement_timeout = '20s'")
	batch.Queue(limitedQuery, args)
	batch.Queue("COMMIT")

	br := conn.SendBatch(ctx, batch)
	defer br.Close()

	if _, err := br.Exec(); err != nil {
		return nil, fmt.Errorf("failed to begin read-only transaction: %w", err)
	}
	if _, err := br.Exec(); err != nil {
		return nil, fmt.Errorf("failed to set statement timeout: %w", err)
	}
	rows, err := br.Query()
	if err != nil {
		r.logger.Error("metrics query execution failed",
			zap.String("cleanQuery", cleanQuery),
			zap.Error(err),
		)
		return nil, fmt.Errorf("failed to execute metrics query: %w", err)
	}
	results, collectErr := pgx.CollectRows(rows, pgx.RowToMap)
	rows.Close()
	if collectErr != nil {
		return nil, fmt.Errorf("error collecting metrics results: %w", collectErr)
	}
	if _, err := br.Exec(); err != nil {
		return nil, fmt.Errorf("failed to commit metrics transaction: %w", err)
	}

	return results, nil
}

func (r *MetricsRepository) GetCachedEntityMetrics(ctx context.Context, profileID, rangeVal, configVersion string) (map[string]any, bool) {
	fieldKey := metricCacheTeamPrefix(ctx) + rangeVal + ":" + configVersion

	r.cacheMu.Lock()
	profileCache := r.cache[profileID]
	entry, ok := profileCache[fieldKey]
	if ok && time.Now().After(entry.expiresAt) {
		delete(profileCache, fieldKey)
		ok = false
	}
	r.cacheMu.Unlock()
	if !ok || len(entry.data) == 0 {
		return nil, false
	}

	var cachedMap map[string]any
	if err := json.Unmarshal(entry.data, &cachedMap); err != nil {
		r.logger.Warn("failed to unmarshal cached entity metrics",
			zap.String("profileID", profileID),
			zap.String("range", rangeVal),
			zap.Error(err),
		)
		return nil, false
	}

	return cachedMap, true
}

func (r *MetricsRepository) CacheEntityMetrics(ctx context.Context, profileID, rangeVal, configVersion string, metrics map[string]any) {
	resultBytes, err := json.Marshal(metrics)
	if err != nil {
		r.logger.Warn("failed to marshal entity metrics for caching",
			zap.String("profileID", profileID),
			zap.String("range", rangeVal),
			zap.Error(err),
		)
		return
	}

	fieldKey := metricCacheTeamPrefix(ctx) + rangeVal + ":" + configVersion
	r.cacheMu.Lock()
	if r.cache == nil {
		r.cache = make(map[string]map[string]cachedMetricEntry)
	}
	if r.cache[profileID] == nil {
		r.cache[profileID] = make(map[string]cachedMetricEntry)
	}
	r.cache[profileID][fieldKey] = cachedMetricEntry{
		data:      resultBytes,
		expiresAt: time.Now().Add(30 * time.Minute),
	}
	r.cacheMu.Unlock()
}

// InvalidateEntityMetrics immediately deletes all cached metrics for a profile
func (r *MetricsRepository) InvalidateEntityMetrics(_ context.Context, profileID string) error {
	r.cacheMu.Lock()
	delete(r.cache, profileID)
	r.cacheMu.Unlock()
	return nil
}

// ClearCache clears all cached entity metrics entries (e.g. after team reassignment).
func (r *MetricsRepository) ClearCache() {
	r.cacheMu.Lock()
	r.cache = make(map[string]map[string]cachedMetricEntry)
	r.cacheMu.Unlock()
}

// normalizeMetricParam converts JSON-unmarshaled string slices ([]any) into []string
// so pgx can bind them to PostgreSQL text[] parameters (e.g. JSONB #>> @pN).
func normalizeMetricParam(v any) any {
	slice, ok := v.([]any)
	if !ok {
		return v
	}
	strs := make([]string, len(slice))
	for i, item := range slice {
		s, ok := item.(string)
		if !ok {
			return v
		}
		strs[i] = s
	}
	return strs
}
