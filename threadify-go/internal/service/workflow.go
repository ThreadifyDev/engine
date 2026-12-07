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
	"go.uber.org/zap"

	"threadify-go/shared/actionmapping"
	"threadify-go/shared/teams"

	"github.com/threadify/engine/internal/config"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/repository/postgres"
	"github.com/threadify/engine/internal/workerpool"
	"github.com/threadify/engine/pkg/rulebook"
	"github.com/threadify/engine/pkg/workflow"
)

// WorkflowLedger abstracts thread reads, linked child thread creation, and
// ledger step recording/checkpoint lookup for WorkflowService.
type WorkflowLedger interface {
	GetThread(ctx context.Context, threadID string) (*domain.Thread, error)
	ListThreadSteps(ctx context.Context, threadID string) ([]rulebook.Step, error)
	ThreadTeamIDs(ctx context.Context, threadID string) ([]string, error)
	CreateLinkedChildThread(ctx context.Context, parent *domain.Thread, workflowName, teamID string) (string, error)
	RecordWorkflowStep(ctx context.Context, targetThreadID, companyID, ownerID, serviceName, stepName, idempotencyKey string, contextMap map[string]string, refs map[string]string, metadata map[string]any, at time.Time) (string, error)
	LoadWorkflowStepFromLedger(ctx context.Context, targetThreadID, stepName, idempotencyKey string) (found bool, contextJSON json.RawMessage, wrapped bool, err error)
}

// ThreadWorkflowLedger implements WorkflowLedger using ThreadService and PostgreSQL.
type ThreadWorkflowLedger struct {
	threadSvc *ThreadService
	wfRepo    *postgres.WorkflowRepository
	ruleSteps RuleStepLog
}

func NewThreadWorkflowLedger(threadSvc *ThreadService, wfRepo *postgres.WorkflowRepository, ruleSteps RuleStepLog) *ThreadWorkflowLedger {
	return &ThreadWorkflowLedger{
		threadSvc: threadSvc,
		wfRepo:    wfRepo,
		ruleSteps: ruleSteps,
	}
}

func (l *ThreadWorkflowLedger) GetThread(ctx context.Context, threadID string) (*domain.Thread, error) {
	if l.threadSvc == nil {
		return nil, errors.New("thread service unavailable")
	}
	return l.threadSvc.GetThread(threadID)
}

func (l *ThreadWorkflowLedger) ListThreadSteps(ctx context.Context, threadID string) ([]rulebook.Step, error) {
	if l.ruleSteps == nil {
		return []rulebook.Step{}, nil
	}
	return l.ruleSteps.List(ctx, threadID)
}

func (l *ThreadWorkflowLedger) ThreadTeamIDs(ctx context.Context, threadID string) ([]string, error) {
	if l.wfRepo == nil {
		return nil, nil
	}
	return l.wfRepo.ThreadTeamIDs(ctx, threadID)
}

func (l *ThreadWorkflowLedger) CreateLinkedChildThread(ctx context.Context, parent *domain.Thread, workflowName, teamID string) (string, error) {
	if l.threadSvc == nil {
		return "", errors.New("thread service unavailable")
	}
	childID := uuid.NewString()
	childRefs := make(map[string]string, len(parent.Refs)+1)
	for k, v := range parent.Refs {
		if k == "threadify.thread_key" || k == "otel_trace_id" || k == "linkedThread:parent" {
			continue
		}
		childRefs[k] = v
	}
	childRefs["linkedThread:parent"] = parent.ID

	ownerID := parent.OwnerID
	if ownerID == "" {
		ownerID = "workflow:" + workflowName
	}
	resp := l.threadSvc.StartThreadForIngestion(ctx, &domain.StartThreadCmd{
		Action:      ActionStartThread,
		ThreadID:    childID,
		Label:       fmt.Sprintf("workflow:%s (%s)", workflowName, parent.ID),
		Role:        "owner",
		ServiceName: "workflow/" + workflowName,
		Refs:        childRefs,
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
		if err := l.wfRepo.CopyThreadTeams(ctx, resp.ThreadID, parent.ID, teamID); err != nil {
			return resp.ThreadID, nil
		}
	}
	return resp.ThreadID, nil
}

func (l *ThreadWorkflowLedger) RecordWorkflowStep(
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
		Type:              "workflow_step",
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
		return "", errors.New("record workflow step returned empty response")
	}
	if resp.IsDuplicate {
		return resp.StepID, nil
	}
	if resp.Status != StepStatusSuccess {
		return "", errors.New(resp.Message)
	}
	return resp.StepID, nil
}

func (l *ThreadWorkflowLedger) LoadWorkflowStepFromLedger(ctx context.Context, targetThreadID, stepName, idempotencyKey string) (bool, json.RawMessage, bool, error) {
	if l.wfRepo == nil {
		return false, nil, false, nil
	}
	return l.wfRepo.LoadStepContextFromLedger(ctx, targetThreadID, stepName, idempotencyKey)
}

// WorkflowService manages workflow definitions, dry-run testing, runtime dispatch, and flow graph introspection.
type WorkflowService struct {
	store          domain.WorkflowStore
	ledger         WorkflowLedger
	contracts      domain.ContractRepository
	actionMappings actionmapping.Store
	fusedSvc       *FusedService
	planSvc        domain.PlanService
	pool           *workerpool.Pool
	cfg            config.WorkflowsConfig
	limits         workflow.Limits
	logger         *zap.Logger
	compiledCache  sync.Map // company/wfID/name/version -> *workflow.Workflow
	teamSlugCache  sync.Map // teamID -> cachedTeamSlug

	onOutcome WorkflowOutcomeFunc

	defaultTeamMu sync.Mutex
	defaultTeamID string

	sweepMu   sync.Mutex
	sweepStop chan struct{}
	sweepDone chan struct{}
}

// WorkflowOutcomeFunc is called after a run finishes for good (completed, or
// failed after its last attempt) so rulebooks can react with `$workflow.*` rules.
type WorkflowOutcomeFunc func(ctx context.Context, run domain.WorkflowRun)

const (
	// workflowRunLease is how long a claimed run is owned by one worker. It is
	// well above workflow.DefaultLimits.Run so a live worker never loses its run.
	workflowRunLease = 5 * time.Minute
	// workflowSweepInterval is how often queued, retrying and orphaned runs are picked up.
	workflowSweepInterval = 5 * time.Second
	workflowSweepBatch    = 32
	workflowRetryBase     = 5 * time.Second
	workflowRetryMax      = 5 * time.Minute
)

func NewWorkflowService(
	store domain.WorkflowStore,
	ledger WorkflowLedger,
	contracts domain.ContractRepository,
	actionMappings actionmapping.Store,
	planSvc domain.PlanService,
	pool *workerpool.Pool,
	cfg config.WorkflowsConfig,
	logger *zap.Logger,
) *WorkflowService {
	if logger == nil {
		logger = zap.NewNop()
	}
	return &WorkflowService{
		store:          store,
		ledger:         ledger,
		contracts:      contracts,
		actionMappings: actionMappings,
		planSvc:        planSvc,
		pool:           pool,
		cfg:            cfg,
		limits:         workflow.DefaultLimits,
		logger:         logger,
	}
}

func (s *WorkflowService) SetActionMappings(store actionmapping.Store) {
	if s != nil {
		s.actionMappings = store
	}
}

func (s *WorkflowService) SetFusedService(fusedSvc *FusedService) {
	if s != nil {
		s.fusedSvc = fusedSvc
	}
}

// --- DTOs ---

type WorkflowTeamDTO struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Slug string `json:"slug"`
}

type WorkflowDTO struct {
	ID            string           `json:"id"`
	Name          string           `json:"name"`
	Description   string           `json:"description,omitempty"`
	LatestVersion int              `json:"latestVersion"`
	LiveVersion   *int             `json:"liveVersion,omitempty"`
	TeamID        string           `json:"-"`
	Team          *WorkflowTeamDTO `json:"team,omitempty"`
	CreatedBy     string           `json:"createdBy"`
	CreatedAt     string           `json:"createdAt"`
	UpdatedAt     string           `json:"updatedAt"`
}

type WorkflowVersionDTO struct {
	ID            string   `json:"id"`
	WorkflowID    string   `json:"workflowId"`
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

type WorkflowDetailResponse struct {
	Workflow WorkflowDTO        `json:"workflow"`
	Version  WorkflowVersionDTO `json:"version"`
}

type WorkflowListResponse struct {
	Items      []WorkflowDTO `json:"items"`
	TotalCount int           `json:"totalCount"`
}

type SyncWorkflowRequest struct {
	Source      string  `json:"source"`
	Compiled    string  `json:"compiled"`
	BaseVersion *int    `json:"baseVersion,omitempty"`
	Publish     bool    `json:"publish,omitempty"`
	Force       bool    `json:"force,omitempty"`
	Team        string  `json:"team,omitempty"`
	Origin      string  `json:"origin,omitempty"`
	GitCommit   *string `json:"gitCommit,omitempty"`
}

type SyncWorkflowResponse struct {
	Workflow  WorkflowDTO        `json:"workflow"`
	Version   WorkflowVersionDTO `json:"version"`
	Created   bool               `json:"created"`
	Unchanged bool               `json:"unchanged,omitempty"`
}

type WorkflowConflictResponse struct {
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

type TransitionWorkflowStatusRequest struct {
	Status string `json:"status"`
}

type TestWorkflowRequest struct {
	Compiled    string                                `json:"compiled"`
	Source      string                                `json:"source,omitempty"`
	ThreadID    string                                `json:"threadId,omitempty"`
	Input       map[string]any                        `json:"input,omitempty"`
	Rulebook    string                                `json:"rulebook,omitempty"`
	Rule        string                                `json:"rule,omitempty"`
	TriggerType string                                `json:"triggerType,omitempty"`
	StepName    string                                `json:"stepName,omitempty"`
	MockHTTP    map[string]workflow.MockHTTPResponse  `json:"mockHttp,omitempty"`
	LiveHTTP    bool                                  `json:"liveHttp,omitempty"`
	MockFused   map[string]workflow.MockFusedResponse `json:"mockFused,omitempty"`
	LiveFused   bool                                  `json:"liveFused,omitempty"`
}

type TestWorkflowResponse struct {
	Workflow         string                     `json:"workflow"`
	DeclaredSteps    []string                   `json:"declaredSteps"`
	DeclaredFusedOps []string                   `json:"declaredFusedOps,omitempty"`
	Steps            []workflow.StepRecord      `json:"steps"`
	HTTPCalls        []workflow.HTTPCallRecord  `json:"httpCalls"`
	FusedCalls       []workflow.FusedCallRecord `json:"fusedCalls"`
	ExtractedRefs    map[string]string          `json:"extractedRefs,omitempty"`
	DurationMs       int64                      `json:"durationMs"`
	Error            string                     `json:"error,omitempty"`
}

// --- Management APIs ---

func (s *WorkflowService) SyncWorkflow(ctx context.Context, ownerID, companyID, actorID string, req SyncWorkflowRequest) (int, any) {
	if strings.TrimSpace(req.Compiled) == "" {
		return 400, map[string]string{"message": "compiled JavaScript is required"}
	}
	compiled, err := workflow.Compile(req.Compiled, s.limits)
	if err != nil {
		return 400, map[string]any{"message": err.Error(), "errors": []string{err.Error()}}
	}
	source := req.Source
	if strings.TrimSpace(source) == "" {
		source = req.Compiled
	}
	origin := normalizeOrigin(req.Origin)

	existing, err := s.store.GetByNameAndCompany(ctx, compiled.Name, companyID)
	if err != nil && !errors.Is(err, domain.ErrWorkflowNotFound) {
		return 500, map[string]string{"message": "Failed to look up workflow"}
	}
	if existing != nil && !postgres.TeamScopeFromContext(ctx).AllowsTeam(existing.TeamID) {
		return 403, map[string]string{"message": "Access denied: workflow belongs to another team"}
	}

	stepsJSON, _ := json.Marshal(compiled.DeclaredSteps)
	hash := calculateContentHash(source + "\x00" + req.Compiled)
	now := time.Now().UTC()

	verStatus := domain.WorkflowVersionStatusDraft
	var pubAt *time.Time
	var pubBy *string
	if req.Publish {
		verStatus = domain.WorkflowVersionStatusLive
		pubAt = &now
		pubBy = &actorID
	}

	if existing == nil {
		if s.planSvc != nil {
			if err := s.planSvc.CheckCompany(ctx, companyID); err != nil {
				return 500, map[string]string{"message": "Failed to verify Threadify license"}
			}
		}
		teamID, teamStatus, teamErr := s.resolveNewWorkflowTeamID(ctx, companyID, req.Team)
		if teamStatus != 0 {
			return teamStatus, teamErr
		}
		var liveVer *int
		if req.Publish {
			v := 1
			liveVer = &v
		}
		wfModel := &domain.Workflow{
			ID:            uuid.NewString(),
			CompanyID:     companyID,
			TeamID:        teamID,
			Name:          compiled.Name,
			Description:   compiled.Description,
			LatestVersion: 1,
			LiveVersion:   liveVer,
			CreatedBy:     actorID,
			CreatedAt:     now,
			UpdatedAt:     now,
		}
		verModel := &domain.WorkflowVersion{
			ID:                uuid.NewString(),
			WorkflowID:        wfModel.ID,
			WorkflowName:      wfModel.Name,
			Version:           1,
			Status:            verStatus,
			SourceTS:          source,
			CompiledJS:        req.Compiled,
			ContentHash:       hash,
			Origin:            origin,
			GitCommit:         req.GitCommit,
			DeclaredStepsJSON: stepsJSON,
			CreatedBy:         actorID,
			PublishedBy:       pubBy,
			PublishedAt:       pubAt,
			CreatedAt:         now,
		}
		if err := s.store.CreateWithVersion(ctx, wfModel, verModel); err != nil {
			if errors.Is(err, domain.ErrWorkflowAlreadyExists) {
				return 409, map[string]string{"message": "A workflow with this name already exists; pull and retry"}
			}
			if status, ok := teams.HTTPStatus(err); ok {
				return status, map[string]string{"message": err.Error()}
			}
			s.logger.Error("create workflow failed", zap.Error(err))
			return 500, map[string]string{"message": "Failed to create workflow"}
		}
		s.compiledCache.Store(compiledCacheKey(companyID, wfModel.ID, wfModel.Name, verModel.Version), compiled)
		s.rememberTeamSlug(wfModel.TeamID, wfModel.TeamSlug)
		return 200, SyncWorkflowResponse{
			Workflow: toWorkflowDTO(wfModel),
			Version:  toWorkflowVersionDTO(verModel, wfModel.Name),
			Created:  true,
		}
	}

	latest, err := s.store.GetLatestVersion(ctx, existing.ID)
	if err != nil {
		return 500, map[string]string{"message": "Failed to load latest workflow version"}
	}

	if !req.Force && req.BaseVersion != nil && *req.BaseVersion != existing.LatestVersion {
		return 409, WorkflowConflictResponse{
			Message:             fmt.Sprintf("Workflow %q was updated to v%d since your last pull (v%d). Run `threadify workflow pull %s`, merge, and sync again, or pass --force.", existing.Name, existing.LatestVersion, *req.BaseVersion, existing.Name),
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

	if latest.ContentHash == hash {
		if req.Publish && latest.Status != domain.WorkflowVersionStatusLive {
			updatedWF, updatedVer, err := s.store.SetVersionStatus(ctx, existing.ID, latest.Version, domain.WorkflowVersionStatusLive, &actorID, &now, true, existing.LiveVersion)
			if err != nil {
				return 500, map[string]string{"message": "Failed to publish existing draft workflow version"}
			}
			return 200, SyncWorkflowResponse{
				Workflow:  toWorkflowDTO(updatedWF),
				Version:   toWorkflowVersionDTO(updatedVer, updatedWF.Name),
				Unchanged: false,
			}
		}
		return 200, SyncWorkflowResponse{
			Workflow:  toWorkflowDTO(existing),
			Version:   toWorkflowVersionDTO(latest, existing.Name),
			Unchanged: true,
		}
	}

	next := existing.LatestVersion + 1
	var liveVer *int
	if req.Publish {
		liveVer = &next
	}
	verModel := &domain.WorkflowVersion{
		ID:                uuid.NewString(),
		WorkflowID:        existing.ID,
		WorkflowName:      existing.Name,
		Version:           next,
		Status:            verStatus,
		SourceTS:          source,
		CompiledJS:        req.Compiled,
		ContentHash:       hash,
		Origin:            origin,
		GitCommit:         req.GitCommit,
		DeclaredStepsJSON: stepsJSON,
		CreatedBy:         actorID,
		PublishedBy:       pubBy,
		PublishedAt:       pubAt,
		CreatedAt:         now,
	}
	updatedWF, updatedVer, err := s.store.UpdateAndCreateVersion(ctx, existing.ID, existing.LatestVersion, compiled.Description, next, liveVer, verModel, req.Publish)
	if err != nil {
		if strings.Contains(err.Error(), "concurrent update") {
			return 409, map[string]string{"message": "Workflow was updated by another process. Please pull and try again."}
		}
		return 500, map[string]string{"message": "Failed to update workflow"}
	}
	s.compiledCache.Store(compiledCacheKey(companyID, updatedWF.ID, updatedWF.Name, updatedVer.Version), compiled)
	s.rememberTeamSlug(updatedWF.TeamID, updatedWF.TeamSlug)
	return 200, SyncWorkflowResponse{
		Workflow: toWorkflowDTO(updatedWF),
		Version:  toWorkflowVersionDTO(updatedVer, updatedWF.Name),
		Created:  false,
	}
}

func (s *WorkflowService) TransitionStatus(ctx context.Context, companyID, actorID, name string, version int, target string) (int, any) {
	target = strings.ToLower(strings.TrimSpace(target))
	switch target {
	case domain.WorkflowVersionStatusLive, domain.WorkflowVersionStatusArchived:
	default:
		return 400, map[string]string{"message": "status must be live or archived"}
	}

	wf, err := s.store.GetByNameAndCompany(ctx, name, companyID)
	if err != nil {
		if errors.Is(err, domain.ErrWorkflowNotFound) {
			return 404, map[string]string{"message": fmt.Sprintf("Workflow %q not found", name)}
		}
		return 500, map[string]string{"message": "Failed to load workflow"}
	}
	if !postgres.TeamScopeFromContext(ctx).AllowsTeam(wf.TeamID) {
		return 403, map[string]string{"message": "Access denied: workflow belongs to another team"}
	}
	ver, err := s.store.GetVersion(ctx, wf.ID, version)
	if err != nil {
		if errors.Is(err, domain.ErrWorkflowNotFound) {
			return 404, map[string]string{"message": "Workflow version not found"}
		}
		return 500, map[string]string{"message": "Failed to load workflow version"}
	}
	if target == domain.WorkflowVersionStatusArchived && wf.LiveVersion != nil && *wf.LiveVersion == version {
		return 400, map[string]string{"message": fmt.Sprintf("Version %d is live. Publish another version before archiving it.", version)}
	}
	if ver.Status == domain.WorkflowVersionStatusArchived && target == domain.WorkflowVersionStatusLive {
		// allow republishing an archived/replaced version only if valid
	} else if ver.Status != domain.WorkflowVersionStatusDraft && ver.Status != domain.WorkflowVersionStatusReplaced && ver.Status != domain.WorkflowVersionStatusLive {
		return 400, map[string]string{"message": fmt.Sprintf("Cannot transition workflow version from %q to %q", ver.Status, target)}
	}

	var pubAt *time.Time
	var pubBy *string
	setLive := false
	if target == domain.WorkflowVersionStatusLive {
		if _, err := workflow.Compile(ver.CompiledJS, s.limits); err != nil {
			return 400, map[string]string{"message": fmt.Sprintf("Cannot publish invalid workflow: %v", err)}
		}
		now := time.Now().UTC()
		pubAt = &now
		pubBy = &actorID
		setLive = true
	}

	updatedWF, updatedVer, err := s.store.SetVersionStatus(ctx, wf.ID, version, target, pubBy, pubAt, setLive, wf.LiveVersion)
	if err != nil {
		return 500, map[string]string{"message": "Failed to update workflow status"}
	}
	return 200, WorkflowDetailResponse{
		Workflow: toWorkflowDTO(updatedWF),
		Version:  toWorkflowVersionDTO(updatedVer, updatedWF.Name),
	}
}

func (s *WorkflowService) ListWorkflows(ctx context.Context, companyID, search, team string, limit, offset int) (int, any) {
	if team != "" {
		var pool *pgxpool.Pool
		if p, ok := s.store.(interface{ Pool() *pgxpool.Pool }); ok {
			pool = p.Pool()
		}
		var err error
		ctx, err = postgres.ApplyTeamFilter(ctx, pool, companyID, &team)
		if err != nil {
			return 500, map[string]string{"message": "Failed to filter by team"}
		}
	}
	all, err := s.store.ListByCompany(ctx, companyID)
	if err != nil {
		return 500, map[string]string{"message": "Failed to list workflows"}
	}
	q := strings.ToLower(strings.TrimSpace(search))
	filtered := make([]WorkflowDTO, 0, len(all))
	for _, wf := range all {
		if q != "" && !strings.Contains(strings.ToLower(wf.Name), q) && !strings.Contains(strings.ToLower(wf.Description), q) {
			continue
		}
		filtered = append(filtered, toWorkflowDTO(wf))
	}
	total := len(filtered)
	if offset < 0 {
		offset = 0
	}
	if offset > total {
		offset = total
	}
	if limit <= 0 {
		limit = 50
	}
	end := offset + limit
	if end > total {
		end = total
	}
	return 200, WorkflowListResponse{
		Items:      filtered[offset:end],
		TotalCount: total,
	}
}

func (s *WorkflowService) GetWorkflow(ctx context.Context, companyID, name string, version *int, status string) (int, any) {
	wf, err := s.store.GetByNameAndCompany(ctx, name, companyID)
	if err != nil {
		if errors.Is(err, domain.ErrWorkflowNotFound) {
			return 404, map[string]string{"message": fmt.Sprintf("Workflow %q not found", name)}
		}
		return 500, map[string]string{"message": "Failed to load workflow"}
	}
	if !postgres.TeamScopeFromContext(ctx).AllowsTeam(wf.TeamID) {
		return 403, map[string]string{"message": "Access denied: workflow belongs to another team"}
	}

	var ver *domain.WorkflowVersion
	switch {
	case version != nil && *version > 0:
		ver, err = s.store.GetVersion(ctx, wf.ID, *version)
	case strings.EqualFold(status, domain.WorkflowVersionStatusLive):
		if wf.LiveVersion == nil || *wf.LiveVersion <= 0 {
			return 404, map[string]string{"message": fmt.Sprintf("Workflow %q has no live published version", name)}
		}
		ver, err = s.store.GetVersion(ctx, wf.ID, *wf.LiveVersion)
	default:
		ver, err = s.store.GetLatestVersion(ctx, wf.ID)
	}
	if err != nil {
		if errors.Is(err, domain.ErrWorkflowNotFound) {
			return 404, map[string]string{"message": "Workflow version not found"}
		}
		return 500, map[string]string{"message": "Failed to load workflow version"}
	}
	return 200, WorkflowDetailResponse{
		Workflow: toWorkflowDTO(wf),
		Version:  toWorkflowVersionDTO(ver, wf.Name),
	}
}

func (s *WorkflowService) ListRuns(ctx context.Context, companyID string, filter domain.WorkflowRunFilter) (int, any) {
	runs, err := s.store.ListRuns(ctx, companyID, filter)
	if err != nil {
		return 500, map[string]string{"message": "Failed to list workflow runs"}
	}
	if runs == nil {
		runs = []domain.WorkflowRun{}
	}
	return 200, map[string]any{"runs": runs}
}

// TestWorkflow executes an unsynced compiled workflow in dry-run mode without
// mutating any live thread, ledger state, or workflow_runs table.
func (s *WorkflowService) TestWorkflow(ctx context.Context, companyID string, req TestWorkflowRequest) (int, any) {
	if strings.TrimSpace(req.Compiled) == "" {
		return 400, map[string]string{"message": "compiled JavaScript is required"}
	}
	wf, err := workflow.Compile(req.Compiled, s.limits)
	if err != nil {
		return 400, map[string]any{"message": err.Error()}
	}

	var snap workflow.ThreadSnapshot
	if strings.TrimSpace(req.ThreadID) != "" {
		if s.ledger == nil {
			return 503, map[string]string{"message": "Thread store unavailable"}
		}
		th, err := s.ledger.GetThread(ctx, strings.TrimSpace(req.ThreadID))
		if err != nil || th == nil || th.CompanyID != companyID {
			return 404, map[string]string{"message": fmt.Sprintf("Thread %q not found", req.ThreadID)}
		}
		if teamIDs, tErr := s.ledger.ThreadTeamIDs(ctx, th.ID); tErr == nil && len(teamIDs) > 0 {
			scope := postgres.TeamScopeFromContext(ctx)
			allowed := false
			for _, tid := range teamIDs {
				if scope.AllowsTeam(tid) {
					allowed = true
					break
				}
			}
			if !allowed {
				return 403, map[string]string{"message": "Access denied: thread belongs to another team"}
			}
		}
		steps, _ := s.ledger.ListThreadSteps(ctx, th.ID)
		snap = buildThreadSnapshot(th, steps)
	} else {
		snap = workflow.ThreadSnapshot{
			ID:        "dry-run-thread",
			Contract:  req.Rulebook,
			Status:    "active",
			StartedAt: time.Now().UTC().Format(time.RFC3339Nano),
			Refs:      map[string]string{},
			Tags:      []string{},
			Steps:     []workflow.Step{},
		}
	}

	inputMap := req.Input
	if inputMap == nil {
		inputMap = map[string]any{}
	}
	trig := workflow.WorkflowTriggerContext{
		Rulebook:    fallbackStr(req.Rulebook, snap.Contract),
		Rule:        req.Rule,
		TriggerType: fallbackStr(req.TriggerType, "manual"),
		EventID:     "dry-run-" + uuid.NewString(),
		StepName:    req.StepName,
	}

	// A dry run executes as the synced workflow's team. A new workflow runs as
	// the caller's team (every user belongs to exactly one), or the default
	// team for admins, whose scope covers every team.
	scope := postgres.TeamScopeFromContext(ctx)
	team := workflowTeam{ID: "-"} // no team: no secrets, global egress rules only
	if existing, lErr := s.store.GetByNameAndCompany(ctx, wf.Name, companyID); lErr == nil && existing != nil {
		if !scope.AllowsTeam(existing.TeamID) {
			return 403, map[string]string{"message": "Access denied: workflow belongs to another team"}
		}
		team = s.teamFor(ctx, existing.TeamID, existing.TeamSlug)
	} else if !scope.All && len(scope.TeamIDs) > 0 {
		team = s.teamFor(ctx, scope.TeamIDs[0], "")
	} else if scope.All {
		if def := s.defaultTeam(ctx); def != "" {
			team = s.teamFor(ctx, def, "")
		}
	}

	res, runErr := wf.Run(ctx, workflow.RunInput{
		RunID:      "dry-" + uuid.NewString(),
		Input:      inputMap,
		Trigger:    trig,
		Thread:     snap,
		DryRun:     true,
		LiveHTTP:   req.LiveHTTP,
		MockHTTP:   req.MockHTTP,
		LiveFused:  req.LiveFused,
		MockFused:  req.MockFused,
		HTTPConfig: s.httpConfig(team),
	}, workflow.RunDeps{
		Secret:       s.secretResolver(team),
		ResolveFused: s.fusedResolver(companyID, team),
	})

	resp := TestWorkflowResponse{
		Workflow:         wf.Name,
		DeclaredSteps:    wf.DeclaredSteps,
		DeclaredFusedOps: wf.DeclaredFusedOps,
	}
	if res != nil {
		resp.Steps = res.Steps
		resp.HTTPCalls = res.HTTPCalls
		resp.FusedCalls = res.FusedCalls
		resp.ExtractedRefs = res.ExtractedRefs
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
//   - A rule's ctx.triggerWorkflow(...) becomes a workflow_runs row. On the step
//     path the row is written in the same transaction as the ruling (see
//     PrepareRuns + the step-commit CTE); other paths insert it right after.
//   - Workers claim a queued run with a lease (ClaimRun / ClaimDueRuns), so a run
//     executes at most once at a time even with several Engine replicas.
//   - A failed attempt is re-queued with exponential backoff until
//     domain.MaxWorkflowRunAttempts; a worker that dies leaves an expired lease
//     that the sweeper reclaims. Steps already on the ledger are not re-executed.
//   - Triggers that can't dispatch are recorded as "skipped" runs.

// SetOutcomeHandler registers the callback fired when a run completes or fails for good.
func (s *WorkflowService) SetOutcomeHandler(fn WorkflowOutcomeFunc) {
	if s != nil {
		s.onOutcome = fn
	}
}

// workflowDispatchBundleGetter is implemented by Postgres WorkflowRepository
// to load workflow + live version + thread team IDs in one SQL round-trip.
type workflowDispatchBundleGetter interface {
	GetDispatchBundleByNameAndCompany(ctx context.Context, name, companyID, threadID string) (*domain.Workflow, *domain.WorkflowVersion, []string, error)
}

type cachedTeamSlug struct {
	slug      string
	expiresAt time.Time
}

const teamSlugCacheTTL = 30 * time.Second

// HandleTrigger records a rulebook trigger as a run and starts it. Used by
// trigger paths that don't commit through the step CTE (thread end, after
// timers, workflow outcomes).
func (s *WorkflowService) HandleTrigger(ctx context.Context, ev domain.WorkflowTriggerEvent) {
	if s == nil || s.store == nil || ev.IsShadow || ev.IsBacktest {
		return
	}
	if s.pool != nil {
		bgCtx := context.WithoutCancel(ctx)
		if s.pool.Submit(func(jobCtx context.Context) {
			s.EnqueueRuns(jobCtx, s.PrepareRuns(bgCtx, []domain.WorkflowTriggerEvent{ev}))
		}) {
			return
		}
	}
	s.EnqueueRuns(ctx, s.PrepareRuns(ctx, []domain.WorkflowTriggerEvent{ev}))
}

// PrepareRuns resolves rule triggers into queued runs (or skipped runs that
// explain why they can't dispatch) without writing anything. Shadow and
// backtest triggers produce nothing.
func (s *WorkflowService) PrepareRuns(ctx context.Context, events []domain.WorkflowTriggerEvent) []domain.WorkflowRun {
	if s == nil || s.store == nil || len(events) == 0 {
		return nil
	}
	teamsByThread := make(map[string][]string, 1)
	teamsLoaded := make(map[string]bool, 1)
	runs := make([]domain.WorkflowRun, 0, len(events))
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

func (s *WorkflowService) prepareRun(
	ctx context.Context,
	ev domain.WorkflowTriggerEvent,
	teamsByThread map[string][]string,
	teamsLoaded map[string]bool,
) *domain.WorkflowRun {
	wfName := strings.TrimSpace(ev.WorkflowName)
	if ev.CompanyID == "" || ev.ThreadID == "" || wfName == "" || ev.EventID == "" {
		return nil
	}
	inputMap := ev.Input
	if inputMap == nil {
		inputMap = map[string]any{}
	}
	payloadJSON, err := json.Marshal(inputMap)
	if err != nil || len(payloadJSON) == 0 {
		payloadJSON = json.RawMessage(`{}`)
	}
	triggerType := fallbackStr(ev.TriggerType, "step")
	trigCtxJSON, _ := json.Marshal(workflow.WorkflowTriggerContext{
		Rulebook:        fallbackStr(ev.RulebookName, ev.ContractName),
		RulebookVersion: ev.RulebookVersion,
		Rule:            ev.Rule,
		TriggerType:     triggerType,
		EventID:         ev.EventID,
		StepName:        ev.StepName,
	})
	run := &domain.WorkflowRun{
		ID:                 uuid.NewString(),
		CompanyID:          ev.CompanyID,
		WorkflowName:       wfName,
		TriggerThreadID:    ev.ThreadID,
		TriggerType:        triggerType,
		TriggerEventID:     ev.EventID,
		TriggerPayloadJSON: payloadJSON,
		TriggerContextJSON: trigCtxJSON,
		CausationDepth:     ev.CausationDepth,
		Status:             domain.WorkflowRunStatusQueued,
		CreatedAt:          time.Now().UTC(),
	}
	if ev.TriggerThreadWritable {
		tid := ev.ThreadID
		run.TargetThreadID = &tid
	}

	getThreadTeams := func() []string {
		if teamsLoaded[ev.ThreadID] {
			return teamsByThread[ev.ThreadID]
		}
		var ids []string
		if s.ledger != nil {
			ids, _ = s.ledger.ThreadTeamIDs(ctx, ev.ThreadID)
		}
		teamsByThread[ev.ThreadID] = ids
		teamsLoaded[ev.ThreadID] = true
		return ids
	}

	skip := func(wf *domain.Workflow, version int, reason string) *domain.WorkflowRun {
		run.Status = domain.WorkflowRunStatusSkipped
		run.TargetThreadID = nil
		run.Error = reason
		if wf != nil {
			run.WorkflowID = wf.ID
		}
		run.WorkflowVersion = version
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
		s.logger.Warn("workflow trigger skipped",
			zap.String("thread_id", ev.ThreadID),
			zap.String("workflow", wfName),
			zap.String("rule", ev.Rule),
			zap.String("reason", reason),
		)
		if run.TeamID == "" {
			return nil
		}
		return run
	}

	if ev.CausationDepth >= domain.MaxWorkflowCausationDepth {
		return skip(nil, 0, fmt.Sprintf("causation depth limit (%d) reached; possible workflow feedback loop", domain.MaxWorkflowCausationDepth))
	}

	var (
		wfRecord *domain.Workflow
		ver      *domain.WorkflowVersion
	)
	if bundler, ok := s.store.(workflowDispatchBundleGetter); ok {
		threadQueryID := ""
		_, isRepoLedger := s.ledger.(*ThreadWorkflowLedger)
		if (s.ledger == nil || isRepoLedger) && !teamsLoaded[ev.ThreadID] && ev.TeamID == "" {
			threadQueryID = ev.ThreadID
		}
		var bundledTeams []string
		wfRecord, ver, bundledTeams, err = bundler.GetDispatchBundleByNameAndCompany(ctx, wfName, ev.CompanyID, threadQueryID)
		if err != nil {
			if errors.Is(err, domain.ErrWorkflowNotFound) {
				return skip(nil, 0, fmt.Sprintf("workflow %q does not exist", wfName))
			}
			s.logger.Error("failed to look up triggered workflow", zap.String("workflow", wfName), zap.Error(err))
			return nil
		}
		if threadQueryID != "" {
			teamsByThread[ev.ThreadID] = bundledTeams
			teamsLoaded[ev.ThreadID] = true
		}
	} else {
		wfRecord, err = s.store.GetByNameAndCompany(ctx, wfName, ev.CompanyID)
		if err != nil {
			if errors.Is(err, domain.ErrWorkflowNotFound) {
				return skip(nil, 0, fmt.Sprintf("workflow %q does not exist", wfName))
			}
			s.logger.Error("failed to look up triggered workflow", zap.String("workflow", wfName), zap.Error(err))
			return nil
		}
	}

	s.rememberTeamSlug(wfRecord.TeamID, wfRecord.TeamSlug)

	if wfRecord.LiveVersion == nil || *wfRecord.LiveVersion <= 0 {
		return skip(wfRecord, 0, fmt.Sprintf("workflow %q has no live published version", wfName))
	}
	if wfRecord.TeamID != "" && ev.TeamID != wfRecord.TeamID {
		if !teamMatches(wfRecord.TeamID, ev.TeamID, getThreadTeams()) {
			return skip(wfRecord, *wfRecord.LiveVersion, fmt.Sprintf("workflow %q belongs to a team the triggering thread isn't in", wfName))
		}
	}
	if ver == nil {
		ver, err = s.store.GetVersion(ctx, wfRecord.ID, *wfRecord.LiveVersion)
		if err != nil && !errors.Is(err, domain.ErrWorkflowNotFound) {
			s.logger.Error("failed to load live workflow version", zap.String("workflow", wfName), zap.Error(err))
			return nil
		}
	}
	if ver == nil || ver.Status != domain.WorkflowVersionStatusLive {
		return skip(wfRecord, *wfRecord.LiveVersion, fmt.Sprintf("workflow %q live version v%d is unavailable", wfName, *wfRecord.LiveVersion))
	}
	if _, err := s.compileCached(wfRecord.CompanyID, wfRecord.ID, wfRecord.Name, ver.Version, ver.CompiledJS); err != nil {
		return skip(wfRecord, ver.Version, fmt.Sprintf("workflow %q v%d failed to compile: %v", wfName, ver.Version, err))
	}
	run.TeamID = wfRecord.TeamID
	if run.TeamID == "" {
		run.TeamID = s.defaultTeam(ctx)
	}
	run.WorkflowID = wfRecord.ID
	run.WorkflowVersion = ver.Version
	return run
}

// EnqueueRuns stores prepared runs (idempotent per trigger event) and starts the queued ones.
func (s *WorkflowService) EnqueueRuns(ctx context.Context, runs []domain.WorkflowRun) {
	if s == nil || s.store == nil {
		return
	}
	for i := range runs {
		run := runs[i]
		created, err := s.store.CreateRunIfAbsent(ctx, &run)
		if err != nil {
			s.logger.Error("failed to record workflow run", zap.String("workflow", run.WorkflowName), zap.Error(err))
			continue
		}
		if created && run.Status == domain.WorkflowRunStatusQueued {
			s.submit(run.ID)
		}
	}
}

// KickRuns starts runs that were already written (e.g. by the step-commit CTE).
// Runs that aren't queued, or were claimed elsewhere, are ignored.
func (s *WorkflowService) KickRuns(runs []domain.WorkflowRun) {
	if s == nil || s.store == nil {
		return
	}
	for _, run := range runs {
		if run.Status == domain.WorkflowRunStatusQueued {
			s.submit(run.ID)
		}
	}
}

// submit schedules a claim-and-execute of runID. When the pool is saturated
// the run stays queued and the sweeper picks it up.
func (s *WorkflowService) submit(runID string) {
	job := func(jobCtx context.Context) {
		run, err := s.store.ClaimRun(jobCtx, runID, workflowRunLease)
		if err != nil {
			s.logger.Error("failed to claim workflow run", zap.String("run_id", runID), zap.Error(err))
			return
		}
		if run == nil {
			return
		}
		s.executeClaimed(jobCtx, run)
	}
	if s.pool != nil {
		if !s.pool.Submit(job) {
			s.logger.Warn("workflow worker pool full; run stays queued for the sweeper", zap.String("run_id", runID))
		}
		return
	}
	go job(context.Background())
}

// executeClaimed runs a leased run with the workflow version it was triggered with.
func (s *WorkflowService) executeClaimed(ctx context.Context, run *domain.WorkflowRun) {
	if run.WorkflowID == "" {
		s.finishRun(ctx, run, fmt.Errorf("workflow %q does not exist", run.WorkflowName), false)
		return
	}
	// Workflow versions are immutable once created, so a cache hit on
	// (CompanyID, WorkflowID, WorkflowVersion) is safe across all replicas
	// without re-querying workflow_versions on every run.
	compiled, ok := s.lookupCompiled(run.CompanyID, run.WorkflowID, run.WorkflowName, run.WorkflowVersion)
	if !ok {
		ver, err := s.store.GetVersion(ctx, run.WorkflowID, run.WorkflowVersion)
		if err != nil || ver == nil {
			if err == nil {
				err = fmt.Errorf("workflow %q v%d not found", run.WorkflowName, run.WorkflowVersion)
			}
			s.finishRun(ctx, run, fmt.Errorf("load workflow version: %w", err), !errors.Is(err, domain.ErrWorkflowNotFound))
			return
		}
		var compErr error
		compiled, compErr = s.compileCached(run.CompanyID, run.WorkflowID, run.WorkflowName, ver.Version, ver.CompiledJS)
		if compErr != nil {
			s.finishRun(ctx, run, fmt.Errorf("compile workflow: %w", compErr), false)
			return
		}
	}
	var trig workflow.WorkflowTriggerContext
	if len(run.TriggerContextJSON) > 0 {
		_ = json.Unmarshal(run.TriggerContextJSON, &trig)
	}
	trig.TriggerType = fallbackStr(trig.TriggerType, run.TriggerType)
	trig.EventID = fallbackStr(trig.EventID, run.TriggerEventID)
	inputMap := map[string]any{}
	if len(run.TriggerPayloadJSON) > 0 {
		_ = json.Unmarshal(run.TriggerPayloadJSON, &inputMap)
	}
	s.finishRun(ctx, run, s.runWorkflow(ctx, compiled, run, trig, inputMap), true)
}

// executeRun runs one attempt of a workflow and records its outcome. Kept for
// callers that already hold a compiled workflow (tests, manual tooling).
func (s *WorkflowService) executeRun(ctx context.Context, wf *workflow.Workflow, run *domain.WorkflowRun, ev workflow.WorkflowTriggerContext, inputMap map[string]any) {
	s.finishRun(ctx, run, s.runWorkflow(ctx, wf, run, ev, inputMap), true)
}

func (s *WorkflowService) runWorkflow(ctx context.Context, wf *workflow.Workflow, run *domain.WorkflowRun, ev workflow.WorkflowTriggerContext, inputMap map[string]any) error {
	if s.ledger == nil {
		return errors.New("workflow ledger unavailable")
	}
	triggerThread, err := s.ledger.GetThread(ctx, run.TriggerThreadID)
	if err != nil || triggerThread == nil {
		if err == nil {
			err = errors.New("trigger thread not found")
		}
		return err
	}

	targetThreadID, ownerID, err := s.resolveTargetThread(ctx, wf, run, triggerThread)
	if err != nil {
		return err
	}

	steps, _ := s.ledger.ListThreadSteps(ctx, triggerThread.ID)
	snap := buildThreadSnapshot(triggerThread, steps)
	team := s.teamForRun(ctx, run)

	deps := workflow.RunDeps{
		Secret:       s.secretResolver(team),
		ResolveFused: s.fusedResolver(run.CompanyID, team),
		LoadStep: func(stepCtx context.Context, seq int, stepName, idempKey string) (bool, json.RawMessage, error) {
			if run.FirstStart {
				return false, nil, nil
			}
			return s.loadCheckpoint(stepCtx, targetThreadID, run.ID, seq, stepName, idempKey)
		},
		SaveStep: func(stepCtx context.Context, rec workflow.StepRecord) error {
			return s.saveCheckpointAndRecord(stepCtx, wf, run, ev, targetThreadID, ownerID, rec)
		},
	}

	_, runErr := wf.Run(ctx, workflow.RunInput{
		RunID:      run.ID,
		Input:      inputMap,
		Trigger:    ev,
		Thread:     snap,
		HTTPConfig: s.httpConfig(team),
	}, deps)
	return runErr
}

// finishRun records an attempt's outcome: completed, re-queued with backoff,
// or failed for good after the last attempt.
func (s *WorkflowService) finishRun(ctx context.Context, run *domain.WorkflowRun, runErr error, retryable bool) {
	// Outcome writes must land even when the job context is cancelled at shutdown.
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if runErr == nil {
		if err := s.store.MarkRunCompleted(writeCtx, run.ID, domain.WorkflowRunStatusCompleted, ""); err != nil {
			s.logger.Error("failed to mark workflow run completed", zap.String("run_id", run.ID), zap.Error(err))
			return
		}
		run.Status = domain.WorkflowRunStatusCompleted
		run.Error = ""
		s.notifyOutcome(writeCtx, *run)
		return
	}
	msg := runErr.Error()
	if retryable && run.AttemptCount < domain.MaxWorkflowRunAttempts && ctx.Err() == nil {
		next := time.Now().UTC().Add(workflowRetryDelay(run.AttemptCount))
		if err := s.store.ScheduleRunRetry(writeCtx, run.ID, msg, next); err != nil {
			s.logger.Error("failed to schedule workflow retry", zap.String("run_id", run.ID), zap.Error(err))
			return
		}
		s.logger.Warn("workflow run attempt failed; retrying",
			zap.String("workflow", run.WorkflowName),
			zap.String("run_id", run.ID),
			zap.Int("attempt", run.AttemptCount),
			zap.Time("next_attempt_at", next),
			zap.Error(runErr),
		)
		return
	}
	if retryable && ctx.Err() != nil {
		// Shutting down: give the attempt back instead of burning it.
		_ = s.store.ScheduleRunRetry(writeCtx, run.ID, msg, time.Now().UTC())
		return
	}
	if err := s.store.MarkRunCompleted(writeCtx, run.ID, domain.WorkflowRunStatusFailed, msg); err != nil {
		s.logger.Error("failed to mark workflow run failed", zap.String("run_id", run.ID), zap.Error(err))
		return
	}
	s.logger.Warn("workflow run failed",
		zap.String("workflow", run.WorkflowName),
		zap.String("run_id", run.ID),
		zap.Int("attempts", run.AttemptCount),
		zap.Error(runErr),
	)
	run.Status = domain.WorkflowRunStatusFailed
	run.Error = msg
	s.notifyOutcome(writeCtx, *run)
}

func workflowRetryDelay(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	d := workflowRetryBase
	for i := 1; i < attempt && d < workflowRetryMax; i++ {
		d *= 2
	}
	if d > workflowRetryMax {
		d = workflowRetryMax
	}
	return d
}

func (s *WorkflowService) notifyOutcome(ctx context.Context, run domain.WorkflowRun) {
	if s.onOutcome == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			s.logger.Error("workflow outcome handler panicked", zap.Any("panic", r), zap.String("run_id", run.ID))
		}
	}()
	s.onOutcome(ctx, run)
}

// --- Sweeper ---

// Start runs the background sweeper that executes queued, retrying and
// orphaned runs. Safe to call more than once.
func (s *WorkflowService) Start() {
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
func (s *WorkflowService) Stop(ctx context.Context) error {
	if s == nil {
		return nil
	}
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

func (s *WorkflowService) sweepLoop(stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	ticker := time.NewTicker(workflowSweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(context.Background(), workflowSweepInterval)
			s.SweepOnce(ctx)
			cancel()
		}
	}
}

// SweepOnce claims due runs and executes them. It returns how many it claimed.
func (s *WorkflowService) SweepOnce(ctx context.Context) int {
	runs, err := s.store.ClaimDueRuns(ctx, workflowSweepBatch, workflowRunLease)
	if err != nil {
		s.logger.Error("workflow sweeper failed to claim runs", zap.Error(err))
		return 0
	}
	for i := range runs {
		run := runs[i]
		job := func(jobCtx context.Context) { s.executeClaimed(jobCtx, &run) }
		if s.pool == nil || !s.pool.Submit(job) {
			// Already leased to us: run it here rather than giving it back.
			job(context.Background())
		}
	}
	return len(runs)
}

// --- Retry, causation, teams, secrets, egress ---

// RetryRun puts a failed run back in the queue with a fresh attempt budget.
// It continues the same run: steps already on the ledger are not repeated.
func (s *WorkflowService) RetryRun(ctx context.Context, companyID, runID string) (int, any) {
	if s == nil || s.store == nil {
		return 503, map[string]string{"message": "Workflows unavailable"}
	}
	existing, err := s.store.GetRun(ctx, strings.TrimSpace(runID))
	if err != nil || existing == nil || existing.CompanyID != companyID {
		return 404, map[string]string{"message": "Workflow run not found"}
	}
	if !postgres.TeamScopeFromContext(ctx).AllowsTeam(existing.TeamID) {
		return 404, map[string]string{"message": "Workflow run not found"}
	}
	run, err := s.store.RequeueFailedRun(ctx, companyID, existing.ID)
	switch {
	case errors.Is(err, domain.ErrWorkflowRunNotFound):
		return 404, map[string]string{"message": "Workflow run not found"}
	case errors.Is(err, domain.ErrWorkflowRunNotFailed):
		return 409, map[string]string{"message": fmt.Sprintf("Run is %s; only failed runs with an existing workflow can be retried", existing.Status)}
	case err != nil:
		s.logger.Error("failed to requeue workflow run", zap.String("run_id", runID), zap.Error(err))
		return 500, map[string]string{"message": "Failed to retry workflow run"}
	}
	s.submit(run.ID)
	return 200, map[string]any{"run": run}
}

// ThreadCausationDepth is the causation depth for events on threadID: one more
// than the deepest workflow run that wrote to it, or 0.
func (s *WorkflowService) ThreadCausationDepth(ctx context.Context, threadID string) int {
	if s == nil || s.store == nil || threadID == "" {
		return 0
	}
	depth, found, err := s.store.MaxCausationDepthForThread(ctx, threadID)
	if err != nil || !found {
		return 0
	}
	return depth + 1
}

func (s *WorkflowService) defaultTeam(ctx context.Context) string {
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

// workflowTeam identifies the team a workflow runs as, for secrets and egress.
type workflowTeam struct {
	ID        string
	Slug      string
	IsDefault bool
}

func (s *WorkflowService) teamFor(ctx context.Context, teamID, slug string) workflowTeam {
	def := s.defaultTeam(ctx)
	return workflowTeam{ID: teamID, Slug: slug, IsDefault: teamID == "" || (def != "" && teamID == def)}
}

func (s *WorkflowService) rememberTeamSlug(teamID, slug string) {
	if teamID == "" {
		return
	}
	s.teamSlugCache.Store(teamID, cachedTeamSlug{
		slug:      slug,
		expiresAt: time.Now().Add(teamSlugCacheTTL),
	})
}

func (s *WorkflowService) teamForRun(ctx context.Context, run *domain.WorkflowRun) workflowTeam {
	slug := ""
	if run.TeamID != "" {
		if v, ok := s.teamSlugCache.Load(run.TeamID); ok {
			entry := v.(cachedTeamSlug)
			if time.Now().Before(entry.expiresAt) {
				return s.teamFor(ctx, run.TeamID, entry.slug)
			}
		}
		if wf, err := s.store.GetByNameAndCompany(ctx, run.WorkflowName, run.CompanyID); err == nil && wf != nil && wf.TeamID == run.TeamID {
			slug = wf.TeamSlug
			s.rememberTeamSlug(wf.TeamID, slug)
		}
	}
	return s.teamFor(ctx, run.TeamID, slug)
}

func lookupTeamMap[T any](m map[string]T, team workflowTeam) (T, bool) {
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
// team when workflows.share_global_secrets is true).
func (s *WorkflowService) secretResolver(team workflowTeam) func(string) (string, bool) {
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

func (s *WorkflowService) resolveGlobalSecret(name string) (string, bool) {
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
func (s *WorkflowService) httpConfig(team workflowTeam) workflow.HTTPConfig {
	hosts := append([]string(nil), s.cfg.HTTP.AllowedHosts...)
	if extra, ok := lookupTeamMap(s.cfg.HTTP.TeamAllowedHosts, team); ok {
		hosts = append(hosts, extra...)
	}
	return workflow.HTTPConfig{
		Egress: &workflow.EgressPolicy{
			AllowedHosts:         hosts,
			AllowPrivateNetworks: s.cfg.HTTP.AllowPrivateNetworks,
		},
	}
}

func (s *WorkflowService) fusedResolver(companyID string, team workflowTeam) func(context.Context) (workflow.FusedTargetConfig, error) {
	return func(ctx context.Context) (workflow.FusedTargetConfig, error) {
		if s.fusedSvc == nil {
			return workflow.FusedTargetConfig{}, errors.New("Fused connector service is not configured")
		}
		teamID := team.ID
		if teamID == "-" {
			teamID = ""
		}
		creds, err := s.fusedSvc.ResolveRuntimeCredentials(ctx, companyID, teamID)
		if err != nil {
			return workflow.FusedTargetConfig{}, err
		}
		var allowed []string
		if parsed, pErr := url.Parse(creds.EngineURL); pErr == nil && parsed.Hostname() != "" {
			// Explicitly allowlist the admin-configured Fused Engine host while enforcing
			// DNS-rebinding and cloud-metadata SSRF protections via EgressPolicy.
			allowed = []string{parsed.Hostname()}
		}
		return workflow.FusedTargetConfig{
			EngineURL:       creds.EngineURL,
			ActiveVersionID: creds.ActiveVersionID,
			ExecutionToken:  creds.ExecutionToken,
			HTTPConfig: workflow.HTTPConfig{
				Egress: &workflow.EgressPolicy{
					AllowedHosts:         allowed,
					AllowPrivateNetworks: s.cfg.HTTP.AllowPrivateNetworks,
				},
			},
		}, nil
	}
}

func (s *WorkflowService) resolveTargetThread(ctx context.Context, wf *workflow.Workflow, run *domain.WorkflowRun, triggerThread *domain.Thread) (string, string, error) {
	ownerID := triggerThread.OwnerID
	if ownerID == "" {
		ownerID = "workflow:" + wf.Name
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
	childID, err := s.ledger.CreateLinkedChildThread(ctx, triggerThread, wf.Name, run.TeamID)
	if err != nil {
		return "", "", fmt.Errorf("create linked child thread for sealed parent %s: %w", triggerThread.ID, err)
	}
	_ = s.store.SetRunTargetThread(ctx, run.ID, childID)
	run.TargetThreadID = &childID
	return childID, ownerID, nil
}

func (s *WorkflowService) loadCheckpoint(ctx context.Context, targetThreadID, runID string, seq int, stepName, idempKey string) (bool, json.RawMessage, error) {
	// 1. Check the Thread Ledger FIRST by deterministic (stepName, idempotencyKey).
	found, ledgerCtx, wrapped, err := s.ledger.LoadWorkflowStepFromLedger(ctx, targetThreadID, stepName, idempKey)
	if err != nil {
		return false, nil, err
	}
	runStep, _ := s.store.GetRunStep(ctx, runID, seq)
	if found {
		if runStep != nil && runStep.Status == domain.WorkflowStepStatusCompleted && len(runStep.OutputJSON) > 0 {
			// If options.context reshaped the ledger context, return the full step output;
			// otherwise prefer the ledger context directly.
			if string(ledgerCtx) != string(runStep.ContextJSON) {
				return true, runStep.OutputJSON, nil
			}
		}
		if wrapped {
			var box struct {
				Result json.RawMessage `json:"result"`
			}
			if json.Unmarshal(ledgerCtx, &box) == nil && len(box.Result) > 0 {
				return true, box.Result, nil
			}
			// void/undefined returned { ok: true }
			return true, json.RawMessage("null"), nil
		}
		return true, ledgerCtx, nil
	}

	// 2. Fallback to workflow_run_steps journal (e.g. before async archiver flushes).
	if runStep != nil && runStep.Status == domain.WorkflowStepStatusCompleted {
		if len(runStep.OutputJSON) > 0 {
			return true, runStep.OutputJSON, nil
		}
		return true, runStep.ContextJSON, nil
	}
	return false, nil, nil
}

func (s *WorkflowService) saveCheckpointAndRecord(
	ctx context.Context,
	wf *workflow.Workflow,
	run *domain.WorkflowRun,
	ev workflow.WorkflowTriggerContext,
	targetThreadID, ownerID string,
	rec workflow.StepRecord,
) error {
	ctxMap := make(map[string]string, len(rec.Context))
	for k, v := range rec.Context {
		raw, err := json.Marshal(v)
		if err != nil {
			return fmt.Errorf("encode step context key %q: %w", k, err)
		}
		ctxMap[k] = string(raw)
	}

	wfMeta := map[string]any{
		"name":           wf.Name,
		"version":        run.WorkflowVersion,
		"runId":          run.ID,
		"seq":            rec.Seq,
		"idempotencyKey": rec.IdempotencyKey,
		"triggerType":    run.TriggerType,
		"triggerEventId": run.TriggerEventID,
		"wrappedResult":  rec.WrappedResult,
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
		"_workflow":       wfMeta,
	}
	if len(rec.PrivateKeys) > 0 {
		meta["privateKeys"] = rec.PrivateKeys
	}

	if _, err := s.ledger.RecordWorkflowStep(
		ctx,
		targetThreadID,
		run.CompanyID,
		ownerID,
		"workflow/"+wf.Name,
		rec.StepName,
		rec.IdempotencyKey,
		ctxMap,
		rec.Refs,
		meta,
		time.Now().UTC(),
	); err != nil {
		_ = s.store.UpsertRunStep(ctx, domain.WorkflowRunStep{
			RunID:          run.ID,
			Seq:            rec.Seq,
			StepName:       rec.StepName,
			IdempotencyKey: rec.IdempotencyKey,
			Status:         domain.WorkflowStepStatusFailed,
			Error:          err.Error(),
			CreatedAt:      time.Now().UTC(),
		})
		return err
	}

	ctxJSON, _ := json.Marshal(rec.Context)
	var refsJSON json.RawMessage
	if len(rec.Refs) > 0 {
		refsJSON, _ = json.Marshal(rec.Refs)
	}
	return s.store.UpsertRunStep(ctx, domain.WorkflowRunStep{
		RunID:          run.ID,
		Seq:            rec.Seq,
		StepName:       rec.StepName,
		IdempotencyKey: rec.IdempotencyKey,
		Status:         domain.WorkflowStepStatusCompleted,
		OutputJSON:     rec.Result,
		ContextJSON:    ctxJSON,
		RefsJSON:       refsJSON,
		CreatedAt:      time.Now().UTC(),
	})
}

func compiledCacheKey(companyID, wfID, name string, version int) string {
	return fmt.Sprintf("%s\x00%s\x00%s\x00%d", companyID, wfID, name, version)
}

func (s *WorkflowService) lookupCompiled(companyID, wfID, name string, version int) (*workflow.Workflow, bool) {
	v, ok := s.compiledCache.Load(compiledCacheKey(companyID, wfID, name, version))
	if !ok {
		return nil, false
	}
	return v.(*workflow.Workflow), true
}

func (s *WorkflowService) compileCached(companyID, wfID, name string, version int, code string) (*workflow.Workflow, error) {
	key := compiledCacheKey(companyID, wfID, name, version)
	if v, ok := s.compiledCache.Load(key); ok {
		return v.(*workflow.Workflow), nil
	}
	compiled, err := workflow.Compile(code, s.limits)
	if err != nil {
		return nil, err
	}
	actual, _ := s.compiledCache.LoadOrStore(key, compiled)
	return actual.(*workflow.Workflow), nil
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

func (s *WorkflowService) resolveNewWorkflowTeamID(ctx context.Context, companyID, reqTeam string) (string, int, any) {
	scope := postgres.TeamScopeFromContext(ctx)
	if teamRef := strings.TrimSpace(reqTeam); teamRef != "" {
		var (
			team *teams.Team
			err  error
		)
		switch store := s.store.(type) {
		case rulebookPoolProvider:
			if store.Pool() != nil {
				team, err = teams.Get(ctx, store.Pool(), companyID, teamRef, true)
			} else if !scope.AllowsTeam(teamRef) {
				return "", 403, map[string]string{"message": "Access denied: cannot create a workflow in another team"}
			} else {
				return teamRef, 0, nil
			}
		case rulebookTeamResolver:
			team, err = store.ResolveTeam(ctx, companyID, teamRef)
		default:
			if !scope.AllowsTeam(teamRef) {
				return "", 403, map[string]string{"message": "Access denied: cannot create a workflow in another team"}
			}
			return teamRef, 0, nil
		}
		if err != nil {
			if errors.Is(err, teams.ErrNotFound) || errors.Is(err, teams.ErrTeamDeleted) {
				if !scope.All {
					return "", 403, map[string]string{"message": "Access denied: cannot create a workflow in another team"}
				}
				return "", 404, map[string]string{"message": err.Error()}
			}
			return "", 500, map[string]string{"message": "Failed to resolve team"}
		}
		if !scope.AllowsTeam(team.ID) {
			return "", 403, map[string]string{"message": "Access denied: cannot create a workflow in another team"}
		}
		return team.ID, 0, nil
	}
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

func buildThreadSnapshot(th *domain.Thread, steps []rulebook.Step) workflow.ThreadSnapshot {
	wfSteps := make([]workflow.Step, 0, len(steps))
	for _, st := range steps {
		wfSteps = append(wfSteps, workflow.Step{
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
	return workflow.ThreadSnapshot{
		ID:        th.ID,
		Contract:  th.ContractName,
		Status:    string(th.Status),
		StartedAt: startedAt,
		ParentID:  parentID,
		Refs:      th.Refs,
		Tags:      th.Tags,
		Steps:     wfSteps,
	}
}

func toWorkflowDTO(wf *domain.Workflow) WorkflowDTO {
	dto := WorkflowDTO{
		ID:            wf.ID,
		Name:          wf.Name,
		Description:   wf.Description,
		LatestVersion: wf.LatestVersion,
		LiveVersion:   wf.LiveVersion,
		TeamID:        wf.TeamID,
		CreatedBy:     wf.CreatedBy,
		CreatedAt:     wf.CreatedAt.UTC().Format(time.RFC3339),
		UpdatedAt:     wf.UpdatedAt.UTC().Format(time.RFC3339),
	}
	if wf.TeamID != "" {
		dto.Team = &WorkflowTeamDTO{ID: wf.TeamID, Name: wf.TeamName, Slug: wf.TeamSlug}
	}
	return dto
}

func toWorkflowVersionDTO(v *domain.WorkflowVersion, wfName string) WorkflowVersionDTO {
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
	name := v.WorkflowName
	if name == "" {
		name = wfName
	}
	return WorkflowVersionDTO{
		ID:            v.ID,
		WorkflowID:    v.WorkflowID,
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
