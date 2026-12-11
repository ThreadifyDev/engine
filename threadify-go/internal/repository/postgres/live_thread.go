package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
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

// CheckCachedThreadTeam checks clean cached team membership for threadID in ThreadMirrorStore (0 DB reads).
func (r *LiveThreadRepository) CheckCachedThreadTeam(threadID, teamID string, requireWrite bool) (bool, bool) {
	if r == nil || r.mirror == nil {
		return false, false
	}
	return r.mirror.CheckThreadTeam(threadID, teamID, requireWrite)
}

// Get returns the thread from the clean local mirror (0 DB reads) or loads
// thread + tags + refs + teams + state_version in a single round-trip on miss/dirty.
func (r *LiveThreadRepository) Get(ctx context.Context, threadID string, _ ...domain.ThreadReadOptions) (*domain.Thread, error) {
	if cached, _, ok := r.mirror.GetCleanMeta(threadID); ok {
		return cached, nil
	}
	startEpoch := r.mirror.Epoch()

	row := r.pool.QueryRow(ctx, `
		SELECT
			t.id, t.label, t.rulebook_id, t.rulebook_name, t.rulebook_version,
			t.owner_id, t.company_id, t.status, t.error, COALESCE(t.last_hash, ''), t.hash_event_count, t.integrity_seal, t.state_version,
			t.created_at, t.updated_at, t.completed_at,
			(SELECT COALESCE(array_agg(tag), '{}') FROM thread_tags WHERE thread_id = t.id) AS tags,
			(SELECT COALESCE(jsonb_object_agg(ref_key, ref_value), '{}'::jsonb) FROM thread_refs WHERE thread_id = t.id) AS refs,
			(SELECT COALESCE(jsonb_agg(jsonb_build_object('id', team_id, 'w', source NOT IN ('joined_observer', 'joined_external'))), '[]'::jsonb) FROM thread_teams WHERE thread_id = t.id) AS mirror_teams
		FROM threads t
		WHERE t.id = $1`,
		threadID,
	)

	var thread domain.Thread
	var createdAt, updatedAt time.Time
	var completedAt *time.Time
	var rulebookID, rulebookName *string
	var rulebookVersion *int
	var ownerID sql.NullString
	var status, errorMsg, label *string
	var lastHash string
	var hashEventCount int
	var integritySeal []byte
	var stateVer int64
	var tags []string
	var refsRaw, teamsRaw []byte

	if err := row.Scan(
		&thread.ID, &label, &rulebookID, &rulebookName, &rulebookVersion,
		&ownerID, &thread.CompanyID, &status, &errorMsg, &lastHash, &hashEventCount, &integritySeal, &stateVer,
		&createdAt, &updatedAt, &completedAt, &tags, &refsRaw, &teamsRaw,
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
	if rulebookID != nil {
		thread.RulebookID = rulebookID
	}
	if rulebookName != nil {
		thread.RulebookName = *rulebookName
	}
	if rulebookVersion != nil {
		thread.RulebookVersion = rulebookVersion
	}
	if status != nil {
		thread.Status = domain.NormalizeThreadStatus(*status)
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
	var mirrorTeams []MirrorThreadTeam
	if len(teamsRaw) > 0 {
		_ = json.Unmarshal(teamsRaw, &mirrorTeams)
	}
	r.mirror.StoreMeta(&thread, stateVer, hashEventCount, startEpoch)
	r.mirror.StoreTeams(thread.ID, mirrorTeams, startEpoch)
	return &thread, nil
}

func (r *LiveThreadRepository) GetThreadWithPermissionCheck(ctx context.Context, threadID, companyID string) (*domain.Thread, error) {
	scope := TeamScopeFromContext(ctx)
	if cached, _, ok := r.mirror.GetCleanMeta(threadID); ok {
		if cached.CompanyID != companyID {
			return nil, fmt.Errorf("%w: thread belongs to a different company", shderrors.ErrAccessDenied)
		}
		if scope.All {
			return cached, nil
		}
		if len(scope.TeamIDs) == 1 && scope.TeamIDs[0] != "" {
			if inTeam, hit := r.mirror.CheckThreadTeam(threadID, scope.TeamIDs[0], false); hit {
				if !inTeam {
					return nil, shderrors.ErrAccessDenied
				}
				return cached, nil
			}
		}
		visible, err := scope.ThreadVisible(ctx, r.pool, threadID)
		if err != nil {
			return nil, fmt.Errorf("check thread team visibility: %w", err)
		}
		if !visible {
			return nil, shderrors.ErrAccessDenied
		}
		return cached, nil
	}

	startEpoch := r.mirror.Epoch()
	args := []any{threadID}
	visExpr := "true"
	if clause, scopeArgs, hasClause := scope.ThreadClauses("t", 2); hasClause {
		visExpr = "(" + clause + ")"
		args = append(args, scopeArgs...)
	}

	row := r.pool.QueryRow(ctx, `
		SELECT
			t.id, t.label, t.rulebook_id, t.rulebook_name, t.rulebook_version,
			t.owner_id, t.company_id, t.status, t.error, COALESCE(t.last_hash, ''), t.hash_event_count, t.integrity_seal, t.state_version,
			t.created_at, t.updated_at, t.completed_at,
			(SELECT COALESCE(array_agg(tag), '{}') FROM thread_tags WHERE thread_id = t.id) AS tags,
			(SELECT COALESCE(jsonb_object_agg(ref_key, ref_value), '{}'::jsonb) FROM thread_refs WHERE thread_id = t.id) AS refs,
			(SELECT COALESCE(jsonb_agg(jsonb_build_object('id', team_id, 'w', source NOT IN ('joined_observer', 'joined_external'))), '[]'::jsonb) FROM thread_teams WHERE thread_id = t.id) AS mirror_teams,
			`+visExpr+` AS team_visible
		FROM threads t
		WHERE t.id = $1`,
		args...,
	)

	var thread domain.Thread
	var createdAt, updatedAt time.Time
	var completedAt *time.Time
	var rulebookID, rulebookName *string
	var rulebookVersion *int
	var ownerID sql.NullString
	var status, errorMsg, label *string
	var lastHash string
	var hashEventCount int
	var integritySeal []byte
	var stateVer int64
	var tags []string
	var refsRaw, teamsRaw []byte
	var visible bool

	if err := row.Scan(
		&thread.ID, &label, &rulebookID, &rulebookName, &rulebookVersion,
		&ownerID, &thread.CompanyID, &status, &errorMsg, &lastHash, &hashEventCount, &integritySeal, &stateVer,
		&createdAt, &updatedAt, &completedAt, &tags, &refsRaw, &teamsRaw, &visible,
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
	if rulebookID != nil {
		thread.RulebookID = rulebookID
	}
	if rulebookName != nil {
		thread.RulebookName = *rulebookName
	}
	if rulebookVersion != nil {
		thread.RulebookVersion = rulebookVersion
	}
	if status != nil {
		thread.Status = domain.NormalizeThreadStatus(*status)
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
	var mirrorTeams []MirrorThreadTeam
	if len(teamsRaw) > 0 {
		_ = json.Unmarshal(teamsRaw, &mirrorTeams)
	}
	r.mirror.StoreMeta(&thread, stateVer, hashEventCount, startEpoch)
	r.mirror.StoreTeams(thread.ID, mirrorTeams, startEpoch)

	if thread.CompanyID != companyID {
		return nil, fmt.Errorf("%w: thread belongs to a different company", shderrors.ErrAccessDenied)
	}
	if !visible {
		return nil, shderrors.ErrAccessDenied
	}
	return &thread, nil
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

// UpdateThreadStatus atomically transitions a non-terminal thread to a terminal state,
// re-seals its hybrid PQ integrity seal, resolves any pending waits/grants, and
// notifies subscribers across all Engine instances in a single SQL CTE.
func (r *LiveThreadRepository) UpdateThreadStatus(ctx context.Context, threadID string, status domain.ThreadStatus, timestamp time.Time) error {
	return r.UpdateTerminalStatusAndWaits(ctx, threadID, status, "Thread "+status.String(), timestamp)
}

// UpdateTerminalStatusAndWaits pre-signs the PQ integrity seal outside any DB lock
// and commits the terminal status update + wait/grant cancellation + pg_notify in 1 optimistic CAS CTE.
func (r *LiveThreadRepository) UpdateTerminalStatusAndWaits(ctx context.Context, threadID string, status domain.ThreadStatus, waitMessage string, timestamp time.Time) error {
	if waitMessage == "" {
		waitMessage = "Thread " + status.String()
	}
	notifyPayload := ""
	if r.notifier != nil {
		notifyPayload = r.notifier.Payload(threadID)
	}

	hintHash, hintStatusRaw, hintCount, hasHint := r.mirror.GetHashHint(threadID)
	hintStatus := domain.NormalizeThreadStatus(hintStatusRaw)
	if hasHint && hintStatus.IsTerminal() {
		return nil
	}
	if !hasHint {
		err := r.pool.QueryRow(ctx, `
			SELECT COALESCE(status, `+domain.SQLThreadStatusActive+`), COALESCE(last_hash, ''), hash_event_count
			FROM threads
			WHERE id = $1`,
			threadID,
		).Scan(&hintStatusRaw, &hintHash, &hintCount)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("query thread for status update: %w", err)
		}
		hintStatus = domain.NormalizeThreadStatus(hintStatusRaw)
		if hintStatus.IsTerminal() {
			return nil
		}
	}

	const maxAttempts = 6
	for attempt := 0; attempt < maxAttempts; attempt++ {
		var sealJSON []byte
		var err error
		if hintHash != "" && r.signingKeys != nil {
			sealJSON, err = r.buildSealJSON(ctx, threadID, hintHash, hintCount, status)
			if err != nil {
				return fmt.Errorf("seal terminal thread state: %w", err)
			}
		}

		var (
			curStatusRaw string
			curHash      string
			curCount     int
			updated      bool
			newVer       int64
		)
		err = r.pool.QueryRow(ctx, `
			WITH cur AS (
				SELECT COALESCE(status, `+domain.SQLThreadStatusActive+`) AS status,
				       COALESCE(last_hash, '') AS last_hash,
				       hash_event_count
				FROM threads
				WHERE id = $1
				FOR NO KEY UPDATE
			),
			upd AS (
				UPDATE threads
				SET status = $2::varchar,
				    integrity_seal = COALESCE($6::jsonb, integrity_seal),
				    state_version = state_version + 1,
				    completed_at = CASE WHEN $2::varchar = `+domain.SQLThreadStatusCompleted+` THEN COALESCE(completed_at, $3) ELSE completed_at END,
				    closed_at = CASE WHEN $2::varchar IN (`+domain.SQLThreadStatusClosedAtList+`) THEN COALESCE(closed_at, $3) ELSE closed_at END,
				    updated_at = $3
				FROM cur
				WHERE threads.id = $1
				  AND cur.status NOT IN (`+domain.SQLThreadStatusTerminalList+`)
				  AND cur.last_hash = $7
				  AND cur.hash_event_count = $8
				RETURNING threads.state_version
			),
			val AS (
				UPDATE thread_step_validations
				SET decision = $2::varchar,
				    payload = jsonb_build_object(
				        'action', 'waitFor',
				        'status', 'success',
				        'threadId', thread_id,
				        'stepName', step_name,
				        'stepId', step_id,
				        'invocationId', COALESCE(invocation_id, ''),
				        'decision', $2::text,
				        'message', $9::text
				    ),
				    pending_state = NULL,
				    updated_at = NOW()
				WHERE EXISTS (SELECT 1 FROM upd)
				  AND thread_id = $1
				  AND pending_state IS NOT NULL
			),
			gr AS (
				UPDATE thread_step_grants
				SET decision = 'cancelled', updated_at = NOW()
				WHERE EXISTS (SELECT 1 FROM upd)
				  AND thread_id = $1
				  AND decision = 'allowed'
			)
			SELECT cur.status,
			       cur.last_hash,
			       cur.hash_event_count,
			       EXISTS(SELECT 1 FROM upd),
			       COALESCE((SELECT state_version FROM upd), 0),
			       CASE WHEN EXISTS(SELECT 1 FROM upd) AND $5 <> '' THEN pg_notify($4, $5) END
			FROM cur`,
			threadID, status.String(), timestamp.UTC(), waitChangesChannel, notifyPayload, sealJSON,
			hintHash, hintCount, waitMessage,
		).Scan(&curStatusRaw, &curHash, &curCount, &updated, &newVer, new(interface{}))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("update thread status: %w", err)
		}
		if updated {
			r.mirror.UpdateStatus(threadID, status, timestamp.UTC(), sealJSON, newVer)
			if r.notifier != nil {
				r.notifier.NotifyLocal(threadID)
			}
			return nil
		}
		curStatus := domain.NormalizeThreadStatus(curStatusRaw)
		if curStatus.IsTerminal() {
			return nil
		}
		hintStatus, hintHash, hintCount = curStatus, curHash, curCount
	}
	return fmt.Errorf("failed to update thread status after %d CAS attempts", maxAttempts)
}

// ErrWaitUnknownInvocation and ErrWaitInvocationUnavailable mirror LiveWaitRepository.Begin errors
// when wait barrier registration is merged into AdvanceHashWithWaitAndRefs.
var (
	ErrWaitUnknownInvocation     = errors.New("Unknown invocation")
	ErrWaitInvocationUnavailable = errors.New("Invocation is unavailable for this caller")
)

// LiveStepAdvanceExtras bundles optional wait-barrier registration and thread_refs upserts
// into the single optimistic CAS CTE of AdvanceHashWithWaitAndRefs.
type LiveStepAdvanceExtras struct {
	NeedsWaitBarrier bool
	StepID           string
	StepName         string
	InvocationID     string
	OwnerID          string
	StepStatus       string
	Refs             map[string]string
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
	return r.AdvanceHashWithWaitAndRefs(ctx, threadID, version, compute, nil)
}

// AdvanceLedgerHash implements domain.LedgerHashStore for system ledger events
// (violations and denials). Unlike AdvanceHash, it allows appending to threads
// in any status (including terminal threads when post-completion rulebook hooks
// record violations) while still signing the hybrid PQ seal with the thread's
// exact current status under optimistic CAS.
func (r *LiveThreadRepository) AdvanceLedgerHash(
	ctx context.Context,
	threadID, version string,
	compute func(oldHash string) (string, error),
) (string, string, error) {
	oldHash, curStatus, oldCount, hasHint := r.mirror.GetHashHint(threadID)
	if !hasHint {
		err := r.pool.QueryRow(ctx, `
			SELECT COALESCE(last_hash, ''), hash_event_count, COALESCE(status, `+domain.SQLThreadStatusActive+`)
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
	}

	const maxAttempts = 8
	for attempt := 0; attempt < maxAttempts; attempt++ {
		threadStatus := domain.NormalizeThreadStatus(curStatus)

		newHash, err := compute(oldHash)
		if err != nil {
			return "", "", err
		}
		nextCount := oldCount + 1
		var sealJSON []byte
		if r.signingKeys != nil {
			sealJSON, err = r.buildSealJSON(ctx, threadID, newHash, nextCount, threadStatus)
			if err != nil {
				return "", "", fmt.Errorf("seal thread after ledger advance: %w", err)
			}
		}

		var (
			updated   bool
			newVer    int64
			freshHash string
			freshCnt  int
			freshStat string
		)
		err = r.pool.QueryRow(ctx, `
			WITH cur AS (
				SELECT COALESCE(last_hash, '') AS last_hash,
				       hash_event_count,
				       COALESCE(status, `+domain.SQLThreadStatusActive+`) AS status
				FROM threads
				WHERE id = $1
			),
			upd AS (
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
				  AND COALESCE(status, `+domain.SQLThreadStatusActive+`) = $8
				RETURNING state_version
			)
			SELECT EXISTS(SELECT 1 FROM upd),
			       COALESCE((SELECT state_version FROM upd), 0),
			       cur.last_hash,
			       cur.hash_event_count,
			       cur.status
			FROM cur`,
			threadID, newHash, version, nextCount, sealJSON, oldHash, oldCount, threadStatus.String(),
		).Scan(&updated, &newVer, &freshHash, &freshCnt, &freshStat)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", "", errors.New("Thread not found")
		}
		if err != nil {
			return "", "", err
		}
		if updated {
			r.mirror.UpdateHash(threadID, newHash, nextCount, sealJSON, newVer)
			return oldHash, newHash, nil
		}
		r.mirror.MarkDirty(threadID)
		oldHash, oldCount, curStatus = freshHash, freshCnt, freshStat
	}

	return "", "", errors.New("concurrent ledger hash update conflict")
}

// AdvanceHashWithWaitAndRefs collapses AdvanceHash, LiveWaitRepository.Begin, and LiveThreadRepository.AddRefs
// into a single optimistic CAS CTE round-trip against PostgreSQL.
func (r *LiveThreadRepository) AdvanceHashWithWaitAndRefs(
	ctx context.Context,
	threadID, version string,
	compute func(oldHash string) (string, error),
	extras *LiveStepAdvanceExtras,
) (string, string, error) {
	var (
		needsWait    bool
		requireGrant bool
		stepID       string
		stepName     string
		invocationID string
		ownerID      string
		waitRaw      []byte
		refKeys      []string
		refVals      []string
		hasNewRefs   bool
	)
	if extras != nil {
		if extras.NeedsWaitBarrier {
			needsWait = true
			stepID = extras.StepID
			stepName = extras.StepName
			invocationID = extras.InvocationID
			ownerID = extras.OwnerID
			requireGrant = invocationID != ""
			var err error
			waitRaw, err = json.Marshal(domain.WaitResult{
				Action:       "waitFor",
				Status:       "success",
				ThreadID:     threadID,
				StepName:     stepName,
				StepID:       stepID,
				InvocationID: invocationID,
				StepStatus:   extras.StepStatus,
				Decision:     "pending",
			})
			if err != nil {
				return "", "", err
			}
		}
		if len(extras.Refs) > 0 && !r.mirror.HasExactRefs(threadID, extras.Refs) {
			hasNewRefs = true
			refKeys = make([]string, 0, len(extras.Refs))
			for k := range extras.Refs {
				refKeys = append(refKeys, k)
			}
			sort.Strings(refKeys)
			refVals = make([]string, len(refKeys))
			for i, k := range refKeys {
				refVals[i] = extras.Refs[k]
			}
		}
	}

	notifyPayload := ""
	if hasNewRefs && r.notifier != nil {
		notifyPayload = r.notifier.Payload(threadID)
	}

	oldHash, curStatus, oldCount, hasHint := r.mirror.GetHashHint(threadID)
	if !hasHint {
		err := r.pool.QueryRow(ctx, `
			SELECT COALESCE(last_hash, ''), hash_event_count, COALESCE(status, `+domain.SQLThreadStatusActive+`)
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
	}

	const maxAttempts = 8
	for attempt := 0; attempt < maxAttempts; attempt++ {
		threadStatus := domain.NormalizeThreadStatus(curStatus)
		if !threadStatus.AcceptsSteps() {
			return "", "", fmt.Errorf("Cannot add steps to %s thread", threadStatus)
		}

		newHash, err := compute(oldHash)
		if err != nil {
			return "", "", err
		}
		nextCount := oldCount + 1
		var sealJSON []byte
		if r.signingKeys != nil {
			sealJSON, err = r.buildSealJSON(ctx, threadID, newHash, nextCount, threadStatus)
			if err != nil {
				return "", "", fmt.Errorf("seal thread after step advance: %w", err)
			}
		}

		if !needsWait && !hasNewRefs {
			var (
				updated   bool
				newVer    int64
				freshHash string
				freshCnt  int
				freshStat string
			)
			err = r.pool.QueryRow(ctx, `
				WITH cur AS (
					SELECT COALESCE(last_hash, '') AS last_hash,
					       hash_event_count,
					       COALESCE(status, `+domain.SQLThreadStatusActive+`) AS status
					FROM threads
					WHERE id = $1
				),
				upd AS (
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
					  AND COALESCE(status, `+domain.SQLThreadStatusActive+`) = $8
					  AND COALESCE(status, `+domain.SQLThreadStatusActive+`) = `+domain.SQLThreadStatusActive+`
					RETURNING state_version
				)
				SELECT EXISTS(SELECT 1 FROM upd),
				       COALESCE((SELECT state_version FROM upd), 0),
				       cur.last_hash,
				       cur.hash_event_count,
				       cur.status
				FROM cur`,
				threadID, newHash, version, nextCount, sealJSON, oldHash, oldCount, threadStatus.String(),
			).Scan(&updated, &newVer, &freshHash, &freshCnt, &freshStat)
			if errors.Is(err, pgx.ErrNoRows) {
				return "", "", errors.New("Thread not found")
			}
			if err != nil {
				return "", "", err
			}
			if updated {
				r.mirror.UpdateHash(threadID, newHash, nextCount, sealJSON, newVer)
				return oldHash, newHash, nil
			}
			r.mirror.MarkDirty(threadID)
			oldHash, oldCount, curStatus = freshHash, freshCnt, freshStat
			continue
		}

		var (
			updated     bool
			newVer      int64
			freshHash   string
			freshCnt    int
			freshStat   string
			grantExists bool
			grantOK     bool
		)
		err = r.pool.QueryRow(ctx, `
			WITH cur AS (
				SELECT COALESCE(last_hash, '') AS last_hash,
				       hash_event_count,
				       COALESCE(status, `+domain.SQLThreadStatusActive+`) AS status
				FROM threads
				WHERE id = $1
			),
			g AS (
				SELECT owner_id, step_name, decision, COALESCE(bound_step_id, '') AS bound_step_id
				FROM thread_step_grants
				WHERE $9::boolean
				  AND thread_id = $1
				  AND invocation_id = $12
				FOR UPDATE
			),
			g_ok AS (
				SELECT 1
				FROM g
				WHERE g.owner_id = $13
				  AND g.step_name = $11
				  AND g.decision = 'allowed'
				  AND g.bound_step_id = ''
			),
			upd AS (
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
				  AND COALESCE(status, `+domain.SQLThreadStatusActive+`) = $8
				  AND COALESCE(status, `+domain.SQLThreadStatusActive+`) = `+domain.SQLThreadStatusActive+`
				  AND (NOT $9::boolean OR EXISTS (SELECT 1 FROM g_ok))
				RETURNING state_version
			),
			upd_grant AS (
				UPDATE thread_step_grants
				SET bound_step_id = $10, updated_at = NOW()
				WHERE $9::boolean
				  AND EXISTS (SELECT 1 FROM upd)
				  AND thread_id = $1
				  AND invocation_id = $12
			),
			ins_val AS (
				INSERT INTO thread_step_validations (
					thread_id, step_id, step_name, invocation_id, decision, payload, pending_state, created_at, updated_at
				)
				SELECT $1, $10, $11, NULLIF($12, ''), 'pending', $14::jsonb, 'pending', NOW(), NOW()
				FROM upd
				WHERE $15::boolean
				ON CONFLICT (thread_id, step_id) DO UPDATE SET
					decision = EXCLUDED.decision,
					payload = EXCLUDED.payload,
					pending_state = EXCLUDED.pending_state,
					updated_at = NOW()
			),
			ins_refs AS (
				INSERT INTO thread_refs (thread_id, ref_key, ref_value, created_at, updated_at)
				SELECT $1, u.k, u.v, NOW(), NOW()
				FROM unnest($16::text[], $17::text[]) AS u(k, v)
				WHERE $18::boolean
				  AND EXISTS (SELECT 1 FROM upd)
				ON CONFLICT (thread_id, ref_key) DO UPDATE SET
					ref_value = EXCLUDED.ref_value,
					updated_at = NOW()
			)
			SELECT EXISTS(SELECT 1 FROM upd),
			       COALESCE((SELECT state_version FROM upd), 0),
			       cur.last_hash,
			       cur.hash_event_count,
			       cur.status,
			       EXISTS(SELECT 1 FROM g),
			       EXISTS(SELECT 1 FROM g_ok),
			       CASE WHEN $18::boolean AND EXISTS(SELECT 1 FROM upd) AND $20::text <> '' THEN pg_notify($19, $20) END
			FROM cur`,
			threadID, newHash, version, nextCount, sealJSON, oldHash, oldCount, curStatus,
			requireGrant, stepID, stepName, invocationID, ownerID, waitRaw, needsWait,
			refKeys, refVals, hasNewRefs, waitChangesChannel, notifyPayload,
		).Scan(&updated, &newVer, &freshHash, &freshCnt, &freshStat, &grantExists, &grantOK, new(interface{}))
		if errors.Is(err, pgx.ErrNoRows) {
			return "", "", errors.New("Thread not found")
		}
		if err != nil {
			return "", "", err
		}
		if requireGrant {
			if !grantExists {
				return "", "", ErrWaitUnknownInvocation
			}
			if !grantOK {
				return "", "", ErrWaitInvocationUnavailable
			}
		}
		if updated {
			r.mirror.UpdateHash(threadID, newHash, nextCount, sealJSON, newVer)
			if hasNewRefs {
				r.mirror.MergeRefs(threadID, extras.Refs, newVer)
			}
			return oldHash, newHash, nil
		}
		r.mirror.MarkDirty(threadID)
		oldHash, oldCount, curStatus = freshHash, freshCnt, freshStat
	}
	return "", "", fmt.Errorf("failed to advance hash after %d attempts", maxAttempts)
}

func (r *LiveThreadRepository) buildSealJSON(ctx context.Context, threadID, lastHash string, eventCount int, status domain.ThreadStatus) ([]byte, error) {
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
		Status:     status.String(),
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
