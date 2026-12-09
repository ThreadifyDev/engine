package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"threadify-go/shared/ingestion"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/threadify/engine/internal/domain"
)

// LiveValidationRepository adapts postgres.ValidationRepository to the GraphQL
// validation reader interface.
type LiveValidationRepository struct {
	postgresRepo *ValidationRepository
}

func NewLiveValidationRepository(postgresRepo *ValidationRepository) *LiveValidationRepository {
	return &LiveValidationRepository{postgresRepo: postgresRepo}
}

func (r *LiveValidationRepository) GetPostgresRepo() *ValidationRepository {
	return r.postgresRepo
}

func (r *LiveValidationRepository) GetValidationResultsWithCache(ctx context.Context, threadID, stepName, idempotencyKey string) ([]*domain.ValidationResultInfo, error) {
	return r.postgresRepo.GetValidationResults(ctx, threadID, stepName, idempotencyKey)
}

func (r *LiveValidationRepository) GetValidationResultsWithPermissionCheck(
	ctx context.Context,
	threadID, companyID string,
	permCheck *domain.PermissionCheckResult,
	options *domain.ValidationQueryOptions,
) ([]*domain.ValidationResultInfo, error) {
	if permCheck == nil || !permCheck.HasAccess {
		return []*domain.ValidationResultInfo{}, nil
	}
	return r.postgresRepo.GetValidationResultsWithPermissionCheck(ctx, threadID, companyID, options)
}

// LiveOTelTraceRepository implements domain.OTelTraceCorrelationRepository in PostgreSQL.
type LiveOTelTraceRepository struct {
	pool    *pgxpool.Pool
	mapTTL  time.Duration
	lockTTL time.Duration
}

func NewLiveOTelTraceRepository(pool *pgxpool.Pool, mapTTL, lockTTL time.Duration) *LiveOTelTraceRepository {
	return &LiveOTelTraceRepository{pool: pool, mapTTL: mapTTL, lockTTL: lockTTL}
}

func (r *LiveOTelTraceRepository) GetThreadID(ctx context.Context, companyID, traceID string) (string, error) {
	var threadID string
	err := r.pool.QueryRow(ctx, `
		SELECT thread_id FROM otel_trace_correlations
		WHERE company_id = $1 AND trace_id = $2 AND expires_at > NOW()`,
		companyID, traceID,
	).Scan(&threadID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return threadID, err
}

// GetTraceCorrelation fetches both thread_id and completed status in 1 SQL round-trip.
func (r *LiveOTelTraceRepository) GetTraceCorrelation(ctx context.Context, companyID, traceID string) (string, bool, error) {
	var threadID string
	var completed bool
	err := r.pool.QueryRow(ctx, `
		SELECT thread_id, completed
		FROM otel_trace_correlations
		WHERE company_id = $1 AND trace_id = $2 AND expires_at > NOW()`,
		companyID, traceID,
	).Scan(&threadID, &completed)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return threadID, completed, err
}

// BindOrGetThreadID atomically sets thread_id if absent/expired and returns the winning thread_id in 1 CTE.
func (r *LiveOTelTraceRepository) BindOrGetThreadID(ctx context.Context, companyID, traceID, threadID string) (string, error) {
	exp := time.Now().UTC().Add(r.mapTTL)
	var winning string
	err := r.pool.QueryRow(ctx, `
		WITH upd AS (
			INSERT INTO otel_trace_correlations (company_id, trace_id, thread_id, expires_at, updated_at)
			VALUES ($1, $2, $3, $4, NOW())
			ON CONFLICT (company_id, trace_id) DO UPDATE SET
				thread_id = EXCLUDED.thread_id,
				expires_at = EXCLUDED.expires_at,
				updated_at = NOW()
			WHERE otel_trace_correlations.thread_id = '' OR otel_trace_correlations.expires_at <= NOW()
			RETURNING thread_id
		)
		SELECT COALESCE(
			(SELECT thread_id FROM upd),
			(SELECT thread_id FROM otel_trace_correlations WHERE company_id = $1 AND trace_id = $2 AND expires_at > NOW()),
			''
		)`,
		companyID, traceID, threadID, exp,
	).Scan(&winning)
	return winning, err
}

func (r *LiveOTelTraceRepository) MarkTraceCompleted(ctx context.Context, companyID, traceID string) error {
	exp := time.Now().UTC().Add(r.mapTTL)
	_, err := r.pool.Exec(ctx, `
		INSERT INTO otel_trace_correlations (company_id, trace_id, thread_id, completed, expires_at, updated_at)
		VALUES ($1, $2, '', TRUE, $3, NOW())
		ON CONFLICT (company_id, trace_id) DO UPDATE SET
			completed = TRUE,
			expires_at = EXCLUDED.expires_at,
			updated_at = NOW()`,
		companyID, traceID, exp,
	)
	return err
}

func (r *LiveOTelTraceRepository) AcquireCreationLock(ctx context.Context, companyID, traceID, token string) (bool, error) {
	now := time.Now().UTC()
	lockExp := now.Add(r.lockTTL)
	mapExp := now.Add(r.mapTTL)
	tag, err := r.pool.Exec(ctx, `
		INSERT INTO otel_trace_correlations (company_id, trace_id, thread_id, lock_token, lock_expires_at, expires_at, updated_at)
		VALUES ($1, $2, '', $3, $4, $5, NOW())
		ON CONFLICT (company_id, trace_id) DO UPDATE SET
			lock_token = EXCLUDED.lock_token,
			lock_expires_at = EXCLUDED.lock_expires_at,
			updated_at = NOW()
		WHERE otel_trace_correlations.lock_token IS NULL
		   OR otel_trace_correlations.lock_expires_at IS NULL
		   OR otel_trace_correlations.lock_expires_at <= NOW()`,
		companyID, traceID, token, lockExp, mapExp,
	)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

func (r *LiveOTelTraceRepository) ReleaseCreationLock(ctx context.Context, companyID, traceID, token string) error {
	_, err := r.pool.Exec(ctx, `
		UPDATE otel_trace_correlations
		SET lock_token = NULL, lock_expires_at = NULL, updated_at = NOW()
		WHERE company_id = $1 AND trace_id = $2 AND lock_token = $3`,
		companyID, traceID, token,
	)
	return err
}

// ClaimSpanWithTraceCheck checks existing span state, claims the span if unclaimed/expired,
// and reads trace completion status in a single SQL CTE (collapsing 3 queries/span to 1).
func (r *LiveOTelTraceRepository) ClaimSpanWithTraceCheck(
	ctx context.Context,
	companyID, traceID, spanID, token string,
) (alreadyDone bool, claimed bool, traceCompleted bool, err error) {
	exp := time.Now().UTC().Add(r.lockTTL)
	err = r.pool.QueryRow(ctx, `
		WITH cur AS (
			SELECT state, expires_at
			  FROM otel_span_states
			 WHERE company_id = $1 AND trace_id = $2 AND span_id = $3
		),
		clm AS (
			INSERT INTO otel_span_states (company_id, trace_id, span_id, state, token, expires_at, updated_at)
			SELECT $1, $2, $3, $4, $4, $5, NOW()
			 WHERE NOT EXISTS (SELECT 1 FROM cur WHERE expires_at > NOW() AND state = 'done')
			ON CONFLICT (company_id, trace_id, span_id) DO UPDATE SET
				state = EXCLUDED.state,
				token = EXCLUDED.token,
				expires_at = EXCLUDED.expires_at,
				updated_at = NOW()
			WHERE otel_span_states.expires_at <= NOW()
			RETURNING 1
		)
		SELECT EXISTS (SELECT 1 FROM cur WHERE expires_at > NOW() AND state = 'done'),
		       EXISTS (SELECT 1 FROM clm),
		       COALESCE((
		           SELECT completed
		             FROM otel_trace_correlations
		            WHERE company_id = $1 AND trace_id = $2 AND expires_at > NOW()
		       ), false)`,
		companyID, traceID, spanID, token, exp,
	).Scan(&alreadyDone, &claimed, &traceCompleted)
	return alreadyDone, claimed, traceCompleted, err
}

func (r *LiveOTelTraceRepository) completeSpan(ctx context.Context, companyID, traceID, spanID, token string) error {
	exp := time.Now().UTC().Add(r.mapTTL)
	tag, err := r.pool.Exec(ctx, `
		UPDATE otel_span_states
		SET state = 'done', expires_at = $5, updated_at = NOW()
		WHERE company_id = $1 AND trace_id = $2 AND span_id = $3 AND token = $4`,
		companyID, traceID, spanID, token, exp,
	)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errors.New("OTLP span claim ownership was lost")
	}
	return nil
}

func (r *LiveOTelTraceRepository) releaseSpan(ctx context.Context, companyID, traceID, spanID, token string) error {
	_, err := r.pool.Exec(ctx, `
		DELETE FROM otel_span_states
		WHERE company_id = $1 AND trace_id = $2 AND span_id = $3 AND token = $4 AND state != 'done'`,
		companyID, traceID, spanID, token,
	)
	return err
}

type (
	OTelCorrelationState = domain.OTelCorrelationState
	OTelSpanClaimInput   = domain.OTelSpanClaimInput
	OTelSpanClaimOutcome = domain.OTelSpanClaimOutcome
)

// GetTraceCorrelationsBatch fetches (thread_id, completed) for multiple (company_id, trace_id) keys in 1 SQL query.
func (r *LiveOTelTraceRepository) GetTraceCorrelationsBatch(
	ctx context.Context,
	companyIDs, traceIDs []string,
) (map[[2]string]OTelCorrelationState, error) {
	out := make(map[[2]string]OTelCorrelationState, len(companyIDs))
	if len(companyIDs) == 0 {
		return out, nil
	}
	rows, err := r.pool.Query(ctx, `
		SELECT c.company_id, c.trace_id, c.thread_id, c.completed
		FROM UNNEST($1::text[], $2::text[]) AS k(company_id, trace_id)
		JOIN otel_trace_correlations c
		  ON c.company_id = k.company_id
		 AND c.trace_id = k.trace_id
		WHERE c.expires_at > NOW()`,
		companyIDs, traceIDs,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid, tid, threadID string
		var completed bool
		if err := rows.Scan(&cid, &tid, &threadID, &completed); err != nil {
			return nil, err
		}
		out[[2]string{cid, tid}] = OTelCorrelationState{ThreadID: threadID, Completed: completed}
	}
	return out, rows.Err()
}

// ClaimSpansBatch checks span states, claims unclaimed/expired spans, and checks trace completion
// across an entire flushed buffer in 1 SQL CTE.
func (r *LiveOTelTraceRepository) ClaimSpansBatch(
	ctx context.Context,
	claims []OTelSpanClaimInput,
) ([]OTelSpanClaimOutcome, error) {
	if len(claims) == 0 {
		return nil, nil
	}
	cids := make([]string, len(claims))
	tids := make([]string, len(claims))
	sids := make([]string, len(claims))
	toks := make([]string, len(claims))
	for i, c := range claims {
		cids[i] = c.CompanyID
		tids[i] = c.TraceID
		sids[i] = c.SpanID
		toks[i] = c.Token
	}
	exp := time.Now().UTC().Add(r.lockTTL)

	rows, err := r.pool.Query(ctx, `
		WITH inp AS (
			SELECT ord::int AS idx, company_id, trace_id, span_id, token
			FROM UNNEST($1::text[], $2::text[], $3::text[], $4::text[]) WITH ORDINALITY AS u(company_id, trace_id, span_id, token, ord)
		),
		dedup AS (
			SELECT DISTINCT ON (company_id, trace_id, span_id) idx, company_id, trace_id, span_id, token
			FROM inp
			ORDER BY company_id, trace_id, span_id, idx ASC
		),
		cur AS (
			SELECT s.company_id, s.trace_id, s.span_id, s.state, s.expires_at
			FROM otel_span_states s
			JOIN dedup d ON d.company_id = s.company_id AND d.trace_id = s.trace_id AND d.span_id = s.span_id
		),
		clm AS (
			INSERT INTO otel_span_states (company_id, trace_id, span_id, state, token, expires_at, updated_at)
			SELECT d.company_id, d.trace_id, d.span_id, d.token, d.token, $5, NOW()
			FROM dedup d
			WHERE NOT EXISTS (
				SELECT 1 FROM cur c
				WHERE c.company_id = d.company_id AND c.trace_id = d.trace_id AND c.span_id = d.span_id
				  AND c.expires_at > NOW() AND c.state = 'done'
			)
			ON CONFLICT (company_id, trace_id, span_id) DO UPDATE SET
				state = EXCLUDED.state,
				token = EXCLUDED.token,
				expires_at = EXCLUDED.expires_at,
				updated_at = NOW()
			WHERE otel_span_states.expires_at <= NOW()
			RETURNING company_id, trace_id, span_id, token
		)
		SELECT i.idx,
		       EXISTS (
		           SELECT 1 FROM cur c
		           WHERE c.company_id = i.company_id AND c.trace_id = i.trace_id AND c.span_id = i.span_id
		             AND c.expires_at > NOW() AND c.state = 'done'
		       ) AS already_done,
		       EXISTS (
		           SELECT 1 FROM clm m
		           WHERE m.company_id = i.company_id AND m.trace_id = i.trace_id AND m.span_id = i.span_id
		             AND m.token = i.token
		       ) AS claimed,
		       COALESCE((
		           SELECT tc.completed
		           FROM otel_trace_correlations tc
		           WHERE tc.company_id = i.company_id AND tc.trace_id = i.trace_id AND tc.expires_at > NOW()
		       ), false) AS trace_completed
		FROM inp i
		ORDER BY i.idx ASC`,
		cids, tids, sids, toks, exp,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	outcomes := make([]OTelSpanClaimOutcome, len(claims))
	for rows.Next() {
		var idx int
		var o OTelSpanClaimOutcome
		if err := rows.Scan(&idx, &o.AlreadyDone, &o.Claimed, &o.TraceCompleted); err != nil {
			return nil, err
		}
		if idx >= 1 && idx <= len(outcomes) {
			outcomes[idx-1] = o
		}
	}
	return outcomes, rows.Err()
}

// CompleteSpansBatch marks multiple claimed spans 'done' in 1 SQL query.
func (r *LiveOTelTraceRepository) CompleteSpansBatch(ctx context.Context, claims []OTelSpanClaimInput) error {
	if len(claims) == 0 {
		return nil
	}
	if len(claims) == 1 {
		return r.completeSpan(ctx, claims[0].CompanyID, claims[0].TraceID, claims[0].SpanID, claims[0].Token)
	}
	cids := make([]string, len(claims))
	tids := make([]string, len(claims))
	sids := make([]string, len(claims))
	toks := make([]string, len(claims))
	for i, c := range claims {
		cids[i] = c.CompanyID
		tids[i] = c.TraceID
		sids[i] = c.SpanID
		toks[i] = c.Token
	}
	exp := time.Now().UTC().Add(r.mapTTL)
	tag, err := r.pool.Exec(ctx, `
		UPDATE otel_span_states AS s
		SET state = 'done', expires_at = $5, updated_at = NOW()
		FROM UNNEST($1::text[], $2::text[], $3::text[], $4::text[]) AS u(company_id, trace_id, span_id, token)
		WHERE s.company_id = u.company_id
		  AND s.trace_id = u.trace_id
		  AND s.span_id = u.span_id
		  AND s.token = u.token`,
		cids, tids, sids, toks, exp,
	)
	if err != nil {
		return err
	}
	if int(tag.RowsAffected()) != len(claims) {
		return errors.New("OTLP span claim ownership was lost")
	}
	return nil
}

// ReleaseSpansBatch deletes multiple uncompleted span claims in 1 SQL query.
func (r *LiveOTelTraceRepository) ReleaseSpansBatch(ctx context.Context, claims []OTelSpanClaimInput) error {
	if len(claims) == 0 {
		return nil
	}
	if len(claims) == 1 {
		return r.releaseSpan(ctx, claims[0].CompanyID, claims[0].TraceID, claims[0].SpanID, claims[0].Token)
	}
	cids := make([]string, len(claims))
	tids := make([]string, len(claims))
	sids := make([]string, len(claims))
	toks := make([]string, len(claims))
	for i, c := range claims {
		cids[i] = c.CompanyID
		tids[i] = c.TraceID
		sids[i] = c.SpanID
		toks[i] = c.Token
	}
	_, err := r.pool.Exec(ctx, `
		DELETE FROM otel_span_states AS s
		USING UNNEST($1::text[], $2::text[], $3::text[], $4::text[]) AS u(company_id, trace_id, span_id, token)
		WHERE s.company_id = u.company_id
		  AND s.trace_id = u.trace_id
		  AND s.span_id = u.span_id
		  AND s.token = u.token
		  AND s.state != 'done'`,
		cids, tids, sids, toks,
	)
	return err
}

type cachedTeamPolicy struct {
	policy    *ingestion.CompiledTeamPolicy
	expiresAt time.Time
}

type cachedTeamOps struct {
	ops       map[ingestion.OperationKey]struct{}
	expiresAt time.Time
}

// LiveOTelOperations implements ingestion.Store in PostgreSQL with a short-lived
// compiled per-team policy cache and bounded-cardinality rolling-window tallies.
type LiveOTelOperations struct {
	pool      *pgxpool.Pool
	cacheMu   sync.RWMutex
	policies  map[[2]string]cachedTeamPolicy
	knownMu   sync.Mutex
	knownOps  map[[2]string]cachedTeamOps
	lastPrune map[[2]string]time.Time
}

func NewLiveOTelOperations(pool *pgxpool.Pool) *LiveOTelOperations {
	return &LiveOTelOperations{
		pool:      pool,
		policies:  make(map[[2]string]cachedTeamPolicy),
		knownOps:  make(map[[2]string]cachedTeamOps),
		lastPrune: make(map[[2]string]time.Time),
	}
}

// LoadPolicy returns a cached compiled per-team policy (reloading after 2s TTL or SaveConfig).
func (s *LiveOTelOperations) LoadPolicy(ctx context.Context, companyID, teamID string) (*ingestion.CompiledTeamPolicy, error) {
	key := [2]string{companyID, teamID}
	now := time.Now()
	s.cacheMu.RLock()
	entry, ok := s.policies[key]
	s.cacheMu.RUnlock()
	if ok && now.Before(entry.expiresAt) && entry.policy != nil {
		return entry.policy, nil
	}
	cfg, err := s.LoadConfig(ctx, companyID, teamID)
	if err != nil {
		return nil, err
	}
	p, err := ingestion.CompileTeamPolicy(cfg)
	if err != nil {
		return nil, err
	}
	s.cacheMu.Lock()
	s.policies[key] = cachedTeamPolicy{
		policy:    p,
		expiresAt: time.Now().Add(2 * time.Second),
	}
	s.cacheMu.Unlock()
	return p, nil
}

// LoadConfig loads the persisted per-team OTel operation config.
// New teams start with nothing ticked and no advanced patterns.
func (s *LiveOTelOperations) LoadConfig(ctx context.Context, companyID, teamID string) (ingestion.TeamConfig, error) {
	result := ingestion.TeamConfig{
		TeamID: teamID,
		Rows:   []ingestion.OperationRule{},
		Advanced: ingestion.AdvancedPatterns{
			Include: []string{},
			Exclude: []string{},
		},
	}
	var rowsRaw, incRaw, excRaw []byte
	var updatedAt sql.NullTime
	err := s.pool.QueryRow(ctx, `
		SELECT revision, rows, advanced_include, advanced_exclude, updated_at
		FROM otel_team_ingestion_config
		WHERE company_id = $1 AND team_id = $2`,
		companyID, teamID,
	).Scan(&result.Revision, &rowsRaw, &incRaw, &excRaw, &updatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return result, nil
	}
	if err != nil {
		return result, err
	}
	if len(rowsRaw) > 0 {
		if err := json.Unmarshal(rowsRaw, &result.Rows); err != nil {
			return result, err
		}
		result.Rows, err = ingestion.NormalizeRows(result.Rows)
		if err != nil {
			return result, err
		}
	}
	if len(incRaw) > 0 {
		if err := json.Unmarshal(incRaw, &result.Advanced.Include); err != nil {
			return result, err
		}
	}
	if len(excRaw) > 0 {
		if err := json.Unmarshal(excRaw, &result.Advanced.Exclude); err != nil {
			return result, err
		}
	}
	result.Advanced, err = ingestion.NormalizeAdvanced(result.Advanced)
	if err != nil {
		return result, err
	}
	if updatedAt.Valid {
		t := updatedAt.Time
		result.UpdatedAt = &t
	}
	return result, nil
}

// SaveConfig persists per-team operation rows and advanced patterns using optimistic locking on revision.
func (s *LiveOTelOperations) SaveConfig(
	ctx context.Context,
	companyID, teamID, revision string,
	rows []ingestion.OperationRule,
	advanced ingestion.AdvancedPatterns,
) (ingestion.TeamConfig, error) {
	normRows, err := ingestion.NormalizeRows(rows)
	if err != nil {
		return ingestion.TeamConfig{}, err
	}
	normAdv, err := ingestion.NormalizeAdvanced(advanced)
	if err != nil {
		return ingestion.TeamConfig{}, err
	}
	rowsJSON, err := json.Marshal(normRows)
	if err != nil {
		return ingestion.TeamConfig{}, err
	}
	incJSON, err := json.Marshal(normAdv.Include)
	if err != nil {
		return ingestion.TeamConfig{}, err
	}
	excJSON, err := json.Marshal(normAdv.Exclude)
	if err != nil {
		return ingestion.TeamConfig{}, err
	}

	next := uuid.NewString()
	now := time.Now().UTC()

	var savedRev string
	err = s.pool.QueryRow(ctx, `
		INSERT INTO otel_team_ingestion_config (company_id, team_id, revision, rows, advanced_include, advanced_exclude, updated_at)
		VALUES ($1, $2, $3, $4::jsonb, $5::jsonb, $6::jsonb, $7)
		ON CONFLICT (company_id, team_id) DO UPDATE SET
			revision = EXCLUDED.revision,
			rows = EXCLUDED.rows,
			advanced_include = EXCLUDED.advanced_include,
			advanced_exclude = EXCLUDED.advanced_exclude,
			updated_at = EXCLUDED.updated_at
		WHERE otel_team_ingestion_config.revision = $8
		RETURNING revision`,
		companyID, teamID, next, rowsJSON, incJSON, excJSON, now, revision,
	).Scan(&savedRev)
	if errors.Is(err, pgx.ErrNoRows) {
		return ingestion.TeamConfig{}, ingestion.ErrConflict
	}
	if err != nil {
		return ingestion.TeamConfig{}, err
	}

	cfg := ingestion.TeamConfig{
		TeamID:    teamID,
		Revision:  savedRev,
		Rows:      normRows,
		Advanced:  normAdv,
		UpdatedAt: &now,
	}
	key := [2]string{companyID, teamID}
	if p, cErr := ingestion.CompileTeamPolicy(cfg); cErr == nil {
		s.cacheMu.Lock()
		s.policies[key] = cachedTeamPolicy{policy: p, expiresAt: time.Now().Add(2 * time.Second)}
		s.cacheMu.Unlock()
	} else {
		s.cacheMu.Lock()
		delete(s.policies, key)
		s.cacheMu.Unlock()
	}
	return cfg, nil
}

// RecordTallies upserts hourly rolling-window tallies for observed operations.
// Cardinality is bounded per team (MaxOperationsPerTeam) and per operation (MaxAttributesPerOperation).
// Attribute values are never accepted or stored.
func (s *LiveOTelOperations) RecordTallies(ctx context.Context, companyID, teamID string, deltas []ingestion.TallyDelta) error {
	if len(deltas) == 0 || companyID == "" || teamID == "" {
		return nil
	}
	if err := s.ensureKnownOpsLoaded(ctx, companyID, teamID); err != nil {
		return err
	}

	batch := &pgx.Batch{}
	queued := 0
	for _, d := range deltas {
		if d.Service == "" || d.Operation == "" || d.SpanCount <= 0 {
			continue
		}
		opKey := ingestion.OperationKey{Service: d.Service, Operation: d.Operation}
		if !s.allowKnownOp(companyID, teamID, opKey) {
			continue
		}
		ts := d.LastSeenAt
		if ts.IsZero() {
			ts = time.Now().UTC()
		} else {
			ts = ts.UTC()
		}
		bucket := ts.Truncate(time.Hour)
		attrCounts := trimAttributeCounts(d.AttributeCounts, ingestion.MaxAttributesPerOperation)
		attrJSON, mErr := json.Marshal(attrCounts)
		if mErr != nil {
			continue
		}
		batch.Queue(`
			INSERT INTO otel_operation_tallies (
				company_id, team_id, bucket_hour, service, operation,
				span_count, trace_count, marked, default_step_name, attribute_counts,
				first_seen_at, last_seen_at
			) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10::jsonb, $11, $11)
			ON CONFLICT (company_id, team_id, bucket_hour, service, operation) DO UPDATE SET
				span_count = otel_operation_tallies.span_count + EXCLUDED.span_count,
				trace_count = otel_operation_tallies.trace_count + EXCLUDED.trace_count,
				marked = otel_operation_tallies.marked OR EXCLUDED.marked,
				default_step_name = CASE
					WHEN EXCLUDED.default_step_name <> '' THEN EXCLUDED.default_step_name
					ELSE otel_operation_tallies.default_step_name
				END,
				attribute_counts = (
					SELECT COALESCE(jsonb_object_agg(k, v), '{}'::jsonb)
					FROM (
						SELECT k, SUM(val)::bigint AS v
						FROM (
							SELECT key AS k, value::bigint AS val FROM jsonb_each_text(otel_operation_tallies.attribute_counts)
							UNION ALL
							SELECT key AS k, value::bigint AS val FROM jsonb_each_text(EXCLUDED.attribute_counts)
						) merged
						GROUP BY k
						ORDER BY SUM(val) DESC, k ASC
						LIMIT $12
					) bounded
				),
				first_seen_at = LEAST(otel_operation_tallies.first_seen_at, EXCLUDED.first_seen_at),
				last_seen_at = GREATEST(otel_operation_tallies.last_seen_at, EXCLUDED.last_seen_at)`,
			companyID, teamID, bucket, d.Service, d.Operation,
			d.SpanCount, d.TraceCount, d.Marked, d.DefaultStepName, attrJSON,
			ts, ingestion.MaxAttributesPerOperation,
		)
		queued++
	}
	if queued == 0 {
		return nil
	}
	br := s.pool.SendBatch(ctx, batch)
	for i := 0; i < queued; i++ {
		if _, err := br.Exec(); err != nil {
			_ = br.Close()
			return err
		}
	}
	if err := br.Close(); err != nil {
		return err
	}
	s.maybePruneTallies(ctx, companyID, teamID)
	return nil
}

// LoadTallies aggregates rolling-window tallies for one team over the last windowHours hours.
func (s *LiveOTelOperations) LoadTallies(ctx context.Context, companyID, teamID string, windowHours int) ([]ingestion.ObservedOperation, error) {
	if windowHours <= 0 {
		windowHours = ingestion.DefaultWindowHours
	}
	cutoff := time.Now().UTC().Add(-time.Duration(windowHours) * time.Hour).Truncate(time.Hour)
	rows, err := s.pool.Query(ctx, `
		SELECT service, operation, span_count, trace_count, marked, default_step_name, attribute_counts, first_seen_at, last_seen_at
		FROM otel_operation_tallies
		WHERE company_id = $1 AND team_id = $2 AND bucket_hour >= $3
		ORDER BY bucket_hour ASC`,
		companyID, teamID, cutoff,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	agg := make(map[ingestion.OperationKey]*ingestion.ObservedOperation)
	for rows.Next() {
		var svc, op, defStep string
		var spanCnt, traceCnt int64
		var marked bool
		var attrRaw []byte
		var firstAt, lastAt time.Time
		if err := rows.Scan(&svc, &op, &spanCnt, &traceCnt, &marked, &defStep, &attrRaw, &firstAt, &lastAt); err != nil {
			return nil, err
		}
		k := ingestion.OperationKey{Service: svc, Operation: op}
		entry, ok := agg[k]
		if !ok {
			f := firstAt
			l := lastAt
			entry = &ingestion.ObservedOperation{
				Service:         svc,
				Operation:       op,
				DefaultStepName: defStep,
				AttributeCounts: make(map[string]int64),
				FirstSeenAt:     &f,
				LastSeenAt:      &l,
			}
			agg[k] = entry
		}
		entry.SpanCount += spanCnt
		entry.TraceCount += traceCnt
		if marked {
			entry.Marked = true
		}
		if defStep != "" {
			entry.DefaultStepName = defStep
		}
		if firstAt.Before(*entry.FirstSeenAt) {
			f := firstAt
			entry.FirstSeenAt = &f
		}
		if lastAt.After(*entry.LastSeenAt) {
			l := lastAt
			entry.LastSeenAt = &l
		}
		if len(attrRaw) > 0 {
			var attrs map[string]int64
			if err := json.Unmarshal(attrRaw, &attrs); err == nil {
				for ak, av := range attrs {
					entry.AttributeCounts[ak] += av
				}
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]ingestion.ObservedOperation, 0, len(agg))
	for _, entry := range agg {
		entry.AttributeCounts = trimAttributeCounts(entry.AttributeCounts, ingestion.MaxAttributesPerOperation)
		out = append(out, *entry)
	}
	return out, nil
}

func (s *LiveOTelOperations) ensureKnownOpsLoaded(ctx context.Context, companyID, teamID string) error {
	key := [2]string{companyID, teamID}
	now := time.Now()
	s.knownMu.Lock()
	if entry, ok := s.knownOps[key]; ok && now.Before(entry.expiresAt) {
		s.knownMu.Unlock()
		return nil
	}
	s.knownMu.Unlock()

	cutoff := time.Now().UTC().Add(-time.Duration(ingestion.DefaultWindowHours) * time.Hour).Truncate(time.Hour)
	rows, err := s.pool.Query(ctx, `
		SELECT DISTINCT service, operation
		FROM otel_operation_tallies
		WHERE company_id = $1 AND team_id = $2 AND bucket_hour >= $3`,
		companyID, teamID, cutoff,
	)
	if err != nil {
		return err
	}
	defer rows.Close()

	ops := make(map[ingestion.OperationKey]struct{})
	for rows.Next() {
		var svc, op string
		if err := rows.Scan(&svc, &op); err != nil {
			return err
		}
		ops[ingestion.OperationKey{Service: svc, Operation: op}] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return err
	}

	s.knownMu.Lock()
	s.knownOps[key] = cachedTeamOps{ops: ops, expiresAt: time.Now().Add(30 * time.Second)}
	s.knownMu.Unlock()
	return nil
}

// allowKnownOp caps tallied operations per team, marked or not. The cap only
// limits what the list counts; capture is decided by the team policy.
func (s *LiveOTelOperations) allowKnownOp(companyID, teamID string, opKey ingestion.OperationKey) bool {
	key := [2]string{companyID, teamID}
	s.knownMu.Lock()
	defer s.knownMu.Unlock()
	entry, ok := s.knownOps[key]
	if !ok || entry.ops == nil {
		entry = cachedTeamOps{ops: make(map[ingestion.OperationKey]struct{}), expiresAt: time.Now().Add(30 * time.Second)}
	}
	if _, exists := entry.ops[opKey]; exists {
		return true
	}
	if len(entry.ops) >= ingestion.MaxOperationsPerTeam {
		return false
	}
	entry.ops[opKey] = struct{}{}
	s.knownOps[key] = entry
	return true
}

func (s *LiveOTelOperations) maybePruneTallies(ctx context.Context, companyID, teamID string) {
	key := [2]string{companyID, teamID}
	now := time.Now()
	s.knownMu.Lock()
	if last, ok := s.lastPrune[key]; ok && now.Sub(last) < 10*time.Minute {
		s.knownMu.Unlock()
		return
	}
	s.lastPrune[key] = now
	s.knownMu.Unlock()

	cutoff := now.UTC().Add(-time.Duration(ingestion.DefaultWindowHours+1) * time.Hour).Truncate(time.Hour)
	_, _ = s.pool.Exec(ctx, `
		DELETE FROM otel_operation_tallies
		WHERE company_id = $1 AND team_id = $2 AND bucket_hour < $3`,
		companyID, teamID, cutoff,
	)
}

func trimAttributeCounts(attrs map[string]int64, limit int) map[string]int64 {
	if len(attrs) == 0 {
		return map[string]int64{}
	}
	if len(attrs) <= limit {
		out := make(map[string]int64, len(attrs))
		for k, v := range attrs {
			if k != "" && v > 0 {
				out[k] = v
			}
		}
		return out
	}
	type kv struct {
		k string
		v int64
	}
	list := make([]kv, 0, len(attrs))
	for k, v := range attrs {
		if k != "" && v > 0 {
			list = append(list, kv{k: k, v: v})
		}
	}
	// Simple partial sort by count DESC, name ASC.
	for i := 0; i < len(list); i++ {
		for j := i + 1; j < len(list); j++ {
			if list[j].v > list[i].v || (list[j].v == list[i].v && list[j].k < list[i].k) {
				list[i], list[j] = list[j], list[i]
			}
		}
	}
	if len(list) > limit {
		list = list[:limit]
	}
	out := make(map[string]int64, len(list))
	for _, item := range list {
		out[item.k] = item.v
	}
	return out
}
