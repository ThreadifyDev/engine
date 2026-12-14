package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/threadify/engine/internal/config"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/pkg/job"
)

func TestAppJobStepSequence(t *testing.T) {
	if !validAppJobStep(0, "receipt", "receipt") || !validAppJobStep(1, "email", "receipt") {
		t.Fatal("expected the registered step at zero and child checkpoints starting at one")
	}
	if validAppJobStep(0, "email", "receipt") || validAppJobStep(-1, "receipt", "receipt") || validAppJobStep(1, "", "receipt") {
		t.Fatal("invalid checkpoint sequence or name was accepted")
	}
}

// memAppJobStore wraps memJobStore with full domain.AppJobStore semantics for
// deterministic tests covering fencing, disconnects, timeouts, deploy version
// mismatches, concurrency limits, and name/schema clashes.
type memAppJobStore struct {
	*memJobStore
	appRegs map[string]*domain.AppJobRegistration // company|name|service -> reg
}

func newMemAppJobStore() *memAppJobStore {
	return &memAppJobStore{
		memJobStore: newMemJobStore(),
		appRegs:     make(map[string]*domain.AppJobRegistration),
	}
}

var _ domain.AppJobStore = (*memAppJobStore)(nil)

func (s *memAppJobStore) ClaimRun(_ context.Context, runID string, lease time.Duration) (*domain.JobRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.runs[runID]
	if !ok || r.Kind == domain.JobKindApp || !runDue(r, time.Now().UTC()) {
		return nil, nil
	}
	cp := s.claimLocked(r, lease)
	cp.LeaseToken = uuid.NewString()
	r.LeaseToken = cp.LeaseToken
	return &cp, nil
}

func (s *memAppJobStore) ClaimDueRuns(_ context.Context, limit int, lease time.Duration) ([]domain.JobRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	var out []domain.JobRun
	for _, r := range s.runs {
		if len(out) >= limit {
			break
		}
		if r.Kind == domain.JobKindApp {
			continue
		}
		expired := r.Status == domain.JobRunStatusRunning && r.LeaseUntil != nil && r.LeaseUntil.Before(now)
		if runDue(r, now) || expired {
			cp := s.claimLocked(r, lease)
			cp.LeaseToken = uuid.NewString()
			r.LeaseToken = cp.LeaseToken
			out = append(out, cp)
		}
	}
	return out, nil
}

func (s *memAppJobStore) SaveRunStepFenced(ctx context.Context, leaseToken string, step domain.JobRunStep, record func(context.Context) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.runs[step.RunID]
	now := time.Now()
	if !ok || leaseToken == "" || r.LeaseToken != leaseToken || r.Status != domain.JobRunStatusRunning ||
		r.LeaseUntil == nil || !now.Before(*r.LeaseUntil) || (r.DeadlineAt != nil && !now.Before(*r.DeadlineAt)) {
		return domain.ErrJobLeaseMismatch
	}
	if err := record(ctx); err != nil {
		return err
	}
	if s.runSteps[step.RunID] == nil {
		s.runSteps[step.RunID] = make(map[int]domain.JobRunStep)
	}
	s.runSteps[step.RunID][step.Seq] = step
	return nil
}

func (s *memAppJobStore) MarkRunCompletedWithOutput(_ context.Context, runID, leaseToken, status, errMsg string, outputJSON json.RawMessage) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.runs[runID]
	if !ok {
		return false, nil
	}
	if leaseToken != "" && (r.Status != domain.JobRunStatusRunning || r.LeaseToken != leaseToken) {
		return false, nil
	}
	now := time.Now().UTC()
	r.Status = status
	r.Error = errMsg
	r.OutputJSON = append([]byte(nil), outputJSON...)
	r.CompletedAt = &now
	r.LeaseUntil = nil
	r.LeaseToken = ""
	r.NextAttemptAt = nil
	return true, nil
}

func (s *memAppJobStore) ScheduleRunRetryFenced(_ context.Context, runID, leaseToken, errMsg string, next time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.runs[runID]
	if !ok {
		return false, nil
	}
	if leaseToken != "" && (r.Status != domain.JobRunStatusRunning || r.LeaseToken != leaseToken) {
		return false, nil
	}
	r.Status = domain.JobRunStatusQueued
	r.Error = errMsg
	n := next.UTC()
	r.NextAttemptAt = &n
	r.LeaseUntil = nil
	r.LeaseToken = ""
	r.WorkerSessionID = ""
	return true, nil
}

func (s *memAppJobStore) ReleaseRunWithoutAttempt(_ context.Context, runID, leaseToken, reason string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.runs[runID]
	if !ok || r.Status != domain.JobRunStatusRunning {
		return false, nil
	}
	if leaseToken != "" && r.LeaseToken != leaseToken {
		return false, nil
	}
	r.Status = domain.JobRunStatusQueued
	if r.AttemptCount > 0 {
		r.AttemptCount--
	}
	if reason != "" {
		r.Error = reason
	}
	now := time.Now().UTC()
	r.NextAttemptAt = &now
	r.LeaseUntil = nil
	r.LeaseToken = ""
	r.WorkerSessionID = ""
	return true, nil
}

func (s *memAppJobStore) ExtendRunLease(_ context.Context, runID, leaseToken string, lease time.Duration) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.runs[runID]
	if !ok || r.Status != domain.JobRunStatusRunning || leaseToken == "" || r.LeaseToken != leaseToken {
		return false, nil
	}
	now := time.Now().UTC()
	if r.DeadlineAt != nil && !now.Before(*r.DeadlineAt) {
		return false, nil
	}
	until := now.Add(lease)
	r.LeaseUntil = &until
	return true, nil
}

func (s *memAppJobStore) VerifyRunLease(_ context.Context, runID, leaseToken string) (*domain.JobRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.runs[runID]
	if !ok || r.Status != domain.JobRunStatusRunning || leaseToken == "" || r.LeaseToken != leaseToken {
		return nil, domain.ErrJobLeaseMismatch
	}
	if r.LeaseUntil != nil && r.LeaseUntil.Before(time.Now().UTC()) {
		return nil, domain.ErrJobLeaseMismatch
	}
	cp := *r
	return &cp, nil
}

func (s *memAppJobStore) ExpireTimedOutRuns(_ context.Context, limit int) ([]domain.JobRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	var out []domain.JobRun
	for _, r := range s.runs {
		if len(out) >= limit {
			break
		}
		if (r.Status == domain.JobRunStatusQueued || r.Status == domain.JobRunStatusRunning) &&
			r.DeadlineAt != nil && !now.Before(*r.DeadlineAt) {
			r.Status = domain.JobRunStatusFailed
			if r.Error != "" {
				r.Error += " (run timed out)"
			} else {
				r.Error = "job run timed out"
			}
			r.CompletedAt = &now
			r.LeaseUntil = nil
			r.LeaseToken = ""
			r.NextAttemptAt = nil
			r.WorkerSessionID = ""
			out = append(out, *r)
		}
	}
	return out, nil
}

func (s *memAppJobStore) ReleaseSessionRuns(_ context.Context, sessionID string) ([]domain.JobRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	var out []domain.JobRun
	for _, r := range s.runs {
		if r.Kind == domain.JobKindApp && r.Status == domain.JobRunStatusRunning && r.WorkerSessionID == sessionID {
			r.Status = domain.JobRunStatusQueued
			r.NextAttemptAt = &now
			r.LeaseUntil = nil
			r.LeaseToken = ""
			r.WorkerSessionID = ""
			out = append(out, *r)
		}
	}
	return out, nil
}

func (s *memAppJobStore) UpsertAppJobRegistration(_ context.Context, reg *domain.AppJobRegistration) (*domain.AppJobRegistration, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := reg.CompanyID + "|" + reg.Name + "|" + reg.ServiceName
	now := time.Now().UTC()
	existing, ok := s.appRegs[key]
	cp := *reg
	if ok {
		cp.ID = existing.ID
		cp.FirstSeenAt = existing.FirstSeenAt
	} else {
		if cp.ID == "" {
			cp.ID = uuid.NewString()
		}
		cp.FirstSeenAt = now
	}
	cp.LastSeenAt = now
	s.appRegs[key] = &cp
	res := cp
	return &res, nil
}

func (s *memAppJobStore) ListAppJobRegistrationsByName(_ context.Context, companyID, name string) ([]domain.AppJobRegistration, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []domain.AppJobRegistration
	for _, reg := range s.appRegs {
		if reg.CompanyID == companyID && reg.Name == name {
			out = append(out, *reg)
		}
	}
	return out, nil
}

func (s *memAppJobStore) ListAppJobRegistrations(_ context.Context, companyID string, opts domain.JobListOptions) ([]domain.AppJobRegistration, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []domain.AppJobRegistration
	for _, reg := range s.appRegs {
		if reg.CompanyID != companyID {
			continue
		}
		if opts.Search != "" && !strings.Contains(strings.ToLower(reg.Name), strings.ToLower(opts.Search)) {
			continue
		}
		out = append(out, *reg)
	}
	return out, nil
}

func (s *memAppJobStore) claimAppLocked(r *domain.JobRun, workerService, sessionID, workerVersion string, lease time.Duration) domain.JobRun {
	now := time.Now().UTC()
	until := now.Add(lease)
	firstStart := r.StartedAt == nil
	if r.WorkerVersion != "" && workerVersion != "" && r.WorkerVersion != workerVersion {
		r.VersionMismatch = true
	}
	r.Status = domain.JobRunStatusRunning
	r.AttemptCount++
	if r.StartedAt == nil {
		r.StartedAt = &now
	}
	r.LeaseUntil = &until
	r.LeaseToken = uuid.NewString()
	r.NextAttemptAt = nil
	r.WorkerService = workerService
	r.WorkerSessionID = sessionID
	r.WorkerVersion = workerVersion
	var hist []domain.JobRunAttempt
	if len(r.AttemptHistoryJSON) > 0 {
		_ = json.Unmarshal(r.AttemptHistoryJSON, &hist)
	}
	hist = append(hist, domain.JobRunAttempt{
		Attempt:   r.AttemptCount,
		Service:   workerService,
		SessionID: sessionID,
		Version:   workerVersion,
		StartedAt: now,
	})
	r.AttemptHistoryJSON, _ = json.Marshal(hist)
	cp := *r
	cp.FirstStart = firstStart
	return cp
}

func (s *memAppJobStore) ClaimAppJobRun(_ context.Context, runID, workerService, sessionID, workerVersion string, lease time.Duration) (*domain.JobRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.runs[runID]
	now := time.Now().UTC()
	if !ok || r.Kind != domain.JobKindApp || !runDue(r, now) {
		return nil, nil
	}
	if r.DeadlineAt != nil && !now.Before(*r.DeadlineAt) {
		return nil, nil
	}
	cp := s.claimAppLocked(r, workerService, sessionID, workerVersion, lease)
	return &cp, nil
}

func (s *memAppJobStore) ClaimDueAppJobRuns(_ context.Context, companyID, teamID, jobName, workerService, sessionID, workerVersion string, limit int, lease time.Duration) ([]domain.JobRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	var out []domain.JobRun
	for _, r := range s.runs {
		if len(out) >= limit {
			break
		}
		if r.Kind != domain.JobKindApp || r.CompanyID != companyID || r.JobName != jobName {
			continue
		}
		if teamID != "" && r.TeamID != "" && r.TeamID != teamID {
			continue
		}
		if r.DeadlineAt != nil && !now.Before(*r.DeadlineAt) {
			continue
		}
		expired := r.Status == domain.JobRunStatusRunning && r.LeaseUntil != nil && r.LeaseUntil.Before(now)
		if runDue(r, now) || expired {
			out = append(out, s.claimAppLocked(r, workerService, sessionID, workerVersion, lease))
		}
	}
	return out, nil
}

type mockWorkerSender struct {
	mu   sync.Mutex
	msgs []map[string]any
	ch   chan map[string]any
}

func newMockWorkerSender() *mockWorkerSender {
	return &mockWorkerSender{ch: make(chan map[string]any, 32)}
}

func (m *mockWorkerSender) SendMessage(msg interface{}) error {
	raw, _ := json.Marshal(msg)
	var decoded map[string]any
	_ = json.Unmarshal(raw, &decoded)
	m.mu.Lock()
	m.msgs = append(m.msgs, decoded)
	m.mu.Unlock()
	m.ch <- decoded
	return nil
}

func (m *mockWorkerSender) waitMsg(t *testing.T) map[string]any {
	t.Helper()
	select {
	case msg := <-m.ch:
		return msg
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for worker message")
		return nil
	}
}

func (m *mockWorkerSender) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.msgs)
}

// --- Phase 1 contract gap tests ---

func TestJobContract_NonRetryableOutputRetriesAndPayloadCap(t *testing.T) {
	store := newMemAppJobStore()
	ledger := newMemJobLedger()
	ledger.threads["th-1"] = &domain.Thread{ID: "th-1", CompanyID: "co-1", OwnerID: "u-1", Status: domain.ThreadStatusActive}

	svc := NewJobService(store, ledger, nil, nil, nil, config.JobsConfig{MaxPayloadBytes: 512}, zap.NewNop())

	var outcomes []domain.JobRun
	var mu sync.Mutex
	svc.SetOutcomeHandler(func(_ context.Context, run domain.JobRun) {
		mu.Lock()
		outcomes = append(outcomes, run)
		mu.Unlock()
	})

	// 1. NonRetryableError fails immediately on attempt 1 without retrying.
	nonRetryCode := `
const { job, NonRetryableError } = require("@threadify/jobs");
module.exports = job("fail_fast", {
  retries: { attempts: 5, backoff: "1s" },
  async run(ctx) {
    throw new NonRetryableError("Out of stock for " + ctx.input.sku);
  }
});`
	status, _ := svc.SyncJob(context.Background(), "u-1", "co-1", "u-1", SyncJobRequest{Compiled: nonRetryCode, Publish: true})
	if status != 200 {
		t.Fatalf("sync fail_fast: got %d", status)
	}
	runs := svc.PrepareRuns(context.Background(), []domain.JobTriggerEvent{{
		CompanyID: "co-1", ThreadID: "th-1", JobName: "fail_fast", EventID: "ev-1",
		Input: map[string]any{"sku": "SKU-9"},
	}})
	_, _ = store.CreateRunsIfAbsentBatch(context.Background(), runs)
	claimed, _ := store.ClaimRun(context.Background(), runs[0].ID, time.Minute)
	svc.executeClaimed(context.Background(), claimed)

	got, _ := store.GetRun(context.Background(), runs[0].ID)
	if got.Status != domain.JobRunStatusFailed {
		t.Fatalf("expected failed immediately, got %s", got.Status)
	}
	if got.AttemptCount != 1 {
		t.Fatalf("expected 1 attempt, got %d", got.AttemptCount)
	}
	if !strings.Contains(got.Error, "Out of stock for SKU-9") {
		t.Fatalf("unexpected error: %s", got.Error)
	}

	// 2. Return value is stored on job_runs.output_json and exposed on outcome; ctx.run works.
	outputCode := `
const { job } = require("@threadify/jobs");
module.exports = job("return_value", {
  timeout: "2m",
  retries: { attempts: 2, backoff: "2s" },
  async run(ctx) {
    return { runId: ctx.run.id, attempt: ctx.run.attempt, version: ctx.run.version, sku: ctx.input.sku };
  }
});`
	status, _ = svc.SyncJob(context.Background(), "u-1", "co-1", "u-1", SyncJobRequest{Compiled: outputCode, Publish: true})
	if status != 200 {
		t.Fatalf("sync return_value: got %d", status)
	}
	runs = svc.PrepareRuns(context.Background(), []domain.JobTriggerEvent{{
		CompanyID: "co-1", ThreadID: "th-1", JobName: "return_value", EventID: "ev-2",
		Input: map[string]any{"sku": "SKU-1"},
	}})
	if runs[0].MaxAttempts != 2 || runs[0].RetryBackoffMs != 2000 {
		t.Fatalf("expected custom retries (2, 2000ms), got (%d, %d)", runs[0].MaxAttempts, runs[0].RetryBackoffMs)
	}
	_, _ = store.CreateRunsIfAbsentBatch(context.Background(), runs)
	claimed, _ = store.ClaimRun(context.Background(), runs[0].ID, time.Minute)
	svc.executeClaimed(context.Background(), claimed)

	got, _ = store.GetRun(context.Background(), runs[0].ID)
	if got.Status != domain.JobRunStatusCompleted {
		t.Fatalf("expected completed, got %s (%s)", got.Status, got.Error)
	}
	var outMap map[string]any
	if err := json.Unmarshal(got.OutputJSON, &outMap); err != nil {
		t.Fatalf("unmarshal output: %v", err)
	}
	if outMap["sku"] != "SKU-1" || outMap["runId"] != runs[0].ID {
		t.Fatalf("unexpected output: %+v", outMap)
	}

	// 3. Oversized result fails with a clear reference message.
	bigCode := `
const { job } = require("@threadify/jobs");
module.exports = job("too_big", {
  async run() {
    return { blob: "x".repeat(1000) };
  }
});`
	_, _ = svc.SyncJob(context.Background(), "u-1", "co-1", "u-1", SyncJobRequest{Compiled: bigCode, Publish: true})
	runs = svc.PrepareRuns(context.Background(), []domain.JobTriggerEvent{{
		CompanyID: "co-1", ThreadID: "th-1", JobName: "too_big", EventID: "ev-3",
	}})
	_, _ = store.CreateRunsIfAbsentBatch(context.Background(), runs)
	claimed, _ = store.ClaimRun(context.Background(), runs[0].ID, time.Minute)
	svc.executeClaimed(context.Background(), claimed)

	got, _ = store.GetRun(context.Background(), runs[0].ID)
	if got.Status != domain.JobRunStatusFailed || !strings.Contains(got.Error, "reference") {
		t.Fatalf("expected oversized failure mentioning reference, got status=%s err=%q", got.Status, got.Error)
	}
}

// --- Phase 2–4 App Jobs critical scenario tests ---

func TestAppJobs_DisconnectResumeAndSkipFinishedSteps(t *testing.T) {
	store := newMemAppJobStore()
	ledger := newMemJobLedger()
	ledger.threads["th-1"] = &domain.Thread{ID: "th-1", CompanyID: "co-1", OwnerID: "u-1", Status: domain.ThreadStatusActive}

	svc := NewJobService(store, ledger, nil, nil, nil, config.JobsConfig{}, zap.NewNop())

	w1 := newMockWorkerSender()
	_, err := svc.RegisterAppJobs(context.Background(), "sess-1", "co-1", "team-1", "order-service", 2, []AppJobSpec{
		{Name: "fulfill_paid_order", Version: "1", TimeoutMs: 60000},
	}, w1)
	if err != nil {
		t.Fatalf("register w1: %v", err)
	}

	runs := svc.PrepareRuns(context.Background(), []domain.JobTriggerEvent{{
		CompanyID: "co-1", TeamID: "team-1", ThreadID: "th-1", JobName: "fulfill_paid_order", EventID: "ev-1",
		Input: map[string]any{"orderId": "ord-1"},
	}})
	if len(runs) != 1 || runs[0].Kind != domain.JobKindApp {
		t.Fatalf("expected 1 app job run, got %+v", runs)
	}
	svc.EnqueueRuns(context.Background(), runs)

	msg1 := w1.waitMsg(t)
	runID := msg1["runId"].(string)
	token1 := msg1["leaseToken"].(string)

	// Worker 1 completes step 1 and then crashes/disconnects before step 2.
	if err := svc.HandleAppJobStepSave(context.Background(), "co-1", "team-1", runID, token1, AppJobStepSaveInput{
		Seq:      1,
		StepName: "inventory_reserved",
		Result:   json.RawMessage(`{"reservationId":"res-1"}`),
		Context:  map[string]any{"reservationId": "res-1"},
	}); err != nil {
		t.Fatalf("step 1 save: %v", err)
	}

	// Worker 2 connects with version "2" (simulating a deploy mid-run).
	w2 := newMockWorkerSender()
	_, err = svc.RegisterAppJobs(context.Background(), "sess-2", "co-1", "team-1", "order-service", 2, []AppJobSpec{
		{Name: "fulfill_paid_order", Version: "2", TimeoutMs: 60000},
	}, w2)
	if err != nil {
		t.Fatalf("register w2: %v", err)
	}

	// Worker 1 disconnects -> run released immediately and dispatched to Worker 2.
	svc.HandleAppWorkerDisconnect(context.Background(), "sess-1")
	msg2 := w2.waitMsg(t)
	token2 := msg2["leaseToken"].(string)
	if token2 == token1 {
		t.Fatalf("expected fresh lease token on attempt 2")
	}

	// Worker 2 loads step 1 -> checkpoint hit, step 1 does NOT re-run!
	hit, res, err := svc.HandleAppJobStepLoad(context.Background(), "co-1", "team-1", runID, token2, 1, "inventory_reserved")
	if err != nil || !hit {
		t.Fatalf("expected step 1 checkpoint hit, got hit=%v err=%v", hit, err)
	}
	if !strings.Contains(string(res), "res-1") {
		t.Fatalf("unexpected replayed step 1 result: %s", string(res))
	}

	// Stalled Worker 1 tries to save step 2 or complete with stale token1 -> rejected!
	if err := svc.HandleAppJobStepSave(context.Background(), "co-1", "team-1", runID, token1, AppJobStepSaveInput{
		Seq: 2, StepName: "shipment_dispatched", Result: json.RawMessage(`{"trk":"stale"}`),
	}); !errors.Is(err, domain.ErrJobLeaseMismatch) {
		t.Fatalf("expected ErrJobLeaseMismatch for stale step save, got %v", err)
	}
	if err := svc.HandleAppJobComplete(context.Background(), "co-1", "team-1", "sess-1", runID, token1, json.RawMessage(`{"trk":"stale"}`)); !errors.Is(err, domain.ErrJobLeaseMismatch) {
		t.Fatalf("expected ErrJobLeaseMismatch for stale complete, got %v", err)
	}

	// Worker 2 finishes step 2 and completes the run.
	if err := svc.HandleAppJobStepSave(context.Background(), "co-1", "team-1", runID, token2, AppJobStepSaveInput{
		Seq:      2,
		StepName: "shipment_dispatched",
		Result:   json.RawMessage(`{"trackingNumber":"TRK-99"}`),
		Context:  map[string]any{"trackingNumber": "TRK-99"},
	}); err != nil {
		t.Fatalf("step 2 save: %v", err)
	}
	if err := svc.HandleAppJobComplete(context.Background(), "co-1", "team-1", "sess-2", runID, token2, json.RawMessage(`{"trackingNumber":"TRK-99"}`)); err != nil {
		t.Fatalf("complete run: %v", err)
	}

	finalRun, _ := store.GetRun(context.Background(), runID)
	if finalRun.Status != domain.JobRunStatusCompleted {
		t.Fatalf("expected completed, got %s", finalRun.Status)
	}
	if !finalRun.VersionMismatch {
		t.Fatalf("expected VersionMismatch=true after deploy from v1 to v2")
	}
	var hist []domain.JobRunAttempt
	_ = json.Unmarshal(finalRun.AttemptHistoryJSON, &hist)
	if len(hist) != 2 || hist[0].Version != "1" || hist[1].Version != "2" {
		t.Fatalf("expected 2 attempts with versions 1 and 2, got %+v", hist)
	}
}

func TestAppJobs_NoWorkerOnlineTimeoutFiresFailedEvent(t *testing.T) {
	store := newMemAppJobStore()
	ledger := newMemJobLedger()
	ledger.threads["th-1"] = &domain.Thread{ID: "th-1", CompanyID: "co-1", OwnerID: "u-1", Status: domain.ThreadStatusActive}

	svc := NewJobService(store, ledger, nil, nil, nil, config.JobsConfig{}, zap.NewNop())
	var failedOutcome *domain.JobRun
	svc.SetOutcomeHandler(func(_ context.Context, run domain.JobRun) {
		cp := run
		failedOutcome = &cp
	})

	// Register once, then disconnect so no worker is online.
	w := newMockWorkerSender()
	_, err := svc.RegisterAppJobs(context.Background(), "sess-1", "co-1", "team-1", "order-service", 2, []AppJobSpec{
		{Name: "slow_app_job", Version: "1", TimeoutMs: 50},
	}, w)
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	svc.HandleAppWorkerDisconnect(context.Background(), "sess-1")

	runs := svc.PrepareRuns(context.Background(), []domain.JobTriggerEvent{{
		CompanyID: "co-1", TeamID: "team-1", ThreadID: "th-1", JobName: "slow_app_job", EventID: "ev-timeout",
	}})
	svc.EnqueueRuns(context.Background(), runs)

	time.Sleep(80 * time.Millisecond)
	svc.SweepOnce(context.Background())

	got, _ := store.GetRun(context.Background(), runs[0].ID)
	if got.Status != domain.JobRunStatusFailed {
		t.Fatalf("expected failed on timeout, got %s", got.Status)
	}
	if failedOutcome == nil || failedOutcome.Status != domain.JobRunStatusFailed {
		t.Fatalf("expected $job.failed outcome callback, got %+v", failedOutcome)
	}
}

func TestAppJobs_NameClashesAndConcurrencyLimits(t *testing.T) {
	store := newMemAppJobStore()
	ledger := newMemJobLedger()
	ledger.threads["th-1"] = &domain.Thread{ID: "th-1", CompanyID: "co-1", OwnerID: "u-1", Status: domain.ThreadStatusActive}

	svc := NewJobService(store, ledger, nil, nil, nil, config.JobsConfig{}, zap.NewNop())

	// 1. Hosted job already exists -> app job with same name refused.
	hostedCode := `const { job } = require("@threadify/jobs"); module.exports = job("shared_name", { async run() {} });`
	_, _ = svc.SyncJob(context.Background(), "u-1", "co-1", "u-1", SyncJobRequest{Compiled: hostedCode, Publish: true})
	_, err := svc.RegisterAppJobs(context.Background(), "s1", "co-1", "team-1", "svc-a", 2, []AppJobSpec{
		{Name: "shared_name", Version: "1"},
	}, newMockWorkerSender())
	if !errors.Is(err, domain.ErrAppJobNameConflict) {
		t.Fatalf("expected ErrAppJobNameConflict against hosted job, got %v", err)
	}

	// 2. App job registered by svc-a -> svc-b with different schema refused, same schema allowed.
	w1 := newMockWorkerSender()
	_, err = svc.RegisterAppJobs(context.Background(), "s-a", "co-1", "team-1", "svc-a", 1, []AppJobSpec{
		{Name: "reserve_stock", Version: "1", InputSchema: json.RawMessage(`{"type":"object","properties":{"sku":{"type":"string"}}}`)},
	}, w1)
	if err != nil {
		t.Fatalf("register svc-a: %v", err)
	}
	_, err = svc.RegisterAppJobs(context.Background(), "s-b-bad", "co-1", "team-1", "svc-b", 1, []AppJobSpec{
		{Name: "reserve_stock", Version: "1", InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"number"}}}`)},
	}, newMockWorkerSender())
	if !errors.Is(err, domain.ErrAppJobNameConflict) {
		t.Fatalf("expected ErrAppJobNameConflict for mismatched schema, got %v", err)
	}

	// Second instance of same service with concurrency=1 -> total cluster capacity is 2.
	w2 := newMockWorkerSender()
	_, err = svc.RegisterAppJobs(context.Background(), "s-a-2", "co-1", "team-1", "svc-a", 1, []AppJobSpec{
		{Name: "reserve_stock", Version: "1", InputSchema: json.RawMessage(`{"type":"object","properties":{"sku":{"type":"string"}}}`)},
	}, w2)
	if err != nil {
		t.Fatalf("register second instance: %v", err)
	}

	// Enqueue 3 runs: only 2 should be dispatched (1 per instance); 3rd stays queued.
	for i := 0; i < 3; i++ {
		runs := svc.PrepareRuns(context.Background(), []domain.JobTriggerEvent{{
			CompanyID: "co-1", TeamID: "team-1", ThreadID: "th-1", JobName: "reserve_stock", EventID: uuid.NewString(),
		}})
		svc.EnqueueRuns(context.Background(), runs)
	}
	m1 := w1.waitMsg(t)
	_ = w2.waitMsg(t)
	time.Sleep(50 * time.Millisecond)
	if w1.count() != 1 || w2.count() != 1 {
		t.Fatalf("expected 1 run per instance respecting concurrency=1, got w1=%d w2=%d", w1.count(), w2.count())
	}

	// Graceful release on w1 gives attempt back without burning it and re-dispatches cleanly.
	runID1 := m1["runId"].(string)
	token1 := m1["leaseToken"].(string)
	if err := svc.HandleAppJobRelease(context.Background(), "co-1", "team-1", "s-a", runID1, token1, "shutting down"); err != nil {
		t.Fatalf("release run: %v", err)
	}
	// After release, w1 has capacity again so a queued run is picked up.
	_ = w1.waitMsg(t)
	r1, _ := store.GetRun(context.Background(), runID1)
	if r1.AttemptCount > 1 {
		t.Fatalf("expected release not to burn an extra attempt, got attemptCount=%d", r1.AttemptCount)
	}
}

func TestAppJobs_HeartbeatExtendsLeaseAndRejectsWrongTeam(t *testing.T) {
	store := newMemAppJobStore()
	ledger := newMemJobLedger()
	ledger.threads["th-1"] = &domain.Thread{ID: "th-1", CompanyID: "co-1", OwnerID: "u-1", Status: domain.ThreadStatusActive}

	svc := NewJobService(store, ledger, nil, nil, nil, config.JobsConfig{}, zap.NewNop())
	w := newMockWorkerSender()
	_, err := svc.RegisterAppJobs(context.Background(), "s1", "co-1", "team-1", "svc-a", 2, []AppJobSpec{
		{Name: "hb_job", Version: "1"},
	}, w)
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	runs := svc.PrepareRuns(context.Background(), []domain.JobTriggerEvent{{
		CompanyID: "co-1", TeamID: "team-1", ThreadID: "th-1", JobName: "hb_job", EventID: "ev-hb",
	}})
	svc.EnqueueRuns(context.Background(), runs)
	msg := w.waitMsg(t)
	runID := msg["runId"].(string)
	token := msg["leaseToken"].(string)

	// Valid heartbeat succeeds.
	if err := svc.HandleAppJobHeartbeat(context.Background(), "co-1", "team-1", runID, token); err != nil {
		t.Fatalf("heartbeat failed: %v", err)
	}
	// Wrong team rejected.
	if err := svc.HandleAppJobHeartbeat(context.Background(), "co-1", "team-2", runID, token); err == nil {
		t.Fatalf("expected error for wrong team")
	}
	// Invalid lease token rejected.
	if err := svc.HandleAppJobHeartbeat(context.Background(), "co-1", "team-1", runID, uuid.NewString()); !errors.Is(err, domain.ErrJobLeaseMismatch) {
		t.Fatalf("expected ErrJobLeaseMismatch, got %v", err)
	}
	_ = job.DefaultMaxPayloadBytes // ensure package link
}

type takeoverCheckpointStore struct {
	*memAppJobStore
	beforeSave func()
}

func (s *takeoverCheckpointStore) SaveRunStepFenced(ctx context.Context, token string, step domain.JobRunStep, record func(context.Context) error) error {
	s.beforeSave()
	return s.memAppJobStore.SaveRunStepFenced(ctx, token, step, record)
}

func TestJobCheckpointFencesTakeoverAfterAccessCheck(t *testing.T) {
	for _, kind := range []string{domain.JobKindApp, domain.JobKindHosted} {
		t.Run(kind, func(t *testing.T) {
			ctx := context.Background()
			store := &takeoverCheckpointStore{memAppJobStore: newMemAppJobStore()}
			ledger := newMemJobLedger()
			ledger.threads["th-1"] = &domain.Thread{ID: "th-1", CompanyID: "co-1", OwnerID: "u-1", Status: domain.ThreadStatusActive}
			until := time.Now().Add(time.Minute)
			target := "th-1"
			run := domain.JobRun{
				ID: "run-1", CompanyID: "co-1", TeamID: "team-1", Kind: kind,
				JobName: "fulfill", TriggerThreadID: target, TargetThreadID: &target,
				Status: domain.JobRunStatusRunning, LeaseToken: "old", LeaseUntil: &until,
			}
			storedRun := run
			store.runs[run.ID] = &storedRun
			// The access check succeeds; takeover happens just before persistence.
			store.beforeSave = func() {
				store.mu.Lock()
				defer store.mu.Unlock()
				store.runs[run.ID].LeaseToken = "new"
				store.runSteps[run.ID] = map[int]domain.JobRunStep{1: {
					RunID: run.ID, Seq: 1, Status: domain.JobStepStatusCompleted,
					OutputJSON: json.RawMessage(`{"worker":"new"}`),
				}}
			}
			svc := NewJobService(store, ledger, nil, nil, nil, config.JobsConfig{}, zap.NewNop())
			var err error
			if kind == domain.JobKindApp {
				err = svc.HandleAppJobStepSave(ctx, "co-1", "team-1", run.ID, "old", AppJobStepSaveInput{
					Seq: 1, StepName: "reserve", Result: json.RawMessage(`{"worker":"old"}`),
				})
			} else {
				err = svc.saveCheckpointAndRecord(ctx, run.JobName, &run, job.JobTriggerContext{}, target, "u-1", job.StepRecord{
					Seq: 1, StepName: "reserve", Result: json.RawMessage(`{"worker":"old"}`),
				})
			}
			if !errors.Is(err, domain.ErrJobLeaseMismatch) {
				t.Fatalf("expected lease mismatch after takeover, got %v", err)
			}
			if len(ledger.entries[target]) != 0 {
				t.Fatal("stale worker wrote to the ledger")
			}
			step, err := store.GetRunStep(ctx, run.ID, 1)
			if err != nil || step == nil || string(step.OutputJSON) != `{"worker":"new"}` {
				t.Fatalf("stale worker changed checkpoint: %+v, %v", step, err)
			}
		})
	}
}
