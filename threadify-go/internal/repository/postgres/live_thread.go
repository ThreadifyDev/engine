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
	"threadify-go/shared/teams"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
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

// ThreadHasTeam checks cached thread team membership first, falling back to PostgreSQL on miss.
func (r *LiveThreadRepository) ThreadHasTeam(ctx context.Context, threadID, teamID string) (bool, error) {
	if inTeam, hit := r.CheckCachedThreadTeam(threadID, teamID, false); hit {
		return inTeam, nil
	}
	if r == nil || r.pool == nil {
		return false, errors.New("thread repository pool is not available")
	}
	return teams.ThreadHasTeam(ctx, r.pool, threadID, teamID)
}

type liveThreadRowScan struct {
	thread          domain.Thread
	createdAt       time.Time
	updatedAt       time.Time
	completedAt     *time.Time
	rulebookID      *string
	rulebookName    *string
	rulebookVersion *int
	ownerID         sql.NullString
	status          *string
	errorMsg        *string
	label           *string
	lastHash        string
	hashEventCount  int
	integritySeal   []byte
	stateVer        int64
	tags            []string
	refsRaw         []byte
	teamsRaw        []byte
}

func (s *liveThreadRowScan) scanTargets(extra ...any) []any {
	targets := []any{
		&s.thread.ID, &s.label, &s.rulebookID, &s.rulebookName, &s.rulebookVersion,
		&s.ownerID, &s.thread.CompanyID, &s.status, &s.errorMsg, &s.lastHash, &s.hashEventCount,
		&s.integritySeal, &s.stateVer, &s.createdAt, &s.updatedAt, &s.completedAt,
		&s.tags, &s.refsRaw, &s.teamsRaw,
	}
	return append(targets, extra...)
}

func (s *liveThreadRowScan) finalizeAndCache(mirror *ThreadMirrorStore, startEpoch uint64) *domain.Thread {
	t := &s.thread
	t.Tags = s.tags
	t.OwnerID = s.ownerID.String
	t.LastHash = s.lastHash
	t.HashEventCount = s.hashEventCount
	t.IntegritySeal = s.integritySeal
	t.RulebookID = s.rulebookID
	t.RulebookVersion = s.rulebookVersion
	t.StartedAt = s.createdAt
	t.CompletedAt = s.completedAt
	if s.label != nil {
		t.Label = *s.label
	}
	if s.rulebookName != nil {
		t.RulebookName = *s.rulebookName
	}
	if s.status != nil {
		t.Status = domain.NormalizeThreadStatus(*s.status)
	} else {
		t.Status = domain.ThreadStatusActive
	}
	if s.errorMsg != nil {
		t.Error = *s.errorMsg
	}
	t.Refs = make(map[string]string)
	if len(s.refsRaw) > 0 {
		_ = json.Unmarshal(s.refsRaw, &t.Refs)
	}
	var mirrorTeams []MirrorThreadTeam
	if len(s.teamsRaw) > 0 {
		_ = json.Unmarshal(s.teamsRaw, &mirrorTeams)
	}
	mirror.StoreMeta(t, s.stateVer, s.hashEventCount, startEpoch)
	mirror.StoreTeams(t.ID, mirrorTeams, startEpoch)
	return t
}

// Get returns the thread from the clean local mirror (0 DB reads) or loads
// thread + tags + refs + teams + state_version in a single round-trip on miss/dirty.
func (r *LiveThreadRepository) Get(ctx context.Context, threadID string, _ ...domain.ThreadReadOptions) (*domain.Thread, error) {
	if cached, _, ok := r.mirror.GetCleanMeta(threadID); ok {
		return cached, nil
	}
	startEpoch := r.mirror.Epoch()

	var sc liveThreadRowScan
	err := r.pool.QueryRow(ctx, `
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
	).Scan(sc.scanTargets()...)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, apperrors.NewNotFoundError(apperrors.MsgThreadNotFound, shderrors.ErrThreadNotFound)
		}
		return nil, fmt.Errorf("get thread: %w", err)
	}
	return sc.finalizeAndCache(r.mirror, startEpoch), nil
}

func (r *LiveThreadRepository) verifyCachedThreadScope(
	ctx context.Context,
	threadID, companyID string,
	scope TeamScope,
	cached *domain.Thread,
) (*domain.Thread, error) {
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

func (r *LiveThreadRepository) GetThreadWithPermissionCheck(ctx context.Context, threadID, companyID string) (*domain.Thread, error) {
	scope := TeamScopeFromContext(ctx)
	if cached, _, ok := r.mirror.GetCleanMeta(threadID); ok {
		return r.verifyCachedThreadScope(ctx, threadID, companyID, scope, cached)
	}

	startEpoch := r.mirror.Epoch()
	args := []any{threadID}
	visExpr := "true"
	if clause, scopeArgs, hasClause := scope.ThreadClauses("t", 2); hasClause {
		visExpr = "(" + clause + ")"
		args = append(args, scopeArgs...)
	}

	var sc liveThreadRowScan
	var visible bool
	err := r.pool.QueryRow(ctx, `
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
	).Scan(sc.scanTargets(&visible)...)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, apperrors.NewNotFoundError(apperrors.MsgThreadNotFound, shderrors.ErrThreadNotFound)
		}
		return nil, fmt.Errorf("get thread: %w", err)
	}

	thread := sc.finalizeAndCache(r.mirror, startEpoch)
	if thread.CompanyID != companyID {
		return nil, fmt.Errorf("%w: thread belongs to a different company", shderrors.ErrAccessDenied)
	}
	if !visible {
		return nil, shderrors.ErrAccessDenied
	}
	return thread, nil
}

// GetStepStatus checks local mirror idempotency memory first (0 DB reads when clean),
// falling back to thread_step_states on cache miss or remote mutation.
func (r *LiveThreadRepository) GetStepStatus(ctx context.Context, query domain.StepStatusQuery, _ ...domain.ThreadReadOptions) (string, error) {
	if isDup, authoritative := r.mirror.CheckSeenKey(query.ThreadID, query.StepName, query.IdempotencyKey); authoritative {
		if isDup {
			return "recorded", nil
		}
		// Only remember committed keys. PostgreSQL arbitrates concurrent submissions.
		return "", nil
	}

	var status string
	err := r.pool.QueryRow(ctx, `
		SELECT status FROM thread_step_states
		WHERE thread_id = $1 AND step_name = $2 AND idempotency_key = $3`,
		query.ThreadID, query.StepName, query.IdempotencyKey,
	).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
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
		FROM thread_step_states
		WHERE thread_id = $1 AND NOT validation_pending AND status IN ('success', 'completed')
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

type threadHashState struct {
	lastHash string
	status   string
	count    int
}

func (r *LiveThreadRepository) loadHashHint(ctx context.Context, threadID string) (threadHashState, bool, error) {
	if h, st, cnt, ok := r.mirror.GetHashHint(threadID); ok {
		return threadHashState{lastHash: h, status: st, count: cnt}, true, nil
	}
	var state threadHashState
	err := r.pool.QueryRow(ctx, `
		SELECT COALESCE(last_hash, ''), hash_event_count, COALESCE(status, `+domain.SQLThreadStatusActive+`)
		FROM threads
		WHERE id = $1`,
		threadID,
	).Scan(&state.lastHash, &state.count, &state.status)
	if errors.Is(err, pgx.ErrNoRows) {
		return threadHashState{}, false, nil
	}
	if err != nil {
		return threadHashState{}, false, err
	}
	return state, true, nil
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

	hint, found, err := r.loadHashHint(ctx, threadID)
	if err != nil {
		return fmt.Errorf("query thread for status update: %w", err)
	}
	if !found || domain.NormalizeThreadStatus(hint.status).IsTerminal() {
		return nil
	}

	const maxAttempts = 6
	for attempt := 0; attempt < maxAttempts; attempt++ {
		done, fresh, err := r.tryUpdateTerminalStatusCAS(ctx, threadID, status, waitMessage, timestamp, notifyPayload, hint)
		if err != nil {
			return err
		}
		if done || domain.NormalizeThreadStatus(fresh.status).IsTerminal() {
			return nil
		}
		hint = fresh
	}
	return fmt.Errorf("failed to update thread status after %d CAS attempts", maxAttempts)
}

func (r *LiveThreadRepository) tryUpdateTerminalStatusCAS(
	ctx context.Context,
	threadID string,
	status domain.ThreadStatus,
	waitMessage string,
	timestamp time.Time,
	notifyPayload string,
	hint threadHashState,
) (bool, threadHashState, error) {
	sealJSON, err := r.buildSealJSON(ctx, threadID, hint.lastHash, hint.count, status)
	if err != nil {
		return false, threadHashState{}, fmt.Errorf("seal terminal thread state: %w", err)
	}

	var (
		fresh   threadHashState
		updated bool
		newVer  int64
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
		hint.lastHash, hint.count, waitMessage,
	).Scan(&fresh.status, &fresh.lastHash, &fresh.count, &updated, &newVer, new(interface{}))
	if errors.Is(err, pgx.ErrNoRows) {
		return true, fresh, nil
	}
	if err != nil {
		return false, fresh, fmt.Errorf("update thread status: %w", err)
	}
	if updated {
		r.mirror.UpdateStatus(threadID, status, timestamp.UTC(), sealJSON, newVer)
		if r.notifier != nil {
			r.notifier.NotifyLocal(threadID)
		}
		return true, fresh, nil
	}
	return false, fresh, nil
}

// ErrWaitUnknownInvocation and ErrWaitInvocationUnavailable mirror LiveWaitRepository.Begin errors
// when wait barrier registration is merged into CommitStepEvent.
var (
	ErrDuplicateStep             = errors.New("step already recorded")
	ErrWaitUnknownInvocation     = errors.New("Unknown invocation")
	ErrWaitInvocationUnavailable = errors.New("Invocation is unavailable for this caller")
)

// AdvanceLedgerHash appends system events such as violations and denials,
// including hooks that run after a thread has reached a terminal state.
func (r *LiveThreadRepository) AdvanceLedgerHash(
	ctx context.Context,
	threadID, version string,
	compute func(oldHash string) (string, error),
) (string, string, error) {
	state, found, err := r.loadHashHint(ctx, threadID)
	if err != nil {
		return "", "", err
	}
	if !found {
		return "", "", errors.New("Thread not found")
	}

	const maxAttempts = 8
	for attempt := 0; attempt < maxAttempts; attempt++ {
		oldHash, newHash, updated, fresh, err := r.tryAdvanceHashCAS(ctx, threadID, version, state, compute)
		if err != nil {
			return "", "", err
		}
		if updated {
			return oldHash, newHash, nil
		}
		state = fresh
	}
	return "", "", errors.New("concurrent ledger hash update conflict")
}

func (r *LiveThreadRepository) tryAdvanceHashCAS(
	ctx context.Context,
	threadID, version string,
	state threadHashState,
	compute func(oldHash string) (string, error),
) (string, string, bool, threadHashState, error) {
	threadStatus := domain.NormalizeThreadStatus(state.status)
	newHash, err := compute(state.lastHash)
	if err != nil {
		return "", "", false, threadHashState{}, err
	}
	nextCount := state.count + 1
	sealJSON, err := r.buildSealJSON(ctx, threadID, newHash, nextCount, threadStatus)
	if err != nil {
		return "", "", false, threadHashState{}, fmt.Errorf("seal thread after hash advance: %w", err)
	}

	var (
		updated bool
		newVer  int64
		fresh   threadHashState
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
		threadID, newHash, version, nextCount, sealJSON, state.lastHash, state.count, threadStatus.String(),
	).Scan(&updated, &newVer, &fresh.lastHash, &fresh.count, &fresh.status)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", false, threadHashState{}, errors.New("Thread not found")
	}
	if err != nil {
		return "", "", false, threadHashState{}, err
	}
	if updated {
		r.mirror.UpdateHash(threadID, newHash, nextCount, sealJSON, newVer)
		return state.lastHash, newHash, true, fresh, nil
	}
	r.mirror.MarkDirty(threadID)
	return "", "", false, fresh, nil
}

type preparedAdvanceExtras struct {
	idempotencyKey    string
	eventTime         time.Time
	stepStatus        string
	validationPending bool
	needsWait         bool
	requireGrant      bool
	stepID            string
	stepName          string
	invocationID      string
	ownerID           string
	actorService      string
	latestContext     *string
	startedAt         *time.Time
	finishedAt        *time.Time
	waitRaw           []byte
	refKeys           []string
	refVals           []string
	hasNewRefs        bool
	refs              map[string]string
	notifyPayload     string
}

func parseOptionalRFC3339(raw string) *time.Time {
	if raw == "" {
		return nil
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		u := t.UTC()
		return &u
	}
	return nil
}

func encodeOptionalContextJSON(ctxMap map[string]interface{}) *string {
	if ctxMap == nil {
		return nil
	}
	raw, err := json.Marshal(ctxMap)
	if err != nil {
		return nil
	}
	s := string(raw)
	return &s
}

func (r *LiveThreadRepository) prepareAdvanceExtras(event domain.StepEvent, ownerID string) (preparedAdvanceExtras, error) {
	var p preparedAdvanceExtras
	if event.StepID == "" || event.StepName == "" || event.IdempotencyKey == "" || event.Timestamp.IsZero() || event.Status == "" {
		return p, errors.New("incomplete live step")
	}
	p.stepID, p.stepName, p.ownerID = event.StepID, event.StepName, ownerID
	p.idempotencyKey, p.stepStatus = event.IdempotencyKey, event.Status
	p.eventTime, p.validationPending = event.Timestamp.UTC(), event.ValidationPending
	p.actorService = event.ServiceName
	p.latestContext = encodeOptionalContextJSON(event.Context)
	p.startedAt = parseOptionalRFC3339(event.StartedAt)
	p.finishedAt = parseOptionalRFC3339(event.FinishedAt)
	if err := p.prepareWaitBarrier(event); err != nil {
		return p, err
	}
	if len(event.Refs) > 0 && !r.mirror.HasExactRefs(event.ThreadID, event.Refs) {
		p.hasNewRefs = true
		p.refs = event.Refs
		p.refKeys, p.refVals = sortedRefKeyValues(event.Refs)
		if r.notifier != nil {
			p.notifyPayload = r.notifier.Payload(event.ThreadID)
		}
	}
	return p, nil
}

func (p *preparedAdvanceExtras) prepareWaitBarrier(event domain.StepEvent) error {
	if !event.NeedsWaitBarrier {
		return nil
	}
	p.needsWait = true
	p.invocationID = event.InvocationID
	p.requireGrant = p.invocationID != ""
	var err error
	p.waitRaw, err = json.Marshal(domain.WaitResult{
		Action:       "waitFor",
		Status:       "success",
		ThreadID:     event.ThreadID,
		StepName:     p.stepName,
		StepID:       p.stepID,
		InvocationID: p.invocationID,
		StepStatus:   event.Status,
		Decision:     "pending",
	})
	return err
}

func isDuplicateStep(err error) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
		return false
	}
	return pgErr.ConstraintName == "thread_step_states_thread_id_step_name_idempotency_key_key" ||
		pgErr.ConstraintName == "thread_step_states_pkey"
}

// CommitStepEvent persists the receipt, ledger, refs and optional wait barrier
// in one optimistic compare-and-swap statement.
func (r *LiveThreadRepository) CommitStepEvent(
	ctx context.Context, event domain.StepEvent, ownerID, version string,
	compute func(string) (string, error),
) (string, string, error) {
	threadID := event.ThreadID
	prep, err := r.prepareAdvanceExtras(event, ownerID)
	if err != nil {
		return "", "", err
	}
	state, found, err := r.loadHashHint(ctx, threadID)
	if err != nil {
		return "", "", err
	}
	if !found {
		return "", "", errors.New("Thread not found")
	}

	const maxAttempts = 8
	for attempt := 0; attempt < maxAttempts; attempt++ {
		threadStatus := domain.NormalizeThreadStatus(state.status)
		if !threadStatus.AcceptsSteps() {
			return "", "", fmt.Errorf("Cannot add steps to %s thread", threadStatus)
		}
		var (
			oldHash, newHash string
			updated          bool
			fresh            threadHashState
		)
		oldHash, newHash, updated, fresh, err = r.tryAdvanceHashWithExtrasCAS(ctx, threadID, version, state, compute, prep)
		if err != nil {
			if isDuplicateStep(err) {
				return "", "", ErrDuplicateStep
			}
			if retryStepWrite(ctx, err, attempt) {
				continue
			}
			return "", "", err
		}
		if updated {
			r.mirror.RecordSeenKey(threadID, prep.stepName, prep.idempotencyKey)
			return oldHash, newHash, nil
		}
		state = fresh
	}
	return "", "", fmt.Errorf("failed to advance hash after %d attempts", maxAttempts)
}

func (r *LiveThreadRepository) tryAdvanceHashWithExtrasCAS(
	ctx context.Context,
	threadID, version string,
	state threadHashState,
	compute func(oldHash string) (string, error),
	prep preparedAdvanceExtras,
) (string, string, bool, threadHashState, error) {
	threadStatus := domain.NormalizeThreadStatus(state.status)
	newHash, err := compute(state.lastHash)
	if err != nil {
		return "", "", false, threadHashState{}, err
	}
	nextCount := state.count + 1
	sealJSON, err := r.buildSealJSON(ctx, threadID, newHash, nextCount, threadStatus)
	if err != nil {
		return "", "", false, threadHashState{}, fmt.Errorf("seal thread after step advance: %w", err)
	}

	var (
		updated     bool
		newVer      int64
		fresh       threadHashState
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
			RETURNING state_version, last_step_key
		),
		-- A duplicate key aborts the entire statement, including the ledger,
		-- grant and refs. DO NOTHING here would silently advance the ledger.
		ins_live AS (
			INSERT INTO thread_step_states (
				id, thread_id, step_name, idempotency_key, status,
				first_seen_at, last_updated_at, started_at, finished_at,
				previous_step, previous_step_key, actor, actor_service, latest_context, validation_pending
			)
			SELECT $10, $1, $11, $21, $22, $23, $23, $27, $28,
			       CASE WHEN POSITION(':' IN COALESCE(last_step_key, '')) > 1
			            THEN SPLIT_PART(last_step_key, ':', 1)
			            ELSE COALESCE(last_step_key, '')
			       END,
			       COALESCE(last_step_key, ''), $13, NULLIF($25::varchar, ''), $26::jsonb, $24
			FROM upd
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
		threadID, newHash, version, nextCount, sealJSON, state.lastHash, state.count, state.status,
		prep.requireGrant, prep.stepID, prep.stepName, prep.invocationID, prep.ownerID, prep.waitRaw, prep.needsWait,
		prep.refKeys, prep.refVals, prep.hasNewRefs, waitChangesChannel, prep.notifyPayload,
		prep.idempotencyKey, prep.stepStatus, prep.eventTime, prep.validationPending,
		prep.actorService, prep.latestContext, prep.startedAt, prep.finishedAt,
	).Scan(&updated, &newVer, &fresh.lastHash, &fresh.count, &fresh.status, &grantExists, &grantOK, new(interface{}))
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", false, threadHashState{}, errors.New("Thread not found")
	}
	if err != nil {
		return "", "", false, threadHashState{}, err
	}
	if err := validateGrantResult(prep.requireGrant, grantExists, grantOK); err != nil {
		return "", "", false, threadHashState{}, err
	}
	if updated {
		r.mirror.UpdateHash(threadID, newHash, nextCount, sealJSON, newVer)
		if prep.hasNewRefs {
			r.mirror.MergeRefs(threadID, prep.refs, newVer)
		}
		return state.lastHash, newHash, true, fresh, nil
	}
	r.mirror.MarkDirty(threadID)
	return "", "", false, fresh, nil
}

func validateGrantResult(requireGrant, grantExists, grantOK bool) error {
	if !requireGrant {
		return nil
	}
	if !grantExists {
		return ErrWaitUnknownInvocation
	}
	if !grantOK {
		return ErrWaitInvocationUnavailable
	}
	return nil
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
