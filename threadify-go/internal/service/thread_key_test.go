package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/internal/config"
	"github.com/threadify/engine/internal/domain"
	"go.uber.org/zap"
	sharedauth "threadify-go/shared/auth"
	shderrors "threadify-go/shared/errors"
	"threadify-go/shared/rbac"
)

func withTeamCtx(teamID string, isDefault bool) context.Context {
	ctx := context.WithValue(context.Background(), sharedauth.CtxTeamID, teamID)
	return context.WithValue(ctx, sharedauth.CtxIsDefaultTeam, isDefault)
}

type fakeThreadKeyWriter struct {
	mu        sync.Mutex
	starts    []*domain.StartThreadCmd
	threads   map[string]*domain.Thread
	statuses  map[string]domain.ThreadStatus
	lookupErr error
}

func newFakeThreadKeyWriter() *fakeThreadKeyWriter {
	return &fakeThreadKeyWriter{
		threads:  make(map[string]*domain.Thread),
		statuses: make(map[string]domain.ThreadStatus),
	}
}

func (f *fakeThreadKeyWriter) LookupThreadForIngestion(_ context.Context, threadID, _, companyID string) (*domain.Thread, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.lookupErr != nil {
		return nil, f.lookupErr
	}
	th, ok := f.threads[threadID]
	if !ok {
		return nil, shderrors.ErrThreadNotFound
	}
	if th.CompanyID != companyID {
		return nil, shderrors.ErrAccessDenied
	}
	cp := *th
	if st, has := f.statuses[threadID]; has {
		cp.Status = st
	}
	return &cp, nil
}

func (f *fakeThreadKeyWriter) StartThreadForIngestion(_ context.Context, req *domain.StartThreadCmd, ownerID, companyID string) *domain.StartThreadResponse {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := *req
	f.starts = append(f.starts, &cp)
	name, ver := parseContractIdentifier(req.ContractName)
	var verPtr *int
	if ver > 0 {
		v := ver
		verPtr = &v
	}
	refs := make(map[string]string, len(req.Refs))
	for k, v := range req.Refs {
		refs[k] = v
	}
	th := &domain.Thread{
		ID:              req.ThreadID,
		CompanyID:       companyID,
		OwnerID:         ownerID,
		Label:           req.Label,
		ContractName:    name,
		ContractVersion: verPtr,
		Status:          domain.ThreadStatusActive,
		Refs:            refs,
		Tags:            append([]string(nil), req.Tags...),
	}
	f.threads[req.ThreadID] = th
	return &domain.StartThreadResponse{
		Action:          ActionStartThread,
		Status:          StepStatusSuccess,
		ThreadID:        req.ThreadID,
		Label:           th.Label,
		ContractName:    th.ContractName,
		ContractVersion: th.ContractVersion,
		Refs:            th.Refs,
		Tags:            th.Tags,
	}
}

type fakeThreadKeyCorrelationRepo struct {
	mu      sync.Mutex
	threads map[string]string
	locks   map[string]string
}

func newFakeThreadKeyCorrelationRepo() *fakeThreadKeyCorrelationRepo {
	return &fakeThreadKeyCorrelationRepo{
		threads: make(map[string]string),
		locks:   make(map[string]string),
	}
}

func (r *fakeThreadKeyCorrelationRepo) GetThreadID(_ context.Context, companyID, key string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.threads[companyID+":"+key], nil
}

func (r *fakeThreadKeyCorrelationRepo) BindOrGetThreadID(_ context.Context, companyID, key, threadID string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	k := companyID + ":" + key
	if existing := r.threads[k]; existing != "" {
		return existing, nil
	}
	r.threads[k] = threadID
	return threadID, nil
}

func (r *fakeThreadKeyCorrelationRepo) AcquireCreationLock(_ context.Context, companyID, key, token string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	k := companyID + ":" + key
	if r.locks[k] != "" {
		return false, nil
	}
	r.locks[k] = token
	return true, nil
}

func (r *fakeThreadKeyCorrelationRepo) ReleaseCreationLock(_ context.Context, companyID, key, token string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	k := companyID + ":" + key
	if r.locks[k] == token {
		delete(r.locks, k)
	}
	return nil
}

func TestThreadKeyCreationAndContractResume(t *testing.T) {
	ctx := context.Background()
	writer := newFakeThreadKeyWriter()
	repo := newFakeThreadKeyCorrelationRepo()
	svc := NewThreadKeyService(writer, repo, zap.NewNop())
	first := svc.StartKeyedThread(ctx, &domain.StartThreadCmd{Action: "thread", ThreadKey: " session-1 ", Label: "Original", ContractName: "agent:3", Refs: map[string]string{"customer": "customer-1"}, Tags: []string{"agent"}}, "owner", "company")
	require.Equal(t, StepStatusSuccess, first.Status, first.Message)
	require.Equal(t, "session-1", first.ThreadKey)
	require.Equal(t, "agent", first.ContractName)
	require.Equal(t, 3, *first.ContractVersion)

	for _, contract := range []string{"", "agent", "agent:3"} {
		// Recreate the service with an empty correlation cache, as after a restart.
		repo.threads = map[string]string{}
		svc = NewThreadKeyService(writer, repo, zap.NewNop())
		resumed := svc.StartKeyedThread(ctx, &domain.StartThreadCmd{Action: "thread", ThreadKey: "session-1", Label: "Ignored", ContractName: contract, Refs: map[string]string{"customer": "ignored"}}, "owner", "company")
		require.Equal(t, StepStatusSuccess, resumed.Status, resumed.Message)
		require.Equal(t, first.ThreadID, resumed.ThreadID)
		require.Equal(t, first.ContractVersion, resumed.ContractVersion)
		require.Equal(t, "Original", resumed.Label)
		require.Equal(t, "customer-1", resumed.Refs["customer"])
		require.Equal(t, []string{"agent"}, resumed.Tags)
	}
	for _, contract := range []string{"other", "agent:4"} {
		rejected := svc.StartKeyedThread(ctx, &domain.StartThreadCmd{ThreadKey: "session-1", ContractName: contract}, "owner", "company")
		require.Equal(t, StepStatusError, rejected.Status)
		require.Contains(t, rejected.Message, "contract conflicts")
	}
	require.Len(t, writer.starts, 1)
}

func TestThreadKeyFreeFormCreationDoesNotAcquireContractOnResume(t *testing.T) {
	svc := NewThreadKeyService(newFakeThreadKeyWriter(), newFakeThreadKeyCorrelationRepo(), zap.NewNop())
	first := svc.StartKeyedThread(context.Background(), &domain.StartThreadCmd{Action: "thread", ThreadKey: "free"}, "owner", "company")
	require.Equal(t, StepStatusSuccess, first.Status, first.Message)
	require.Empty(t, first.ContractName)
	require.Nil(t, first.ContractVersion)
	rejected := svc.StartKeyedThread(context.Background(), &domain.StartThreadCmd{ThreadKey: "free", ContractName: "agent"}, "owner", "company")
	require.Equal(t, StepStatusError, rejected.Status)
	require.Contains(t, rejected.Message, "contract conflicts")
}

func TestThreadKeyClosedThreadsCannotResume(t *testing.T) {
	for _, status := range []domain.ThreadStatus{domain.ThreadStatusCompleted, domain.ThreadStatusCancelled, domain.ThreadStatusClosed, domain.ThreadStatusFailed} {
		for _, cacheLoss := range []bool{false, true} {
			writer := newFakeThreadKeyWriter()
			repo := newFakeThreadKeyCorrelationRepo()
			svc := NewThreadKeyService(writer, repo, zap.NewNop())
			first := svc.StartKeyedThread(context.Background(), &domain.StartThreadCmd{ThreadKey: "session"}, "owner", "company")
			require.Equal(t, StepStatusSuccess, first.Status, first.Message)
			writer.statuses[first.ThreadID] = status
			if cacheLoss {
				repo.threads = map[string]string{}
			}
			resumed := svc.StartKeyedThread(context.Background(), &domain.StartThreadCmd{ThreadKey: "session"}, "owner", "company")
			require.Equal(t, StepStatusError, resumed.Status)
			require.Contains(t, resumed.Message, string(status)+" thread")
			require.Len(t, writer.starts, 1)
		}
	}
}

func TestThreadKeyConcurrentAndTenantIsolation(t *testing.T) {
	writer := newFakeThreadKeyWriter()
	repo := newFakeThreadKeyCorrelationRepo()
	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			svc := NewThreadKeyService(writer, repo, zap.NewNop())
			r := svc.StartKeyedThread(context.Background(), &domain.StartThreadCmd{ThreadKey: "session"}, "owner", "company")
			if r.Status != StepStatusSuccess {
				t.Errorf("SDK: %s", r.Message)
			}
		}()
	}
	wg.Wait()
	require.Len(t, writer.starts, 1)

	svc := NewThreadKeyService(writer, repo, zap.NewNop())
	other := svc.StartKeyedThread(context.Background(), &domain.StartThreadCmd{ThreadKey: "session"}, "owner", "other-company")
	require.Equal(t, StepStatusSuccess, other.Status, other.Message)
	require.Len(t, writer.starts, 2)
	require.NotEqual(t, writer.starts[0].ThreadID, other.ThreadID)
}

func TestThreadKeyTeamIsolation(t *testing.T) {
	writer := newFakeThreadKeyWriter()
	repo := newFakeThreadKeyCorrelationRepo()
	svc := NewThreadKeyService(writer, repo, zap.NewNop())

	for _, tc := range []struct {
		teamID    string
		isDefault bool
		owner     string
	}{
		{"team-default", true, "sa-default"},
		{"team-a", false, "sa-a"},
		{"team-b", false, "sa-b"},
	} {
		resp := svc.StartKeyedThread(withTeamCtx(tc.teamID, tc.isDefault), &domain.StartThreadCmd{ThreadKey: "order-99"}, tc.owner, "company")
		require.Equal(t, StepStatusSuccess, resp.Status, resp.Message)
	}

	require.Len(t, writer.starts, 3)
	require.Equal(t, correlatedThreadID("company", "team-default", true, threadKeyCorrelationID("order-99")), writer.starts[0].ThreadID)
	require.Equal(t, correlatedThreadID("company", "team-a", false, threadKeyCorrelationID("order-99")), writer.starts[1].ThreadID)
	require.Equal(t, correlatedThreadID("company", "team-b", false, threadKeyCorrelationID("order-99")), writer.starts[2].ThreadID)
	require.NotEqual(t, writer.starts[0].ThreadID, writer.starts[1].ThreadID)
	require.NotEqual(t, writer.starts[1].ThreadID, writer.starts[2].ThreadID)
}

func TestThreadKeyValidation(t *testing.T) {
	writer := newFakeThreadKeyWriter()
	svc := NewThreadKeyService(writer, newFakeThreadKeyCorrelationRepo(), zap.NewNop())
	for _, key := range []string{"", "  ", strings.Repeat("é", 513)} {
		r := svc.StartKeyedThread(context.Background(), &domain.StartThreadCmd{Action: "thread", ThreadKey: key}, "owner", "company")
		require.Equal(t, StepStatusError, r.Status)
	}
	require.Empty(t, writer.starts)
}

func TestThreadKeyCannotBeReassignedThroughBusinessRefs(t *testing.T) {
	thread := &domain.Thread{Refs: map[string]string{"threadify.thread_key": "session"}}
	require.NoError(t, validateThreadKeyRefs(thread, map[string]string{"customer": "other"}))
	require.NoError(t, validateThreadKeyRefs(thread, map[string]string{"threadify.thread_key": "session"}))
	require.ErrorContains(t, validateThreadKeyRefs(thread, map[string]string{"threadify.thread_key": "other"}), "cannot be changed")
	require.Error(t, validateThreadKeyRefs(thread, map[string]string{"threadify.thread_key": ""}))
}

type fakeInMemoryThreadRepo struct {
	domain.ThreadRepository
	threads map[string]*domain.Thread
}

func (f *fakeInMemoryThreadRepo) Get(_ context.Context, threadID string, _ ...domain.ThreadReadOptions) (*domain.Thread, error) {
	if t, ok := f.threads[threadID]; ok {
		return t, nil
	}
	return nil, shderrors.ErrThreadNotFound
}

type fakeInMemoryAccessRepo struct {
	domain.LiveAccessRepository
	mu      sync.Mutex
	access  map[string]*domain.UserAccess
	roles   map[string]string
	granted []domain.GrantAccessParams
}

func newFakeInMemoryAccessRepo() *fakeInMemoryAccessRepo {
	return &fakeInMemoryAccessRepo{
		access: make(map[string]*domain.UserAccess),
		roles:  make(map[string]string),
	}
}

func (f *fakeInMemoryAccessRepo) GetUserAccess(_ context.Context, threadID, userID string, _ ...domain.AccessReadOptions) (*domain.UserAccess, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if acc, ok := f.access[threadID+":"+userID]; ok && acc.Status == "active" {
		return acc, nil
	}
	return nil, errors.New("user does not have access")
}

func (f *fakeInMemoryAccessRepo) GetAllAccess(_ context.Context, threadID string, _ ...domain.AccessReadOptions) (map[string]*domain.UserAccess, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	prefix := threadID + ":"
	out := make(map[string]*domain.UserAccess)
	for k, v := range f.access {
		if strings.HasPrefix(k, prefix) {
			out[strings.TrimPrefix(k, prefix)] = v
		}
	}
	return out, nil
}

func (f *fakeInMemoryAccessRepo) GrantOrUpdateAccess(_ context.Context, params domain.GrantAccessParams) (*domain.UserAccess, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	roleKey := params.ThreadID + ":" + params.Role
	if existing, ok := f.roles[roleKey]; ok && existing != params.UserID {
		return nil, fmt.Errorf("role already assigned to another user: ROLE_ALREADY_ASSIGNED:%s", existing)
	}
	f.roles[roleKey] = params.UserID
	acc := &domain.UserAccess{
		Roles:       []string{params.Role},
		RuntimeRole: params.RuntimeRole,
		Permissions: params.Permissions,
		GrantedBy:   params.InvitedBy,
		Status:      "active",
	}
	f.access[params.ThreadID+":"+params.UserID] = acc
	f.granted = append(f.granted, params)
	return acc, nil
}

func newTeamTestThreadService(t *testing.T, thread *domain.Thread, teamMemberships map[string]map[string]bool) (*ThreadService, *fakeInMemoryAccessRepo) {
	t.Helper()
	loader, err := rbac.NewEmbeddedLoader()
	require.NoError(t, err)
	threadRepo := &fakeInMemoryThreadRepo{threads: map[string]*domain.Thread{thread.ID: thread}}
	accessRepo := newFakeInMemoryAccessRepo()
	cache := NewCacheService(zap.NewNop())
	accessSvc := NewThreadAccessService(accessRepo, cache, loader, zap.NewNop())
	cfg := &config.Config{
		NotificationSystem: config.NotificationSystemConfig{
			DefaultScope: domain.AccessLevelParticipant,
			Scopes: map[string]config.ScopeConfig{
				domain.AccessLevelOwner:       {Permissions: []string{"thread.write.*"}},
				domain.AccessLevelParticipant: {Permissions: []string{"thread.write.*"}},
				domain.AccessLevelObserver:    {Permissions: []string{"thread.read.*"}},
				domain.AccessLevelExternal:    {Permissions: []string{"thread.write.*"}},
			},
		},
	}
	svc := &ThreadService{
		repo:              threadRepo,
		accessRepo:        accessRepo,
		accessService:     accessSvc,
		cacheManager:      cache,
		connectionMgr:     NewConnectionService(zap.NewNop()),
		scopeResolver:     NewScopeResolver(cfg, threadRepo, zap.NewNop()),
		invitationService: NewInvitationTokenService("test-secret", "threadify"),
		rbacLoader:        loader,
		logger:            zap.NewNop(),
		threadHasTeamFn: func(_ context.Context, threadID, teamID string) (bool, error) {
			return teamMemberships[threadID][teamID], nil
		},
	}
	return svc, accessRepo
}

type failingRow struct{ err error }

func (r failingRow) Scan(...any) error { return r.err }

type failingTeamsQuerier struct{ err error }

func (q failingTeamsQuerier) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, q.err
}
func (q failingTeamsQuerier) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, q.err
}
func (q failingTeamsQuerier) QueryRow(context.Context, string, ...any) pgx.Row {
	return failingRow{err: q.err}
}

func TestCallerTeamWithQuerierPropagatesDBErrors(t *testing.T) {
	dbErr := errors.New("connection refused")
	_, _, err := callerTeamWithQuerier(context.Background(), failingTeamsQuerier{err: dbErr}, "sa-1")
	require.ErrorIs(t, err, dbErr)

	tid, isDef, err := callerTeamWithQuerier(context.Background(), failingTeamsQuerier{err: pgx.ErrNoRows}, "sa-1")
	require.NoError(t, err)
	require.Empty(t, tid)
	require.True(t, isDef)
}

func TestHandleJoinThreadPlainThreadIDAcrossTeamsReturnsInviteRequired(t *testing.T) {
	thread := &domain.Thread{
		ID:        "thread-team-a",
		CompanyID: "co-1",
		OwnerID:   "sa-a1",
		Status:    domain.ThreadStatusActive,
	}
	svc, _ := newTeamTestThreadService(t, thread, map[string]map[string]bool{
		"thread-team-a": {"team-a": true},
	})

	_, err := svc.HandleJoinThread(withTeamCtx("team-b", false), &domain.JoinThreadCmd{
		Action:   ActionJoinThread,
		ThreadID: "thread-team-a",
		Role:     "reviewer",
	}, "sa-b1", "co-1")
	require.Error(t, err)
	require.True(t, errors.Is(err, ErrInviteRequired))

	resp, err := svc.HandleJoinThread(withTeamCtx("team-a", false), &domain.JoinThreadCmd{
		Action:   ActionJoinThread,
		ThreadID: "thread-team-a",
		Role:     "reviewer",
	}, "sa-a2", "co-1")
	require.NoError(t, err)
	require.Equal(t, "thread-team-a", resp.ThreadID)
	require.Equal(t, domain.AccessLevelParticipant, resp.AccessLevel)

	invite, err := svc.HandleInviteParty(withTeamCtx("team-a", false), &domain.InvitePartyCmd{
		Action:      ActionInviteParty,
		ThreadID:    "thread-team-a",
		Role:        "partner",
		AccessLevel: domain.AccessLevelParticipant,
		ExpiresIn:   "1h",
	}, "sa-a1", "co-1", nil)
	require.NoError(t, err)
	require.NotEmpty(t, invite.ThreadToken)

	joined, err := svc.HandleJoinThread(withTeamCtx("team-b", false), &domain.JoinThreadCmd{
		Action:      ActionJoinThread,
		ThreadToken: invite.ThreadToken,
	}, "sa-b1", "co-1")
	require.NoError(t, err)
	require.Equal(t, "thread-team-a", joined.ThreadID)
}

func TestHandleInvitePartyEnforcesCallerTeamMembership(t *testing.T) {
	thread := &domain.Thread{
		ID:        "thread-team-a",
		CompanyID: "co-1",
		OwnerID:   "sa-a1",
		Status:    domain.ThreadStatusActive,
	}
	svc, _ := newTeamTestThreadService(t, thread, map[string]map[string]bool{
		"thread-team-a": {"team-a": true},
	})

	_, err := svc.HandleInviteParty(withTeamCtx("team-b", false), &domain.InvitePartyCmd{
		Action:      ActionInviteParty,
		ThreadID:    "thread-team-a",
		Role:        "partner",
		AccessLevel: domain.AccessLevelParticipant,
		ExpiresIn:   "1h",
	}, "sa-a1", "co-1", nil)
	require.ErrorIs(t, err, shderrors.ErrAccessDenied)
}

func TestLookupThreadForIngestionSecurityInvariants(t *testing.T) {
	t.Run("revoked principal in same write team is never resurrected", func(t *testing.T) {
		thread := &domain.Thread{ID: "thread-rev", CompanyID: "co-1", OwnerID: "sa-a1", Status: domain.ThreadStatusActive}
		svc, accessRepo := newTeamTestThreadService(t, thread, map[string]map[string]bool{
			"thread-rev": {"team-a": true},
		})
		accessRepo.access["thread-rev:sa-revoked"] = &domain.UserAccess{
			Roles:       []string{"participant"},
			RuntimeRole: domain.AccessLevelParticipant,
			Permissions: []string{"thread.write.*"},
			Status:      "revoked",
		}
		_, err := svc.LookupThreadForIngestion(withTeamCtx("team-a", false), "thread-rev", "sa-revoked", "co-1")
		require.ErrorIs(t, err, shderrors.ErrAccessDenied)
		require.Empty(t, accessRepo.granted)
	})

	t.Run("completed thread does not auto-grant peer access", func(t *testing.T) {
		thread := &domain.Thread{ID: "thread-done", CompanyID: "co-1", OwnerID: "sa-a1", Status: domain.ThreadStatusCompleted}
		svc, accessRepo := newTeamTestThreadService(t, thread, map[string]map[string]bool{
			"thread-done": {"team-a": true},
		})
		_, err := svc.LookupThreadForIngestion(withTeamCtx("team-a", false), "thread-done", "sa-a2", "co-1")
		require.Error(t, err)
		require.Contains(t, err.Error(), "Cannot add steps to completed thread")
		require.Empty(t, accessRepo.granted)
	})

	t.Run("StartKeyedThread propagates invite_required code", func(t *testing.T) {
		writer := newFakeThreadKeyWriter()
		writer.lookupErr = ErrInviteRequired
		svc := NewThreadKeyService(writer, newFakeThreadKeyCorrelationRepo(), zap.NewNop())
		resp := svc.StartKeyedThread(withTeamCtx("team-b", false), &domain.StartThreadCmd{
			Action:    "thread",
			ThreadKey: "order-1",
		}, "sa-b1", "co-1")
		require.Equal(t, StepStatusError, resp.Status)
		require.Equal(t, "invite_required", resp.Code)
	})
}
