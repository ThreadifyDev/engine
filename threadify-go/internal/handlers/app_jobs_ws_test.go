package handlers

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/threadify/engine/internal/config"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/dto"
	"github.com/threadify/engine/internal/service"
	"github.com/threadify/engine/pkg/rulebook"
)

type wsTestConn struct {
	mu   sync.Mutex
	sent []map[string]any
	ch   chan map[string]any
}

func newWSTestConn() *wsTestConn {
	return &wsTestConn{ch: make(chan map[string]any, 16)}
}

func (c *wsTestConn) WriteJSON(v interface{}) error {
	raw, _ := json.Marshal(v)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	c.mu.Lock()
	c.sent = append(c.sent, m)
	c.mu.Unlock()
	c.ch <- m
	return nil
}

func (c *wsTestConn) ReadMessage() (int, []byte, error) { return 0, nil, nil }
func (c *wsTestConn) Close() error                      { return nil }

type wsAppJobStore struct {
	*stubJobStore
	mu    sync.Mutex
	regs  map[string]*domain.AppJobRegistration
	runs  map[string]*domain.JobRun
	steps map[string]map[int]domain.JobRunStep
}

func newWSAppJobStore() *wsAppJobStore {
	return &wsAppJobStore{
		stubJobStore: newStubJobStore(),
		regs:         make(map[string]*domain.AppJobRegistration),
		runs:         make(map[string]*domain.JobRun),
		steps:        make(map[string]map[int]domain.JobRunStep),
	}
}

var _ domain.AppJobStore = (*wsAppJobStore)(nil)

func (s *wsAppJobStore) CreateRunsIfAbsentBatch(_ context.Context, runs []domain.JobRun) (map[string]bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res := make(map[string]bool, len(runs))
	for _, r := range runs {
		cp := r
		s.runs[r.ID] = &cp
		res[r.ID] = true
	}
	return res, nil
}

func (s *wsAppJobStore) GetRun(_ context.Context, runID string) (*domain.JobRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.runs[runID]
	if !ok {
		return nil, domain.ErrJobRunNotFound
	}
	cp := *r
	return &cp, nil
}

func (s *wsAppJobStore) GetRunStep(_ context.Context, runID string, seq int) (*domain.JobRunStep, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m, ok := s.steps[runID]; ok {
		if st, ok := m[seq]; ok {
			cp := st
			return &cp, nil
		}
	}
	return nil, nil
}

func (s *wsAppJobStore) UpsertRunStep(_ context.Context, step domain.JobRunStep) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.steps[step.RunID] == nil {
		s.steps[step.RunID] = make(map[int]domain.JobRunStep)
	}
	s.steps[step.RunID][step.Seq] = step
	return nil
}

func (s *wsAppJobStore) SaveRunStepFenced(ctx context.Context, leaseToken string, step domain.JobRunStep, record func(context.Context) error) error {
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
	if s.steps[step.RunID] == nil {
		s.steps[step.RunID] = make(map[int]domain.JobRunStep)
	}
	s.steps[step.RunID][step.Seq] = step
	return nil
}

func (s *wsAppJobStore) MarkRunCompletedWithOutput(_ context.Context, runID, leaseToken, status, errMsg string, outputJSON json.RawMessage) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.runs[runID]
	if !ok || (leaseToken != "" && (r.Status != domain.JobRunStatusRunning || r.LeaseToken != leaseToken)) {
		return false, nil
	}
	r.Status = status
	r.Error = errMsg
	r.OutputJSON = append([]byte(nil), outputJSON...)
	r.LeaseToken = ""
	return true, nil
}

func (s *wsAppJobStore) ScheduleRunRetryFenced(_ context.Context, runID, leaseToken, errMsg string, next time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.runs[runID]
	if !ok || (leaseToken != "" && r.LeaseToken != leaseToken) {
		return false, nil
	}
	r.Status = domain.JobRunStatusQueued
	r.Error = errMsg
	r.NextAttemptAt = &next
	r.LeaseToken = ""
	return true, nil
}

func (s *wsAppJobStore) ReleaseRunWithoutAttempt(_ context.Context, runID, leaseToken, reason string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.runs[runID]
	if !ok || (leaseToken != "" && r.LeaseToken != leaseToken) {
		return false, nil
	}
	r.Status = domain.JobRunStatusQueued
	if r.AttemptCount > 0 {
		r.AttemptCount--
	}
	r.LeaseToken = ""
	return true, nil
}

func (s *wsAppJobStore) ExtendRunLease(_ context.Context, runID, leaseToken string, lease time.Duration) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.runs[runID]
	if !ok || r.Status != domain.JobRunStatusRunning || r.LeaseToken != leaseToken {
		return false, nil
	}
	until := time.Now().UTC().Add(lease)
	r.LeaseUntil = &until
	return true, nil
}

func (s *wsAppJobStore) VerifyRunLease(_ context.Context, runID, leaseToken string) (*domain.JobRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.runs[runID]
	if !ok || r.Status != domain.JobRunStatusRunning || r.LeaseToken != leaseToken {
		return nil, domain.ErrJobLeaseMismatch
	}
	cp := *r
	return &cp, nil
}

func (s *wsAppJobStore) ExpireTimedOutRuns(_ context.Context, _ int) ([]domain.JobRun, error) {
	return nil, nil
}

func (s *wsAppJobStore) ReleaseSessionRuns(_ context.Context, sessionID string) ([]domain.JobRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []domain.JobRun
	for _, r := range s.runs {
		if r.WorkerSessionID == sessionID && r.Status == domain.JobRunStatusRunning {
			r.Status = domain.JobRunStatusQueued
			r.LeaseToken = ""
			r.WorkerSessionID = ""
			out = append(out, *r)
		}
	}
	return out, nil
}

func (s *wsAppJobStore) UpsertAppJobRegistration(_ context.Context, reg *domain.AppJobRegistration) (*domain.AppJobRegistration, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := *reg
	cp.ID = uuid.NewString()
	cp.FirstSeenAt = time.Now().UTC()
	cp.LastSeenAt = cp.FirstSeenAt
	s.regs[reg.CompanyID+"|"+reg.Name+"|"+reg.ServiceName] = &cp
	return &cp, nil
}

func (s *wsAppJobStore) ListAppJobRegistrationsByName(_ context.Context, companyID, name string) ([]domain.AppJobRegistration, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []domain.AppJobRegistration
	for _, reg := range s.regs {
		if reg.CompanyID == companyID && reg.Name == name {
			out = append(out, *reg)
		}
	}
	return out, nil
}

func (s *wsAppJobStore) ListAppJobRegistrations(_ context.Context, companyID string, _ domain.JobListOptions) ([]domain.AppJobRegistration, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []domain.AppJobRegistration
	for _, reg := range s.regs {
		if reg.CompanyID == companyID {
			out = append(out, *reg)
		}
	}
	return out, nil
}

func (s *wsAppJobStore) ClaimAppJobRun(_ context.Context, runID, workerService, sessionID, workerVersion string, lease time.Duration) (*domain.JobRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.runs[runID]
	if !ok || r.Status != domain.JobRunStatusQueued {
		return nil, nil
	}
	r.Status = domain.JobRunStatusRunning
	r.AttemptCount++
	r.LeaseToken = uuid.NewString()
	until := time.Now().UTC().Add(lease)
	r.LeaseUntil = &until
	r.WorkerService = workerService
	r.WorkerSessionID = sessionID
	r.WorkerVersion = workerVersion
	cp := *r
	return &cp, nil
}

func (s *wsAppJobStore) ClaimDueAppJobRuns(_ context.Context, companyID, _, jobName, workerService, sessionID, workerVersion string, limit int, lease time.Duration) ([]domain.JobRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []domain.JobRun
	for _, r := range s.runs {
		if len(out) >= limit {
			break
		}
		if r.CompanyID == companyID && r.JobName == jobName && r.Status == domain.JobRunStatusQueued {
			r.Status = domain.JobRunStatusRunning
			r.AttemptCount++
			r.LeaseToken = uuid.NewString()
			until := time.Now().UTC().Add(lease)
			r.LeaseUntil = &until
			r.WorkerService = workerService
			r.WorkerSessionID = sessionID
			r.WorkerVersion = workerVersion
			out = append(out, *r)
		}
	}
	return out, nil
}

type wsJobLedger struct {
	thread *domain.Thread
}

func (l *wsJobLedger) GetThread(_ context.Context, _ string) (*domain.Thread, error) {
	return l.thread, nil
}
func (l *wsJobLedger) ListThreadSteps(_ context.Context, _ string) ([]rulebook.Step, error) {
	return nil, nil
}
func (l *wsJobLedger) ThreadTeamIDs(_ context.Context, _ string) ([]string, error) { return nil, nil }
func (l *wsJobLedger) CreateLinkedChildThread(_ context.Context, _ *domain.Thread, _, _ string) (string, error) {
	return "child-1", nil
}
func (l *wsJobLedger) RecordJobStep(_ context.Context, _, _, _, _, _, _ string, _, _ map[string]string, _ map[string]any, _ time.Time) (string, error) {
	return "step-1", nil
}
func (l *wsJobLedger) LoadJobStepFromLedger(_ context.Context, _, _, _ string) (bool, json.RawMessage, bool, error) {
	return false, nil, false, nil
}

type wsNoopPlanService struct{}

func (wsNoopPlanService) CheckCompany(context.Context, string) error { return nil }

func TestWebSocketAppJobsProtocolEndToEnd(t *testing.T) {
	store := newWSAppJobStore()
	ledger := &wsJobLedger{thread: &domain.Thread{ID: "th-1", CompanyID: "co-1", OwnerID: "u-1", Status: domain.ThreadStatusActive}}
	jobSvc := service.NewJobService(store, ledger, nil, nil, nil, config.JobsConfig{}, zap.NewNop())

	h := NewWebSocketHandler(nil, nil, nil, nil, nil, wsNoopPlanService{}, &config.WebSocketConfig{}, zap.NewNop())
	h.SetJobService(jobSvc)

	conn := newWSTestConn()
	sess := &WSSession{
		conn:        conn,
		sessionID:   "ws-sess-1",
		ownerID:     "u-1",
		companyID:   "co-1",
		teamID:      "team-1",
		serviceName: "order-service",
		ctx:         context.Background(),
	}

	// Browser sessions must be rejected from registering app jobs.
	browserSess := &WSSession{conn: conn, sessionID: "b1", ownerID: "u-1", companyID: "co-1", browserToken: "tok", ctx: context.Background()}
	browserResp, ok := h.handleMessage(ActionRegisterJobs, nil, []byte(`{"action":"register_jobs","jobs":[{"name":"x"}]}`), browserSess).(dto.ErrorResponse)
	if !ok || browserResp.Status != StatusError {
		t.Fatalf("expected dto.ErrorResponse for browser session, got %#v", browserResp)
	}

	// Register app job over WS protocol.
	regPayload := []byte(`{"action":"register_jobs","concurrency":4,"jobs":[{"name":"fulfill_paid_order","version":"3","timeoutMs":60000}]}`)
	regResp := h.handleMessage(ActionRegisterJobs, nil, regPayload, sess).(map[string]interface{})
	if regResp["status"] != StatusSuccess {
		t.Fatalf("register_jobs failed: %+v", regResp)
	}

	// Trigger run -> delivered via job_run over WS connection.
	runs := jobSvc.PrepareRuns(context.Background(), []domain.JobTriggerEvent{{
		CompanyID: "co-1", TeamID: "team-1", ThreadID: "th-1", JobName: "fulfill_paid_order", EventID: "ev-ws-1",
		Input: map[string]any{"orderId": "ORD-9"},
	}})
	jobSvc.EnqueueRuns(context.Background(), runs)

	var pushed map[string]any
	select {
	case pushed = <-conn.ch:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for job_run push")
	}
	if pushed["action"] != "job_run" {
		t.Fatalf("expected job_run, got %+v", pushed)
	}
	runID := pushed["runId"].(string)
	leaseToken := pushed["leaseToken"].(string)

	// Heartbeat
	hbBytes, _ := json.Marshal(map[string]any{"action": ActionJobHeartbeat, "runId": runID, "leaseToken": leaseToken})
	hbResp := h.handleMessage(ActionJobHeartbeat, nil, hbBytes, sess).(map[string]interface{})
	if hbResp["status"] != StatusSuccess {
		t.Fatalf("heartbeat failed: %+v", hbResp)
	}

	// Step load (miss) -> Step save -> Step load (hit)
	loadBytes, _ := json.Marshal(map[string]any{"action": ActionJobStepLoad, "runId": runID, "leaseToken": leaseToken, "seq": 1, "stepName": "reserve"})
	loadResp := h.handleMessage(ActionJobStepLoad, nil, loadBytes, sess).(map[string]interface{})
	if loadResp["status"] != StatusSuccess || loadResp["hit"] != false {
		t.Fatalf("expected miss on first load: %+v", loadResp)
	}

	saveBytes, _ := json.Marshal(map[string]any{
		"action": ActionJobStepSave, "runId": runID, "leaseToken": leaseToken,
		"seq": 1, "stepName": "reserve", "result": map[string]any{"ok": true}, "context": map[string]any{"ok": true},
	})
	saveResp := h.handleMessage(ActionJobStepSave, nil, saveBytes, sess).(map[string]interface{})
	if saveResp["status"] != StatusSuccess {
		t.Fatalf("step save failed: %+v", saveResp)
	}

	loadResp2 := h.handleMessage(ActionJobStepLoad, nil, loadBytes, sess).(map[string]interface{})
	if loadResp2["status"] != StatusSuccess || loadResp2["hit"] != true {
		t.Fatalf("expected hit on second load: %+v", loadResp2)
	}

	// Complete run with output
	compBytes, _ := json.Marshal(map[string]any{"action": ActionJobComplete, "runId": runID, "leaseToken": leaseToken, "result": map[string]any{"tracking": "TRK-1"}})
	compResp := h.handleMessage(ActionJobComplete, nil, compBytes, sess).(map[string]interface{})
	if compResp["status"] != StatusSuccess {
		t.Fatalf("job_complete failed: %+v", compResp)
	}

	// Stale token after completion returns code=lease_lost.
	staleResp := h.handleMessage(ActionJobHeartbeat, nil, hbBytes, sess).(map[string]interface{})
	if staleResp["status"] != StatusError || staleResp["code"] != "lease_lost" {
		t.Fatalf("expected lease_lost after completion, got %+v", staleResp)
	}
}
