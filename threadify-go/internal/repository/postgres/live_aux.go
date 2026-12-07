package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"threadify-go/shared/actionmapping"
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

type cachedIngestionMatcher struct {
	matcher   *ingestion.Matcher
	expiresAt time.Time
}

// LiveIngestionRules implements ingestion.Store in PostgreSQL with a short-lived
// compiled matcher cache for OTLP batch filtering.
type LiveIngestionRules struct {
	pool     *pgxpool.Pool
	cacheMu  sync.RWMutex
	matchers map[string]cachedIngestionMatcher
}

func NewLiveIngestionRules(pool *pgxpool.Pool) *LiveIngestionRules {
	return &LiveIngestionRules{
		pool:     pool,
		matchers: make(map[string]cachedIngestionMatcher),
	}
}

// LoadMatcher returns a cached compiled ingestion.Matcher for company (reloading after 2s TTL or Save).
func (s *LiveIngestionRules) LoadMatcher(ctx context.Context, company string) (*ingestion.Matcher, error) {
	now := time.Now()
	s.cacheMu.RLock()
	entry, ok := s.matchers[company]
	s.cacheMu.RUnlock()
	if ok && now.Before(entry.expiresAt) && entry.matcher != nil {
		return entry.matcher, nil
	}
	settings, err := s.Load(ctx, company)
	if err != nil {
		return nil, err
	}
	m, err := ingestion.Compile(settings)
	if err != nil {
		return nil, err
	}
	s.cacheMu.Lock()
	s.matchers[company] = cachedIngestionMatcher{
		matcher:   m,
		expiresAt: time.Now().Add(2 * time.Second),
	}
	s.cacheMu.Unlock()
	return m, nil
}

func (s *LiveIngestionRules) Load(ctx context.Context, company string) (ingestion.Settings, error) {
	result := ingestion.Settings{Filters: []string{"*"}, Exclude: []string{}, Mode: ingestion.ModeInclude}
	var filtersRaw, excludeRaw []byte
	var updatedAt sql.NullTime
	err := s.pool.QueryRow(ctx, `
		SELECT revision, mode, filters, exclude, updated_at, evaluated, dropped
		FROM ingestion_rules_state WHERE company_id = $1`,
		company,
	).Scan(&result.Revision, &result.Mode, &filtersRaw, &excludeRaw, &updatedAt, &result.EvaluatedSpans, &result.DroppedSpans)
	if errors.Is(err, pgx.ErrNoRows) {
		return result, nil
	}
	if err != nil {
		return result, err
	}
	if len(filtersRaw) > 0 {
		if err := json.Unmarshal(filtersRaw, &result.Filters); err != nil {
			return result, err
		}
		result.Filters, err = ingestion.Normalize(result.Filters)
		if err != nil {
			return result, err
		}
	}
	if len(excludeRaw) > 0 {
		if err := json.Unmarshal(excludeRaw, &result.Exclude); err != nil {
			return result, err
		}
		result.Exclude, err = ingestion.Normalize(result.Exclude)
		if err != nil {
			return result, err
		}
	}
	if updatedAt.Valid {
		t := updatedAt.Time
		result.UpdatedAt = &t
	}
	return result, nil
}

func (s *LiveIngestionRules) Save(ctx context.Context, company, revision string, filters, exclusions []string) (ingestion.Settings, error) {
	normalized, err := ingestion.Normalize(filters)
	if err != nil {
		return ingestion.Settings{}, err
	}
	filtersJSON, err := json.Marshal(normalized)
	if err != nil {
		return ingestion.Settings{}, err
	}
	var excludeArg any
	if exclusions != nil {
		exclusions, err = ingestion.Normalize(exclusions)
		if err != nil {
			return ingestion.Settings{}, err
		}
		excludeBytes, mErr := json.Marshal(exclusions)
		if mErr != nil {
			return ingestion.Settings{}, mErr
		}
		excludeArg = excludeBytes
	}
	next := uuid.NewString()
	now := time.Now().UTC()

	var excludeRaw []byte
	var evaluated, dropped int64
	err = s.pool.QueryRow(ctx, `
		INSERT INTO ingestion_rules_state (company_id, revision, mode, filters, exclude, updated_at)
		VALUES ($1, $2, 'include', $3::jsonb, COALESCE($4::jsonb, '[]'::jsonb), $5)
		ON CONFLICT (company_id) DO UPDATE SET
			revision = EXCLUDED.revision,
			mode = 'include',
			filters = EXCLUDED.filters,
			exclude = COALESCE($4::jsonb, ingestion_rules_state.exclude),
			updated_at = EXCLUDED.updated_at
		WHERE ingestion_rules_state.revision = $6
		RETURNING exclude, evaluated, dropped`,
		company, next, filtersJSON, excludeArg, now, revision,
	).Scan(&excludeRaw, &evaluated, &dropped)
	if errors.Is(err, pgx.ErrNoRows) {
		return ingestion.Settings{}, ingestion.ErrConflict
	}
	if err != nil {
		return ingestion.Settings{}, err
	}
	outExclusions := exclusions
	if outExclusions == nil {
		outExclusions = []string{}
		if len(excludeRaw) > 0 {
			if err := json.Unmarshal(excludeRaw, &outExclusions); err == nil {
				outExclusions, _ = ingestion.Normalize(outExclusions)
			}
		}
	}
	res := ingestion.Settings{
		Filters:        normalized,
		Exclude:        outExclusions,
		Mode:           ingestion.ModeInclude,
		Revision:       next,
		UpdatedAt:      &now,
		EvaluatedSpans: evaluated,
		DroppedSpans:   dropped,
	}
	if m, cErr := ingestion.Compile(res); cErr == nil {
		s.cacheMu.Lock()
		s.matchers[company] = cachedIngestionMatcher{matcher: m, expiresAt: time.Now().Add(2 * time.Second)}
		s.cacheMu.Unlock()
	} else {
		s.cacheMu.Lock()
		delete(s.matchers, company)
		s.cacheMu.Unlock()
	}
	return res, nil
}

func (s *LiveIngestionRules) Record(ctx context.Context, company string, evaluated, dropped int) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO ingestion_rules_state (company_id, evaluated, dropped)
		VALUES ($1, $2, $3)
		ON CONFLICT (company_id) DO UPDATE SET
			evaluated = ingestion_rules_state.evaluated + EXCLUDED.evaluated,
			dropped = ingestion_rules_state.dropped + EXCLUDED.dropped`,
		company, evaluated, dropped,
	)
	return err
}

// LiveBrowserActionMappings implements actionmapping.Store in PostgreSQL with a short TTL cache.
type LiveBrowserActionMappings struct {
	pool      *pgxpool.Pool
	cacheMu   sync.RWMutex
	cached    actionmapping.Settings
	expiresAt time.Time
}

func NewLiveBrowserActionMappings(pool *pgxpool.Pool) *LiveBrowserActionMappings {
	return &LiveBrowserActionMappings{pool: pool}
}

func cloneActionMappingSettings(src actionmapping.Settings) actionmapping.Settings {
	cp := src
	cp.Rules = make([]actionmapping.Rule, len(src.Rules))
	copy(cp.Rules, src.Rules)
	if src.UpdatedAt != nil {
		t := *src.UpdatedAt
		cp.UpdatedAt = &t
	}
	return cp
}

func (s *LiveBrowserActionMappings) Load(ctx context.Context, _ string) (actionmapping.Settings, error) {
	now := time.Now()
	s.cacheMu.RLock()
	if now.Before(s.expiresAt) {
		cp := cloneActionMappingSettings(s.cached)
		s.cacheMu.RUnlock()
		return cp, nil
	}
	s.cacheMu.RUnlock()

	result := actionmapping.Settings{Rules: []actionmapping.Rule{}}
	var rulesRaw []byte
	var updatedAt sql.NullTime
	err := s.pool.QueryRow(ctx, `
		SELECT revision, rules, updated_at FROM browser_action_mappings_state WHERE id = 'default'`,
	).Scan(&result.Revision, &rulesRaw, &updatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		s.cacheMu.Lock()
		s.cached = cloneActionMappingSettings(result)
		s.expiresAt = time.Now().Add(2 * time.Second)
		s.cacheMu.Unlock()
		return result, nil
	}
	if err != nil {
		return result, err
	}
	if len(rulesRaw) > 0 {
		if err := json.Unmarshal(rulesRaw, &result.Rules); err != nil {
			return result, err
		}
		result.Rules, err = actionmapping.Normalize(result.Rules)
		if err != nil {
			return result, err
		}
	}
	if updatedAt.Valid {
		t := updatedAt.Time
		result.UpdatedAt = &t
	}
	s.cacheMu.Lock()
	s.cached = cloneActionMappingSettings(result)
	s.expiresAt = time.Now().Add(2 * time.Second)
	s.cacheMu.Unlock()
	return result, nil
}

func (s *LiveBrowserActionMappings) Save(ctx context.Context, _ string, revision string, rules []actionmapping.Rule) (actionmapping.Settings, error) {
	normalized, err := actionmapping.Normalize(rules)
	if err != nil {
		return actionmapping.Settings{}, err
	}
	payload, err := json.Marshal(normalized)
	if err != nil {
		return actionmapping.Settings{}, err
	}
	next := uuid.NewString()
	now := time.Now().UTC()

	tag, err := s.pool.Exec(ctx, `
		INSERT INTO browser_action_mappings_state (id, revision, rules, updated_at)
		VALUES ('default', $1, $2::jsonb, $3)
		ON CONFLICT (id) DO UPDATE SET
			revision = EXCLUDED.revision,
			rules = EXCLUDED.rules,
			updated_at = EXCLUDED.updated_at
		WHERE browser_action_mappings_state.revision = $4`,
		next, payload, now, revision,
	)
	if err != nil {
		return actionmapping.Settings{}, err
	}
	if tag.RowsAffected() == 0 {
		s.cacheMu.Lock()
		s.expiresAt = time.Time{}
		s.cacheMu.Unlock()
		return actionmapping.Settings{}, actionmapping.ErrConflict
	}
	res := actionmapping.Settings{Rules: normalized, Revision: next, UpdatedAt: &now}
	s.cacheMu.Lock()
	s.cached = cloneActionMappingSettings(res)
	s.expiresAt = time.Now().Add(2 * time.Second)
	s.cacheMu.Unlock()
	return res, nil
}
