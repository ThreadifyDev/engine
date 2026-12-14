package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"go.uber.org/zap"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/pkg/job"
)

const (
	appJobWakeSubject         = "threadify.jobs.wake"
	appJobHeartbeatIntervalMs = 20000
)

// AppWorkerSender sends a server-initiated JSON frame over a worker's WebSocket session.
type AppWorkerSender interface {
	SendMessage(message interface{}) error
}

// AppJobSpec describes one app job registered by an SDK worker on connect.
type AppJobSpec struct {
	Name           string          `json:"name"`
	Description    string          `json:"description,omitempty"`
	Version        string          `json:"version,omitempty"`
	InputSchema    json.RawMessage `json:"inputSchema,omitempty"`
	TimeoutMs      int             `json:"timeoutMs,omitempty"`
	RetryAttempts  int             `json:"retryAttempts,omitempty"`
	RetryBackoffMs int             `json:"retryBackoffMs,omitempty"`
}

// AppJobStepSaveInput carries a completed ctx.step(...) payload from an app job worker.
type AppJobStepSaveInput struct {
	Seq              int               `json:"seq"`
	StepName         string            `json:"stepName"`
	Result           json.RawMessage   `json:"result"`
	Context          map[string]any    `json:"context"`
	Refs             map[string]string `json:"refs,omitempty"`
	PrivateKeys      []string          `json:"privateKeys,omitempty"`
	WrappedResult    bool              `json:"wrappedResult,omitempty"`
	HasCustomContext bool              `json:"hasCustomContext,omitempty"`
}

type appWorkerSession struct {
	SessionID   string
	CompanyID   string
	TeamID      string
	ServiceName string
	Concurrency int
	Sender      AppWorkerSender
	Jobs        map[string]AppJobSpec
	InFlight    map[string]string // runID -> jobName
	Pending     int               // reserved slots awaiting DB claim
}

func (w *appWorkerSession) freeSlots() int {
	used := len(w.InFlight) + w.Pending
	if used >= w.Concurrency {
		return 0
	}
	return w.Concurrency - used
}

// AppJobRegistry tracks in-memory WebSocket presence and concurrency slots for
// app job workers connected to this engine replica.
type AppJobRegistry struct {
	mu       sync.Mutex
	sessions map[string]*appWorkerSession // sessionID -> session
}

func NewAppJobRegistry() *AppJobRegistry {
	return &AppJobRegistry{
		sessions: make(map[string]*appWorkerSession),
	}
}

func (r *AppJobRegistry) Register(sess *appWorkerSession) {
	if r == nil || sess == nil || sess.SessionID == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if sess.Concurrency <= 0 {
		sess.Concurrency = 10
	}
	if sess.InFlight == nil {
		sess.InFlight = make(map[string]string)
	}
	// Preserve existing in-flight tracking if the same session re-registers.
	if prev, ok := r.sessions[sess.SessionID]; ok {
		sess.InFlight = prev.InFlight
		sess.Pending = prev.Pending
	}
	r.sessions[sess.SessionID] = sess
}

func (r *AppJobRegistry) Unregister(sessionID string) *appWorkerSession {
	if r == nil || sessionID == "" {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	sess := r.sessions[sessionID]
	delete(r.sessions, sessionID)
	return sess
}

func (r *AppJobRegistry) OnlineWorkers(companyID, jobName string) int {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	count := 0
	for _, sess := range r.sessions {
		if sess.CompanyID != companyID {
			continue
		}
		if _, ok := sess.Jobs[jobName]; ok {
			count++
		}
	}
	return count
}

// ReserveLeastLoaded picks the connected session for (companyID, teamID, jobName)
// with the most spare capacity and reserves 1 pending slot.
func (r *AppJobRegistry) ReserveLeastLoaded(companyID, teamID, jobName string) (*appWorkerSession, AppJobSpec, bool) {
	if r == nil {
		return nil, AppJobSpec{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var best *appWorkerSession
	var bestSpec AppJobSpec
	bestFree := 0
	for _, sess := range r.sessions {
		if sess.CompanyID != companyID {
			continue
		}
		if teamID != "" && sess.TeamID != "" && sess.TeamID != teamID {
			continue
		}
		spec, ok := sess.Jobs[jobName]
		if !ok {
			continue
		}
		free := sess.freeSlots()
		if free > bestFree {
			best = sess
			bestSpec = spec
			bestFree = free
		}
	}
	if best == nil {
		return nil, AppJobSpec{}, false
	}
	best.Pending++
	return best, bestSpec, true
}

func (r *AppJobRegistry) ConfirmSlot(sessionID, runID, jobName string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	sess, ok := r.sessions[sessionID]
	if !ok {
		return
	}
	if sess.Pending > 0 {
		sess.Pending--
	}
	sess.InFlight[runID] = jobName
}

func (r *AppJobRegistry) CancelPending(sessionID string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if sess, ok := r.sessions[sessionID]; ok && sess.Pending > 0 {
		sess.Pending--
	}
}

func (r *AppJobRegistry) ReleaseSlot(sessionID, runID string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if sess, ok := r.sessions[sessionID]; ok {
		delete(sess.InFlight, runID)
	}
}

type localAppJobTarget struct {
	CompanyID string
	TeamID    string
	JobName   string
}

func (r *AppJobRegistry) UniqueTargetsWithCapacity() []localAppJobTarget {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	seen := make(map[localAppJobTarget]struct{})
	var out []localAppJobTarget
	for _, sess := range r.sessions {
		if sess.freeSlots() <= 0 {
			continue
		}
		for name := range sess.Jobs {
			t := localAppJobTarget{CompanyID: sess.CompanyID, TeamID: sess.TeamID, JobName: name}
			if _, ok := seen[t]; !ok {
				seen[t] = struct{}{}
				out = append(out, t)
			}
		}
	}
	return out
}

// --- NATS cross-replica wake-up ---

type appJobWakeMsg struct {
	CompanyID string `json:"companyId"`
	TeamID    string `json:"teamId"`
	JobName   string `json:"jobName"`
}

// SetNATSConn attaches a NATS connection for instant cross-replica wake-ups
// when an app job is enqueued on a replica that does not hold the worker WebSocket.
func (s *JobService) SetNATSConn(nc *nats.Conn) {
	if s == nil || nc == nil {
		return
	}
	s.natsMu.Lock()
	defer s.natsMu.Unlock()
	s.natsConn = nc
	if s.natsSub != nil {
		_ = s.natsSub.Unsubscribe()
		s.natsSub = nil
	}
	sub, err := nc.Subscribe(appJobWakeSubject, func(msg *nats.Msg) {
		var wake appJobWakeMsg
		if err := json.Unmarshal(msg.Data, &wake); err != nil || wake.CompanyID == "" || wake.JobName == "" {
			return
		}
		if s.appRegistry.OnlineWorkers(wake.CompanyID, wake.JobName) == 0 {
			return
		}
		s.submitAppDrain(wake.CompanyID, wake.TeamID, wake.JobName)
	})
	if err != nil {
		s.logger.Warn("failed to subscribe to app job wake subject", zap.Error(err))
		return
	}
	s.natsSub = sub
}

func (s *JobService) stopAppJobWakeSub() {
	if s == nil {
		return
	}
	s.natsMu.Lock()
	defer s.natsMu.Unlock()
	if s.natsSub != nil {
		_ = s.natsSub.Unsubscribe()
		s.natsSub = nil
	}
}

func (s *JobService) publishAppJobWake(companyID, teamID, jobName string) {
	if s == nil || companyID == "" || jobName == "" {
		return
	}
	s.natsMu.Lock()
	nc := s.natsConn
	s.natsMu.Unlock()
	if nc == nil {
		return
	}
	data, err := json.Marshal(appJobWakeMsg{
		CompanyID: companyID,
		TeamID:    teamID,
		JobName:   jobName,
	})
	if err != nil {
		return
	}
	_ = nc.Publish(appJobWakeSubject, data)
}

// --- Registration & trigger resolution ---

func canonicalSchemaHash(raw json.RawMessage) (json.RawMessage, string, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil, "", nil
	}
	var parsed any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, "", fmt.Errorf("invalid inputSchema JSON: %w", err)
	}
	canon, err := json.Marshal(parsed)
	if err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(canon)
	return canon, hex.EncodeToString(sum[:]), nil
}

// RegisterAppJobs validates name/schema clashes, persists registrations, updates
// in-memory session presence, and immediately drains queued runs for the registered jobs.
func (s *JobService) RegisterAppJobs(
	ctx context.Context,
	sessionID, companyID, teamID, serviceName string,
	concurrency int,
	specs []AppJobSpec,
	sender AppWorkerSender,
) ([]domain.AppJobRegistration, error) {
	regs, err := s.RegisterAppJobsNoDrain(ctx, sessionID, companyID, teamID, serviceName, concurrency, specs, sender)
	if err != nil {
		return nil, err
	}
	s.DrainAppJobsForSession(sessionID)
	return regs, nil
}

func (s *JobService) validateAppJobRegisterParams(
	ctx context.Context,
	sessionID, companyID, teamID, serviceName string,
	concurrency int,
) (domain.AppJobStore, string, string, int, error) {
	if s == nil || s.store == nil {
		return nil, "", "", 0, errors.New("jobs service unavailable")
	}
	as, ok := s.appStore()
	if !ok {
		return nil, "", "", 0, errors.New("app jobs storage is not enabled")
	}
	if companyID == "" || sessionID == "" {
		return nil, "", "", 0, errors.New("authenticated session is required to register jobs")
	}
	if strings.TrimSpace(serviceName) == "" {
		serviceName = "unnamed-service"
	}
	if teamID == "" {
		teamID = s.defaultTeam(ctx)
	}
	if teamID == "" {
		return nil, "", "", 0, errors.New("could not resolve team for service account")
	}
	return as, teamID, serviceName, clampAppJobConcurrency(concurrency), nil
}

func clampAppJobConcurrency(concurrency int) int {
	if concurrency <= 0 {
		return 10
	}
	if concurrency > 100 {
		return 100
	}
	return concurrency
}

func (s *JobService) checkHostedJobClash(ctx context.Context, companyID, name string) error {
	hosted, err := s.store.GetByNameAndCompany(ctx, name, companyID)
	if err == nil && hosted != nil {
		return fmt.Errorf("%w: job %q is already defined as a hosted job", domain.ErrAppJobNameConflict, name)
	}
	if err != nil && !errors.Is(err, domain.ErrJobNotFound) {
		return fmt.Errorf("check hosted job clash for %q: %w", name, err)
	}
	return nil
}

func (s *JobService) checkAppJobClashes(
	ctx context.Context,
	as domain.AppJobStore,
	companyID, teamID, serviceName, name, schemaHash string,
) error {
	// Clash check 1: hosted job with the same name.
	if err := s.checkHostedJobClash(ctx, companyID, name); err != nil {
		return err
	}

	// Clash check 2: another team or another service with a different schema.
	existing, err := as.ListAppJobRegistrationsByName(ctx, companyID, name)
	if err != nil {
		return fmt.Errorf("check existing app job %q: %w", name, err)
	}
	for _, reg := range existing {
		if reg.TeamID != "" && reg.TeamID != teamID {
			return fmt.Errorf("%w: job %q is already registered by another team", domain.ErrAppJobNameConflict, name)
		}
		if reg.ServiceName != serviceName && reg.SchemaHash != schemaHash {
			return fmt.Errorf("%w: job %q is already registered by service %q with a different input schema", domain.ErrAppJobNameConflict, name, reg.ServiceName)
		}
	}
	return nil
}

func (s *JobService) prepareAppJobRegistrations(
	ctx context.Context,
	as domain.AppJobStore,
	companyID, teamID, serviceName string,
	specs []AppJobSpec,
) ([]*domain.AppJobRegistration, map[string]AppJobSpec, error) {
	seen := make(map[string]struct{}, len(specs))
	prepared := make([]*domain.AppJobRegistration, 0, len(specs))
	jobMap := make(map[string]AppJobSpec, len(specs))

	for _, spec := range specs {
		name := strings.TrimSpace(spec.Name)
		if name == "" {
			return nil, nil, errors.New("app job name is required")
		}
		if _, dup := seen[name]; dup {
			return nil, nil, fmt.Errorf("duplicate app job name %q in register_jobs", name)
		}
		seen[name] = struct{}{}

		canonSchema, schemaHash, err := canonicalSchemaHash(spec.InputSchema)
		if err != nil {
			return nil, nil, fmt.Errorf("job %q: %w", name, err)
		}
		if err := s.checkAppJobClashes(ctx, as, companyID, teamID, serviceName, name, schemaHash); err != nil {
			return nil, nil, err
		}

		spec.Name = name
		spec.InputSchema = canonSchema
		jobMap[name] = spec
		prepared = append(prepared, &domain.AppJobRegistration{
			CompanyID:       companyID,
			TeamID:          teamID,
			Name:            name,
			Description:     strings.TrimSpace(spec.Description),
			ServiceName:     serviceName,
			Version:         strings.TrimSpace(spec.Version),
			InputSchemaJSON: canonSchema,
			SchemaHash:      schemaHash,
			TimeoutMs:       spec.TimeoutMs,
			RetryAttempts:   spec.RetryAttempts,
			RetryBackoffMs:  spec.RetryBackoffMs,
		})
	}
	return prepared, jobMap, nil
}

// RegisterAppJobsNoDrain persists registrations and records session presence
// without kicking queued runs yet, allowing WebSocket handlers to flush the
// register_jobs acknowledgement before dispatching the first job_run frame.
func (s *JobService) RegisterAppJobsNoDrain(
	ctx context.Context,
	sessionID, companyID, teamID, serviceName string,
	concurrency int,
	specs []AppJobSpec,
	sender AppWorkerSender,
) ([]domain.AppJobRegistration, error) {
	as, teamID, serviceName, concurrency, err := s.validateAppJobRegisterParams(ctx, sessionID, companyID, teamID, serviceName, concurrency)
	if err != nil {
		return nil, err
	}
	prepared, jobMap, err := s.prepareAppJobRegistrations(ctx, as, companyID, teamID, serviceName, specs)
	if err != nil {
		return nil, err
	}

	persisted := make([]domain.AppJobRegistration, 0, len(prepared))
	for _, reg := range prepared {
		saved, err := as.UpsertAppJobRegistration(ctx, reg)
		if err != nil {
			return nil, err
		}
		persisted = append(persisted, *saved)
	}

	s.appRegistry.Register(&appWorkerSession{
		SessionID:   sessionID,
		CompanyID:   companyID,
		TeamID:      teamID,
		ServiceName: serviceName,
		Concurrency: concurrency,
		Sender:      sender,
		Jobs:        jobMap,
	})

	return persisted, nil
}

// DrainAppJobsForSession kicks queued runs for every app job registered on sessionID.
func (s *JobService) DrainAppJobsForSession(sessionID string) {
	if s == nil || s.appRegistry == nil || sessionID == "" {
		return
	}
	s.appRegistry.mu.Lock()
	sess, ok := s.appRegistry.sessions[sessionID]
	if !ok {
		s.appRegistry.mu.Unlock()
		return
	}
	companyID, teamID := sess.CompanyID, sess.TeamID
	names := make([]string, 0, len(sess.Jobs))
	for name := range sess.Jobs {
		names = append(names, name)
	}
	s.appRegistry.mu.Unlock()
	for _, name := range names {
		s.submitAppDrain(companyID, teamID, name)
	}
}

func (s *JobService) prepareAppRun(
	ctx context.Context,
	run *domain.JobRun,
	ev domain.JobTriggerEvent,
	wfName string,
	now time.Time,
	getThreadTeams func() []string,
	skip func(*domain.Job, int, string) *domain.JobRun,
) (*domain.JobRun, bool) {
	as, ok := s.appStore()
	if !ok {
		return nil, false
	}
	regs, err := as.ListAppJobRegistrationsByName(ctx, ev.CompanyID, wfName)
	if err != nil {
		s.logger.Error("failed to look up app job registration", zap.String("job", wfName), zap.Error(err))
		return nil, true
	}
	if len(regs) == 0 {
		return nil, false
	}
	reg := regs[0]
	if reg.TeamID != "" && ev.TeamID != reg.TeamID && !teamMatches(reg.TeamID, ev.TeamID, getThreadTeams()) {
		return skip(nil, 0, fmt.Sprintf("job %q belongs to a team the triggering thread isn't in", wfName)), true
	}
	s.applyAppJobRegistrationToRun(ctx, run, reg, now)
	return run, true
}

func (s *JobService) applyAppJobRegistrationToRun(ctx context.Context, run *domain.JobRun, reg domain.AppJobRegistration, now time.Time) {
	run.Kind = domain.JobKindApp
	run.TeamID = reg.TeamID
	if run.TeamID == "" {
		run.TeamID = s.defaultTeam(ctx)
	}
	run.JobID = ""
	run.JobVersion = 0
	timeout := s.defaultTimeout()
	if reg.TimeoutMs > 0 {
		timeout = time.Duration(reg.TimeoutMs) * time.Millisecond
	}
	deadline := now.Add(timeout)
	run.DeadlineAt = &deadline
	if reg.RetryAttempts > 0 {
		run.MaxAttempts = reg.RetryAttempts
	}
	if reg.RetryBackoffMs > 0 {
		run.RetryBackoffMs = reg.RetryBackoffMs
	}
}

// --- Dispatch & sweeping ---

func (s *JobService) kickAppRun(run domain.JobRun) {
	task := func(taskCtx context.Context) {
		if !s.tryDispatchSpecificAppRun(taskCtx, run) {
			s.publishAppJobWake(run.CompanyID, run.TeamID, run.JobName)
		}
	}
	if s.pool != nil {
		if s.pool.Submit(task) {
			return
		}
	}
	go task(context.Background())
}

func (s *JobService) submitAppDrain(companyID, teamID, jobName string) {
	task := func(taskCtx context.Context) {
		s.drainAppJob(taskCtx, companyID, teamID, jobName)
	}
	if s.pool != nil {
		if s.pool.Submit(task) {
			return
		}
	}
	go task(context.Background())
}

func (s *JobService) tryDispatchSpecificAppRun(ctx context.Context, run domain.JobRun) bool {
	as, ok := s.appStore()
	if !ok {
		return false
	}
	sess, spec, reserved := s.appRegistry.ReserveLeastLoaded(run.CompanyID, run.TeamID, run.JobName)
	if !reserved {
		return false
	}
	claimed, err := as.ClaimAppJobRun(ctx, run.ID, sess.ServiceName, sess.SessionID, spec.Version, domain.AppJobRunLease)
	if err != nil {
		s.appRegistry.CancelPending(sess.SessionID)
		s.logger.Error("failed to claim app job run", zap.String("run_id", run.ID), zap.Error(err))
		return false
	}
	if claimed == nil {
		s.appRegistry.CancelPending(sess.SessionID)
		return true // already claimed or not due
	}
	s.deliverClaimedAppRun(ctx, sess, claimed)
	return true
}

func (s *JobService) sweepLocalAppJobs(ctx context.Context) int {
	targets := s.appRegistry.UniqueTargetsWithCapacity()
	claimedTotal := 0
	for _, t := range targets {
		claimedTotal += s.drainAppJob(ctx, t.CompanyID, t.TeamID, t.JobName)
	}
	return claimedTotal
}

func (s *JobService) drainAppJob(ctx context.Context, companyID, teamID, jobName string) int {
	as, ok := s.appStore()
	if !ok {
		return 0
	}
	total := 0
	for total < jobSweepBatch {
		sess, spec, reserved := s.appRegistry.ReserveLeastLoaded(companyID, teamID, jobName)
		if !reserved {
			break
		}
		claimed, err := as.ClaimDueAppJobRuns(ctx, companyID, teamID, jobName, sess.ServiceName, sess.SessionID, spec.Version, 1, domain.AppJobRunLease)
		if err != nil {
			s.appRegistry.CancelPending(sess.SessionID)
			s.logger.Error("failed to claim due app job runs", zap.String("job", jobName), zap.Error(err))
			break
		}
		if len(claimed) == 0 {
			s.appRegistry.CancelPending(sess.SessionID)
			break
		}
		s.deliverClaimedAppRun(ctx, sess, &claimed[0])
		total++
	}
	return total
}

func (s *JobService) validateAppRunDelivery(ctx context.Context, sess *appWorkerSession, run *domain.JobRun) bool {
	maxAttempts := effectiveMaxAttempts(run)
	if run.AttemptCount > maxAttempts {
		s.appRegistry.CancelPending(sess.SessionID)
		s.finishRunWithOutput(ctx, run, nil, fmt.Errorf("job %q exhausted %d attempts", run.JobName, maxAttempts), false)
		return false
	}
	if len(run.TriggerPayloadJSON) > 0 {
		if err := job.CheckPayloadSize("job input", run.TriggerPayloadJSON, s.maxPayloadBytes()); err != nil {
			s.appRegistry.CancelPending(sess.SessionID)
			s.finishRunWithOutput(ctx, run, nil, err, false)
			return false
		}
	}
	return true
}

func (s *JobService) loadAppRunThreadSnapshot(ctx context.Context, sess *appWorkerSession, run *domain.JobRun) (job.ThreadSnapshot, bool) {
	if s.ledger == nil {
		return job.ThreadSnapshot{}, true
	}
	triggerThread, err := s.ledger.GetThread(ctx, run.TriggerThreadID)
	if err != nil || triggerThread == nil {
		s.appRegistry.CancelPending(sess.SessionID)
		if err == nil {
			err = errors.New("trigger thread not found")
		}
		s.finishRunWithOutput(ctx, run, nil, err, true)
		return job.ThreadSnapshot{}, false
	}
	if _, _, err := s.resolveTargetThread(ctx, run.JobName, run, triggerThread); err != nil {
		s.appRegistry.CancelPending(sess.SessionID)
		s.finishRunWithOutput(ctx, run, nil, err, true)
		return job.ThreadSnapshot{}, false
	}
	steps, _ := s.ledger.ListThreadSteps(ctx, triggerThread.ID)
	return buildThreadSnapshot(triggerThread, steps), true
}

func appJobRunMessage(run *domain.JobRun, snap job.ThreadSnapshot) map[string]any {
	var trig job.JobTriggerContext
	if len(run.TriggerContextJSON) > 0 {
		_ = json.Unmarshal(run.TriggerContextJSON, &trig)
	}
	trig.TriggerType = fallbackStr(trig.TriggerType, run.TriggerType)
	trig.EventID = fallbackStr(trig.EventID, run.TriggerEventID)

	inputMap := map[string]any{}
	if len(run.TriggerPayloadJSON) > 0 {
		_ = json.Unmarshal(run.TriggerPayloadJSON, &inputMap)
	}

	var deadlineStr string
	if run.DeadlineAt != nil {
		deadlineStr = run.DeadlineAt.UTC().Format(time.RFC3339)
	}

	return map[string]any{
		"action":              "job_run",
		"runId":               run.ID,
		"leaseToken":          run.LeaseToken,
		"job":                 run.JobName,
		"version":             run.WorkerVersion,
		"attempt":             run.AttemptCount,
		"firstStart":          run.FirstStart,
		"input":               inputMap,
		"trigger":             trig,
		"thread":              snap,
		"deadlineAt":          deadlineStr,
		"heartbeatIntervalMs": appJobHeartbeatIntervalMs,
	}
}

func (s *JobService) deliverClaimedAppRun(ctx context.Context, sess *appWorkerSession, run *domain.JobRun) {
	if !s.validateAppRunDelivery(ctx, sess, run) {
		return
	}
	snap, ok := s.loadAppRunThreadSnapshot(ctx, sess, run)
	if !ok {
		return
	}

	s.appRegistry.ConfirmSlot(sess.SessionID, run.ID, run.JobName)

	msg := appJobRunMessage(run, snap)
	if err := sess.Sender.SendMessage(msg); err != nil {
		s.logger.Warn("failed to dispatch app job run to worker; releasing without burning attempt",
			zap.String("run_id", run.ID),
			zap.String("session_id", sess.SessionID),
			zap.Error(err),
		)
		s.appRegistry.ReleaseSlot(sess.SessionID, run.ID)
		if as, ok := s.appStore(); ok {
			_, _ = as.ReleaseRunWithoutAttempt(context.Background(), run.ID, run.LeaseToken, "")
		}
		s.publishAppJobWake(run.CompanyID, run.TeamID, run.JobName)
	}
}

// --- Protocol handlers (called from WebSocketHandler) ---

func (s *JobService) verifyWorkerRunAccess(ctx context.Context, companyID, teamID, runID, leaseToken string) (*domain.JobRun, error) {
	as, ok := s.appStore()
	if !ok {
		return nil, errors.New("app jobs storage is not enabled")
	}
	run, err := as.VerifyRunLease(ctx, runID, leaseToken)
	if err != nil {
		return nil, err
	}
	if run.CompanyID != companyID {
		return nil, domain.ErrJobLeaseMismatch
	}
	if teamID != "" && run.TeamID != "" && run.TeamID != teamID {
		return nil, errors.New("access denied: job run belongs to another team")
	}
	return run, nil
}

func (s *JobService) HandleAppJobHeartbeat(ctx context.Context, companyID, teamID, runID, leaseToken string) error {
	if _, err := s.verifyWorkerRunAccess(ctx, companyID, teamID, runID, leaseToken); err != nil {
		return err
	}
	as, _ := s.appStore()
	ok, err := as.ExtendRunLease(ctx, runID, leaseToken, domain.AppJobRunLease)
	if err != nil {
		return err
	}
	if !ok {
		return domain.ErrJobLeaseMismatch
	}
	return nil
}

// The registered step uses slot zero. Nested checkpoints keep their one-based sequence.
func validAppJobStep(seq int, stepName, jobName string) bool {
	return stepName != "" && (seq > 0 || (seq == 0 && stepName == jobName))
}

func (s *JobService) HandleAppJobStepLoad(ctx context.Context, companyID, teamID, runID, leaseToken string, seq int, stepName string) (bool, json.RawMessage, error) {
	run, err := s.verifyWorkerRunAccess(ctx, companyID, teamID, runID, leaseToken)
	if err != nil {
		return false, nil, err
	}
	stepName = strings.TrimSpace(stepName)
	if !validAppJobStep(seq, stepName, run.JobName) {
		return false, nil, errors.New("valid step seq and stepName are required")
	}
	targetThreadID := run.TriggerThreadID
	if run.TargetThreadID != nil && *run.TargetThreadID != "" {
		targetThreadID = *run.TargetThreadID
	}
	idempKey := job.StepIdempotencyKey(run.ID, seq, stepName)
	return s.loadCheckpoint(ctx, targetThreadID, run.ID, seq, stepName, idempKey)
}

func validateAppJobStepSaveInput(in AppJobStepSaveInput, jobName string, maxPayloadBytes int) (string, error) {
	stepName := strings.TrimSpace(in.StepName)
	if !validAppJobStep(in.Seq, stepName, jobName) {
		return "", errors.New("valid step seq and stepName are required")
	}
	if err := job.CheckPayloadSize(fmt.Sprintf("step %q result", stepName), in.Result, maxPayloadBytes); err != nil {
		return "", err
	}
	for k := range in.Refs {
		lower := strings.ToLower(strings.TrimSpace(k))
		if strings.HasPrefix(lower, "threadify.") || strings.HasPrefix(lower, "linkedthread:") {
			return "", fmt.Errorf("cannot set reserved ref %q", k)
		}
	}
	return stepName, nil
}

func (s *JobService) resolveAppJobStepTarget(ctx context.Context, run *domain.JobRun) (string, string, error) {
	if s.ledger == nil {
		return "", "", errors.New("job ledger unavailable")
	}
	triggerThread, err := s.ledger.GetThread(ctx, run.TriggerThreadID)
	if err != nil || triggerThread == nil {
		if err == nil {
			err = errors.New("trigger thread not found")
		}
		return "", "", err
	}
	return s.resolveTargetThread(ctx, run.JobName, run, triggerThread)
}

func appJobStepSavePayload(run *domain.JobRun, stepName string, in AppJobStepSaveInput) (job.JobTriggerContext, job.StepRecord) {
	var trig job.JobTriggerContext
	if len(run.TriggerContextJSON) > 0 {
		_ = json.Unmarshal(run.TriggerContextJSON, &trig)
	}
	trig.TriggerType = fallbackStr(trig.TriggerType, run.TriggerType)
	trig.EventID = fallbackStr(trig.EventID, run.TriggerEventID)

	ctxMap := in.Context
	if ctxMap == nil {
		ctxMap = map[string]any{"ok": true}
	}
	rec := job.StepRecord{
		Seq:              in.Seq,
		StepName:         stepName,
		IdempotencyKey:   job.StepIdempotencyKey(run.ID, in.Seq, stepName),
		Result:           in.Result,
		Context:          ctxMap,
		Refs:             in.Refs,
		PrivateKeys:      in.PrivateKeys,
		WrappedResult:    in.WrappedResult,
		HasCustomContext: in.HasCustomContext,
	}
	return trig, rec
}

func (s *JobService) HandleAppJobStepSave(ctx context.Context, companyID, teamID, runID, leaseToken string, in AppJobStepSaveInput) error {
	run, err := s.verifyWorkerRunAccess(ctx, companyID, teamID, runID, leaseToken)
	if err != nil {
		return err
	}
	stepName, err := validateAppJobStepSaveInput(in, run.JobName, s.maxPayloadBytes())
	if err != nil {
		return err
	}
	targetThreadID, ownerID, err := s.resolveAppJobStepTarget(ctx, run)
	if err != nil {
		return err
	}
	trig, rec := appJobStepSavePayload(run, stepName, in)
	return s.saveCheckpointAndRecord(ctx, run.JobName, run, trig, targetThreadID, ownerID, rec)
}

func (s *JobService) HandleAppJobComplete(ctx context.Context, companyID, teamID, sessionID, runID, leaseToken string, output json.RawMessage) error {
	run, err := s.verifyWorkerRunAccess(ctx, companyID, teamID, runID, leaseToken)
	if err != nil {
		return err
	}
	if len(output) > 0 && strings.TrimSpace(string(output)) != "" {
		if err := job.CheckPayloadSize("job result", output, s.maxPayloadBytes()); err != nil {
			s.appRegistry.ReleaseSlot(sessionID, run.ID)
			s.finishRunWithOutput(ctx, run, nil, err, false)
			s.submitAppDrain(run.CompanyID, run.TeamID, run.JobName)
			return err
		}
	} else {
		output = nil
	}
	s.appRegistry.ReleaseSlot(sessionID, run.ID)
	if !s.finishRunWithOutput(ctx, run, output, nil, false) {
		return domain.ErrJobLeaseMismatch
	}
	s.submitAppDrain(run.CompanyID, run.TeamID, run.JobName)
	return nil
}

func (s *JobService) HandleAppJobFail(ctx context.Context, companyID, teamID, sessionID, runID, leaseToken, errMsg string, retryable bool) error {
	run, err := s.verifyWorkerRunAccess(ctx, companyID, teamID, runID, leaseToken)
	if err != nil {
		return err
	}
	if strings.TrimSpace(errMsg) == "" {
		errMsg = "job failed"
	}
	s.appRegistry.ReleaseSlot(sessionID, run.ID)
	if !s.finishRunWithOutput(ctx, run, nil, errors.New(errMsg), retryable) {
		return domain.ErrJobLeaseMismatch
	}
	s.submitAppDrain(run.CompanyID, run.TeamID, run.JobName)
	return nil
}

func (s *JobService) HandleAppJobRelease(ctx context.Context, companyID, teamID, sessionID, runID, leaseToken, reason string) error {
	run, err := s.verifyWorkerRunAccess(ctx, companyID, teamID, runID, leaseToken)
	if err != nil {
		return err
	}
	as, _ := s.appStore()
	s.appRegistry.ReleaseSlot(sessionID, run.ID)
	ok, err := as.ReleaseRunWithoutAttempt(ctx, run.ID, leaseToken, reason)
	if err != nil {
		return err
	}
	if !ok {
		return domain.ErrJobLeaseMismatch
	}
	s.kickAppRun(*run)
	return nil
}

// HandleAppWorkerDisconnect removes worker presence and immediately releases
// any runs held by that WebSocket session so another instance can resume them.
func (s *JobService) HandleAppWorkerDisconnect(ctx context.Context, sessionID string) {
	if s == nil || sessionID == "" {
		return
	}
	sess := s.appRegistry.Unregister(sessionID)
	as, ok := s.appStore()
	if !ok {
		return
	}
	released, err := as.ReleaseSessionRuns(ctx, sessionID)
	if err != nil {
		s.logger.Warn("failed to release app job runs on worker disconnect",
			zap.String("session_id", sessionID), zap.Error(err))
		return
	}
	for _, run := range released {
		if run.Status == domain.JobRunStatusFailed {
			s.notifyOutcome(ctx, run)
		} else {
			s.kickAppRun(run)
		}
	}
	if sess != nil && len(released) > 0 {
		s.logger.Info("released in-flight app job runs on worker disconnect",
			zap.String("session_id", sessionID),
			zap.String("service", sess.ServiceName),
			zap.Int("released", len(released)),
		)
	}
}

// --- Listing app jobs alongside hosted jobs ---

func (s *JobService) newAppJobDTO(companyID string, reg domain.AppJobRegistration) *JobDTO {
	lastSeen := reg.LastSeenAt.UTC().Format(time.RFC3339)
	created := reg.FirstSeenAt.UTC().Format(time.RFC3339)
	item := &JobDTO{
		ID:            reg.ID,
		Name:          reg.Name,
		Kind:          domain.JobKindApp,
		Description:   reg.Description,
		TeamID:        reg.TeamID,
		Services:      []string{reg.ServiceName},
		OnlineWorkers: s.appRegistry.OnlineWorkers(companyID, reg.Name),
		WorkerVersion: reg.Version,
		LastSeenAt:    &lastSeen,
		InputSchema:   reg.InputSchemaJSON,
		CreatedBy:     reg.ServiceName,
		CreatedAt:     created,
		UpdatedAt:     lastSeen,
	}
	if reg.TeamID != "" {
		item.Team = &JobTeamDTO{ID: reg.TeamID, Name: reg.TeamName, Slug: reg.TeamSlug}
	}
	return item
}

func mergeAppJobRegistrationDTO(dto *JobDTO, reg domain.AppJobRegistration) {
	dto.Services = append(dto.Services, reg.ServiceName)
	if dto.Description == "" && reg.Description != "" {
		dto.Description = reg.Description
	}
	if dto.WorkerVersion == "" && reg.Version != "" {
		dto.WorkerVersion = reg.Version
	}
	if len(dto.InputSchema) == 0 && len(reg.InputSchemaJSON) > 0 {
		dto.InputSchema = reg.InputSchemaJSON
	}
}

func (s *JobService) listAppJobDTOs(ctx context.Context, companyID, search string) []JobDTO {
	as, ok := s.appStore()
	if !ok {
		return nil
	}
	regs, err := as.ListAppJobRegistrations(ctx, companyID, domain.JobListOptions{Search: search})
	if err != nil || len(regs) == 0 {
		return nil
	}
	grouped := make(map[string]*JobDTO)
	order := make([]string, 0)
	for _, reg := range regs {
		if dto, exists := grouped[reg.Name]; exists {
			mergeAppJobRegistrationDTO(dto, reg)
			continue
		}
		grouped[reg.Name] = s.newAppJobDTO(companyID, reg)
		order = append(order, reg.Name)
	}
	out := make([]JobDTO, 0, len(order))
	for _, name := range order {
		out = append(out, *grouped[name])
	}
	return out
}
