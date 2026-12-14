package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"go.uber.org/zap"

	"threadify-go/shared/teams"

	"github.com/threadify/engine/internal/config"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/repository/postgres"
	"github.com/threadify/engine/internal/workerpool"
	"github.com/threadify/engine/pkg/job"
	"github.com/threadify/engine/pkg/rulebook"
)

// JobLedger abstracts thread reads, linked child thread creation, and
// ledger step recording/checkpoint lookup for JobService.
type JobLedger interface {
	GetThread(ctx context.Context, threadID string) (*domain.Thread, error)
	ListThreadSteps(ctx context.Context, threadID string) ([]rulebook.Step, error)
	ThreadTeamIDs(ctx context.Context, threadID string) ([]string, error)
	CreateLinkedChildThread(ctx context.Context, parent *domain.Thread, jobName, teamID string) (string, error)
	RecordJobStep(ctx context.Context, targetThreadID, companyID, ownerID, serviceName, stepName, idempotencyKey string, contextMap map[string]string, refs map[string]string, metadata map[string]any, at time.Time) (string, error)
	LoadJobStepFromLedger(ctx context.Context, targetThreadID, stepName, idempotencyKey string) (found bool, contextJSON json.RawMessage, wrapped bool, err error)
}

// ThreadJobLedger implements JobLedger using ThreadService and PostgreSQL.
type ThreadJobLedger struct {
	threadSvc *ThreadService
	wfRepo    *postgres.JobRepository
	ruleSteps RuleStepLog
}

func NewThreadJobLedger(threadSvc *ThreadService, wfRepo *postgres.JobRepository, ruleSteps RuleStepLog) *ThreadJobLedger {
	return &ThreadJobLedger{
		threadSvc: threadSvc,
		wfRepo:    wfRepo,
		ruleSteps: ruleSteps,
	}
}

func (l *ThreadJobLedger) GetThread(ctx context.Context, threadID string) (*domain.Thread, error) {
	if l.threadSvc == nil {
		return nil, errors.New("thread service unavailable")
	}
	return l.threadSvc.GetThread(threadID)
}

func (l *ThreadJobLedger) ListThreadSteps(ctx context.Context, threadID string) ([]rulebook.Step, error) {
	if l.ruleSteps == nil {
		return []rulebook.Step{}, nil
	}
	return l.ruleSteps.List(ctx, threadID)
}

func (l *ThreadJobLedger) ThreadTeamIDs(ctx context.Context, threadID string) ([]string, error) {
	if l.wfRepo == nil {
		return nil, nil
	}
	return l.wfRepo.ThreadTeamIDs(ctx, threadID)
}

func jobChildThreadRefs(parent *domain.Thread) map[string]string {
	childRefs := make(map[string]string, len(parent.Refs)+1)
	for k, v := range parent.Refs {
		if k == "threadify.thread_key" || k == "otel_trace_id" || k == "linkedThread:parent" {
			continue
		}
		childRefs[k] = v
	}
	childRefs["linkedThread:parent"] = parent.ID
	return childRefs
}

func (l *ThreadJobLedger) CreateLinkedChildThread(ctx context.Context, parent *domain.Thread, jobName, teamID string) (string, error) {
	if l.threadSvc == nil {
		return "", errors.New("thread service unavailable")
	}
	childID := uuid.NewString()
	ownerID := parent.OwnerID
	if ownerID == "" {
		ownerID = "job:" + jobName
	}
	resp := l.threadSvc.StartThreadForIngestion(ctx, &domain.StartThreadCmd{
		Action:      ActionStartThread,
		ThreadID:    childID,
		Label:       fmt.Sprintf("job:%s (%s)", jobName, parent.ID),
		Role:        "owner",
		ServiceName: "job/" + jobName,
		Refs:        jobChildThreadRefs(parent),
		StartedAt:   time.Now().UTC().Format(time.RFC3339Nano),
	}, ownerID, parent.CompanyID)
	if resp == nil || resp.Status != StepStatusSuccess {
		msg := "failed to start linked child thread"
		if resp != nil && resp.Message != "" {
			msg = resp.Message
		}
		return "", errors.New(msg)
	}
	if l.wfRepo != nil {
		_ = l.wfRepo.CopyThreadTeams(ctx, resp.ThreadID, parent.ID, teamID)
	}
	return resp.ThreadID, nil
}

func (l *ThreadJobLedger) RecordJobStep(
	ctx context.Context,
	targetThreadID, companyID, ownerID, serviceName, stepName, idempotencyKey string,
	contextMap map[string]string,
	refs map[string]string,
	metadata map[string]any,
	at time.Time,
) (string, error) {
	if l.threadSvc == nil {
		return "", errors.New("thread service unavailable")
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	ts := at.UTC().Format(time.RFC3339Nano)
	if contextMap == nil {
		contextMap = map[string]string{}
	}
	resp := l.threadSvc.RecordEventForIngestion(ctx, &domain.RecordEventCmd{
		Action:            ActionRecordThreadEvent,
		ThreadID:          targetThreadID,
		StepName:          stepName,
		Type:              "job_step",
		StartedAt:         ts,
		FinishedAt:        ts,
		Context:           contextMap,
		Refs:              refs,
		Status:            StepStatusSuccess,
		ServiceName:       serviceName,
		IdempotencyKey:    idempotencyKey,
		ThreadifyMetadata: metadata,
	}, ownerID, companyID)
	if resp == nil {
		return "", errors.New("record job step returned empty response")
	}
	if resp.IsDuplicate {
		return resp.StepID, nil
	}
	if resp.Status != StepStatusSuccess {
		return "", errors.New(resp.Message)
	}
	return resp.StepID, nil
}

func (l *ThreadJobLedger) LoadJobStepFromLedger(ctx context.Context, targetThreadID, stepName, idempotencyKey string) (bool, json.RawMessage, bool, error) {
	if l.wfRepo == nil {
		return false, nil, false, nil
	}
	return l.wfRepo.LoadStepContextFromLedger(ctx, targetThreadID, stepName, idempotencyKey)
}

// JobService manages job definitions, dry-run testing, runtime dispatch, and flow graph introspection.
type JobService struct {
	store         domain.JobStore
	ledger        JobLedger
	rulebooks     domain.RulebookRepository
	fusedSvc      *FusedService
	nangoSvc      *NangoService
	planSvc       domain.PlanService
	pool          *workerpool.Pool
	cfg           config.JobsConfig
	limits        job.Limits
	logger        *zap.Logger
	compiledCache sync.Map // company/wfID/name/version -> *job.Job
	teamSlugCache sync.Map // teamID -> cachedTeamSlug

	onOutcome JobOutcomeFunc

	appRegistry *AppJobRegistry
	natsConn    *nats.Conn
	natsSub     *nats.Subscription
	natsMu      sync.Mutex

	defaultTeamMu sync.Mutex
	defaultTeamID string

	sweepMu   sync.Mutex
	sweepStop chan struct{}
	sweepDone chan struct{}
}

// JobOutcomeFunc is called after a run finishes for good (completed, or
// failed after its last attempt) so rulebooks can react with `$job.*` rules.
type JobOutcomeFunc func(ctx context.Context, run domain.JobRun)

const (
	// jobRunLease is how long a claimed run is owned by one worker. It is
	// well above job.DefaultLimits.Run so a live worker never loses its run.
	jobRunLease = 5 * time.Minute
	// jobSweepInterval is how often queued, retrying and orphaned runs are picked up.
	jobSweepInterval = 5 * time.Second
	jobSweepBatch    = 32
	jobRetryBase     = 5 * time.Second
	jobRetryMax      = 5 * time.Minute
)

func NewJobService(
	store domain.JobStore,
	ledger JobLedger,
	rulebooks domain.RulebookRepository,
	planSvc domain.PlanService,
	pool *workerpool.Pool,
	cfg config.JobsConfig,
	logger *zap.Logger,
) *JobService {
	if logger == nil {
		logger = zap.NewNop()
	}
	return &JobService{
		store:       store,
		ledger:      ledger,
		rulebooks:   rulebooks,
		planSvc:     planSvc,
		pool:        pool,
		cfg:         cfg,
		limits:      job.DefaultLimits,
		logger:      logger,
		appRegistry: NewAppJobRegistry(),
	}
}

func (s *JobService) maxPayloadBytes() int {
	if s != nil && s.cfg.MaxPayloadBytes > 0 {
		return s.cfg.MaxPayloadBytes
	}
	return job.DefaultMaxPayloadBytes
}

func (s *JobService) defaultTimeout() time.Duration {
	if s != nil && s.cfg.DefaultTimeoutSeconds > 0 {
		return time.Duration(s.cfg.DefaultTimeoutSeconds) * time.Second
	}
	return domain.DefaultJobRunTimeout
}

func (s *JobService) appStore() (domain.AppJobStore, bool) {
	if s == nil || s.store == nil {
		return nil, false
	}
	as, ok := s.store.(domain.AppJobStore)
	return as, ok
}

func (s *JobService) SetNangoService(svc *NangoService) { s.nangoSvc = svc }

func (s *JobService) SetFusedService(fusedSvc *FusedService) {
	if s != nil {
		s.fusedSvc = fusedSvc
	}
}

// --- DTOs ---

type JobTeamDTO struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Slug string `json:"slug"`
}

type JobDTO struct {
	ID            string          `json:"id"`
	Name          string          `json:"name"`
	Kind          string          `json:"kind"`
	Description   string          `json:"description,omitempty"`
	LatestVersion int             `json:"latestVersion"`
	LiveVersion   *int            `json:"liveVersion,omitempty"`
	TeamID        string          `json:"-"`
	Team          *JobTeamDTO     `json:"team,omitempty"`
	Services      []string        `json:"services,omitempty"`
	OnlineWorkers int             `json:"onlineWorkers"`
	WorkerVersion string          `json:"workerVersion,omitempty"`
	LastSeenAt    *string         `json:"lastSeenAt,omitempty"`
	InputSchema   json.RawMessage `json:"inputSchema,omitempty"`
	CreatedBy     string          `json:"createdBy"`
	CreatedAt     string          `json:"createdAt"`
	UpdatedAt     string          `json:"updatedAt"`
}

type JobVersionDTO struct {
	ID            string   `json:"id"`
	JobID         string   `json:"jobId"`
	Name          string   `json:"name"`
	Version       int      `json:"version"`
	Status        string   `json:"status"`
	Origin        string   `json:"origin,omitempty"`
	GitCommit     *string  `json:"gitCommit,omitempty"`
	Source        string   `json:"source"`
	Compiled      string   `json:"compiled,omitempty"`
	ContentHash   string   `json:"contentHash"`
	DeclaredSteps []string `json:"declaredSteps"`
	CreatedBy     string   `json:"createdBy"`
	PublishedBy   *string  `json:"publishedBy,omitempty"`
	PublishedAt   *string  `json:"publishedAt,omitempty"`
	CreatedAt     string   `json:"createdAt"`
}

type JobDetailResponse struct {
	Job     JobDTO        `json:"job"`
	Version JobVersionDTO `json:"version"`
}

type JobListResponse struct {
	Items      []JobDTO `json:"items"`
	TotalCount int      `json:"totalCount"`
}

type SyncJobRequest struct {
	CreateOnly  bool    `json:"-"`
	CreationID  string  `json:"-"`
	Source      string  `json:"source"`
	Compiled    string  `json:"compiled"`
	BaseVersion *int    `json:"baseVersion,omitempty"`
	Publish     bool    `json:"publish,omitempty"`
	Force       bool    `json:"force,omitempty"`
	Team        string  `json:"team,omitempty"`
	Origin      string  `json:"origin,omitempty"`
	GitCommit   *string `json:"gitCommit,omitempty"`
}

type SyncJobResponse struct {
	Job       JobDTO        `json:"job"`
	Version   JobVersionDTO `json:"version"`
	Created   bool          `json:"created"`
	Unchanged bool          `json:"unchanged,omitempty"`
}

type JobConflictResponse struct {
	Message             string  `json:"message"`
	ExpectedBaseVersion int     `json:"expectedBaseVersion"`
	RemoteLatestVersion int     `json:"remoteLatestVersion"`
	RemoteLiveVersion   *int    `json:"remoteLiveVersion,omitempty"`
	RemoteSource        string  `json:"remoteSource"`
	RemoteContentHash   string  `json:"remoteContentHash"`
	RemoteStatus        string  `json:"remoteStatus"`
	RemoteOrigin        string  `json:"remoteOrigin"`
	RemoteCreatedBy     string  `json:"remoteCreatedBy"`
	RemoteGitCommit     *string `json:"remoteGitCommit,omitempty"`
}

type TransitionJobStatusRequest struct {
	Status string `json:"status"`
}

type TestJobRequest struct {
	MockNango   map[string]job.MockNangoResponse `json:"mockNango,omitempty"`
	LiveNango   bool                             `json:"liveNango,omitempty"`
	Compiled    string                           `json:"compiled"`
	Source      string                           `json:"source,omitempty"`
	ThreadID    string                           `json:"threadId,omitempty"`
	Input       map[string]any                   `json:"input,omitempty"`
	Rulebook    string                           `json:"rulebook,omitempty"`
	Rule        string                           `json:"rule,omitempty"`
	TriggerType string                           `json:"triggerType,omitempty"`
	StepName    string                           `json:"stepName,omitempty"`
	MockHTTP    map[string]job.MockHTTPResponse  `json:"mockHttp,omitempty"`
	LiveHTTP    bool                             `json:"liveHttp,omitempty"`
	MockFused   map[string]job.MockFusedResponse `json:"mockFused,omitempty"`
	LiveFused   bool                             `json:"liveFused,omitempty"`
}

type TestJobResponse struct {
	NangoCalls       []job.NangoCallRecord `json:"nangoCalls"`
	Job              string                `json:"job"`
	DeclaredSteps    []string              `json:"declaredSteps"`
	DeclaredFusedOps []string              `json:"declaredFusedOps,omitempty"`
	Steps            []job.StepRecord      `json:"steps"`
	HTTPCalls        []job.HTTPCallRecord  `json:"httpCalls"`
	FusedCalls       []job.FusedCallRecord `json:"fusedCalls"`
	ExtractedRefs    map[string]string     `json:"extractedRefs,omitempty"`
	Output           json.RawMessage       `json:"output,omitempty"`
	DurationMs       int64                 `json:"durationMs"`
	Error            string                `json:"error,omitempty"`
}

// --- Management APIs ---

type preparedSyncJob struct {
	compiled  *job.Job
	source    string
	origin    string
	stepsJSON []byte
	hash      string
	now       time.Time
	verStatus string
	pubAt     *time.Time
	pubBy     *string
}

func (s *JobService) prepareSyncJobInput(actorID string, req SyncJobRequest) (*preparedSyncJob, int, any) {
	if strings.TrimSpace(req.Compiled) == "" {
		return nil, 400, map[string]string{"message": "compiled JavaScript is required"}
	}
	compiled, err := job.Compile(req.Compiled, s.limits)
	if err != nil {
		return nil, 400, map[string]any{"message": err.Error(), "errors": []string{err.Error()}}
	}
	source := req.Source
	if strings.TrimSpace(source) == "" {
		source = req.Compiled
	}
	stepsJSON, _ := json.Marshal(compiled.DeclaredSteps)
	now := time.Now().UTC()
	p := &preparedSyncJob{
		compiled:  compiled,
		source:    source,
		origin:    normalizeOrigin(req.Origin),
		stepsJSON: stepsJSON,
		hash:      calculateContentHash(source + "\x00" + req.Compiled),
		now:       now,
		verStatus: domain.JobVersionStatusDraft,
	}
	if req.Publish {
		p.verStatus = domain.JobVersionStatusLive
		p.pubAt = &now
		p.pubBy = &actorID
	}
	return p, 0, nil
}

func (s *JobService) lookupExistingJobForSync(ctx context.Context, companyID, name string, createOnly bool) (*domain.Job, *domain.JobVersion, int, any) {
	existing, latest, err := s.store.GetJobAndVersionByName(ctx, name, companyID, -1)
	if existing != nil && createOnly {
		return nil, nil, 409, map[string]string{"message": "A job with this name already exists"}
	}
	if err != nil && !errors.Is(err, domain.ErrJobNotFound) {
		return nil, nil, 500, map[string]string{"message": "Failed to look up job"}
	}
	if existing != nil && !postgres.TeamScopeFromContext(ctx).AllowsTeam(existing.TeamID) {
		return nil, nil, 403, map[string]string{"message": "Access denied: job belongs to another team"}
	}
	return existing, latest, 0, nil
}

func (s *JobService) checkNewJobPrereqs(ctx context.Context, companyID, jobName, reqTeam string) (string, int, any) {
	if as, ok := s.appStore(); ok {
		if regs, regErr := as.ListAppJobRegistrationsByName(ctx, companyID, jobName); regErr == nil && len(regs) > 0 {
			return "", 409, map[string]string{"message": fmt.Sprintf("An app job named %q is already registered in this workspace", jobName)}
		}
	}
	if s.planSvc != nil {
		if err := s.planSvc.CheckCompany(ctx, companyID); err != nil {
			return "", 500, map[string]string{"message": "Failed to verify Threadify license"}
		}
	}
	return s.resolveNewJobTeamID(ctx, companyID, reqTeam)
}

func (s *JobService) syncNewJob(ctx context.Context, companyID, actorID string, req SyncJobRequest, p *preparedSyncJob) (int, any) {
	teamID, teamStatus, teamErr := s.checkNewJobPrereqs(ctx, companyID, p.compiled.Name, req.Team)
	if teamStatus != 0 {
		return teamStatus, teamErr
	}
	var liveVer *int
	if req.Publish {
		v := 1
		liveVer = &v
	}
	wfModel := &domain.Job{
		ID:            createResourceID(req.CreationID),
		CompanyID:     companyID,
		TeamID:        teamID,
		Name:          p.compiled.Name,
		Description:   p.compiled.Description,
		LatestVersion: 1,
		LiveVersion:   liveVer,
		CreatedBy:     actorID,
		CreatedAt:     p.now,
		UpdatedAt:     p.now,
	}
	verModel := &domain.JobVersion{
		ID:                uuid.NewString(),
		JobID:             wfModel.ID,
		JobName:           wfModel.Name,
		Version:           1,
		Status:            p.verStatus,
		SourceTS:          p.source,
		CompiledJS:        req.Compiled,
		ContentHash:       p.hash,
		Origin:            p.origin,
		GitCommit:         req.GitCommit,
		DeclaredStepsJSON: p.stepsJSON,
		CreatedBy:         actorID,
		PublishedBy:       p.pubBy,
		PublishedAt:       p.pubAt,
		CreatedAt:         p.now,
	}
	if err := s.store.CreateWithVersion(ctx, wfModel, verModel); err != nil {
		if errors.Is(err, domain.ErrJobAlreadyExists) {
			return 409, map[string]string{"message": "A job with this name already exists; pull and retry"}
		}
		if status, ok := teams.HTTPStatus(err); ok {
			return status, map[string]string{"message": err.Error()}
		}
		s.logger.Error("create job failed", zap.Error(err))
		return 500, map[string]string{"message": "Failed to create job"}
	}
	s.compiledCache.Store(compiledCacheKey(companyID, wfModel.ID, wfModel.Name, verModel.Version), p.compiled)
	s.rememberTeamSlug(wfModel.TeamID, wfModel.TeamSlug)
	return 200, SyncJobResponse{
		Job:     toJobDTO(wfModel),
		Version: toJobVersionDTO(verModel, wfModel.Name),
		Created: true,
	}
}

func (s *JobService) syncUnchangedJob(ctx context.Context, actorID string, existing *domain.Job, latest *domain.JobVersion, req SyncJobRequest, now time.Time) (int, any) {
	if req.Publish && latest.Status != domain.JobVersionStatusLive {
		updatedWF, updatedVer, err := s.store.SetVersionStatus(ctx, existing.ID, latest.Version, domain.JobVersionStatusLive, &actorID, &now, true, existing.LiveVersion)
		if err != nil {
			return 500, map[string]string{"message": "Failed to publish existing draft job version"}
		}
		return 200, SyncJobResponse{
			Job:       toJobDTO(updatedWF),
			Version:   toJobVersionDTO(updatedVer, updatedWF.Name),
			Unchanged: false,
		}
	}
	return 200, SyncJobResponse{
		Job:       toJobDTO(existing),
		Version:   toJobVersionDTO(latest, existing.Name),
		Unchanged: true,
	}
}

func (s *JobService) syncUpdatedJob(ctx context.Context, companyID, actorID string, existing *domain.Job, req SyncJobRequest, p *preparedSyncJob) (int, any) {
	next := existing.LatestVersion + 1
	var liveVer *int
	if req.Publish {
		liveVer = &next
	}
	verModel := &domain.JobVersion{
		ID:                uuid.NewString(),
		JobID:             existing.ID,
		JobName:           existing.Name,
		Version:           next,
		Status:            p.verStatus,
		SourceTS:          p.source,
		CompiledJS:        req.Compiled,
		ContentHash:       p.hash,
		Origin:            p.origin,
		GitCommit:         req.GitCommit,
		DeclaredStepsJSON: p.stepsJSON,
		CreatedBy:         actorID,
		PublishedBy:       p.pubBy,
		PublishedAt:       p.pubAt,
		CreatedAt:         p.now,
	}
	updatedWF, updatedVer, err := s.store.UpdateAndCreateVersion(ctx, existing.ID, existing.LatestVersion, p.compiled.Description, next, liveVer, verModel, req.Publish)
	if err != nil {
		if strings.Contains(err.Error(), "concurrent update") {
			return 409, map[string]string{"message": "Job was updated by another process. Please pull and try again."}
		}
		return 500, map[string]string{"message": "Failed to update job"}
	}
	s.compiledCache.Store(compiledCacheKey(companyID, updatedWF.ID, updatedWF.Name, updatedVer.Version), p.compiled)
	s.rememberTeamSlug(updatedWF.TeamID, updatedWF.TeamSlug)
	return 200, SyncJobResponse{
		Job:     toJobDTO(updatedWF),
		Version: toJobVersionDTO(updatedVer, updatedWF.Name),
		Created: false,
	}
}

func (s *JobService) SyncJob(ctx context.Context, ownerID, companyID, actorID string, req SyncJobRequest) (int, any) {
	p, errStatus, errBody := s.prepareSyncJobInput(actorID, req)
	if errStatus != 0 {
		return errStatus, errBody
	}
	existing, latest, errStatus, errBody := s.lookupExistingJobForSync(ctx, companyID, p.compiled.Name, req.CreateOnly)
	if errStatus != 0 {
		return errStatus, errBody
	}
	if existing == nil {
		return s.syncNewJob(ctx, companyID, actorID, req, p)
	}
	if latest == nil {
		return 500, map[string]string{"message": "Failed to load latest job version"}
	}
	if !req.Force && req.BaseVersion != nil && *req.BaseVersion != existing.LatestVersion {
		return 409, JobConflictResponse{
			Message:             fmt.Sprintf("Job %q was updated to v%d since your last pull (v%d). Run `threadify job pull %s`, merge, and sync again, or pass --force.", existing.Name, existing.LatestVersion, *req.BaseVersion, existing.Name),
			ExpectedBaseVersion: *req.BaseVersion,
			RemoteLatestVersion: existing.LatestVersion,
			RemoteLiveVersion:   existing.LiveVersion,
			RemoteSource:        latest.SourceTS,
			RemoteContentHash:   latest.ContentHash,
			RemoteStatus:        latest.Status,
			RemoteOrigin:        latest.Origin,
			RemoteCreatedBy:     latest.CreatedBy,
			RemoteGitCommit:     latest.GitCommit,
		}
	}
	if latest.ContentHash == p.hash {
		return s.syncUnchangedJob(ctx, actorID, existing, latest, req, p.now)
	}
	return s.syncUpdatedJob(ctx, companyID, actorID, existing, req, p)
}

func jobLoadVersionError(err error) (int, any) {
	if errors.Is(err, domain.ErrJobNotFound) {
		return 404, map[string]string{"message": "Job version not found"}
	}
	return 500, map[string]string{"message": "Failed to load job version"}
}

func (s *JobService) loadJobAndVersionScoped(ctx context.Context, companyID, name string, targetVer int, requireLive bool) (*domain.Job, *domain.JobVersion, int, any) {
	wf, ver, err := s.store.GetJobAndVersionByName(ctx, name, companyID, targetVer)
	if err != nil && wf == nil {
		if errors.Is(err, domain.ErrJobNotFound) {
			return nil, nil, 404, map[string]string{"message": fmt.Sprintf("Job %q not found", name)}
		}
		return nil, nil, 500, map[string]string{"message": "Failed to load job"}
	}
	if !postgres.TeamScopeFromContext(ctx).AllowsTeam(wf.TeamID) {
		return nil, nil, 403, map[string]string{"message": "Access denied: job belongs to another team"}
	}
	if requireLive && (wf.LiveVersion == nil || *wf.LiveVersion <= 0) {
		return nil, nil, 404, map[string]string{"message": fmt.Sprintf("Job %q has no live published version", name)}
	}
	if err != nil || ver == nil {
		status, body := jobLoadVersionError(err)
		return nil, nil, status, body
	}
	return wf, ver, 0, nil
}

func validateJobStatusTransition(wf *domain.Job, ver *domain.JobVersion, version int, target string) (int, any) {
	if target == domain.JobVersionStatusArchived && wf.LiveVersion != nil && *wf.LiveVersion == version {
		return 400, map[string]string{"message": fmt.Sprintf("Version %d is live. Publish another version before archiving it.", version)}
	}
	if ver.Status == domain.JobVersionStatusArchived && target == domain.JobVersionStatusLive {
		return 0, nil
	}
	if ver.Status != domain.JobVersionStatusDraft && ver.Status != domain.JobVersionStatusReplaced && ver.Status != domain.JobVersionStatusLive {
		return 400, map[string]string{"message": fmt.Sprintf("Cannot transition job version from %q to %q", ver.Status, target)}
	}
	return 0, nil
}

func (s *JobService) TransitionStatus(ctx context.Context, companyID, actorID, name string, version int, target string) (int, any) {
	target = strings.ToLower(strings.TrimSpace(target))
	switch target {
	case domain.JobVersionStatusLive, domain.JobVersionStatusArchived:
	default:
		return 400, map[string]string{"message": "status must be live or archived"}
	}

	wf, ver, errStatus, errBody := s.loadJobAndVersionScoped(ctx, companyID, name, version, false)
	if errStatus != 0 {
		return errStatus, errBody
	}
	if vStatus, vBody := validateJobStatusTransition(wf, ver, version, target); vStatus != 0 {
		return vStatus, vBody
	}

	var pubAt *time.Time
	var pubBy *string
	setLive := false
	if target == domain.JobVersionStatusLive {
		if _, err := job.Compile(ver.CompiledJS, s.limits); err != nil {
			return 400, map[string]string{"message": fmt.Sprintf("Cannot publish invalid job: %v", err)}
		}
		now := time.Now().UTC()
		pubAt = &now
		pubBy = &actorID
		setLive = true
	}

	updatedWF, updatedVer, err := s.store.SetVersionStatus(ctx, wf.ID, version, target, pubBy, pubAt, setLive, wf.LiveVersion)
	if err != nil {
		return 500, map[string]string{"message": "Failed to update job status"}
	}
	return 200, JobDetailResponse{
		Job:     toJobDTO(updatedWF),
		Version: toJobVersionDTO(updatedVer, updatedWF.Name),
	}
}

func (s *JobService) applyJobListTeamFilter(ctx context.Context, companyID, team string) (context.Context, error) {
	if team == "" {
		return ctx, nil
	}
	var pool *pgxpool.Pool
	if p, ok := s.store.(interface{ Pool() *pgxpool.Pool }); ok {
		pool = p.Pool()
	}
	return postgres.ApplyTeamFilter(ctx, pool, companyID, &team)
}

func sortAndPaginateJobDTOs(dtos []JobDTO, needsSort bool, limit, offset int) []JobDTO {
	if needsSort {
		// Sort combined list deterministically by name.
		for i := 1; i < len(dtos); i++ {
			for j := i; j > 0 && dtos[j-1].Name > dtos[j].Name; j-- {
				dtos[j-1], dtos[j] = dtos[j], dtos[j-1]
			}
		}
	}
	if offset >= len(dtos) {
		return []JobDTO{}
	}
	end := offset + limit
	if end > len(dtos) {
		end = len(dtos)
	}
	return dtos[offset:end]
}

func (s *JobService) ListJobs(ctx context.Context, companyID, search, team string, limit, offset int) (int, any) {
	var err error
	ctx, err = s.applyJobListTeamFilter(ctx, companyID, team)
	if err != nil {
		return 500, map[string]string{"message": "Failed to filter by team"}
	}
	if offset < 0 {
		offset = 0
	}
	if limit <= 0 {
		limit = 50
	}
	items, total, err := s.store.ListJobsByCompany(ctx, companyID, domain.JobListOptions{
		Search: search,
		Limit:  limit + offset,
		Offset: 0,
	})
	if err != nil {
		return 500, map[string]string{"message": "Failed to list jobs"}
	}
	dtos := make([]JobDTO, 0, len(items))
	for _, wf := range items {
		dtos = append(dtos, toJobDTO(wf))
	}
	appDTOs := s.listAppJobDTOs(ctx, companyID, search)
	dtos = append(dtos, appDTOs...)
	totalCount := total + len(appDTOs)
	return 200, JobListResponse{
		Items:      sortAndPaginateJobDTOs(dtos, len(appDTOs) > 0, limit, offset),
		TotalCount: totalCount,
	}
}

func resolveGetJobVersionTarget(version *int, status string) (int, bool) {
	wantLive := (version == nil || *version <= 0) && strings.EqualFold(status, domain.JobVersionStatusLive)
	if version != nil && *version > 0 {
		return *version, wantLive
	}
	if wantLive {
		return 0, wantLive
	}
	return -1, wantLive
}

func (s *JobService) GetJob(ctx context.Context, companyID, name string, version *int, status string) (int, any) {
	targetVer, wantLive := resolveGetJobVersionTarget(version, status)
	wf, ver, errStatus, errBody := s.loadJobAndVersionScoped(ctx, companyID, name, targetVer, wantLive)
	if errStatus != 0 {
		return errStatus, errBody
	}
	return 200, JobDetailResponse{
		Job:     toJobDTO(wf),
		Version: toJobVersionDTO(ver, wf.Name),
	}
}

func (s *JobService) ListRuns(ctx context.Context, companyID string, filter domain.JobRunFilter) (int, any) {
	runs, err := s.store.ListRuns(ctx, companyID, filter)
	if err != nil {
		return 500, map[string]string{"message": "Failed to list job runs"}
	}
	if runs == nil {
		runs = []domain.JobRun{}
	}
	return 200, map[string]any{"runs": runs}
}

func jobThreadTeamsAllowed(ctx context.Context, teamIDs []string) bool {
	if len(teamIDs) == 0 {
		return true
	}
	scope := postgres.TeamScopeFromContext(ctx)
	for _, tid := range teamIDs {
		if scope.AllowsTeam(tid) {
			return true
		}
	}
	return false
}

func (s *JobService) loadTestJobThreadSnapshot(ctx context.Context, companyID string, req TestJobRequest) (job.ThreadSnapshot, int, any) {
	threadID := strings.TrimSpace(req.ThreadID)
	if threadID == "" {
		return job.ThreadSnapshot{
			ID:        "dry-run-thread",
			Rulebook:  req.Rulebook,
			Status:    domain.ThreadStatusActive.String(),
			StartedAt: time.Now().UTC().Format(time.RFC3339Nano),
			Refs:      map[string]string{},
			Tags:      []string{},
			Steps:     []job.Step{},
		}, 0, nil
	}
	if s.ledger == nil {
		return job.ThreadSnapshot{}, 503, map[string]string{"message": "Thread store unavailable"}
	}
	th, err := s.ledger.GetThread(ctx, threadID)
	if err != nil || th == nil || th.CompanyID != companyID {
		return job.ThreadSnapshot{}, 404, map[string]string{"message": fmt.Sprintf("Thread %q not found", req.ThreadID)}
	}
	if teamIDs, tErr := s.ledger.ThreadTeamIDs(ctx, th.ID); tErr == nil && !jobThreadTeamsAllowed(ctx, teamIDs) {
		return job.ThreadSnapshot{}, 403, map[string]string{"message": "Access denied: thread belongs to another team"}
	}
	steps, _ := s.ledger.ListThreadSteps(ctx, th.ID)
	return buildThreadSnapshot(th, steps), 0, nil
}

func (s *JobService) resolveTestJobTeam(ctx context.Context, companyID, jobName string) (jobTeam, int, any) {
	// A dry run executes as the synced job's team. A new job runs as
	// the caller's team (every user belongs to exactly one), or the default
	// team for admins, whose scope covers every team.
	scope := postgres.TeamScopeFromContext(ctx)
	team := jobTeam{ID: "-"} // no team: no secrets, global egress rules only
	if existing, lErr := s.store.GetByNameAndCompany(ctx, jobName, companyID); lErr == nil && existing != nil {
		if !scope.AllowsTeam(existing.TeamID) {
			return jobTeam{}, 403, map[string]string{"message": "Access denied: job belongs to another team"}
		}
		return s.teamFor(ctx, existing.TeamID, existing.TeamSlug), 0, nil
	}
	if !scope.All && len(scope.TeamIDs) > 0 {
		return s.teamFor(ctx, scope.TeamIDs[0], ""), 0, nil
	}
	if scope.All {
		if def := s.defaultTeam(ctx); def != "" {
			return s.teamFor(ctx, def, ""), 0, nil
		}
	}
	return team, 0, nil
}

// TestJob executes an unsynced compiled job in dry-run mode without
// mutating any live thread, ledger state, or job_runs table.
func (s *JobService) TestJob(ctx context.Context, companyID string, req TestJobRequest) (int, any) {
	if strings.TrimSpace(req.Compiled) == "" {
		return 400, map[string]string{"message": "compiled JavaScript is required"}
	}
	wf, err := job.Compile(req.Compiled, s.limits)
	if err != nil {
		return 400, map[string]any{"message": err.Error()}
	}
	snap, errStatus, errBody := s.loadTestJobThreadSnapshot(ctx, companyID, req)
	if errStatus != 0 {
		return errStatus, errBody
	}
	team, errStatus, errBody := s.resolveTestJobTeam(ctx, companyID, wf.Name)
	if errStatus != 0 {
		return errStatus, errBody
	}

	inputMap := req.Input
	if inputMap == nil {
		inputMap = map[string]any{}
	}
	trig := job.JobTriggerContext{
		Rulebook:    fallbackStr(req.Rulebook, snap.Rulebook),
		Rule:        req.Rule,
		TriggerType: fallbackStr(req.TriggerType, "manual"),
		EventID:     "dry-run-" + uuid.NewString(),
		StepName:    req.StepName,
	}

	res, runErr := wf.Run(ctx, job.RunInput{
		RunID:           "dry-" + uuid.NewString(),
		Attempt:         1,
		Version:         "0",
		Input:           inputMap,
		Trigger:         trig,
		Thread:          snap,
		MaxPayloadBytes: s.maxPayloadBytes(),
		DryRun:          true,
		LiveHTTP:        req.LiveHTTP,
		MockHTTP:        req.MockHTTP,
		LiveFused:       req.LiveFused,
		LiveNango:       req.LiveNango,
		MockNango:       req.MockNango,
		MockFused:       req.MockFused,
		HTTPConfig:      s.httpConfig(team),
	}, job.RunDeps{
		Secret:       s.secretResolver(team),
		ResolveFused: s.fusedResolver(companyID, team),
		CallNango:    s.nangoCaller(companyID, team),
	})

	resp := TestJobResponse{
		Job:              wf.Name,
		DeclaredSteps:    wf.DeclaredSteps,
		DeclaredFusedOps: wf.DeclaredFusedOps,
	}
	if res != nil {
		resp.Steps = res.Steps
		resp.HTTPCalls = res.HTTPCalls
		resp.FusedCalls = res.FusedCalls
		resp.NangoCalls = res.NangoCalls
		resp.ExtractedRefs = res.ExtractedRefs
		resp.Output = res.Output
		resp.DurationMs = res.DurationMs
	}
	if runErr != nil {
		resp.Error = runErr.Error()
	}
	return 200, resp
}

// --- Runtime Triggering & Worker Execution ---
//
// Durability model:
//   - A rule's ctx.triggerStep(...) becomes a job_runs row. On the step
//     path the row is written in the same transaction as the ruling (see
//     PrepareRuns + the step-commit CTE); other paths insert it right after.
//   - Workers claim a queued run with a lease (ClaimRun / ClaimDueRuns), so a run
//     executes at most once at a time even with several Engine replicas.
//   - A failed attempt is re-queued with exponential backoff until
//     domain.MaxJobRunAttempts; a worker that dies leaves an expired lease
//     that the sweeper reclaims. Steps already on the ledger are not re-executed.
//   - Triggers that can't dispatch are recorded as "skipped" runs.

// SetOutcomeHandler registers the callback fired when a run completes or fails for good.
func (s *JobService) SetOutcomeHandler(fn JobOutcomeFunc) {
	if s != nil {
		s.onOutcome = fn
	}
}

// jobDispatchBundleGetter is implemented by Postgres JobRepository
// to load job + live version + thread team IDs in one SQL round-trip.
type jobDispatchBundleGetter interface {
	GetDispatchBundleByNameAndCompany(ctx context.Context, name, companyID, threadID string) (*domain.Job, *domain.JobVersion, []string, error)
}

type cachedTeamSlug struct {
	slug      string
	expiresAt time.Time
}

const teamSlugCacheTTL = 30 * time.Second

// HandleTrigger records a rulebook trigger as a run and starts it. Used by
// trigger paths that don't commit through the step CTE (thread end, after
// timers, job outcomes).
func (s *JobService) HandleTrigger(ctx context.Context, ev domain.JobTriggerEvent) {
	if s == nil || s.store == nil || ev.IsShadow || ev.IsBacktest {
		return
	}
	if s.pool != nil {
		bgCtx := context.WithoutCancel(ctx)
		if s.pool.Submit(func(taskCtx context.Context) {
			s.EnqueueRuns(taskCtx, s.PrepareRuns(bgCtx, []domain.JobTriggerEvent{ev}))
		}) {
			return
		}
	}
	s.EnqueueRuns(ctx, s.PrepareRuns(ctx, []domain.JobTriggerEvent{ev}))
}

// PrepareRuns resolves rule triggers into queued runs (or skipped runs that
// explain why they can't dispatch) without writing anything. Shadow and
// backtest triggers produce nothing.
func (s *JobService) PrepareRuns(ctx context.Context, events []domain.JobTriggerEvent) []domain.JobRun {
	if s == nil || s.store == nil || len(events) == 0 {
		return nil
	}
	teamsByThread := make(map[string][]string, 1)
	teamsLoaded := make(map[string]bool, 1)
	runs := make([]domain.JobRun, 0, len(events))
	for _, ev := range events {
		if ev.IsShadow || ev.IsBacktest {
			continue
		}
		if run := s.prepareRun(ctx, ev, teamsByThread, teamsLoaded); run != nil {
			runs = append(runs, *run)
		}
	}
	return runs
}

func newInitialJobRun(ev domain.JobTriggerEvent, wfName string, now time.Time) *domain.JobRun {
	inputMap := ev.Input
	if inputMap == nil {
		inputMap = map[string]any{}
	}
	payloadJSON, err := json.Marshal(inputMap)
	if err != nil || len(payloadJSON) == 0 {
		payloadJSON = json.RawMessage(`{}`)
	}
	triggerType := fallbackStr(ev.TriggerType, "step")
	trigCtxJSON, _ := json.Marshal(job.JobTriggerContext{
		Rulebook:        fallbackStr(ev.RulebookName, ev.ThreadRulebookName),
		RulebookVersion: ev.RulebookVersion,
		Rule:            ev.Rule,
		TriggerType:     triggerType,
		EventID:         ev.EventID,
		StepName:        ev.StepName,
	})
	run := &domain.JobRun{
		ID:                 uuid.NewString(),
		CompanyID:          ev.CompanyID,
		Kind:               domain.JobKindHosted,
		JobName:            wfName,
		TriggerThreadID:    ev.ThreadID,
		TriggerType:        triggerType,
		TriggerEventID:     ev.EventID,
		TriggerPayloadJSON: payloadJSON,
		TriggerContextJSON: trigCtxJSON,
		CausationDepth:     ev.CausationDepth,
		Status:             domain.JobRunStatusQueued,
		MaxAttempts:        domain.MaxJobRunAttempts,
		RetryBackoffMs:     int(domain.DefaultJobRetryBackoff.Milliseconds()),
		CreatedAt:          now,
	}
	if ev.TriggerThreadWritable {
		tid := ev.ThreadID
		run.TargetThreadID = &tid
	}
	return run
}

func (s *JobService) newThreadTeamsGetter(
	ctx context.Context,
	threadID string,
	teamsByThread map[string][]string,
	teamsLoaded map[string]bool,
) func() []string {
	return func() []string {
		if teamsLoaded[threadID] {
			return teamsByThread[threadID]
		}
		var ids []string
		if s.ledger != nil {
			ids, _ = s.ledger.ThreadTeamIDs(ctx, threadID)
		}
		teamsByThread[threadID] = ids
		teamsLoaded[threadID] = true
		return ids
	}
}

func (s *JobService) skipPreparedRun(
	ctx context.Context,
	run *domain.JobRun,
	ev domain.JobTriggerEvent,
	wfName string,
	wf *domain.Job,
	version int,
	reason string,
	getThreadTeams func() []string,
) *domain.JobRun {
	run.Status = domain.JobRunStatusSkipped
	run.TargetThreadID = nil
	run.Error = reason
	if wf != nil {
		run.JobID = wf.ID
	}
	run.JobVersion = version
	// A skipped run belongs to the team that owns the triggering rule/thread,
	// so the people who wrote the rule can see why nothing happened.
	run.TeamID = ev.TeamID
	if run.TeamID == "" {
		if threadTeams := getThreadTeams(); len(threadTeams) > 0 {
			run.TeamID = threadTeams[0]
		}
	}
	if run.TeamID == "" {
		run.TeamID = s.defaultTeam(ctx)
	}
	s.logger.Warn("job trigger skipped",
		zap.String("thread_id", ev.ThreadID),
		zap.String("job", wfName),
		zap.String("rule", ev.Rule),
		zap.String("reason", reason),
	)
	if run.TeamID == "" {
		return nil
	}
	return run
}

func (s *JobService) lookupJobForDispatch(
	ctx context.Context,
	ev domain.JobTriggerEvent,
	wfName string,
	teamsByThread map[string][]string,
	teamsLoaded map[string]bool,
) (*domain.Job, *domain.JobVersion, error) {
	bundler, ok := s.store.(jobDispatchBundleGetter)
	if !ok {
		wfRecord, err := s.store.GetByNameAndCompany(ctx, wfName, ev.CompanyID)
		return wfRecord, nil, err
	}
	threadQueryID := ""
	_, isRepoLedger := s.ledger.(*ThreadJobLedger)
	if (s.ledger == nil || isRepoLedger) && !teamsLoaded[ev.ThreadID] && ev.TeamID == "" {
		threadQueryID = ev.ThreadID
	}
	wfRecord, ver, bundledTeams, err := bundler.GetDispatchBundleByNameAndCompany(ctx, wfName, ev.CompanyID, threadQueryID)
	if err != nil {
		return nil, nil, err
	}
	if threadQueryID != "" {
		teamsByThread[ev.ThreadID] = bundledTeams
		teamsLoaded[ev.ThreadID] = true
	}
	return wfRecord, ver, nil
}

func (s *JobService) applyHostedJobRunConfig(ctx context.Context, run *domain.JobRun, wfRecord *domain.Job, ver *domain.JobVersion, compiled *job.Job, now time.Time) {
	run.TeamID = wfRecord.TeamID
	if run.TeamID == "" {
		run.TeamID = s.defaultTeam(ctx)
	}
	run.Kind = domain.JobKindHosted
	run.JobID = wfRecord.ID
	run.JobVersion = ver.Version
	timeout := compiled.Timeout
	if timeout <= 0 {
		timeout = s.defaultTimeout()
	}
	deadline := now.Add(timeout)
	run.DeadlineAt = &deadline
	if compiled.RetryAttempts > 0 {
		run.MaxAttempts = compiled.RetryAttempts
	}
	if compiled.RetryBackoff > 0 {
		run.RetryBackoffMs = int(compiled.RetryBackoff.Milliseconds())
	}
}

func (s *JobService) loadLiveHostedJobVersion(ctx context.Context, wfRecord *domain.Job, ver *domain.JobVersion, wfName string) (*domain.JobVersion, bool) {
	if ver != nil {
		return ver, true
	}
	loaded, err := s.store.GetVersion(ctx, wfRecord.ID, *wfRecord.LiveVersion)
	if err != nil && !errors.Is(err, domain.ErrJobNotFound) {
		s.logger.Error("failed to load live job version", zap.String("job", wfName), zap.Error(err))
		return nil, false
	}
	return loaded, true
}

func (s *JobService) finalizeHostedJobRun(
	ctx context.Context,
	run *domain.JobRun,
	ev domain.JobTriggerEvent,
	wfRecord *domain.Job,
	ver *domain.JobVersion,
	wfName string,
	now time.Time,
	getThreadTeams func() []string,
	skip func(*domain.Job, int, string) *domain.JobRun,
) *domain.JobRun {
	s.rememberTeamSlug(wfRecord.TeamID, wfRecord.TeamSlug)
	if wfRecord.LiveVersion == nil || *wfRecord.LiveVersion <= 0 {
		return skip(wfRecord, 0, fmt.Sprintf("job %q has no live published version", wfName))
	}
	if wfRecord.TeamID != "" && ev.TeamID != wfRecord.TeamID && !teamMatches(wfRecord.TeamID, ev.TeamID, getThreadTeams()) {
		return skip(wfRecord, *wfRecord.LiveVersion, fmt.Sprintf("job %q belongs to a team the triggering thread isn't in", wfName))
	}
	ver, ok := s.loadLiveHostedJobVersion(ctx, wfRecord, ver, wfName)
	if !ok {
		return nil
	}
	if ver == nil || ver.Status != domain.JobVersionStatusLive {
		return skip(wfRecord, *wfRecord.LiveVersion, fmt.Sprintf("job %q live version v%d is unavailable", wfName, *wfRecord.LiveVersion))
	}
	compiled, err := s.compileCached(wfRecord.CompanyID, wfRecord.ID, wfRecord.Name, ver.Version, ver.CompiledJS)
	if err != nil {
		return skip(wfRecord, ver.Version, fmt.Sprintf("job %q v%d failed to compile: %v", wfName, ver.Version, err))
	}
	s.applyHostedJobRunConfig(ctx, run, wfRecord, ver, compiled, now)
	return run
}

func (s *JobService) prepareRun(
	ctx context.Context,
	ev domain.JobTriggerEvent,
	teamsByThread map[string][]string,
	teamsLoaded map[string]bool,
) *domain.JobRun {
	wfName := strings.TrimSpace(ev.JobName)
	if ev.CompanyID == "" || ev.ThreadID == "" || wfName == "" || ev.EventID == "" {
		return nil
	}
	now := time.Now().UTC()
	run := newInitialJobRun(ev, wfName, now)
	getThreadTeams := s.newThreadTeamsGetter(ctx, ev.ThreadID, teamsByThread, teamsLoaded)
	skip := func(wf *domain.Job, version int, reason string) *domain.JobRun {
		return s.skipPreparedRun(ctx, run, ev, wfName, wf, version, reason, getThreadTeams)
	}
	if ev.CausationDepth >= domain.MaxJobCausationDepth {
		return skip(nil, 0, fmt.Sprintf("causation depth limit (%d) reached; possible job feedback loop", domain.MaxJobCausationDepth))
	}
	wfRecord, ver, err := s.lookupJobForDispatch(ctx, ev, wfName, teamsByThread, teamsLoaded)
	if err != nil {
		if errors.Is(err, domain.ErrJobNotFound) {
			if appRun, handled := s.prepareAppRun(ctx, run, ev, wfName, now, getThreadTeams, skip); handled {
				return appRun
			}
			return skip(nil, 0, fmt.Sprintf("job %q does not exist", wfName))
		}
		s.logger.Error("failed to look up triggered job", zap.String("job", wfName), zap.Error(err))
		return nil
	}
	return s.finalizeHostedJobRun(ctx, run, ev, wfRecord, ver, wfName, now, getThreadTeams, skip)
}

// EnqueueRuns stores prepared runs (idempotent per trigger event) and starts the queued ones.
func (s *JobService) EnqueueRuns(ctx context.Context, runs []domain.JobRun) {
	if s == nil || s.store == nil || len(runs) == 0 {
		return
	}
	createdSet, err := s.store.CreateRunsIfAbsentBatch(ctx, runs)
	if err != nil {
		s.logger.Error("failed to batch record job runs", zap.Int("count", len(runs)), zap.Error(err))
		return
	}
	for i := range runs {
		if createdSet[runs[i].ID] && runs[i].Status == domain.JobRunStatusQueued {
			if runs[i].Kind == domain.JobKindApp {
				s.kickAppRun(runs[i])
			} else {
				s.submit(runs[i].ID)
			}
		}
	}
}

// KickRuns starts runs that were already written (e.g. by the step-commit CTE).
// Runs that aren't queued, or were claimed elsewhere, are ignored.
func (s *JobService) KickRuns(runs []domain.JobRun) {
	if s == nil || s.store == nil {
		return
	}
	for _, run := range runs {
		if run.Status == domain.JobRunStatusQueued {
			if run.Kind == domain.JobKindApp {
				s.kickAppRun(run)
			} else {
				s.submit(run.ID)
			}
		}
	}
}

// submit schedules a claim-and-execute of runID. When the pool is saturated
// the run stays queued and the sweeper picks it up.
func (s *JobService) submit(runID string) {
	task := func(taskCtx context.Context) {
		run, err := s.store.ClaimRun(taskCtx, runID, jobRunLease)
		if err != nil {
			s.logger.Error("failed to claim job run", zap.String("run_id", runID), zap.Error(err))
			return
		}
		if run == nil {
			return
		}
		s.executeClaimed(taskCtx, run)
	}
	if s.pool != nil {
		if !s.pool.Submit(task) {
			s.logger.Warn("job worker pool full; run stays queued for the sweeper", zap.String("run_id", runID))
		}
		return
	}
	go task(context.Background())
}

func (s *JobService) validateClaimedHostedRun(ctx context.Context, run *domain.JobRun) bool {
	if run.Kind == domain.JobKindApp {
		return false
	}
	if run.DeadlineAt != nil && !time.Now().UTC().Before(*run.DeadlineAt) {
		s.finishRunWithOutput(ctx, run, nil, errors.New("job run timed out"), false)
		return false
	}
	maxAttempts := effectiveMaxAttempts(run)
	if run.AttemptCount > maxAttempts {
		s.finishRunWithOutput(ctx, run, nil, fmt.Errorf("job %q exhausted %d attempts", run.JobName, maxAttempts), false)
		return false
	}
	if run.JobID == "" {
		s.finishRunWithOutput(ctx, run, nil, fmt.Errorf("job %q does not exist", run.JobName), false)
		return false
	}
	return true
}

func (s *JobService) loadCompiledForRun(ctx context.Context, run *domain.JobRun) (*job.Job, bool) {
	// Job versions are immutable once created, so a cache hit on
	// (CompanyID, JobID, JobVersion) is safe across all replicas
	// without re-querying job_versions on every run.
	if compiled, ok := s.lookupCompiled(run.CompanyID, run.JobID, run.JobName, run.JobVersion); ok {
		return compiled, true
	}
	ver, err := s.store.GetVersion(ctx, run.JobID, run.JobVersion)
	if err != nil || ver == nil {
		if err == nil {
			err = fmt.Errorf("job %q v%d not found", run.JobName, run.JobVersion)
		}
		s.finishRunWithOutput(ctx, run, nil, fmt.Errorf("load job version: %w", err), !errors.Is(err, domain.ErrJobNotFound))
		return nil, false
	}
	compiled, compErr := s.compileCached(run.CompanyID, run.JobID, run.JobName, ver.Version, ver.CompiledJS)
	if compErr != nil {
		s.finishRunWithOutput(ctx, run, nil, fmt.Errorf("compile job: %w", compErr), false)
		return nil, false
	}
	return compiled, true
}

func decodeJobRunTriggerAndInput(run *domain.JobRun) (job.JobTriggerContext, map[string]any) {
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
	return trig, inputMap
}

// executeClaimed runs a leased run with the job version it was triggered with.
func (s *JobService) executeClaimed(ctx context.Context, run *domain.JobRun) {
	if !s.validateClaimedHostedRun(ctx, run) {
		return
	}
	compiled, ok := s.loadCompiledForRun(ctx, run)
	if !ok {
		return
	}
	trig, inputMap := decodeJobRunTriggerAndInput(run)
	runCtx := ctx
	var cancel context.CancelFunc
	if run.DeadlineAt != nil {
		runCtx, cancel = context.WithDeadline(ctx, *run.DeadlineAt)
		defer cancel()
	}
	out, runErr := s.runJob(runCtx, compiled, run, trig, inputMap)
	if runErr != nil && run.DeadlineAt != nil && !time.Now().UTC().Before(*run.DeadlineAt) && ctx.Err() == nil {
		s.finishRunWithOutput(ctx, run, nil, errors.New("job run timed out"), false)
		return
	}
	s.finishRunWithOutput(ctx, run, out, runErr, true)
}

// executeRun runs one attempt of a job and records its outcome. Kept for
// callers that already hold a compiled job (tests, manual tooling).
func (s *JobService) executeRun(ctx context.Context, wf *job.Job, run *domain.JobRun, ev job.JobTriggerContext, inputMap map[string]any) {
	out, runErr := s.runJob(ctx, wf, run, ev, inputMap)
	s.finishRunWithOutput(ctx, run, out, runErr, true)
}

func (s *JobService) runJob(ctx context.Context, wf *job.Job, run *domain.JobRun, ev job.JobTriggerContext, inputMap map[string]any) (json.RawMessage, error) {
	if s.ledger == nil {
		return nil, errors.New("job ledger unavailable")
	}
	triggerThread, err := s.ledger.GetThread(ctx, run.TriggerThreadID)
	if err != nil || triggerThread == nil {
		if err == nil {
			err = errors.New("trigger thread not found")
		}
		return nil, err
	}

	targetThreadID, ownerID, err := s.resolveTargetThread(ctx, wf.Name, run, triggerThread)
	if err != nil {
		return nil, err
	}

	steps, _ := s.ledger.ListThreadSteps(ctx, triggerThread.ID)
	snap := buildThreadSnapshot(triggerThread, steps)
	team := s.teamForRun(ctx, run)

	deps := job.RunDeps{
		Secret:       s.secretResolver(team),
		ResolveFused: s.fusedResolver(run.CompanyID, team),
		CallNango:    s.nangoCaller(run.CompanyID, team),
		LoadStep: func(stepCtx context.Context, seq int, stepName, idempKey string) (bool, json.RawMessage, error) {
			if run.FirstStart {
				return false, nil, nil
			}
			return s.loadCheckpoint(stepCtx, targetThreadID, run.ID, seq, stepName, idempKey)
		},
		SaveStep: func(stepCtx context.Context, rec job.StepRecord) error {
			return s.saveCheckpointAndRecord(stepCtx, wf.Name, run, ev, targetThreadID, ownerID, rec)
		},
	}

	res, runErr := wf.Run(ctx, job.RunInput{
		RunID:           run.ID,
		Attempt:         run.AttemptCount,
		Version:         fmt.Sprintf("%d", run.JobVersion),
		Input:           inputMap,
		Trigger:         ev,
		Thread:          snap,
		MaxPayloadBytes: s.maxPayloadBytes(),
		HTTPConfig:      s.httpConfig(team),
	}, deps)
	if res == nil {
		return nil, runErr
	}
	return res.Output, runErr
}

// finishRun records an attempt's outcome without a return value (backwards-compatible wrapper).
func (s *JobService) finishRun(ctx context.Context, run *domain.JobRun, runErr error, retryable bool) {
	s.finishRunWithOutput(ctx, run, nil, runErr, retryable)
}

func effectiveMaxAttempts(run *domain.JobRun) int {
	if run != nil && run.MaxAttempts > 0 {
		return run.MaxAttempts
	}
	return domain.MaxJobRunAttempts
}

func jobRetryDelayForRun(run *domain.JobRun) time.Duration {
	attempt := 1
	if run != nil && run.AttemptCount > 0 {
		attempt = run.AttemptCount
	}
	base := jobRetryBase
	if run != nil && run.RetryBackoffMs > 0 {
		base = time.Duration(run.RetryBackoffMs) * time.Millisecond
	}
	d := base
	for i := 1; i < attempt && d < jobRetryMax; i++ {
		d *= 2
	}
	if d > jobRetryMax {
		d = jobRetryMax
	}
	return d
}

func (s *JobService) markRunTerminalStatus(writeCtx context.Context, run *domain.JobRun, status, errMsg string, output json.RawMessage, logMsg string) bool {
	if as, hasAppStore := s.appStore(); hasAppStore {
		updated, err := as.MarkRunCompletedWithOutput(writeCtx, run.ID, run.LeaseToken, status, errMsg, output)
		if err != nil {
			s.logger.Error(logMsg, zap.String("run_id", run.ID), zap.Error(err))
			return false
		}
		return updated
	}
	if err := s.store.MarkRunCompleted(writeCtx, run.ID, status, errMsg); err != nil {
		s.logger.Error(logMsg, zap.String("run_id", run.ID), zap.Error(err))
		return false
	}
	return true
}

func (s *JobService) persistRunRetry(writeCtx context.Context, run *domain.JobRun, msg string, next time.Time) bool {
	if as, hasAppStore := s.appStore(); hasAppStore {
		updated, err := as.ScheduleRunRetryFenced(writeCtx, run.ID, run.LeaseToken, msg, next)
		if err != nil {
			s.logger.Error("failed to schedule job retry", zap.String("run_id", run.ID), zap.Error(err))
			return false
		}
		return updated
	}
	if err := s.store.ScheduleRunRetry(writeCtx, run.ID, msg, next); err != nil {
		s.logger.Error("failed to schedule job retry", zap.String("run_id", run.ID), zap.Error(err))
		return false
	}
	return true
}

func (s *JobService) tryScheduleRunRetry(ctx, writeCtx context.Context, run *domain.JobRun, msg string, runErr error, retryable bool) (bool, bool) {
	if !retryable || run.AttemptCount >= effectiveMaxAttempts(run) || ctx.Err() != nil {
		return false, false
	}
	next := time.Now().UTC().Add(jobRetryDelayForRun(run))
	if run.DeadlineAt != nil && !next.Before(*run.DeadlineAt) {
		// Next retry would land after the run deadline; fail immediately.
		return false, false
	}
	if !s.persistRunRetry(writeCtx, run, msg, next) {
		return true, false
	}
	s.logger.Warn("job run attempt failed; retrying",
		zap.String("job", run.JobName),
		zap.String("run_id", run.ID),
		zap.Int("attempt", run.AttemptCount),
		zap.Time("next_attempt_at", next),
		zap.Error(runErr),
	)
	return true, true
}

// finishRunWithOutput records an attempt's outcome: completed (with optional JSON output),
// re-queued with backoff, or failed for good after the last attempt or on NonRetryableError.
func (s *JobService) finishRunWithOutput(ctx context.Context, run *domain.JobRun, output json.RawMessage, runErr error, retryable bool) bool {
	// Outcome writes must land even when the job context is cancelled at shutdown.
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()

	if runErr == nil {
		if !s.markRunTerminalStatus(writeCtx, run, domain.JobRunStatusCompleted, "", output, "failed to mark job run completed") {
			return false
		}
		run.Status = domain.JobRunStatusCompleted
		run.Error = ""
		run.OutputJSON = output
		s.notifyOutcome(writeCtx, *run)
		return true
	}

	if job.IsNonRetryable(runErr) {
		retryable = false
	}
	msg := runErr.Error()
	if handled, ok := s.tryScheduleRunRetry(ctx, writeCtx, run, msg, runErr, retryable); handled {
		return ok
	}
	if retryable && ctx.Err() != nil {
		// Shutting down: give the attempt back instead of burning it.
		if as, hasAppStore := s.appStore(); hasAppStore {
			_, _ = as.ReleaseRunWithoutAttempt(writeCtx, run.ID, run.LeaseToken, msg)
		} else {
			_ = s.store.ScheduleRunRetry(writeCtx, run.ID, msg, time.Now().UTC())
		}
		return true
	}
	if !s.markRunTerminalStatus(writeCtx, run, domain.JobRunStatusFailed, msg, nil, "failed to mark job run failed") {
		return false
	}
	s.logger.Warn("job run failed",
		zap.String("job", run.JobName),
		zap.String("run_id", run.ID),
		zap.Int("attempts", run.AttemptCount),
		zap.Error(runErr),
	)
	run.Status = domain.JobRunStatusFailed
	run.Error = msg
	s.notifyOutcome(writeCtx, *run)
	return true
}

func jobRetryDelay(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	d := jobRetryBase
	for i := 1; i < attempt && d < jobRetryMax; i++ {
		d *= 2
	}
	if d > jobRetryMax {
		d = jobRetryMax
	}
	return d
}

func (s *JobService) notifyOutcome(ctx context.Context, run domain.JobRun) {
	if s.onOutcome == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			s.logger.Error("job outcome handler panicked", zap.Any("panic", r), zap.String("run_id", run.ID))
		}
	}()
	s.onOutcome(ctx, run)
}

// --- Sweeper ---

// Start runs the background sweeper that executes queued, retrying and
// orphaned runs. Safe to call more than once.
func (s *JobService) Start() {
	if s == nil || s.store == nil {
		return
	}
	s.sweepMu.Lock()
	defer s.sweepMu.Unlock()
	if s.sweepStop != nil {
		return
	}
	s.sweepStop = make(chan struct{})
	s.sweepDone = make(chan struct{})
	go s.sweepLoop(s.sweepStop, s.sweepDone)
}

// Stop halts the sweeper and waits for its current pass.
func (s *JobService) Stop(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.stopAppJobWakeSub()
	s.sweepMu.Lock()
	stop, done := s.sweepStop, s.sweepDone
	s.sweepStop, s.sweepDone = nil, nil
	s.sweepMu.Unlock()
	if stop == nil {
		return nil
	}
	close(stop)
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *JobService) sweepLoop(stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	ticker := time.NewTicker(jobSweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(context.Background(), jobSweepInterval)
			s.SweepOnce(ctx)
			cancel()
		}
	}
}

// SweepOnce expires timed-out runs, claims due hosted runs, and claims due
// app job runs for locally connected workers. It returns how many runs it claimed.
func (s *JobService) SweepOnce(ctx context.Context) int {
	if as, ok := s.appStore(); ok {
		expired, err := as.ExpireTimedOutRuns(ctx, jobSweepBatch)
		if err != nil {
			s.logger.Error("job sweeper failed to expire timed-out runs", zap.Error(err))
		} else {
			for i := range expired {
				s.notifyOutcome(ctx, expired[i])
			}
		}
	}
	runs, err := s.store.ClaimDueRuns(ctx, jobSweepBatch, jobRunLease)
	if err != nil {
		s.logger.Error("job sweeper failed to claim runs", zap.Error(err))
		return 0
	}
	for i := range runs {
		run := runs[i]
		task := func(taskCtx context.Context) { s.executeClaimed(taskCtx, &run) }
		if s.pool == nil || !s.pool.Submit(task) {
			// Already leased to us: run it here rather than giving it back.
			task(context.Background())
		}
	}
	appClaimed := s.sweepLocalAppJobs(ctx)
	return len(runs) + appClaimed
}

// --- Retry, causation, teams, secrets, egress ---

// RetryRun puts a failed run back in the queue with a fresh attempt budget.
// It continues the same run: steps already on the ledger are not repeated.
func (s *JobService) RetryRun(ctx context.Context, companyID, runID string) (int, any) {
	if s == nil || s.store == nil {
		return 503, map[string]string{"message": "Jobs unavailable"}
	}
	trimmedID := strings.TrimSpace(runID)
	run, priorStatus, err := s.store.RequeueFailedRunScoped(ctx, companyID, trimmedID)
	switch {
	case errors.Is(err, domain.ErrJobRunNotFound):
		return 404, map[string]string{"message": "Job run not found"}
	case errors.Is(err, domain.ErrJobRunNotFailed):
		return 409, map[string]string{"message": fmt.Sprintf("Run is %s; only failed runs with an existing job can be retried", priorStatus)}
	case err != nil:
		s.logger.Error("failed to requeue job run", zap.String("run_id", runID), zap.Error(err))
		return 500, map[string]string{"message": "Failed to retry job run"}
	}
	if run.Kind == domain.JobKindApp {
		s.kickAppRun(*run)
	} else {
		s.submit(run.ID)
	}
	return 200, map[string]any{"run": run}
}

// ThreadCausationDepth is the causation depth for events on threadID: one more
// than the deepest job run that wrote to it, or 0.
func (s *JobService) ThreadCausationDepth(ctx context.Context, threadID string) int {
	if s == nil || s.store == nil || threadID == "" {
		return 0
	}
	depth, found, err := s.store.MaxCausationDepthForThread(ctx, threadID)
	if err != nil || !found {
		return 0
	}
	return depth + 1
}

func (s *JobService) defaultTeam(ctx context.Context) string {
	s.defaultTeamMu.Lock()
	defer s.defaultTeamMu.Unlock()
	if s.defaultTeamID != "" {
		return s.defaultTeamID
	}
	id, err := s.store.DefaultTeamID(ctx)
	if err != nil {
		s.logger.Warn("failed to load default team", zap.Error(err))
		return ""
	}
	s.defaultTeamID = id
	return id
}

// jobTeam identifies the team a job runs as, for secrets and egress.
type jobTeam struct {
	ID        string
	Slug      string
	IsDefault bool
}

func (s *JobService) teamFor(ctx context.Context, teamID, slug string) jobTeam {
	def := s.defaultTeam(ctx)
	return jobTeam{ID: teamID, Slug: slug, IsDefault: teamID == "" || (def != "" && teamID == def)}
}

func (s *JobService) rememberTeamSlug(teamID, slug string) {
	if teamID == "" {
		return
	}
	s.teamSlugCache.Store(teamID, cachedTeamSlug{
		slug:      slug,
		expiresAt: time.Now().Add(teamSlugCacheTTL),
	})
}

func (s *JobService) teamForRun(ctx context.Context, run *domain.JobRun) jobTeam {
	slug := ""
	if run.TeamID != "" {
		if v, ok := s.teamSlugCache.Load(run.TeamID); ok {
			entry := v.(cachedTeamSlug)
			if time.Now().Before(entry.expiresAt) {
				return s.teamFor(ctx, run.TeamID, entry.slug)
			}
		}
		if wf, err := s.store.GetByNameAndCompany(ctx, run.JobName, run.CompanyID); err == nil && wf != nil && wf.TeamID == run.TeamID {
			slug = wf.TeamSlug
			s.rememberTeamSlug(wf.TeamID, slug)
		}
	}
	return s.teamFor(ctx, run.TeamID, slug)
}

func lookupTeamMap[T any](m map[string]T, team jobTeam) (T, bool) {
	var zero T
	if len(m) == 0 {
		return zero, false
	}
	for _, key := range []string{team.ID, team.Slug} {
		if key == "" {
			continue
		}
		if v, ok := m[key]; ok {
			return v, true
		}
		// Viper lowercases YAML map keys.
		if v, ok := m[strings.ToLower(key)]; ok {
			return v, true
		}
	}
	return zero, false
}

// secretResolver resolves ctx.secret(name) for a team: the team's own secrets
// first, then installation-wide secrets only for the default team (or every
// team when jobs.share_global_secrets is true).
func (s *JobService) secretResolver(team jobTeam) func(string) (string, bool) {
	return func(name string) (string, bool) {
		if name == "" {
			return "", false
		}
		if secrets, ok := lookupTeamMap(s.cfg.TeamSecrets, team); ok {
			if v, ok := secrets[name]; ok {
				return v, true
			}
			if v, ok := secrets[strings.ToLower(name)]; ok {
				return v, true
			}
		}
		if team.Slug != "" {
			envName := "THREADIFY_WF_TEAM_" + sanitizeSecretEnv(team.Slug) + "_SECRET_" + sanitizeSecretEnv(name)
			if v, ok := os.LookupEnv(envName); ok {
				return v, true
			}
		}
		if !team.IsDefault && !s.cfg.ShareGlobalSecrets {
			return "", false
		}
		return s.resolveGlobalSecret(name)
	}
}

func (s *JobService) resolveGlobalSecret(name string) (string, bool) {
	if s.cfg.Secrets != nil {
		if v, ok := s.cfg.Secrets[name]; ok {
			return v, true
		}
		// Viper normalizes YAML map keys to lowercase when unmarshaling config.yaml.
		if v, ok := s.cfg.Secrets[strings.ToLower(name)]; ok {
			return v, true
		}
	}
	for _, allowed := range s.cfg.AllowedSecretEnv {
		if strings.EqualFold(allowed, name) {
			return os.LookupEnv(name)
		}
	}
	envName := "THREADIFY_WF_SECRET_" + sanitizeSecretEnv(name)
	return os.LookupEnv(envName)
}

// httpConfig builds the ctx.http(...) egress policy for a team.
func (s *JobService) httpConfig(team jobTeam) job.HTTPConfig {
	hosts := append([]string(nil), s.cfg.HTTP.AllowedHosts...)
	if extra, ok := lookupTeamMap(s.cfg.HTTP.TeamAllowedHosts, team); ok {
		hosts = append(hosts, extra...)
	}
	return job.HTTPConfig{
		Egress: &job.EgressPolicy{
			AllowedHosts:         hosts,
			AllowPrivateNetworks: s.cfg.HTTP.AllowPrivateNetworks,
		},
	}
}

func (s *JobService) nangoCaller(companyID string, team jobTeam) func(context.Context, job.NangoAction) (job.NangoResponse, error) {
	return func(ctx context.Context, req job.NangoAction) (job.NangoResponse, error) {
		if s.nangoSvc == nil {
			return job.NangoResponse{}, errors.New("Nango connector service is not configured")
		}
		return s.nangoSvc.CallAction(ctx, companyID, team.ID, req)
	}
}

func (s *JobService) fusedResolver(companyID string, team jobTeam) func(context.Context) (job.FusedTargetConfig, error) {
	return func(ctx context.Context) (job.FusedTargetConfig, error) {
		if s.fusedSvc == nil {
			return job.FusedTargetConfig{}, errors.New("Fused connector service is not configured")
		}
		teamID := team.ID
		if teamID == "-" {
			teamID = ""
		}
		creds, err := s.fusedSvc.ResolveRuntimeCredentials(ctx, companyID, teamID)
		if err != nil {
			return job.FusedTargetConfig{}, err
		}
		var allowed []string
		if parsed, pErr := url.Parse(creds.EngineURL); pErr == nil && parsed.Hostname() != "" {
			// Explicitly allowlist the admin-configured Fused Engine host while enforcing
			// DNS-rebinding and cloud-metadata SSRF protections via EgressPolicy.
			allowed = []string{parsed.Hostname()}
		}
		return job.FusedTargetConfig{
			EngineURL:       creds.EngineURL,
			ActiveVersionID: creds.ActiveVersionID,
			ExecutionToken:  creds.ExecutionToken,
			HTTPConfig: job.HTTPConfig{
				Egress: &job.EgressPolicy{
					AllowedHosts:         allowed,
					AllowPrivateNetworks: s.cfg.HTTP.AllowPrivateNetworks,
				},
			},
		}, nil
	}
}

func (s *JobService) resolveTargetThread(ctx context.Context, jobName string, run *domain.JobRun, triggerThread *domain.Thread) (string, string, error) {
	ownerID := triggerThread.OwnerID
	if ownerID == "" {
		ownerID = "job:" + jobName
	}
	if run.TargetThreadID != nil && *run.TargetThreadID != "" {
		if *run.TargetThreadID != triggerThread.ID || !run.FirstStart || writableThread(triggerThread) == nil {
			return *run.TargetThreadID, ownerID, nil
		}
	}
	if writableThread(triggerThread) == nil {
		_ = s.store.SetRunTargetThread(ctx, run.ID, triggerThread.ID)
		tid := triggerThread.ID
		run.TargetThreadID = &tid
		return triggerThread.ID, ownerID, nil
	}
	childID, err := s.ledger.CreateLinkedChildThread(ctx, triggerThread, jobName, run.TeamID)
	if err != nil {
		return "", "", fmt.Errorf("create linked child thread for sealed parent %s: %w", triggerThread.ID, err)
	}
	_ = s.store.SetRunTargetThread(ctx, run.ID, childID)
	run.TargetThreadID = &childID
	return childID, ownerID, nil
}

func (s *JobService) fetchCheckpointSources(ctx context.Context, targetThreadID, runID string, seq int, stepName, idempKey string) (bool, json.RawMessage, bool, *domain.JobRunStep, error) {
	if tl, ok := s.ledger.(*ThreadJobLedger); ok && tl != nil && tl.wfRepo != nil {
		return tl.wfRepo.LoadCheckpointFromLedgerAndSteps(ctx, targetThreadID, runID, seq, stepName, idempKey)
	}
	// 1. Check the Thread Ledger FIRST by deterministic (stepName, idempotencyKey).
	found, ledgerCtx, wrapped, err := s.ledger.LoadJobStepFromLedger(ctx, targetThreadID, stepName, idempKey)
	if err != nil {
		return false, nil, false, nil, err
	}
	runStep, _ := s.store.GetRunStep(ctx, runID, seq)
	return found, ledgerCtx, wrapped, runStep, nil
}

func extractFoundCheckpointOutput(ledgerCtx json.RawMessage, wrapped bool, runStep *domain.JobRunStep) json.RawMessage {
	if runStep != nil && runStep.Status == domain.JobStepStatusCompleted && len(runStep.OutputJSON) > 0 {
		// The worker returns result, which can differ from its ledger context.
		// Archiver timing must not change a replay from result to context.
		return runStep.OutputJSON
	}
	if wrapped {
		var box struct {
			Result json.RawMessage `json:"result"`
		}
		if json.Unmarshal(ledgerCtx, &box) == nil && len(box.Result) > 0 {
			return box.Result
		}
		// void/undefined returned { ok: true }
		return json.RawMessage("null")
	}
	return ledgerCtx
}

func (s *JobService) loadCheckpoint(ctx context.Context, targetThreadID, runID string, seq int, stepName, idempKey string) (bool, json.RawMessage, error) {
	found, ledgerCtx, wrapped, runStep, err := s.fetchCheckpointSources(ctx, targetThreadID, runID, seq, stepName, idempKey)
	if err != nil {
		return false, nil, err
	}
	if found {
		return true, extractFoundCheckpointOutput(ledgerCtx, wrapped, runStep), nil
	}
	// 2. Fallback to job_run_steps journal (e.g. before async archiver flushes).
	if runStep != nil && runStep.Status == domain.JobStepStatusCompleted {
		if len(runStep.OutputJSON) > 0 {
			return true, runStep.OutputJSON, nil
		}
		return true, runStep.ContextJSON, nil
	}
	return false, nil, nil
}

func encodeJobStepContextMap(rawCtx map[string]any) (map[string]string, error) {
	ctxMap := make(map[string]string, len(rawCtx))
	for k, v := range rawCtx {
		raw, err := json.Marshal(v)
		if err != nil {
			return nil, fmt.Errorf("encode step context key %q: %w", k, err)
		}
		ctxMap[k] = string(raw)
	}
	return ctxMap, nil
}

func buildJobStepMetadata(jobName string, run *domain.JobRun, ev job.JobTriggerContext, rec job.StepRecord) map[string]any {
	wfMeta := map[string]any{
		"name":           jobName,
		"version":        run.JobVersion,
		"runId":          run.ID,
		"seq":            rec.Seq,
		"idempotencyKey": rec.IdempotencyKey,
		"triggerType":    run.TriggerType,
		"triggerEventId": run.TriggerEventID,
		"wrappedResult":  rec.WrappedResult,
	}
	if run.Kind != "" {
		wfMeta["kind"] = run.Kind
	}
	if run.WorkerVersion != "" {
		wfMeta["workerVersion"] = run.WorkerVersion
	}
	if run.WorkerService != "" {
		wfMeta["workerService"] = run.WorkerService
	}
	if ev.Rulebook != "" {
		wfMeta["triggerRulebook"] = ev.Rulebook
		wfMeta["triggerRulebookVersion"] = ev.RulebookVersion
	}
	if ev.StepName != "" {
		wfMeta["triggerStep"] = ev.StepName
	}
	if ev.Rule != "" {
		wfMeta["triggerRule"] = ev.Rule
	}
	meta := map[string]any{
		"causation_depth": run.CausationDepth + 1,
		"_job":            wfMeta,
	}
	if len(rec.PrivateKeys) > 0 {
		meta["privateKeys"] = rec.PrivateKeys
	}
	return meta
}

func (s *JobService) saveCheckpointAndRecord(
	ctx context.Context,
	jobName string,
	run *domain.JobRun,
	ev job.JobTriggerContext,
	targetThreadID, ownerID string,
	rec job.StepRecord,
) error {
	ctxMap, err := encodeJobStepContextMap(rec.Context)
	if err != nil {
		return err
	}
	meta := buildJobStepMetadata(jobName, run, ev, rec)

	ctxJSON, _ := json.Marshal(rec.Context)
	var refsJSON json.RawMessage
	if len(rec.Refs) > 0 {
		refsJSON, _ = json.Marshal(rec.Refs)
	}
	step := domain.JobRunStep{
		RunID:          run.ID,
		Seq:            rec.Seq,
		StepName:       rec.StepName,
		IdempotencyKey: rec.IdempotencyKey,
		Status:         domain.JobStepStatusCompleted,
		OutputJSON:     rec.Result,
		ContextJSON:    ctxJSON,
		RefsJSON:       refsJSON,
		CreatedAt:      time.Now().UTC(),
	}
	record := func(recordCtx context.Context) error {
		_, err := s.ledger.RecordJobStep(
			recordCtx, targetThreadID, run.CompanyID, ownerID,
			"job/"+jobName, rec.StepName, rec.IdempotencyKey,
			ctxMap, rec.Refs, meta, step.CreatedAt,
		)
		return err
	}
	if run.LeaseToken != "" {
		as, ok := s.appStore()
		if !ok {
			return errors.New("fenced job checkpoint storage unavailable")
		}
		// Applies to hosted and app jobs alike. The lease must remain owned
		// throughout both writes, not merely at a preceding access check.
		return as.SaveRunStepFenced(ctx, run.LeaseToken, step, record)
	}
	if err := record(ctx); err != nil {
		_ = s.store.UpsertRunStep(ctx, domain.JobRunStep{
			RunID: run.ID, Seq: rec.Seq, StepName: rec.StepName,
			IdempotencyKey: rec.IdempotencyKey, Status: domain.JobStepStatusFailed,
			Error: err.Error(), CreatedAt: step.CreatedAt,
		})
		return err
	}
	return s.store.UpsertRunStep(ctx, step)
}

func compiledCacheKey(companyID, wfID, name string, version int) string {
	return fmt.Sprintf("%s\x00%s\x00%s\x00%d", companyID, wfID, name, version)
}

func (s *JobService) lookupCompiled(companyID, wfID, name string, version int) (*job.Job, bool) {
	v, ok := s.compiledCache.Load(compiledCacheKey(companyID, wfID, name, version))
	if !ok {
		return nil, false
	}
	return v.(*job.Job), true
}

func (s *JobService) compileCached(companyID, wfID, name string, version int, code string) (*job.Job, error) {
	key := compiledCacheKey(companyID, wfID, name, version)
	if v, ok := s.compiledCache.Load(key); ok {
		return v.(*job.Job), nil
	}
	compiled, err := job.Compile(code, s.limits)
	if err != nil {
		return nil, err
	}
	actual, _ := s.compiledCache.LoadOrStore(key, compiled)
	return actual.(*job.Job), nil
}

func sanitizeSecretEnv(name string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(name) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

func (s *JobService) lookupJobTeamEntity(ctx context.Context, companyID, teamRef string) (*teams.Team, bool, error) {
	switch store := s.store.(type) {
	case rulebookPoolProvider:
		if store.Pool() == nil {
			return nil, false, nil
		}
		team, err := teams.Get(ctx, store.Pool(), companyID, teamRef, true)
		return team, true, err
	case rulebookTeamResolver:
		team, err := store.ResolveTeam(ctx, companyID, teamRef)
		return team, true, err
	default:
		return nil, false, nil
	}
}

func (s *JobService) resolveExplicitJobTeamID(ctx context.Context, companyID, teamRef string) (string, int, any) {
	scope := postgres.TeamScopeFromContext(ctx)
	team, resolved, err := s.lookupJobTeamEntity(ctx, companyID, teamRef)
	if !resolved {
		if !scope.AllowsTeam(teamRef) {
			return "", 403, map[string]string{"message": "Access denied: cannot create a job in another team"}
		}
		return teamRef, 0, nil
	}
	if err != nil {
		if errors.Is(err, teams.ErrNotFound) || errors.Is(err, teams.ErrTeamDeleted) {
			if !scope.All {
				return "", 403, map[string]string{"message": "Access denied: cannot create a job in another team"}
			}
			return "", 404, map[string]string{"message": err.Error()}
		}
		return "", 500, map[string]string{"message": "Failed to resolve team"}
	}
	if !scope.AllowsTeam(team.ID) {
		return "", 403, map[string]string{"message": "Access denied: cannot create a job in another team"}
	}
	return team.ID, 0, nil
}

func (s *JobService) resolveNewJobTeamID(ctx context.Context, companyID, reqTeam string) (string, int, any) {
	if teamRef := strings.TrimSpace(reqTeam); teamRef != "" {
		return s.resolveExplicitJobTeamID(ctx, companyID, teamRef)
	}
	scope := postgres.TeamScopeFromContext(ctx)
	if !scope.All && len(scope.TeamIDs) == 1 {
		return scope.TeamIDs[0], 0, nil
	}
	return "", 0, nil
}

func teamMatches(wfTeamID, evTeamID string, threadTeams []string) bool {
	if wfTeamID == "" {
		return true
	}
	if evTeamID != "" && evTeamID == wfTeamID {
		return true
	}
	if len(threadTeams) == 0 {
		return true
	}
	for _, tid := range threadTeams {
		if tid == wfTeamID {
			return true
		}
	}
	return false
}

func buildThreadSnapshot(th *domain.Thread, steps []rulebook.Step) job.ThreadSnapshot {
	wfSteps := make([]job.Step, 0, len(steps))
	for _, st := range steps {
		wfSteps = append(wfSteps, job.Step{
			Name:    st.Name,
			Status:  st.Status,
			Context: st.Context,
			Actor:   st.Actor,
			Service: st.Service,
			At:      st.At,
			Retries: st.Retries,
		})
	}
	startedAt := ""
	if !th.StartedAt.IsZero() {
		startedAt = th.StartedAt.UTC().Format(time.RFC3339Nano)
	}
	parentID := ""
	if th.Refs != nil {
		parentID = th.Refs["linkedThread:parent"]
	}
	return job.ThreadSnapshot{
		ID:        th.ID,
		Rulebook:  th.RulebookName,
		Status:    string(th.Status),
		StartedAt: startedAt,
		ParentID:  parentID,
		Refs:      th.Refs,
		Tags:      th.Tags,
		Steps:     wfSteps,
	}
}

func toJobDTO(wf *domain.Job) JobDTO {
	dto := JobDTO{
		ID:            wf.ID,
		Name:          wf.Name,
		Kind:          domain.JobKindHosted,
		Description:   wf.Description,
		LatestVersion: wf.LatestVersion,
		LiveVersion:   wf.LiveVersion,
		TeamID:        wf.TeamID,
		CreatedBy:     wf.CreatedBy,
		CreatedAt:     wf.CreatedAt.UTC().Format(time.RFC3339),
		UpdatedAt:     wf.UpdatedAt.UTC().Format(time.RFC3339),
	}
	if wf.TeamID != "" {
		dto.Team = &JobTeamDTO{ID: wf.TeamID, Name: wf.TeamName, Slug: wf.TeamSlug}
	}
	return dto
}

func toJobVersionDTO(v *domain.JobVersion, wfName string) JobVersionDTO {
	var steps []string
	if len(v.DeclaredStepsJSON) > 0 {
		_ = json.Unmarshal(v.DeclaredStepsJSON, &steps)
	}
	if steps == nil {
		steps = []string{}
	}
	var pubAt *string
	if v.PublishedAt != nil {
		s := v.PublishedAt.UTC().Format(time.RFC3339)
		pubAt = &s
	}
	name := v.JobName
	if name == "" {
		name = wfName
	}
	return JobVersionDTO{
		ID:            v.ID,
		JobID:         v.JobID,
		Name:          name,
		Version:       v.Version,
		Status:        v.Status,
		Origin:        v.Origin,
		GitCommit:     v.GitCommit,
		Source:        v.SourceTS,
		Compiled:      v.CompiledJS,
		ContentHash:   v.ContentHash,
		DeclaredSteps: steps,
		CreatedBy:     v.CreatedBy,
		PublishedBy:   v.PublishedBy,
		PublishedAt:   pubAt,
		CreatedAt:     v.CreatedAt.UTC().Format(time.RFC3339),
	}
}

func fallbackStr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
