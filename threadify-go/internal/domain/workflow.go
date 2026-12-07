package domain

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

const (
	MaxWorkflowCausationDepth = 5

	// MaxWorkflowRunAttempts bounds automatic retries of a failed run. Manual
	// retries (POST /v1/workflows/runs/:id/retry) start a fresh attempt budget.
	MaxWorkflowRunAttempts = 5

	WorkflowVersionStatusDraft    = "draft"
	WorkflowVersionStatusLive     = "live"
	WorkflowVersionStatusReplaced = "replaced"
	WorkflowVersionStatusArchived = "archived"

	WorkflowRunStatusQueued    = "queued"
	WorkflowRunStatusRunning   = "running"
	WorkflowRunStatusCompleted = "completed"
	WorkflowRunStatusFailed    = "failed"
	// WorkflowRunStatusSkipped records a trigger that could not dispatch (unknown
	// workflow, no live version, team mismatch, causation limit) so it stays visible.
	WorkflowRunStatusSkipped = "skipped"

	WorkflowStepStatusCompleted = "completed"
	WorkflowStepStatusFailed    = "failed"
)

var (
	ErrWorkflowNotFound      = errors.New("workflow not found")
	ErrWorkflowAlreadyExists = errors.New("workflow already exists")
	ErrWorkflowRunExists     = errors.New("workflow run already exists for trigger event")
	ErrWorkflowRunNotFound   = errors.New("workflow run not found")
	ErrWorkflowRunNotFailed  = errors.New("only failed workflow runs can be retried")
)

// Workflow represents a hosted workflow definition scoped to a company and team.
type Workflow struct {
	ID            string    `json:"id"`
	CompanyID     string    `json:"companyId"`
	TeamID        string    `json:"teamId"`
	TeamName      string    `json:"teamName,omitempty"`
	TeamSlug      string    `json:"teamSlug,omitempty"`
	Name          string    `json:"name"`
	Description   string    `json:"description"`
	LatestVersion int       `json:"latestVersion"`
	LiveVersion   *int      `json:"liveVersion,omitempty"`
	IsDeleted     bool      `json:"-"`
	CreatedBy     string    `json:"createdBy"`
	CreatedAt     time.Time `json:"createdAt"`
	UpdatedAt     time.Time `json:"updatedAt"`
}

// WorkflowVersion represents one immutable version of a hosted workflow.
type WorkflowVersion struct {
	ID                string          `json:"id"`
	WorkflowID        string          `json:"workflowId"`
	WorkflowName      string          `json:"workflowName,omitempty"`
	Version           int             `json:"version"`
	Status            string          `json:"status"`
	SourceTS          string          `json:"source"`
	CompiledJS        string          `json:"compiled,omitempty"`
	ContentHash       string          `json:"contentHash"`
	Origin            string          `json:"origin,omitempty"`
	GitCommit         *string         `json:"gitCommit,omitempty"`
	DeclaredStepsJSON json.RawMessage `json:"declaredSteps"`
	CreatedBy         string          `json:"createdBy"`
	PublishedBy       *string         `json:"publishedBy,omitempty"`
	PublishedAt       *time.Time      `json:"publishedAt,omitempty"`
	CreatedAt         time.Time       `json:"createdAt"`
}

// LiveWorkflowRecord pairs a Workflow with its active live (or latest) version.
type LiveWorkflowRecord struct {
	Workflow Workflow
	Version  WorkflowVersion
}

// WorkflowRun represents one triggered execution of a workflow.
type WorkflowRun struct {
	ID                 string            `json:"id"`
	CompanyID          string            `json:"companyId"`
	TeamID             string            `json:"teamId"`
	WorkflowID         string            `json:"workflowId"`
	WorkflowName       string            `json:"workflowName"`
	WorkflowVersion    int               `json:"workflowVersion"`
	TriggerThreadID    string            `json:"triggerThreadId"`
	TargetThreadID     *string           `json:"targetThreadId,omitempty"`
	TriggerType        string            `json:"triggerType"`
	TriggerEventID     string            `json:"triggerEventId"`
	TriggerPayloadJSON json.RawMessage   `json:"triggerPayload"`
	// TriggerContextJSON stores the rule evaluation that triggered the run
	// (rulebook, version, rule, step) so a resumed or retried run sees the same ctx.trigger.
	TriggerContextJSON json.RawMessage `json:"triggerContext,omitempty"`
	CausationDepth     int             `json:"causationDepth"`
	Status             string          `json:"status"`
	AttemptCount       int             `json:"attemptCount"`
	Error              string          `json:"error,omitempty"`
	NextAttemptAt      *time.Time      `json:"nextAttemptAt,omitempty"`
	LeaseUntil         *time.Time      `json:"leaseUntil,omitempty"`
	StartedAt          *time.Time      `json:"startedAt,omitempty"`
	CompletedAt        *time.Time        `json:"completedAt,omitempty"`
	CreatedAt          time.Time         `json:"createdAt"`
	Steps              []WorkflowRunStep `json:"steps,omitempty"`
	// FirstStart is true only on the single cluster-wide claim that transitions
	// started_at from NULL to NOW(), allowing the worker to skip checkpoint DB reads.
	FirstStart bool `json:"-"`
}

// WorkflowRunStep represents a checkpointed step within a workflow run.
type WorkflowRunStep struct {
	RunID          string          `json:"runId"`
	Seq            int             `json:"seq"`
	StepName       string          `json:"stepName"`
	IdempotencyKey string          `json:"idempotencyKey"`
	Status         string          `json:"status"`
	OutputJSON     json.RawMessage `json:"output,omitempty"`
	ContextJSON    json.RawMessage `json:"context,omitempty"`
	RefsJSON       json.RawMessage `json:"refs,omitempty"`
	Error          string          `json:"error,omitempty"`
	CreatedAt      time.Time       `json:"createdAt"`
}

// WorkflowRunFilter filters GraphQL workflowRuns queries.
type WorkflowRunFilter struct {
	WorkflowName string
	ThreadID     string
	Status       string
	Limit        int
}

// WorkflowTriggerEvent is emitted when a rule calls ctx.triggerWorkflow(name, input?).
type WorkflowTriggerEvent struct {
	CompanyID       string
	TeamID          string
	ThreadID        string
	ContractName    string
	WorkflowName    string
	TriggerType     string // "step" | "after" | "thread_end" | "manual"
	EventID         string
	StepID          string
	StepName        string
	RulebookName    string
	RulebookVersion int
	Rule            string
	Input           map[string]any
	CausationDepth  int
	IsShadow              bool
	IsBacktest            bool
	TriggerThreadWritable bool
	OccurredAt            time.Time
}

// WorkflowListOptions filters and paginates workflow queries.
type WorkflowListOptions struct {
	Search string
	Limit  int
	Offset int
}

// WorkflowStore defines persistence operations for workflows, versions, runs, and step checkpoints.
type WorkflowStore interface {
	CreateWithVersion(ctx context.Context, wf *Workflow, ver *WorkflowVersion) error
	UpdateAndCreateVersion(ctx context.Context, wfID string, expectedLatest int, desc string, nextVer int, liveVer *int, ver *WorkflowVersion, replacePrevLive bool) (*Workflow, *WorkflowVersion, error)
	SetVersionStatus(ctx context.Context, wfID string, version int, status string, publishedBy *string, publishedAt *time.Time, setLive bool, prevLive *int) (*Workflow, *WorkflowVersion, error)
	GetByNameAndCompany(ctx context.Context, name, companyID string) (*Workflow, error)
	GetWorkflowAndVersionByName(ctx context.Context, name, companyID string, version int) (*Workflow, *WorkflowVersion, error)
	GetByNamesAndCompany(ctx context.Context, companyID string, names []string) (map[string]*Workflow, error)
	ListWorkflowsByCompany(ctx context.Context, companyID string, opts WorkflowListOptions) ([]*Workflow, int, error)
	GetVersion(ctx context.Context, wfID string, version int) (*WorkflowVersion, error)
	ListActiveVersions(ctx context.Context, companyID string, includeDrafts bool) ([]LiveWorkflowRecord, error)

	// CreateRunsIfAbsentBatch inserts runs keyed by (company, workflow name, trigger event).
	CreateRunsIfAbsentBatch(ctx context.Context, runs []WorkflowRun) (map[string]bool, error)
	SetRunTargetThread(ctx context.Context, runID, targetThreadID string) error
	MarkRunCompleted(ctx context.Context, runID, status, errMsg string) error
	ListRuns(ctx context.Context, companyID string, filter WorkflowRunFilter) ([]WorkflowRun, error)
	GetRun(ctx context.Context, runID string) (*WorkflowRun, error)

	// ClaimRun leases one queued, due run for execution (status -> running,
	// attempt_count+1). It returns nil when the run is missing, not due, or
	// already claimed, so concurrent claimers never execute a run twice.
	ClaimRun(ctx context.Context, runID string, lease time.Duration) (*WorkflowRun, error)
	// ClaimDueRuns leases up to limit runs that are queued and due, or running
	// with an expired lease (the worker that held them died).
	ClaimDueRuns(ctx context.Context, limit int, lease time.Duration) ([]WorkflowRun, error)
	// ScheduleRunRetry puts a failed attempt back in the queue until next.
	ScheduleRunRetry(ctx context.Context, runID, errMsg string, next time.Time) error
	// RequeueFailedRunScoped validates company/team scope and moves a failed run back to queued.
	RequeueFailedRunScoped(ctx context.Context, companyID, runID string) (*WorkflowRun, string, error)
	// MaxCausationDepthForThread is the deepest causation depth of runs that wrote to threadID.
	MaxCausationDepthForThread(ctx context.Context, threadID string) (depth int, found bool, err error)
	// DefaultTeamID returns the installation's default team.
	DefaultTeamID(ctx context.Context) (string, error)

	GetRunStep(ctx context.Context, runID string, seq int) (*WorkflowRunStep, error)
	UpsertRunStep(ctx context.Context, step WorkflowRunStep) error
}
