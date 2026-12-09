package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	sharedauth "threadify-go/shared/auth"
	shderrors "threadify-go/shared/errors"
	"threadify-go/shared/teams"

	"github.com/google/uuid"
	"github.com/threadify/engine/internal/domain"
	"go.uber.org/zap"
)

const threadKeyCorrelationWait = 5 * time.Second

var errThreadKeyCorrelationTimeout = errors.New("timed out waiting for thread key correlation")

// ThreadKeyService resolves and serializes keyed thread creation (connection.thread(key))
// across Engine replicas so repeated starts with the same team-scoped threadKey converge
// on a single durable thread.
type ThreadKeyService struct {
	threads      domain.ThreadKeyWriter
	correlations domain.ThreadKeyCorrelationRepository
	logger       *zap.Logger
}

// NewThreadKeyService creates a ThreadKeyService and attaches it to writer when
// writer is a *ThreadService.
func NewThreadKeyService(
	writer domain.ThreadKeyWriter,
	correlations domain.ThreadKeyCorrelationRepository,
	logger *zap.Logger,
) *ThreadKeyService {
	if logger == nil {
		logger = zap.NewNop()
	}
	svc := &ThreadKeyService{
		threads:      writer,
		correlations: correlations,
		logger:       logger,
	}
	if ts, ok := writer.(*ThreadService); ok && ts != nil {
		ts.threadKey = svc
	}
	return svc
}

type resolvedCallerTeamCtxKey struct{}

type resolvedCallerTeam struct {
	ownerID   string
	teamID    string
	isDefault bool
}

func withResolvedCallerTeam(ctx context.Context, ownerID, teamID string, isDefault bool) context.Context {
	return context.WithValue(ctx, resolvedCallerTeamCtxKey{}, resolvedCallerTeam{
		ownerID:   ownerID,
		teamID:    teamID,
		isDefault: isDefault,
	})
}

// threadKeyCorrelationID hashes caller thread keys into the ref:<sha256> namespace.
func threadKeyCorrelationID(ref string) string {
	sum := sha256.Sum256([]byte(ref))
	return "ref:" + hex.EncodeToString(sum[:])
}

// correlatedThreadID derives a deterministic UUID per (company, team, correlationID).
// Default team keeps the legacy input so existing keyed threads do not move.
func correlatedThreadID(companyID, teamID string, defaultTeam bool, correlationID string) string {
	input := companyID + ":" + correlationID
	if !defaultTeam && teamID != "" {
		input = companyID + ":team:" + teamID + ":" + correlationID
	}
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte(input)).String()
}

// scopedCorrelationKey namespaces correlation rows per team while preserving
// Default team's legacy key format.
func scopedCorrelationKey(teamID string, defaultTeam bool, correlationID string) string {
	if defaultTeam || teamID == "" {
		return correlationID
	}
	return "team:" + teamID + ":" + correlationID
}

// callerTeamWithQuerier resolves the caller's active team from auth context or DB.
func callerTeamWithQuerier(ctx context.Context, q teams.Querier, ownerID string) (teamID string, isDefault bool, err error) {
	if ctx != nil {
		if cached, ok := ctx.Value(resolvedCallerTeamCtxKey{}).(resolvedCallerTeam); ok && cached.ownerID == ownerID {
			return cached.teamID, cached.isDefault, nil
		}
	}
	if tid := sharedauth.CallerTeamID(ctx); tid != "" {
		isDef, _ := ctx.Value(sharedauth.CtxIsDefaultTeam).(bool)
		return tid, isDef, nil
	}
	if ownerID != "" {
		var (
			tid   string
			isDef bool
		)
		if q != nil {
			tid, isDef, err = teams.PrincipalTeam(ctx, q, ownerID)
		} else {
			tid, isDef, err = sharedauth.PrincipalTeam(ctx, ownerID)
		}
		if err == nil && tid != "" {
			return tid, isDef, nil
		}
		if err != nil && !errors.Is(err, teams.ErrNotFound) {
			return "", false, err
		}
	}
	return "", true, nil
}

func (s *ThreadKeyService) callerTeam(ctx context.Context, ownerID string) (string, bool, error) {
	var q teams.Querier
	if ts, ok := s.threads.(*ThreadService); ok && ts.dbPool != nil {
		q = ts.dbPool
	}
	return callerTeamWithQuerier(ctx, q, ownerID)
}

// writableThread ensures the thread accepts new writes.
func writableThread(thread *domain.Thread) error {
	if !thread.AcceptsSteps() {
		return fmt.Errorf("Cannot add steps to %s thread", thread.Status)
	}
	return nil
}

func validateThreadKeyRefs(thread *domain.Thread, refs map[string]string) error {
	if key, supplied := refs["threadify.thread_key"]; supplied && key != thread.Refs["threadify.thread_key"] {
		return errors.New("threadKey cannot be changed through refs")
	}
	return nil
}

// StartKeyedThread resolves or atomically creates the thread for req.ThreadKey.
func (s *ThreadKeyService) StartKeyedThread(ctx context.Context, req *domain.StartThreadCmd, owner, company string) *domain.StartThreadResponse {
	fail := func(err error) *domain.StartThreadResponse {
		resp := &domain.StartThreadResponse{Action: ActionStartThread, Status: StepStatusError, Message: err.Error()}
		if errors.Is(err, ErrInviteRequired) {
			resp.Code = "invite_required"
		}
		return resp
	}

	rawKey := req.ThreadKey
	if rawKey == "" {
		rawKey = req.Refs["threadify.thread_key"]
	}
	ref := strings.TrimSpace(rawKey)
	if ref == "" {
		return fail(errors.New("threadKey must be a non-empty string"))
	}
	if len(ref) > 1024 {
		return fail(errors.New("threadify.thread_key exceeds 1024 bytes"))
	}

	teamID, isDefault, err := s.callerTeam(ctx, owner)
	if err != nil {
		return fail(err)
	}
	ctx = withResolvedCallerTeam(ctx, owner, teamID, isDefault)

	correlationID := threadKeyCorrelationID(ref)
	scopedKey := scopedCorrelationKey(teamID, isDefault, correlationID)

	id, thread, err := s.resolveOrCreate(ctx, owner, company, teamID, isDefault, correlationID, scopedKey, ref, req)
	if err != nil {
		return fail(err)
	}
	if thread == nil {
		thread, err = s.validateThread(ctx, id, owner, company, req.ContractName)
		if err != nil {
			return fail(err)
		}
	} else if err := checkContractBinding(thread, req.ContractName); err != nil {
		return fail(err)
	}
	if err := writableThread(thread); err != nil {
		return fail(err)
	}

	return &domain.StartThreadResponse{
		Action:          ActionStartThread,
		Status:          StepStatusSuccess,
		ThreadID:        id,
		ThreadKey:       ref,
		Label:           thread.Label,
		ContractID:      thread.ContractID,
		ContractName:    thread.ContractName,
		ContractVersion: thread.ContractVersion,
		Refs:            thread.Refs,
		Tags:            thread.Tags,
	}
}

func (s *ThreadKeyService) resolveOrCreate(
	ctx context.Context,
	ownerID, companyID, teamID string,
	isDefault bool,
	correlationID, scopedKey, threadKey string,
	req *domain.StartThreadCmd,
) (string, *domain.Thread, error) {
	existing, err := s.correlations.GetThreadID(ctx, companyID, scopedKey)
	if err != nil {
		return "", nil, err
	}
	if existing != "" {
		th, err := s.threads.LookupThreadForIngestion(ctx, existing, ownerID, companyID)
		if err != nil {
			return "", nil, err
		}
		return existing, th, nil
	}

	deadline := time.NewTimer(threadKeyCorrelationWait)
	defer deadline.Stop()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	token := uuid.NewString()

	for {
		acquired, err := s.correlations.AcquireCreationLock(ctx, companyID, scopedKey, token)
		if err != nil {
			return "", nil, err
		}
		if acquired {
			return s.createUnderLock(ctx, ownerID, companyID, teamID, isDefault, correlationID, scopedKey, threadKey, token, req)
		}

		select {
		case <-ctx.Done():
			return "", nil, ctx.Err()
		case <-deadline.C:
			return "", nil, errThreadKeyCorrelationTimeout
		case <-ticker.C:
			existing, err := s.correlations.GetThreadID(ctx, companyID, scopedKey)
			if err != nil {
				return "", nil, err
			}
			if existing != "" {
				th, lErr := s.threads.LookupThreadForIngestion(ctx, existing, ownerID, companyID)
				if lErr != nil {
					return "", nil, lErr
				}
				return existing, th, nil
			}
		}
	}
}

func (s *ThreadKeyService) createUnderLock(
	ctx context.Context,
	ownerID, companyID, teamID string,
	isDefault bool,
	correlationID, scopedKey, threadKey, token string,
	req *domain.StartThreadCmd,
) (string, *domain.Thread, error) {
	defer func() {
		releaseCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := s.correlations.ReleaseCreationLock(releaseCtx, companyID, scopedKey, token); err != nil {
			s.logger.Warn("failed to release thread key creation lock", zap.String("key", correlationID), zap.Error(err))
		}
	}()

	existing, err := s.correlations.GetThreadID(ctx, companyID, scopedKey)
	if err != nil {
		return "", nil, err
	}
	if existing != "" {
		th, lErr := s.threads.LookupThreadForIngestion(ctx, existing, ownerID, companyID)
		if lErr != nil {
			return "", nil, lErr
		}
		return existing, th, nil
	}

	candidateThreadID := correlatedThreadID(companyID, teamID, isDefault, correlationID)
	recovered, lookupErr := s.validateThread(ctx, candidateThreadID, ownerID, companyID, req.ContractName)
	if lookupErr == nil {
		winning, bErr := s.bind(ctx, companyID, scopedKey, candidateThreadID)
		return winning, recovered, bErr
	}
	if !errors.Is(lookupErr, shderrors.ErrThreadNotFound) {
		return "", nil, lookupErr
	}

	serviceName := req.ServiceName
	if serviceName == "" {
		serviceName = req.Refs["serviceName"]
	}
	role := req.Role
	if req.ContractName != "" && role == "" {
		role = strings.TrimSuffix(serviceName, "-service")
		if role == "" || role == "unknown" {
			role = "participant"
		}
	}
	refs := make(map[string]string, len(req.Refs)+1)
	for k, v := range req.Refs {
		if k != "threadify.thread_key" && k != "otel_trace_id" {
			refs[k] = v
		}
	}
	refs["threadify.thread_key"] = threadKey

	startedAt := req.StartedAt
	if startedAt == "" {
		startedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	resp := s.threads.StartThreadForIngestion(ctx, &domain.StartThreadCmd{
		Action:       ActionStartThread,
		ThreadID:     candidateThreadID,
		Label:        StartThreadLabel(req),
		ContractName: req.ContractName,
		Role:         role,
		ServiceName:  serviceName,
		StartedAt:    startedAt,
		Refs:         refs,
		Tags:         req.Tags,
	}, ownerID, companyID)
	if resp == nil || resp.Status != StepStatusSuccess || resp.ThreadID == "" {
		if recTh, recErr := s.validateThread(ctx, candidateThreadID, ownerID, companyID, req.ContractName); recErr == nil {
			if winning, bindErr := s.correlations.BindOrGetThreadID(ctx, companyID, scopedKey, candidateThreadID); bindErr == nil && winning != "" {
				if winning != candidateThreadID {
					recTh, _ = s.threads.LookupThreadForIngestion(ctx, winning, ownerID, companyID)
				}
				return winning, recTh, nil
			}
		}
		msg := "failed to start Threadify thread"
		if resp != nil && resp.Message != "" {
			msg = resp.Message
		}
		return "", nil, errors.New(msg)
	}

	winning, err := s.correlations.BindOrGetThreadID(ctx, companyID, scopedKey, resp.ThreadID)
	if err != nil {
		return "", nil, err
	}
	createdTh, _ := s.threads.LookupThreadForIngestion(ctx, winning, ownerID, companyID)
	return winning, createdTh, nil
}

func (s *ThreadKeyService) bind(ctx context.Context, companyID, scopedKey, threadID string) (string, error) {
	winning, err := s.correlations.BindOrGetThreadID(ctx, companyID, scopedKey, threadID)
	if err != nil {
		return "", err
	}
	if winning != threadID {
		return "", errors.New("correlation conflicts with the existing thread binding")
	}
	return threadID, nil
}

func (s *ThreadKeyService) validateThread(ctx context.Context, id, owner, company, contract string) (*domain.Thread, error) {
	thread, err := s.threads.LookupThreadForIngestion(ctx, id, owner, company)
	if err != nil {
		return nil, err
	}
	if err := checkContractBinding(thread, contract); err != nil {
		return nil, err
	}
	return thread, nil
}

func checkContractBinding(thread *domain.Thread, contract string) error {
	if contract == "" {
		return nil
	}
	name, version := parseContractIdentifier(contract)
	if thread.ContractName != name || (version > 0 && (thread.ContractVersion == nil || *thread.ContractVersion != version)) {
		return errors.New("contract conflicts with the existing thread binding")
	}
	return nil
}

// hasExistingThreadAccessRow checks raw thread_access presence INCLUDING revoked
// rows so auto-grant can never escalate an observer or resurrect a revoked principal.
func (s *ThreadService) hasExistingThreadAccessRow(ctx context.Context, threadID, userID string) (bool, error) {
	if s.dbPool != nil {
		var exists bool
		err := s.dbPool.QueryRow(ctx,
			`SELECT EXISTS(SELECT 1 FROM thread_access WHERE thread_id = $1 AND user_id = $2)`,
			threadID, userID,
		).Scan(&exists)
		return exists, err
	}
	if s.accessRepo != nil {
		all, err := s.accessRepo.GetAllAccess(ctx, threadID)
		if err != nil {
			return false, err
		}
		if _, exists := all[userID]; exists {
			return true, nil
		}
	}
	return false, nil
}

// LookupThreadForIngestion resolves a thread and verifies company/team write access,
// auto-granting participant access to peer principals within the same write team.
func (s *ThreadService) LookupThreadForIngestion(ctx context.Context, id, owner, company string) (*domain.Thread, error) {
	thread, err := s.repo.Get(ctx, id)
	if err != nil {
		if errors.Is(err, domain.ErrThreadTerminal) {
			return nil, errors.New("Cannot add steps to completed thread")
		}
		return nil, err
	}
	if thread == nil {
		return nil, shderrors.ErrThreadNotFound
	}
	if thread.CompanyID != company {
		return nil, shderrors.ErrAccessDenied
	}
	allowed, err := s.accessService.CheckThreadAccess(ctx, id, owner, "thread.write.*", thread)
	if err != nil {
		return nil, err
	}
	if allowed {
		inTeam, checked, teamErr := s.threadHasCallerTeam(ctx, id, owner)
		if teamErr != nil {
			return nil, teamErr
		}
		if checked && !inTeam {
			return nil, ErrInviteRequired
		}
		return thread, nil
	}

	if s.dbPool != nil && s.threadHasWriteTeamFn == nil && s.threadHasTeamFn == nil && owner != "" {
		var hasAccessRow bool
		var resolvedTeam string
		var inWriteTeam bool
		qErr := s.dbPool.QueryRow(ctx, `
			WITH p AS (
				SELECT threadify_principal_team($2::text) AS team_id
			)
			SELECT EXISTS (SELECT 1 FROM thread_access WHERE thread_id = $1 AND user_id = $2),
			       COALESCE(p.team_id, ''),
			       CASE
			           WHEN p.team_id IS NULL THEN false
			           ELSE EXISTS (
			               SELECT 1 FROM thread_teams tt
			                WHERE tt.thread_id = $1
			                  AND tt.team_id = p.team_id
			                  AND tt.source NOT IN ('joined_observer', 'joined_external')
			           )
			       END
			  FROM p`,
			id, owner,
		).Scan(&hasAccessRow, &resolvedTeam, &inWriteTeam)
		if qErr != nil {
			return nil, qErr
		}
		if hasAccessRow || resolvedTeam == "" {
			return nil, shderrors.ErrAccessDenied
		}
		if !inWriteTeam {
			return nil, ErrInviteRequired
		}
		if err := writableThread(thread); err != nil {
			return nil, err
		}
		if err := s.autoGrantTeamParticipant(ctx, id, owner, company); err != nil {
			return nil, err
		}
		return thread, nil
	}

	hasAccessRow, accErr := s.hasExistingThreadAccessRow(ctx, id, owner)
	if accErr != nil {
		return nil, accErr
	}
	if hasAccessRow {
		return nil, shderrors.ErrAccessDenied
	}

	inWriteTeam, checked, teamErr := s.threadHasCallerWriteTeam(ctx, id, owner)
	if teamErr != nil {
		return nil, teamErr
	}
	if checked && !inWriteTeam {
		return nil, ErrInviteRequired
	}
	if checked && inWriteTeam {
		if err := writableThread(thread); err != nil {
			return nil, err
		}
		if err := s.autoGrantTeamParticipant(ctx, id, owner, company); err != nil {
			return nil, err
		}
		return thread, nil
	}
	return nil, shderrors.ErrAccessDenied
}

// autoGrantTeamParticipant grants participant write access to a peer principal
// in the same team so service accounts in one team seamlessly share keyed threads.
func (s *ThreadService) autoGrantTeamParticipant(ctx context.Context, threadID, owner, company string) error {
	grant := func(role string) error {
		if s.scopeResolver != nil && s.activityRepo != nil && s.connectionMgr != nil {
			participant := domain.AccessLevelParticipant
			return s.GrantOrUpdateThreadAccess(threadID, owner, role, company, false, &participant)
		}
		return s.accessService.GrantOrUpdateAccess(ctx, threadID, owner, []string{role}, domain.AccessLevelParticipant, company)
	}
	err := grant(domain.AccessLevelParticipant)
	if err != nil && strings.Contains(err.Error(), "ROLE_ALREADY_ASSIGNED") {
		err = grant(domain.AccessLevelParticipant + ":" + owner)
	}
	return err
}
