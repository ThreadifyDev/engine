package domain

import (
	"time"
)

type ContractListOptions struct {
	Search string
	Limit  int
	Offset int
}

type ContractListResult struct {
	Contracts  []*Contract
	TotalCount int
}

// ContractWithSelectedVersion pairs a contract with its selected live/latest version.
type ContractWithSelectedVersion struct {
	Contract Contract
	Version  ContractVersion
}

// OTelCorrelationState holds the cached thread binding and completion flag for a trace key.
type OTelCorrelationState struct {
	ThreadID  string
	Completed bool
}

// OTelSpanClaimInput describes a single span claim in a batched OTLP flush.
type OTelSpanClaimInput struct {
	CompanyID string
	TraceID   string
	SpanID    string
	Token     string
}

// OTelSpanClaimOutcome reports the batch claim result for one span.
type OTelSpanClaimOutcome struct {
	AlreadyDone    bool
	Claimed        bool
	TraceCompleted bool
}

type UpdateContractParams struct {
	ContractID      string
	Description     string
	ContentHash     string
	LatestVersion   int
	LiveVersion     *int
	ExpectedVersion int
	UpdatedAt       time.Time
}

type StepStatusQuery struct {
	ThreadID       string
	StepName       string
	ExpectedStatus string
	IdempotencyKey string
}

type ThreadReadOptions struct {
	WriteBack bool
}

type AccessReadOptions struct {
	WriteBack bool
}

type StepStateSnapshot struct {
	SuccessOrder   int64
	SuccessContext string
	ID             string
	ThreadID       string
	StepName       string
	IdempotencyKey string
	Status         string
	RetryCount     int
	FirstSeenAt    time.Time
	LastUpdatedAt  time.Time
	StartedAt      *time.Time
	FinishedAt     *time.Time
	PreviousStep   string
	Actor          string
	ActorService   string
	LatestContext  string
}

type StepWithTimestamp struct {
	StepName    string
	CompletedAt time.Time
}

type UserAccess struct {
	Roles       []string
	RuntimeRole string
	Permissions []string
	GrantedBy   string
	GrantedAt   time.Time
	UpdatedAt   *time.Time
	Status      string
}

type GrantAccessParams struct {
	ThreadID    string
	UserID      string
	Role        string
	RuntimeRole string
	Permissions []string
	InvitedBy   string
	ThreadData  *string
	ThreadTTL   *int
}

type NATSMessage struct {
	Subject string
	Data    []byte
}

type PermissionCheckResult struct {
	HasAccess   bool
	HasFullRead bool
	HasOwnRead  bool
	Permissions []string
	RuntimeRole string
}

// ValidateStepParams contains all parameters for step validation and update
type ValidateStepParams struct {
	FreshRequiredSteps     []string
	InvocationID           string
	RawContext             string
	ThreadID               string
	StepID                 string
	StepName               string
	IdempotencyKey         string
	Status                 string
	ExistingViolations     []Violation
	IsTerminalStep         bool
	Timestamp              string
	MaxRetries             int
	TransitionsMap         map[string][]string // Map of stepName -> allowed next steps
	RequiredSteps          []string            // Partial-order prerequisites for this step
	TerminalSteps          []string
	AllowMultipleTerminals bool
	Actor                  string // User who recorded this step (for .own permission filtering)
	// WorkflowRunsJSON is a JSON array of queued workflow runs (see
	// domain.WorkflowRun) to insert in the same transaction as the step commit,
	// so a rule's ctx.triggerWorkflow(...) can't be lost after its ruling commits.
	WorkflowRunsJSON []byte
}

// Violation represents a validation violation
type Violation struct {
	Type     string                 `json:"violationType"`
	Severity string                 `json:"severity"`
	Message  string                 `json:"message"`
	Details  map[string]interface{} `json:"details,omitempty"`
}

// StepStateResult contains the results of step validation and update
type StepStateResult struct {
	SuccessOrder         int64 `json:"successOrder,string"`
	Status               string
	Violations           []Violation
	RetryCount           int
	HasCriticalViolation bool
	FirstSeenAt          string
	PreviousStep         string
}

type AuthContext struct {
	OwnerID   string
	CompanyID string
	Role      string
}
