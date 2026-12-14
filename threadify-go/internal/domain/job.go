package domain

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

const (
	MaxJobCausationDepth = 5

	// MaxJobRunAttempts bounds automatic retries of a failed run. Manual
	// retries (POST /v1/jobs/runs/:id/retry) start a fresh attempt budget.
	MaxJobRunAttempts = 5

	DefaultJobRunTimeout   = 15 * time.Minute
	DefaultJobRetryBackoff = 5 * time.Second
	AppJobRunLease         = 60 * time.Second

	JobKindHosted = "hosted"
	JobKindApp    = "app"

	JobVersionStatusDraft    = "draft"
	JobVersionStatusLive     = "live"
	JobVersionStatusReplaced = "replaced"
	JobVersionStatusArchived = "archived"

	JobRunStatusQueued    = "queued"
	JobRunStatusRunning   = "running"
	JobRunStatusCompleted = "completed"
	JobRunStatusFailed    = "failed"
	// JobRunStatusSkipped records a trigger that could not dispatch (unknown
	// job, no live version, team mismatch, causation limit) so it stays visible.
	JobRunStatusSkipped = "skipped"

	JobStepStatusCompleted = "completed"
	JobStepStatusFailed    = "failed"
)

var (
	ErrJobNotFound        = errors.New("job not found")
	ErrJobAlreadyExists   = errors.New("job already exists")
	ErrJobRunExists       = errors.New("job run already exists for trigger event")
	ErrJobRunNotFound     = errors.New("job run not found")
	ErrJobRunNotFailed    = errors.New("only failed job runs can be retried")
	ErrJobLeaseMismatch   = errors.New("job run lease token expired or invalid")
	ErrAppJobNameConflict = errors.New("app job name conflict")
)

// Job represents a hosted job definition scoped to a company and team.
type Job struct {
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

// JobVersion represents one immutable version of a hosted job.
type JobVersion struct {
	ID                string          `json:"id"`
	JobID             string          `json:"jobId"`
	JobName           string          `json:"jobName,omitempty"`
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

// LiveJobRecord pairs a Job with its active live (or latest) version.
type LiveJobRecord struct {
	Job     Job
	Version JobVersion
}

// JobRunAttempt records which worker instance and version executed an attempt.
type JobRunAttempt struct {
	Attempt   int       `json:"attempt"`
	Service   string    `json:"service,omitempty"`
	SessionID string    `json:"sessionId,omitempty"`
	Version   string    `json:"version,omitempty"`
	StartedAt time.Time `json:"startedAt"`
}

// AppJobRegistration records an app job registered by a connected service via the SDK.
type AppJobRegistration struct {
	ID              string          `json:"id"`
	CompanyID       string          `json:"companyId"`
	TeamID          string          `json:"teamId"`
	TeamName        string          `json:"teamName,omitempty"`
	TeamSlug        string          `json:"teamSlug,omitempty"`
	Name            string          `json:"name"`
	Description     string          `json:"description,omitempty"`
	ServiceName     string          `json:"serviceName"`
	Version         string          `json:"version,omitempty"`
	InputSchemaJSON json.RawMessage `json:"inputSchema,omitempty"`
	SchemaHash      string          `json:"schemaHash,omitempty"`
	TimeoutMs       int             `json:"timeoutMs,omitempty"`
	RetryAttempts   int             `json:"retryAttempts,omitempty"`
	RetryBackoffMs  int             `json:"retryBackoffMs,omitempty"`
	FirstSeenAt     time.Time       `json:"firstSeenAt"`
	LastSeenAt      time.Time       `json:"lastSeenAt"`
}

// JobRun represents one triggered execution of a job.
type JobRun struct {
	ID                 string          `json:"id"`
	CompanyID          string          `json:"companyId"`
	TeamID             string          `json:"teamId"`
	Kind               string          `json:"kind"`
	JobID              string          `json:"jobId"`
	JobName            string          `json:"jobName"`
	JobVersion         int             `json:"jobVersion"`
	TriggerThreadID    string          `json:"triggerThreadId"`
	TargetThreadID     *string         `json:"targetThreadId,omitempty"`
	TriggerType        string          `json:"triggerType"`
	TriggerEventID     string          `json:"triggerEventId"`
	TriggerPayloadJSON json.RawMessage `json:"triggerPayload"`
	// TriggerContextJSON stores the rule evaluation that triggered the run
	// (rulebook, version, rule, step) so a resumed or retried run sees the same ctx.trigger.
	TriggerContextJSON json.RawMessage `json:"triggerContext,omitempty"`
	CausationDepth     int             `json:"causationDepth"`
	Status             string          `json:"status"`
	AttemptCount       int             `json:"attemptCount"`
	MaxAttempts        int             `json:"maxAttempts"`
	RetryBackoffMs     int             `json:"retryBackoffMs"`
	Error              string          `json:"error,omitempty"`
	OutputJSON         json.RawMessage `json:"output,omitempty"`
	DeadlineAt         *time.Time      `json:"deadlineAt,omitempty"`
	NextAttemptAt      *time.Time      `json:"nextAttemptAt,omitempty"`
	LeaseUntil         *time.Time      `json:"leaseUntil,omitempty"`
	LeaseToken         string          `json:"-"`
	WorkerService      string          `json:"workerService,omitempty"`
	WorkerSessionID    string          `json:"workerSessionId,omitempty"`
	WorkerVersion      string          `json:"workerVersion,omitempty"`
	VersionMismatch    bool            `json:"versionMismatch,omitempty"`
	AttemptHistoryJSON json.RawMessage `json:"attemptHistory,omitempty"`
	StartedAt          *time.Time      `json:"startedAt,omitempty"`
	CompletedAt        *time.Time      `json:"completedAt,omitempty"`
	CreatedAt          time.Time       `json:"createdAt"`
	Steps              []JobRunStep    `json:"steps,omitempty"`
	// FirstStart is true only on the single cluster-wide claim that transitions
	// started_at from NULL to NOW(), allowing the worker to skip checkpoint DB reads.
	FirstStart bool `json:"-"`
}

// JobRunStep represents a checkpointed step within a job run.
type JobRunStep struct {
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

// JobRunFilter filters GraphQL jobRuns queries.
type JobRunFilter struct {
	JobName  string
	ThreadID string
	Status   string
	Limit    int
}

// JobTriggerEvent is emitted when a rule calls ctx.triggerStep(name, input?).
type JobTriggerEvent struct {
	CompanyID             string
	TeamID                string
	ThreadID              string
	ThreadRulebookName    string
	JobName               string
	TriggerType           string // "step" | "after" | "thread_end" | "manual"
	EventID               string
	StepID                string
	StepName              string
	RulebookName          string
	RulebookVersion       int
	Rule                  string
	Input                 map[string]any
	CausationDepth        int
	IsShadow              bool
	IsBacktest            bool
	TriggerThreadWritable bool
	OccurredAt            time.Time
}

// JobListOptions filters and paginates job queries.
type JobListOptions struct {
	Search string
	Limit  int
	Offset int
}

// JobStore defines persistence operations for jobs, versions, runs, and step checkpoints.
type JobStore interface {
	CreateWithVersion(ctx context.Context, wf *Job, ver *JobVersion) error
	UpdateAndCreateVersion(ctx context.Context, wfID string, expectedLatest int, desc string, nextVer int, liveVer *int, ver *JobVersion, replacePrevLive bool) (*Job, *JobVersion, error)
	SetVersionStatus(ctx context.Context, wfID string, version int, status string, publishedBy *string, publishedAt *time.Time, setLive bool, prevLive *int) (*Job, *JobVersion, error)
	GetByNameAndCompany(ctx context.Context, name, companyID string) (*Job, error)
	GetJobAndVersionByName(ctx context.Context, name, companyID string, version int) (*Job, *JobVersion, error)
	GetByNamesAndCompany(ctx context.Context, companyID string, names []string) (map[string]*Job, error)
	ListJobsByCompany(ctx context.Context, companyID string, opts JobListOptions) ([]*Job, int, error)
	GetVersion(ctx context.Context, wfID string, version int) (*JobVersion, error)
	ListActiveVersions(ctx context.Context, companyID string, includeDrafts bool) ([]LiveJobRecord, error)

	// CreateRunsIfAbsentBatch inserts runs keyed by (company, job name, trigger event).
	CreateRunsIfAbsentBatch(ctx context.Context, runs []JobRun) (map[string]bool, error)
	SetRunTargetThread(ctx context.Context, runID, targetThreadID string) error
	MarkRunCompleted(ctx context.Context, runID, status, errMsg string) error
	ListRuns(ctx context.Context, companyID string, filter JobRunFilter) ([]JobRun, error)
	GetRun(ctx context.Context, runID string) (*JobRun, error)

	// ClaimRun leases one queued, due run for execution (status -> running,
	// attempt_count+1). It returns nil when the run is missing, not due, or
	// already claimed, so concurrent claimers never execute a run twice.
	ClaimRun(ctx context.Context, runID string, lease time.Duration) (*JobRun, error)
	// ClaimDueRuns leases up to limit runs that are queued and due, or running
	// with an expired lease (the worker that held them died).
	ClaimDueRuns(ctx context.Context, limit int, lease time.Duration) ([]JobRun, error)
	// ScheduleRunRetry puts a failed attempt back in the queue until next.
	ScheduleRunRetry(ctx context.Context, runID, errMsg string, next time.Time) error
	// RequeueFailedRunScoped validates company/team scope and moves a failed run back to queued.
	RequeueFailedRunScoped(ctx context.Context, companyID, runID string) (*JobRun, string, error)
	// MaxCausationDepthForThread is the deepest causation depth of runs that wrote to threadID.
	MaxCausationDepthForThread(ctx context.Context, threadID string) (depth int, found bool, err error)
	// DefaultTeamID returns the installation's default team.
	DefaultTeamID(ctx context.Context) (string, error)

	GetRunStep(ctx context.Context, runID string, seq int) (*JobRunStep, error)
	UpsertRunStep(ctx context.Context, step JobRunStep) error
}

// AppJobStore extends JobStore with run durability fencing, outputs, timeouts,
// and app job registration/dispatch persistence. Implemented by Postgres and test stores.
type AppJobStore interface {
	// SaveRunStepFenced holds the run's ownership lock while recording the ledger
	// entry and persisting its checkpoint. It rejects stale/expired leases before
	// invoking record, and prevents ownership changes until the checkpoint commits.
	SaveRunStepFenced(ctx context.Context, leaseToken string, step JobRunStep, record func(context.Context) error) error
	MarkRunCompletedWithOutput(ctx context.Context, runID, leaseToken, status, errMsg string, outputJSON json.RawMessage) (bool, error)
	ScheduleRunRetryFenced(ctx context.Context, runID, leaseToken, errMsg string, next time.Time) (bool, error)
	ReleaseRunWithoutAttempt(ctx context.Context, runID, leaseToken, reason string) (bool, error)
	ExtendRunLease(ctx context.Context, runID, leaseToken string, lease time.Duration) (bool, error)
	VerifyRunLease(ctx context.Context, runID, leaseToken string) (*JobRun, error)
	ExpireTimedOutRuns(ctx context.Context, limit int) ([]JobRun, error)
	ReleaseSessionRuns(ctx context.Context, sessionID string) ([]JobRun, error)

	UpsertAppJobRegistration(ctx context.Context, reg *AppJobRegistration) (*AppJobRegistration, error)
	ListAppJobRegistrationsByName(ctx context.Context, companyID, name string) ([]AppJobRegistration, error)
	ListAppJobRegistrations(ctx context.Context, companyID string, opts JobListOptions) ([]AppJobRegistration, error)
	ClaimAppJobRun(ctx context.Context, runID, workerService, sessionID, workerVersion string, lease time.Duration) (*JobRun, error)
	ClaimDueAppJobRuns(ctx context.Context, companyID, teamID, jobName, workerService, sessionID, workerVersion string, limit int, lease time.Duration) ([]JobRun, error)
}
