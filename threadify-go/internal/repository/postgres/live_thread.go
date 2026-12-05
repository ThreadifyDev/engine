package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	shderrors "threadify-go/shared/errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/threadify/engine/internal/domain"
	apperrors "github.com/threadify/engine/internal/utils/errors"
	"github.com/threadify/engine/pkg/ledger"
	"go.uber.org/zap"
)

// LiveThreadRepository implements domain.ThreadRepository and domain.ThreadHashStore
// directly against PostgreSQL with Engine-local ThreadMirror caching.
// Uses ThreadMirrorStore so the Engine handling a thread avoids redundant DB reads.
type LiveThreadRepository struct {
	pool         *pgxpool.Pool
	postgresRepo *ThreadRepository
	notifier     *LiveNotifier
	mirror       *ThreadMirrorStore
	signingKeys  *SigningKeyRepository
	logger       *zap.Logger
}

func NewLiveThreadRepository(
	pool *pgxpool.Pool,
	postgresRepo *ThreadRepository,
	notifier *LiveNotifier,
	mirror *ThreadMirrorStore,
	logger *zap.Logger,
) *LiveThreadRepository {
	if logger == nil {
		logger = zap.NewNop()
	}
	if mirror == nil {
		mirror = NewThreadMirrorStore()
	}
	return &LiveThreadRepository{
		pool:         pool,
		postgresRepo: postgresRepo,
		notifier:     notifier,
		mirror:       mirror,
		logger:       logger,
	}
}

func (r *LiveThreadRepository) GetPostgresRepo() *ThreadRepository {
	return r.postgresRepo
}

// SetSigningKeyRepository attaches the hybrid PQ signing key repository used to
// seal thread chain tips and terminal transitions.
func (r *LiveThreadRepository) SetSigningKeyRepository(signingKeys *SigningKeyRepository) {
	r.signingKeys = signingKeys
}

func (r *LiveThreadRepository) Save(ctx context.Context, thread *domain.Thread) error {
	return r.postgresRepo.Save(ctx, thread)
}

func (r *LiveThreadRepository) Delete(ctx context.Context, threadID string) error {
	_, err := r.pool.Exec(ctx, `DELETE FROM threads WHERE id = $1`, threadID)
	return err
}

func (r *LiveThreadRepository) Exists(ctx context.Context, threadID string) (bool, error) {
	var exists bool
	err := r.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM threads WHERE id = $1)`, threadID).Scan(&exists)
	return exists, err
}

func (r *LiveThreadRepository) GetByOwner(ctx context.Context, ownerID string) ([]string, error) {
	rows, err := r.pool.Query(ctx, `SELECT id FROM threads WHERE owner_id = $1`, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (r *LiveThreadRepository) ExtendTTL(_ context.Context, _ string) error {
	return nil
}

func (r *LiveThreadRepository) AddRefs(ctx context.Context, threadID string, refs map[string]string) error {
	if len(refs) == 0 {
		return nil
	}
	// Skip redundant write when startThread already persisted these exact refs in the creation tx.
	if r.mirror.HasExactRefs(threadID, refs) {
		return nil
	}
	placeholders := make([]string, 0, len(refs))
	args := make([]interface{}, 0, len(refs)*3+2)
	idx := 1
	for k, v := range refs {
		placeholders = append(placeholders, fmt.Sprintf("($%d,$%d,$%d,NOW(),NOW())", idx, idx+1, idx+2))
		args = append(args, threadID, k, v)
		idx += 3
	}
	args = append(args, threadID, r.notifier.Payload(threadID))
	query := `
		WITH ins AS (
			INSERT INTO thread_refs (thread_id, ref_key, ref_value, created_at, updated_at) VALUES ` +
		strings.Join(placeholders, ", ") +
		` ON CONFLICT (thread_id, ref_key) DO UPDATE SET ref_value = EXCLUDED.ref_value, updated_at = NOW()
		),
		upd AS (
			UPDATE threads SET state_version = state_version + 1, updated_at = NOW()
			WHERE id = $` + fmt.Sprintf("%d", idx) + `
			RETURNING state_version
		)
		SELECT COALESCE((SELECT state_version FROM upd), 0), pg_notify('` + waitChangesChannel + `', $` + fmt.Sprintf("%d", idx+1) + `)`
	var newVer int64
	if err := r.pool.QueryRow(ctx, query, args...).Scan(&newVer, new(interface{})); err != nil {
		return fmt.Errorf("failed to add refs: %w", err)
	}
	r.mirror.MergeRefs(threadID, refs, newVer)
	return nil
}

// Get returns the thread from the clean local mirror (0 DB reads) or loads
// thread + tags + refs + state_version in a single round-trip on miss/dirty.
func (r *LiveThreadRepository) Get(ctx context.Context, threadID string, _ ...domain.ThreadReadOptions) (*domain.Thread, error) {
	if cached, _, ok := r.mirror.GetCleanMeta(threadID); ok {
		return cached, nil
	}
	startEpoch := r.mirror.Epoch()

	row := r.pool.QueryRow(ctx, `
		SELECT
			t.id, t.label, t.contract_id, t.contract_name, t.contract_version,
			t.owner_id, t.company_id, t.status, t.error, COALESCE(t.last_hash, ''), t.hash_event_count, t.integrity_seal, t.state_version,
			t.created_at, t.updated_at, t.completed_at,
			(SELECT COALESCE(array_agg(tag), '{}') FROM thread_tags WHERE thread_id = t.id) AS tags,
			(SELECT COALESCE(jsonb_object_agg(ref_key, ref_value), '{}'::jsonb) FROM thread_refs WHERE thread_id = t.id) AS refs
		FROM threads t
		WHERE t.id = $1`,
		threadID,
	)

	var thread domain.Thread
	var createdAt, updatedAt time.Time
	var completedAt *time.Time
	var contractID, contractName *string
	var contractVersion *int
	var ownerID sql.NullString
	var status, errorMsg, label *string
	var lastHash string
	var hashEventCount int
	var integritySeal []byte
	var stateVer int64
	var tags []string
	var refsRaw []byte

	if err := row.Scan(
		&thread.ID, &label, &contractID, &contractName, &contractVersion,
		&ownerID, &thread.CompanyID, &status, &errorMsg, &lastHash, &hashEventCount, &integritySeal, &stateVer,
		&createdAt, &updatedAt, &completedAt, &tags, &refsRaw,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, apperrors.NewNotFoundError(apperrors.MsgThreadNotFound, shderrors.ErrThreadNotFound)
		}
		return nil, fmt.Errorf("get thread: %w", err)
	}

	thread.Tags = tags
	thread.OwnerID = ownerID.String
	thread.LastHash = lastHash
	thread.HashEventCount = hashEventCount
	thread.IntegritySeal = integritySeal
	if label != nil {
		thread.Label = *label
	}
	if contractID != nil {
		thread.ContractID = contractID
	}
	if contractName != nil {
		thread.ContractName = *contractName
	}
	if contractVersion != nil {
		thread.ContractVersion = contractVersion
	}
	if status != nil {
		thread.Status = domain.ThreadStatus(*status)
	} else {
		thread.Status = domain.ThreadStatusActive
	}
	if errorMsg != nil {
		thread.Error = *errorMsg
	}
	thread.StartedAt = createdAt
	thread.CompletedAt = completedAt
	thread.Refs = make(map[string]string)
	if len(refsRaw) > 0 {
		_ = json.Unmarshal(refsRaw, &thread.Refs)
	}
	r.mirror.StoreMeta(&thread, stateVer, hashEventCount, startEpoch)
	return &thread, nil
}

func (r *LiveThreadRepository) GetThreadWithPermissionCheck(ctx context.Context, threadID, companyID string) (*domain.Thread, error) {
	thread, err := r.Get(ctx, threadID)
	if err != nil {
		return nil, err
	}
	if thread.CompanyID != companyID {
		return nil, fmt.Errorf("%w: thread belongs to a different company", shderrors.ErrAccessDenied)
	}
	visible, err := TeamScopeFromContext(ctx).ThreadVisible(ctx, r.pool, threadID)
	if err != nil {
		return nil, fmt.Errorf("check thread team visibility: %w", err)
	}
	if !visible {
		return nil, shderrors.ErrAccessDenied
	}
	return thread, nil
}

// GetStepStatus checks local mirror idempotency memory first (0 DB reads when clean),
// falling back to thread_live_step_states on cache miss or remote mutation.
func (r *LiveThreadRepository) GetStepStatus(ctx context.Context, query domain.StepStatusQuery, _ ...domain.ThreadReadOptions) (string, error) {
	if isDup, authoritative := r.mirror.CheckSeenKey(query.ThreadID, query.StepName, query.IdempotencyKey); authoritative {
		if isDup {
			return "recorded", nil
		}
		// Reserve locally so back-to-back duplicates on the same Engine are caught immediately.
		r.mirror.RecordSeenKey(query.ThreadID, query.StepName, query.IdempotencyKey)
		return "", nil
	}

	var status string
	err := r.pool.QueryRow(ctx, `
		SELECT status FROM thread_live_step_states
		WHERE thread_id = $1 AND step_name = $2 AND idempotency_key = $3`,
		query.ThreadID, query.StepName, query.IdempotencyKey,
	).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		r.mirror.RecordSeenKey(query.ThreadID, query.StepName, query.IdempotencyKey)
		return "", nil
	}
	if err != nil {
		return "", err
	}
	r.mirror.RecordSeenKey(query.ThreadID, query.StepName, query.IdempotencyKey)
	return status, nil
}

func (r *LiveThreadRepository) GetCompletedStepsCount(ctx context.Context, threadID string, _ ...domain.ThreadReadOptions) (int64, error) {
	var count int64
	err := r.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM thread_live_step_states
		WHERE thread_id = $1 AND status IN ('success', 'completed')`,
		threadID,
	).Scan(&count)
	return count, err
}

func (r *LiveThreadRepository) GetCompletedSteps(ctx context.Context, threadID string, _ ...domain.ThreadReadOptions) ([]string, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT step_name, idempotency_key
		FROM thread_live_step_states
		WHERE thread_id = $1 AND status IN ('success', 'completed')
		ORDER BY last_updated_at ASC`,
		threadID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var steps []string
	for rows.Next() {
		var name, key string
		if err := rows.Scan(&name, &key); err != nil {
			return nil, err
		}
		steps = append(steps, name+":"+key)
	}
	return steps, rows.Err()
}

// UpdateThreadStatus atomically transitions an active thread to a terminal state,
// re-seals its hybrid PQ integrity seal with the terminal status in the same
// transaction, and notifies any active waitFor subscribers across all Engine instances.
func (r *LiveThreadRepository) UpdateThreadStatus(ctx context.Context, threadID string, status string, timestamp time.Time) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin update thread status tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var (
		currentStatus string
		lastHash      string
		eventCount    int
	)
	err = tx.QueryRow(ctx, `
		SELECT COALESCE(status, 'active'), COALESCE(last_hash, ''), hash_event_count
		FROM threads
		WHERE id = $1
		FOR UPDATE`,
		threadID,
	).Scan(&currentStatus, &lastHash, &eventCount)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("lock thread for status update: %w", err)
	}
	if isLiveTerminalStatus(currentStatus) {
		return nil
	}

	var sealJSON []byte
	if lastHash != "" && r.signingKeys != nil {
		sealJSON, err = r.buildSealJSON(ctx, threadID, lastHash, eventCount, status)
		if err != nil {
			return fmt.Errorf("seal terminal thread state: %w", err)
		}
	}

	var newVer int64
	err = tx.QueryRow(ctx, `
		WITH upd AS (
			UPDATE threads
			SET status = $2::varchar,
			    integrity_seal = COALESCE($6::jsonb, integrity_seal),
			    state_version = state_version + 1,
			    completed_at = CASE WHEN $2::varchar = 'completed' THEN COALESCE(completed_at, $3) ELSE completed_at END,
			    closed_at = CASE WHEN $2::varchar IN ('cancelled', 'closed', 'failed') THEN COALESCE(closed_at, $3) ELSE closed_at END,
			    updated_at = $3
			WHERE id = $1
			RETURNING state_version
		)
		SELECT COALESCE((SELECT state_version FROM upd), 0), pg_notify($4, $5)`,
		threadID, status, timestamp.UTC(), waitChangesChannel, r.notifier.Payload(threadID), sealJSON,
	).Scan(&newVer, new(interface{}))
	if err != nil {
		return fmt.Errorf("update thread status: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit update thread status tx: %w", err)
	}

	r.mirror.UpdateStatus(threadID, status, timestamp.UTC(), sealJSON, newVer)
	if r.notifier != nil {
		r.notifier.NotifyLocal(threadID)
	}
	return nil
}

// AdvanceHash implements domain.ThreadHashStore using a zero-read optimistic CAS
// against the local ThreadMirror's LastHash and hash_event_count, atomically
// persisting last_hash, hash_event_count, and the hybrid PQ integrity_seal in a
// single SQL statement (falling back to SELECT + retry if another Engine mutated
// the thread in between).
func (r *LiveThreadRepository) AdvanceHash(
	ctx context.Context,
	threadID, version string,
	compute func(oldHash string) (string, error),
) (string, string, error) {
	// Zero-read fast path using the local mirror's last_hash and event count.
	if hintHash, hintStatus, hintCount, ok := r.mirror.GetHashHint(threadID); ok {
		if hintStatus == "" {
			hintStatus = "active"
		}
		if isLiveTerminalStatus(hintStatus) {
			return "", "", fmt.Errorf("Cannot add steps to %s thread", hintStatus)
		}
		newHash, err := compute(hintHash)
		if err != nil {
			return "", "", err
		}
		nextCount := hintCount + 1
		var sealJSON []byte
		if r.signingKeys != nil {
			sealJSON, err = r.buildSealJSON(ctx, threadID, newHash, nextCount, hintStatus)
			if err != nil {
				return "", "", fmt.Errorf("seal thread after step advance: %w", err)
			}
		}
		var newVer int64
		err = r.pool.QueryRow(ctx, `
			UPDATE threads
			SET last_hash = $2,
			    hash_version = $3,
			    hash_event_count = $4,
			    integrity_seal = COALESCE($5::jsonb, integrity_seal),
			    state_version = state_version + 1,
			    updated_at = NOW()
			WHERE id = $1
			  AND COALESCE(last_hash, '') = $6
			  AND hash_event_count = $7
			  AND COALESCE(status, 'active') = $8
			  AND status NOT IN ('completed', 'cancelled', 'closed', 'failed')
			RETURNING state_version`,
			threadID, newHash, version, nextCount, sealJSON, hintHash, hintCount, hintStatus,
		).Scan(&newVer)
		if err == nil {
			r.mirror.UpdateHash(threadID, newHash, nextCount, sealJSON, newVer)
			return hintHash, newHash, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return "", "", err
		}
		// Another Engine mutated the thread; mark dirty and fall through to authoritative SELECT+CAS.
		r.mirror.MarkDirty(threadID)
	}

	const maxAttempts = 8
	for attempt := 0; attempt < maxAttempts; attempt++ {
		var (
			oldHash    string
			oldCount   int
			curStatus  string
		)
		err := r.pool.QueryRow(ctx, `
			SELECT COALESCE(last_hash, ''), hash_event_count, COALESCE(status, 'active')
			FROM threads
			WHERE id = $1`,
			threadID,
		).Scan(&oldHash, &oldCount, &curStatus)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", "", errors.New("Thread not found")
		}
		if err != nil {
			return "", "", err
		}
		if isLiveTerminalStatus(curStatus) {
			return "", "", fmt.Errorf("Cannot add steps to %s thread", curStatus)
		}

		newHash, err := compute(oldHash)
		if err != nil {
			return "", "", err
		}
		nextCount := oldCount + 1
		var sealJSON []byte
		if r.signingKeys != nil {
			sealJSON, err = r.buildSealJSON(ctx, threadID, newHash, nextCount, curStatus)
			if err != nil {
				return "", "", fmt.Errorf("seal thread after step advance: %w", err)
			}
		}

		var newVer int64
		err = r.pool.QueryRow(ctx, `
			UPDATE threads
			SET last_hash = $2,
			    hash_version = $3,
			    hash_event_count = $4,
			    integrity_seal = COALESCE($5::jsonb, integrity_seal),
			    state_version = state_version + 1,
			    updated_at = NOW()
			WHERE id = $1
			  AND COALESCE(last_hash, '') = $6
			  AND hash_event_count = $7
			  AND COALESCE(status, 'active') = $8
			  AND status NOT IN ('completed', 'cancelled', 'closed', 'failed')
			RETURNING state_version`,
			threadID, newHash, version, nextCount, sealJSON, oldHash, oldCount, curStatus,
		).Scan(&newVer)
		if err == nil {
			r.mirror.UpdateHash(threadID, newHash, nextCount, sealJSON, newVer)
			return oldHash, newHash, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return "", "", err
		}
	}
	return "", "", fmt.Errorf("failed to advance hash after %d attempts", maxAttempts)
}

func (r *LiveThreadRepository) buildSealJSON(ctx context.Context, threadID, lastHash string, eventCount int, status string) ([]byte, error) {
	if r.signingKeys == nil || lastHash == "" {
		return nil, nil
	}
	kp, err := r.signingKeys.EnsureActiveKey(ctx)
	if err != nil {
		return nil, fmt.Errorf("ensure active signing key: %w", err)
	}
	seal, err := kp.SignSeal(ledger.SealPayload{
		ThreadID:   threadID,
		LastHash:   lastHash,
		EventCount: eventCount,
		Status:     status,
	})
	if err != nil {
		return nil, fmt.Errorf("sign thread seal: %w", err)
	}
	sealJSON, err := json.Marshal(seal)
	if err != nil {
		return nil, fmt.Errorf("marshal thread seal: %w", err)
	}
	return sealJSON, nil
}

func isLiveTerminalStatus(status string) bool {
	switch status {
	case "completed", "cancelled", "closed", "failed":
		return true
	default:
		return false
	}
}
