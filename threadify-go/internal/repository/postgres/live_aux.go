package postgres

import (
	"context"
	"errors"
	"time"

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

// LiveThreadKeyRepository implements domain.ThreadKeyCorrelationRepository in PostgreSQL.
type LiveThreadKeyRepository struct {
	pool    *pgxpool.Pool
	mapTTL  time.Duration
	lockTTL time.Duration
}

func NewLiveThreadKeyRepository(pool *pgxpool.Pool, mapTTL, lockTTL time.Duration) *LiveThreadKeyRepository {
	return &LiveThreadKeyRepository{pool: pool, mapTTL: mapTTL, lockTTL: lockTTL}
}

func (r *LiveThreadKeyRepository) GetThreadID(ctx context.Context, companyID, key string) (string, error) {
	var threadID string
	err := r.pool.QueryRow(ctx, `
		SELECT thread_id FROM thread_key_correlations
		WHERE company_id = $1 AND thread_key = $2 AND expires_at > NOW()`,
		companyID, key,
	).Scan(&threadID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return threadID, err
}

// BindOrGetThreadID atomically sets thread_id if absent/expired and returns the winning thread_id in 1 CTE.
func (r *LiveThreadKeyRepository) BindOrGetThreadID(ctx context.Context, companyID, key, threadID string) (string, error) {
	exp := time.Now().UTC().Add(r.mapTTL)
	var winning string
	err := r.pool.QueryRow(ctx, `
		WITH upd AS (
			INSERT INTO thread_key_correlations (company_id, thread_key, thread_id, expires_at, updated_at)
			VALUES ($1, $2, $3, $4, NOW())
			ON CONFLICT (company_id, thread_key) DO UPDATE SET
				thread_id = EXCLUDED.thread_id,
				expires_at = EXCLUDED.expires_at,
				updated_at = NOW()
			WHERE thread_key_correlations.thread_id = '' OR thread_key_correlations.expires_at <= NOW()
			RETURNING thread_id
		)
		SELECT COALESCE(
			(SELECT thread_id FROM upd),
			(SELECT thread_id FROM thread_key_correlations WHERE company_id = $1 AND thread_key = $2 AND expires_at > NOW()),
			''
		)`,
		companyID, key, threadID, exp,
	).Scan(&winning)
	return winning, err
}

func (r *LiveThreadKeyRepository) AcquireCreationLock(ctx context.Context, companyID, key, token string) (bool, error) {
	now := time.Now().UTC()
	lockExp := now.Add(r.lockTTL)
	mapExp := now.Add(r.mapTTL)
	tag, err := r.pool.Exec(ctx, `
		INSERT INTO thread_key_correlations (company_id, thread_key, thread_id, lock_token, lock_expires_at, expires_at, updated_at)
		VALUES ($1, $2, '', $3, $4, $5, NOW())
		ON CONFLICT (company_id, thread_key) DO UPDATE SET
			lock_token = EXCLUDED.lock_token,
			lock_expires_at = EXCLUDED.lock_expires_at,
			updated_at = NOW()
		WHERE thread_key_correlations.lock_token IS NULL
		   OR thread_key_correlations.lock_expires_at IS NULL
		   OR thread_key_correlations.lock_expires_at <= NOW()`,
		companyID, key, token, lockExp, mapExp,
	)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

func (r *LiveThreadKeyRepository) ReleaseCreationLock(ctx context.Context, companyID, key, token string) error {
	_, err := r.pool.Exec(ctx, `
		UPDATE thread_key_correlations
		SET lock_token = NULL, lock_expires_at = NULL, updated_at = NOW()
		WHERE company_id = $1 AND thread_key = $2 AND lock_token = $3`,
		companyID, key, token,
	)
	return err
}
