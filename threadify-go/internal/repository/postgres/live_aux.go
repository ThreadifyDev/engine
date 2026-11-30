package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/threadify/engine/internal/domain"
	"threadify-go/shared/actionmapping"
	"threadify-go/shared/ingestion"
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
	threadID, userID string,
	permCheck *domain.PermissionCheckResult,
	options *domain.ValidationQueryOptions,
) ([]*domain.ValidationResultInfo, error) {
	if permCheck == nil || !permCheck.HasAccess {
		return []*domain.ValidationResultInfo{}, nil
	}
	if permCheck.HasFullRead {
		return r.postgresRepo.GetThreadValidationResults(ctx, threadID, options)
	}
	return r.postgresRepo.GetValidationResultsWithPermissionCheck(ctx, threadID, userID, options)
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

func (r *LiveOTelTraceRepository) SetThreadIDIfAbsent(ctx context.Context, companyID, traceID, threadID string) (bool, error) {
	exp := time.Now().UTC().Add(r.mapTTL)
	tag, err := r.pool.Exec(ctx, `
		INSERT INTO otel_trace_correlations (company_id, trace_id, thread_id, expires_at, updated_at)
		VALUES ($1, $2, $3, $4, NOW())
		ON CONFLICT (company_id, trace_id) DO UPDATE SET
			thread_id = EXCLUDED.thread_id,
			expires_at = EXCLUDED.expires_at,
			updated_at = NOW()
		WHERE otel_trace_correlations.thread_id = '' OR otel_trace_correlations.expires_at <= NOW()`,
		companyID, traceID, threadID, exp,
	)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

func (r *LiveOTelTraceRepository) IsTraceCompleted(ctx context.Context, companyID, traceID string) (bool, error) {
	var completed bool
	err := r.pool.QueryRow(ctx, `
		SELECT completed FROM otel_trace_correlations
		WHERE company_id = $1 AND trace_id = $2 AND expires_at > NOW()`,
		companyID, traceID,
	).Scan(&completed)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return completed, err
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

func (r *LiveOTelTraceRepository) GetSpanState(ctx context.Context, companyID, traceID, spanID string) (string, error) {
	var state string
	err := r.pool.QueryRow(ctx, `
		SELECT state FROM otel_span_states
		WHERE company_id = $1 AND trace_id = $2 AND span_id = $3 AND expires_at > NOW()`,
		companyID, traceID, spanID,
	).Scan(&state)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return state, err
}

func (r *LiveOTelTraceRepository) ClaimSpan(ctx context.Context, companyID, traceID, spanID, token string) (bool, error) {
	exp := time.Now().UTC().Add(r.lockTTL)
	tag, err := r.pool.Exec(ctx, `
		INSERT INTO otel_span_states (company_id, trace_id, span_id, state, token, expires_at, updated_at)
		VALUES ($1, $2, $3, $4, $4, $5, NOW())
		ON CONFLICT (company_id, trace_id, span_id) DO UPDATE SET
			state = EXCLUDED.state,
			token = EXCLUDED.token,
			expires_at = EXCLUDED.expires_at,
			updated_at = NOW()
		WHERE otel_span_states.expires_at <= NOW()`,
		companyID, traceID, spanID, token, exp,
	)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

func (r *LiveOTelTraceRepository) CompleteSpan(ctx context.Context, companyID, traceID, spanID, token string) error {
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

func (r *LiveOTelTraceRepository) ReleaseSpan(ctx context.Context, companyID, traceID, spanID, token string) error {
	_, err := r.pool.Exec(ctx, `
		DELETE FROM otel_span_states
		WHERE company_id = $1 AND trace_id = $2 AND span_id = $3 AND token = $4 AND state != 'done'`,
		companyID, traceID, spanID, token,
	)
	return err
}

// LiveIngestionRules implements ingestion.Store in PostgreSQL.
type LiveIngestionRules struct {
	pool *pgxpool.Pool
}

func NewLiveIngestionRules(pool *pgxpool.Pool) *LiveIngestionRules {
	return &LiveIngestionRules{pool: pool}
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
	if exclusions == nil {
		cur, err := s.Load(ctx, company)
		if err != nil {
			return ingestion.Settings{}, err
		}
		exclusions = cur.Exclude
	}
	exclusions, err = ingestion.Normalize(exclusions)
	if err != nil {
		return ingestion.Settings{}, err
	}
	filtersJSON, err := json.Marshal(normalized)
	if err != nil {
		return ingestion.Settings{}, err
	}
	excludeJSON, err := json.Marshal(exclusions)
	if err != nil {
		return ingestion.Settings{}, err
	}
	next := uuid.NewString()
	now := time.Now().UTC()

	var evaluated, dropped int64
	err = s.pool.QueryRow(ctx, `
		INSERT INTO ingestion_rules_state (company_id, revision, mode, filters, exclude, updated_at)
		VALUES ($1, $2, 'include', $3::jsonb, $4::jsonb, $5)
		ON CONFLICT (company_id) DO UPDATE SET
			revision = EXCLUDED.revision,
			mode = 'include',
			filters = EXCLUDED.filters,
			exclude = EXCLUDED.exclude,
			updated_at = EXCLUDED.updated_at
		WHERE ingestion_rules_state.revision = $6
		RETURNING evaluated, dropped`,
		company, next, filtersJSON, excludeJSON, now, revision,
	).Scan(&evaluated, &dropped)
	if errors.Is(err, pgx.ErrNoRows) {
		return ingestion.Settings{}, ingestion.ErrConflict
	}
	if err != nil {
		return ingestion.Settings{}, err
	}
	return ingestion.Settings{
		Filters:        normalized,
		Exclude:        exclusions,
		Mode:           ingestion.ModeInclude,
		Revision:       next,
		UpdatedAt:      &now,
		EvaluatedSpans: evaluated,
		DroppedSpans:   dropped,
	}, nil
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

// LiveBrowserActionMappings implements actionmapping.Store in PostgreSQL.
type LiveBrowserActionMappings struct {
	pool *pgxpool.Pool
}

func NewLiveBrowserActionMappings(pool *pgxpool.Pool) *LiveBrowserActionMappings {
	return &LiveBrowserActionMappings{pool: pool}
}

func (s *LiveBrowserActionMappings) Load(ctx context.Context, _ string) (actionmapping.Settings, error) {
	result := actionmapping.Settings{Rules: []actionmapping.Rule{}}
	var rulesRaw []byte
	var updatedAt sql.NullTime
	err := s.pool.QueryRow(ctx, `
		SELECT revision, rules, updated_at FROM browser_action_mappings_state WHERE id = 'default'`,
	).Scan(&result.Revision, &rulesRaw, &updatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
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
		return actionmapping.Settings{}, actionmapping.ErrConflict
	}
	return actionmapping.Settings{Rules: normalized, Revision: next, UpdatedAt: &now}, nil
}
