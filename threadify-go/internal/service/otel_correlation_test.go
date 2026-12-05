package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/internal/config"
	"github.com/threadify/engine/internal/domain"
	collecttracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	"go.uber.org/zap"
	shderrors "threadify-go/shared/errors"
	"threadify-go/shared/rbac"
)

// correlatedExport gives every invocation a distinct wire trace while retaining the caller reference.
func correlatedExport(index byte, key, value string) *collecttracepb.ExportTraceServiceRequest {
	span := validOTelSpan()
	span.TraceId[0] = index
	if key != "" {
		span.Attributes = append(span.Attributes, otelKV(key, otelString(value)))
	}
	return otelRequest(span, nil)
}

func TestOTelThreadKeyResolution(t *testing.T) {
	for _, key := range []string{"threadify.thread_key", "workflow.run_id"} {
		t.Run(key, func(t *testing.T) {
			writer := newFakeOTelThreadWriter()
			repo := newFakeOTelCorrelationRepository()
			svc := NewOTelTraceService(writer, repo, zap.NewNop())
			for i := byte(1); i <= 3; i++ {
				response, err := svc.Ingest(context.Background(), correlatedExport(i, key, "payment-123"), "owner", "company")
				require.NoError(t, err)
				require.Nil(t, response.PartialSuccess)
			}
			require.Len(t, writer.starts, 1)
			require.Len(t, writer.records, 3)
			require.Empty(t, writer.completions)
			for _, r := range writer.records {
				require.Equal(t, writer.starts[0].ThreadID, r.ThreadID)
				require.NotContains(t, r.Refs, "otel_trace_id")
			}
			// Cache loss must recover the original persisted thread, not reset it.
			repo.threads = map[string]string{}
			response, err := svc.Ingest(context.Background(), correlatedExport(4, key, "payment-123"), "owner", "company")
			require.NoError(t, err)
			require.Nil(t, response.PartialSuccess)
			require.Len(t, writer.starts, 1)
		})
	}
}

func TestOTelWorkflowOptOutAndExternalPrecedence(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		writer := newFakeOTelThreadWriter()
		svc := NewOTelTraceService(writer, newFakeOTelCorrelationRepository(), zap.NewNop())
		for i := byte(1); i <= 2; i++ {
			_, err := svc.Ingest(WithOTelWorkflowRunID(context.Background(), enabled), correlatedExport(i, "workflow.run_id", "run"), "owner", "company")
			require.NoError(t, err)
		}
		if enabled {
			require.Len(t, writer.starts, 1)
		} else {
			require.Len(t, writer.starts, 2)
		}
	}
	writer := newFakeOTelThreadWriter()
	svc := NewOTelTraceService(writer, newFakeOTelCorrelationRepository(), zap.NewNop())
	for i := byte(1); i <= 2; i++ {
		req := correlatedExport(i, "threadify.thread_key", "explicit")
		span := req.ResourceSpans[0].ScopeSpans[0].Spans[0]
		span.Attributes = append(span.Attributes, otelKV("workflow.run_id", otelString(fmt.Sprint(i))))
		_, err := svc.Ingest(WithOTelWorkflowRunID(context.Background(), false), req, "owner", "company")
		require.NoError(t, err)
	}
	require.Len(t, writer.starts, 1)
}

func TestOTelThreadKeyRejectsConflictBeforeRecording(t *testing.T) {
	writer := newFakeOTelThreadWriter()
	svc := NewOTelTraceService(writer, newFakeOTelCorrelationRepository(), zap.NewNop())
	first := correlatedExport(1, "threadify.thread_key", "run")
	first.ResourceSpans[0].ScopeSpans[0].Spans[0].Attributes = append(first.ResourceSpans[0].ScopeSpans[0].Spans[0].Attributes, otelKV("threadify.contract", otelString("payment")))
	_, err := svc.Ingest(context.Background(), first, "owner", "company")
	require.NoError(t, err)
	second := correlatedExport(2, "threadify.thread_key", "run")
	second.ResourceSpans[0].ScopeSpans[0].Spans[0].Attributes = append(second.ResourceSpans[0].ScopeSpans[0].Spans[0].Attributes, otelKV("threadify.contract", otelString("shipping")))
	response, err := svc.Ingest(context.Background(), second, "owner", "company")
	require.NoError(t, err)
	require.EqualValues(t, 1, response.GetPartialSuccess().GetRejectedSpans())
	require.Len(t, writer.records, 1)
	// A trace already accepted under one identity cannot be remapped by later batches.
	response, err = svc.Ingest(context.Background(), correlatedExport(1, "threadify.thread_key", "other"), "owner", "company")
	require.NoError(t, err)
	require.EqualValues(t, 1, response.GetPartialSuccess().GetRejectedSpans())
	require.Len(t, writer.starts, 1)
}

func TestOTelThreadKeyConcurrentReplicas(t *testing.T) {
	writer := newFakeOTelThreadWriter()
	repo := newFakeOTelCorrelationRepository()
	a := NewOTelTraceService(writer, repo, zap.NewNop())
	b := NewOTelTraceService(writer, repo, zap.NewNop())
	var wg sync.WaitGroup
	errs := make(chan error, 32)
	for i := byte(1); i <= 32; i++ {
		wg.Add(1)
		go func(i byte) {
			defer wg.Done()
			svc := a
			if i%2 == 0 {
				svc = b
			}
			r, err := svc.Ingest(context.Background(), correlatedExport(i, "threadify.thread_key", "shared"), "owner", "company")
			if err == nil && r.GetPartialSuccess().GetRejectedSpans() > 0 {
				err = fmt.Errorf("rejected: %s", r.GetPartialSuccess().GetErrorMessage())
			}
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	require.Len(t, writer.starts, 1)
	require.Len(t, writer.records, 32)
}

func TestOTelThreadKeyValidationAndCompletion(t *testing.T) {
	for _, value := range []*commonpb.AnyValue{otelInt(3), otelString(strings.Repeat("x", 1025))} {
		writer := newFakeOTelThreadWriter()
		svc := NewOTelTraceService(writer, newFakeOTelCorrelationRepository(), zap.NewNop())
		req := correlatedExport(1, "", "")
		req.ResourceSpans[0].ScopeSpans[0].Spans[0].Attributes = []*commonpb.KeyValue{otelKV("threadify.thread_key", value)}
		r, err := svc.Ingest(context.Background(), req, "owner", "company")
		require.NoError(t, err)
		require.EqualValues(t, 1, r.GetPartialSuccess().GetRejectedSpans())
		require.Empty(t, writer.starts)
	}
	writer := newFakeOTelThreadWriter()
	svc := NewOTelTraceService(writer, newFakeOTelCorrelationRepository(), zap.NewNop())
	req := correlatedExport(1, "threadify.thread_key", "run")
	req.ResourceSpans[0].ScopeSpans[0].Spans[0].Attributes = append(req.ResourceSpans[0].ScopeSpans[0].Spans[0].Attributes, otelKV("threadify.run.complete", &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{BoolValue: true}}))
	_, err := svc.Ingest(context.Background(), req, "owner", "company")
	require.NoError(t, err)
	require.Len(t, writer.completions, 1)
}

func TestOTelSDKAndHTTPShareThreadKeyIdentity(t *testing.T) {
	writer := newFakeOTelThreadWriter()
	svc := NewOTelTraceService(writer, newFakeOTelCorrelationRepository(), zap.NewNop())
	response := svc.startSDKThread(context.Background(), &domain.StartThreadCmd{Label: "SDK", Refs: map[string]string{"threadify.thread_key": "run", "otel_trace_id": "ff02030405060708090a0b0c0d0e0f10"}}, "owner", "company")
	require.Equal(t, StepStatusSuccess, response.Status, response.Message)
	r, err := svc.Ingest(context.Background(), correlatedExport(1, "workflow.run_id", "run"), "owner", "company")
	require.NoError(t, err)
	require.Nil(t, r.PartialSuccess)
	require.Len(t, writer.starts, 1)
	require.Equal(t, response.ThreadID, writer.records[0].ThreadID)
}

func TestOTelCorrelationLookupFailureDoesNotRecreate(t *testing.T) {
	writer := newFakeOTelThreadWriter()
	writer.lookupErr = fmt.Errorf("database unavailable")
	svc := NewOTelTraceService(writer, newFakeOTelCorrelationRepository(), zap.NewNop())
	_, err := svc.Ingest(context.Background(), correlatedExport(1, "workflow.run_id", "run"), "owner", "company")
	require.ErrorContains(t, err, "database unavailable")
	require.Empty(t, writer.starts)
	require.Empty(t, writer.records)
}

func TestOTelCorrelationContractVersionAndCompanyScope(t *testing.T) {
	writer := newFakeOTelThreadWriter()
	svc := NewOTelTraceService(writer, newFakeOTelCorrelationRepository(), zap.NewNop())
	for i, company := range []string{"a", "b"} {
		req := correlatedExport(byte(i+1), "workflow.run_id", "run")
		req.ResourceSpans[0].ScopeSpans[0].Spans[0].Attributes = append(req.ResourceSpans[0].ScopeSpans[0].Spans[0].Attributes, otelKV("threadify.contract", otelString("payment:1")))
		r, err := svc.Ingest(context.Background(), req, "owner", company)
		require.NoError(t, err)
		require.Nil(t, r.PartialSuccess)
	}
	require.Len(t, writer.starts, 2)
	require.NotEqual(t, writer.starts[0].ThreadID, writer.starts[1].ThreadID)
	req := correlatedExport(3, "workflow.run_id", "run")
	req.ResourceSpans[0].ScopeSpans[0].Spans[0].Attributes = append(req.ResourceSpans[0].ScopeSpans[0].Spans[0].Attributes, otelKV("threadify.contract", otelString("payment:2")))
	r, err := svc.Ingest(context.Background(), req, "owner", "a")
	require.NoError(t, err)
	require.EqualValues(t, 1, r.GetPartialSuccess().GetRejectedSpans())
	require.Len(t, writer.records, 2)
}

func TestOTelLaterSpanWithoutReferenceKeepsSharedThreadOpen(t *testing.T) {
	writer := newFakeOTelThreadWriter()
	svc := NewOTelTraceService(writer, newFakeOTelCorrelationRepository(), zap.NewNop())
	_, err := svc.Ingest(context.Background(), correlatedExport(1, "workflow.run_id", "run"), "owner", "company")
	require.NoError(t, err)
	req := correlatedExport(1, "", "")
	req.ResourceSpans[0].ScopeSpans[0].Spans[0].SpanId[0] = 99
	r, err := svc.Ingest(context.Background(), req, "owner", "company")
	require.NoError(t, err)
	require.Nil(t, r.PartialSuccess)
	require.Len(t, writer.starts, 1)
	require.Len(t, writer.records, 2)
	require.Empty(t, writer.completions)
	// The SDK's trace-only fallback must use the existing Engine binding too.
	traceID := fmt.Sprintf("%x", req.ResourceSpans[0].ScopeSpans[0].Spans[0].TraceId)
	response := svc.startSDKThread(context.Background(), &domain.StartThreadCmd{Refs: map[string]string{"otel_trace_id": traceID}}, "owner", "company")
	require.Equal(t, StepStatusSuccess, response.Status, response.Message)
	require.Equal(t, writer.starts[0].ThreadID, response.ThreadID)
}

func TestCorrelatedThreadIDAndScopedCorrelationKeyPerTeam(t *testing.T) {
	legacy := uuid.NewSHA1(uuid.NameSpaceOID, []byte("co-1:corr-1")).String()

	// Default team preserves legacy thread ID and correlation key format.
	require.Equal(t, legacy, correlatedThreadID("co-1", "team-default", true, "corr-1"))
	require.Equal(t, legacy, correlatedThreadID("co-1", "", false, "corr-1"))
	require.Equal(t, "corr-1", scopedCorrelationKey("team-default", true, "corr-1"))
	require.Equal(t, "corr-1", scopedCorrelationKey("", false, "corr-1"))

	// Non-default teams derive distinct thread IDs and team-prefixed correlation keys.
	idA := correlatedThreadID("co-1", "team-a", false, "corr-1")
	idB := correlatedThreadID("co-1", "team-b", false, "corr-1")
	require.NotEqual(t, legacy, idA)
	require.NotEqual(t, legacy, idB)
	require.NotEqual(t, idA, idB)
	require.Equal(t, "team:team-a:corr-1", scopedCorrelationKey("team-a", false, "corr-1"))
	require.Equal(t, "team:team-b:corr-1", scopedCorrelationKey("team-b", false, "corr-1"))
}

func TestOTelThreadKeyTeamIsolation(t *testing.T) {
	writer := newFakeOTelThreadWriter()
	repo := newFakeOTelCorrelationRepository()
	svc := NewOTelTraceService(writer, repo, zap.NewNop())

	// Same threadKey across Default, Team A, and Team B yields three isolated threads.
	for i, tc := range []struct {
		teamID    string
		isDefault bool
		owner     string
	}{
		{"team-default", true, "sa-default"},
		{"team-a", false, "sa-a"},
		{"team-b", false, "sa-b"},
	} {
		resp, err := svc.Ingest(withTeamCtx(tc.teamID, tc.isDefault), correlatedExport(byte(i+1), "threadify.thread_key", "order-99"), tc.owner, "company")
		require.NoError(t, err)
		require.Nil(t, resp.GetPartialSuccess())
	}

	require.Len(t, writer.starts, 3)
	require.Equal(t, correlatedThreadID("company", "team-default", true, threadKeyCorrelationID("order-99")), writer.starts[0].ThreadID)
	require.Equal(t, correlatedThreadID("company", "team-a", false, threadKeyCorrelationID("order-99")), writer.starts[1].ThreadID)
	require.Equal(t, correlatedThreadID("company", "team-b", false, threadKeyCorrelationID("order-99")), writer.starts[2].ThreadID)
	require.NotEqual(t, writer.starts[0].ThreadID, writer.starts[1].ThreadID)
	require.NotEqual(t, writer.starts[1].ThreadID, writer.starts[2].ThreadID)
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
	access  map[string]*domain.UserAccess // key: threadID + ":" + userID
	roles   map[string]string             // key: threadID + ":" + role -> userID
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

func TestLookupThreadForIngestionSameTeamAutoGrantAndCrossTeamInviteRequired(t *testing.T) {
	thread := &domain.Thread{
		ID:        "thread-1",
		CompanyID: "co-1",
		OwnerID:   "sa-a1",
		Status:    domain.ThreadStatusActive,
	}
	svc, accessRepo := newTeamTestThreadService(t, thread, map[string]map[string]bool{
		"thread-1": {"team-a": true},
	})

	// 1. Peer sa-a2 in Team A auto-gets participant access with role "participant".
	got, err := svc.LookupThreadForIngestion(withTeamCtx("team-a", false), "thread-1", "sa-a2", "co-1")
	require.NoError(t, err)
	require.Equal(t, "thread-1", got.ID)
	require.Len(t, accessRepo.granted, 1)
	require.Equal(t, "participant", accessRepo.granted[0].Role)
	require.Equal(t, domain.AccessLevelParticipant, accessRepo.granted[0].RuntimeRole)

	// 2. Second peer sa-a3 in Team A falls back to "participant:sa-a3" when "participant" is already claimed.
	got, err = svc.LookupThreadForIngestion(withTeamCtx("team-a", false), "thread-1", "sa-a3", "co-1")
	require.NoError(t, err)
	require.Equal(t, "thread-1", got.ID)
	require.Len(t, accessRepo.granted, 2)
	require.Equal(t, "participant:sa-a3", accessRepo.granted[1].Role)
	require.Equal(t, domain.AccessLevelParticipant, accessRepo.granted[1].RuntimeRole)

	// 3. Existing observer in Team A is NOT escalated to participant.
	accessRepo.access["thread-1:sa-obs"] = &domain.UserAccess{
		Roles:       []string{"auditor"},
		RuntimeRole: domain.AccessLevelObserver,
		Permissions: []string{"thread.read.*"},
		Status:      "active",
	}
	_, err = svc.LookupThreadForIngestion(withTeamCtx("team-a", false), "thread-1", "sa-obs", "co-1")
	require.Error(t, err)
	require.True(t, errors.Is(err, shderrors.ErrAccessDenied))
	require.False(t, errors.Is(err, ErrInviteRequired))

	// 4. Principal in Team B (not on thread_teams) gets permanent ErrInviteRequired.
	_, err = svc.LookupThreadForIngestion(withTeamCtx("team-b", false), "thread-1", "sa-b1", "co-1")
	require.Error(t, err)
	require.True(t, errors.Is(err, ErrInviteRequired))
	var permanent *permanentOTelError
	require.ErrorAs(t, err, &permanent)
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
	// Real DB error must propagate rather than failing open to Default team.
	dbErr := errors.New("connection refused")
	_, _, err := callerTeamWithQuerier(context.Background(), failingTeamsQuerier{err: dbErr}, "sa-1")
	require.ErrorIs(t, err, dbErr)

	// pgx.ErrNoRows (mapped to teams.ErrNotFound) falls back to legacy Default team.
	tid, isDef, err := callerTeamWithQuerier(context.Background(), failingTeamsQuerier{err: pgx.ErrNoRows}, "sa-1")
	require.NoError(t, err)
	require.Empty(t, tid)
	require.True(t, isDef)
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
		require.Empty(t, accessRepo.granted, "revoked principal must never be re-granted access")
	})

	t.Run("completed thread does not auto-grant peer access", func(t *testing.T) {
		thread := &domain.Thread{ID: "thread-done", CompanyID: "co-1", OwnerID: "sa-a1", Status: domain.ThreadStatusCompleted}
		svc, accessRepo := newTeamTestThreadService(t, thread, map[string]map[string]bool{
			"thread-done": {"team-a": true},
		})
		_, err := svc.LookupThreadForIngestion(withTeamCtx("team-a", false), "thread-done", "sa-a2", "co-1")
		require.Error(t, err)
		require.Contains(t, err.Error(), "Cannot add steps to completed thread")
		var permanent *permanentOTelError
		require.ErrorAs(t, err, &permanent)
		require.Empty(t, accessRepo.granted, "completed thread must not mutate thread_access")
	})

	t.Run("observer or external join does not allow teammates to auto-join or plain-join", func(t *testing.T) {
		thread := &domain.Thread{ID: "thread-ext", CompanyID: "co-1", OwnerID: "sa-a1", Status: domain.ThreadStatusActive}
		svc, accessRepo := newTeamTestThreadService(t, thread, map[string]map[string]bool{
			"thread-ext": {"team-a": true, "team-b": true},
		})
		// Team B only joined via observer/external, so it is NOT a write team.
		svc.threadHasWriteTeamFn = func(_ context.Context, threadID, teamID string) (bool, error) {
			return threadID == "thread-ext" && teamID == "team-a", nil
		}
		// Invited external principal sa-b1 already has active write access and may continue writing.
		accessRepo.access["thread-ext:sa-b1"] = &domain.UserAccess{
			Roles:       []string{"partner"},
			RuntimeRole: domain.AccessLevelExternal,
			Permissions: []string{"thread.write.*"},
			Status:      "active",
		}
		got, err := svc.LookupThreadForIngestion(withTeamCtx("team-b", false), "thread-ext", "sa-b1", "co-1")
		require.NoError(t, err)
		require.Equal(t, "thread-ext", got.ID)

		// Uninvited teammate sa-b2 in Team B cannot auto-join via LookupThreadForIngestion.
		_, err = svc.LookupThreadForIngestion(withTeamCtx("team-b", false), "thread-ext", "sa-b2", "co-1")
		require.ErrorIs(t, err, ErrInviteRequired)
		require.Empty(t, accessRepo.granted)

		// Uninvited teammate sa-b2 in Team B cannot plain-join by threadId via HandleJoinThread.
		_, err = svc.HandleJoinThread(withTeamCtx("team-b", false), &domain.JoinThreadCmd{
			Action:   ActionJoinThread,
			ThreadID: "thread-ext",
			Role:     "partner-2",
		}, "sa-b2", "co-1")
		require.ErrorIs(t, err, ErrInviteRequired)
		require.Empty(t, accessRepo.granted)
	})
}
