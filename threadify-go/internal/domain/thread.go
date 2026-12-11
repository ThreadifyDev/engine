package domain

import (
	"time"

	"threadify-go/shared/teams"
)

// ThreadStatus represents the current lifecycle state of a thread.
type ThreadStatus string

const (
	ThreadStatusActive    ThreadStatus = "active"
	ThreadStatusCompleted ThreadStatus = "completed"
	ThreadStatusFailed    ThreadStatus = "failed"
	ThreadStatusCancelled ThreadStatus = "cancelled"
	ThreadStatusClosed    ThreadStatus = "closed"
)

// SQL fragments derived from the canonical ThreadStatus enum values so SQL
// queries share one source of truth instead of duplicating literal lists.
// Consistency with ThreadStatus predicates is verified by unit tests.
const (
	SQLThreadStatusActive                = "'active'"
	SQLThreadStatusCompleted             = "'completed'"
	SQLThreadStatusFailed                = "'failed'"
	SQLThreadStatusTerminalList          = "'completed', 'cancelled', 'closed', 'failed'"
	SQLThreadStatusClosedAtList          = "'cancelled', 'closed', 'failed'"
	SQLThreadStatusFailedOrCancelledList = "'failed', 'cancelled'"
)

// AllThreadStatuses returns every valid ThreadStatus enum value.
func AllThreadStatuses() []ThreadStatus {
	return []ThreadStatus{
		ThreadStatusActive,
		ThreadStatusCompleted,
		ThreadStatusFailed,
		ThreadStatusCancelled,
		ThreadStatusClosed,
	}
}

// String returns the wire/storage string value of the thread status.
func (s ThreadStatus) String() string {
	return string(s)
}

// NormalizeThreadStatus maps an empty stored status to ThreadStatusActive and
// preserves any other value as a typed ThreadStatus.
func NormalizeThreadStatus(raw string) ThreadStatus {
	if raw == "" {
		return ThreadStatusActive
	}
	return ThreadStatus(raw)
}

// ParseThreadStatus parses and validates a raw status string into a ThreadStatus.
func ParseThreadStatus(raw string) (ThreadStatus, bool) {
	status := ThreadStatus(raw)
	if !status.IsValid() {
		return "", false
	}
	return status, true
}

// IsValid reports whether s is a known ThreadStatus enum value.
func (s ThreadStatus) IsValid() bool {
	switch s {
	case ThreadStatusActive,
		ThreadStatusCompleted,
		ThreadStatusFailed,
		ThreadStatusCancelled,
		ThreadStatusClosed:
		return true
	default:
		return false
	}
}

// IsTerminal reports whether the thread has reached a final state that cannot
// transition further (eligible for terminal sealing, archival, and retention).
func (s ThreadStatus) IsTerminal() bool {
	switch s {
	case ThreadStatusCompleted,
		ThreadStatusFailed,
		ThreadStatusCancelled,
		ThreadStatusClosed:
		return true
	default:
		return false
	}
}

// IsOpen reports whether the thread has not reached a terminal state.
func (s ThreadStatus) IsOpen() bool {
	return !s.IsTerminal()
}

// AcceptsSteps reports whether new steps, `can` grants, and active timers may
// proceed for a thread in this status. An empty status defaults to active.
func (s ThreadStatus) AcceptsSteps() bool {
	return s == "" || s == ThreadStatusActive
}

// CanEnd reports whether a thread in this status may transition to a terminal state.
func (s ThreadStatus) CanEnd() bool {
	return !s.IsTerminal()
}

// IsValidEndStatus reports whether s is a permitted target status for EndThread.
// When allowClosed is true, system lifecycle rules may also transition to closed.
func (s ThreadStatus) IsValidEndStatus(allowClosed bool) bool {
	switch s {
	case ThreadStatusCancelled, ThreadStatusCompleted:
		return true
	case ThreadStatusClosed:
		return allowClosed
	default:
		return false
	}
}

// RecordsClosedAt reports whether transitioning into s records closed_at
// (as opposed to completed_at for ThreadStatusCompleted).
func (s ThreadStatus) RecordsClosedAt() bool {
	switch s {
	case ThreadStatusCancelled, ThreadStatusClosed, ThreadStatusFailed:
		return true
	default:
		return false
	}
}

// StepStatus represents the current state of a step
type StepStatus string

const (
	StepStatusPending    StepStatus = "pending"
	StepStatusInProgress StepStatus = "in_progress"
	StepStatusCompleted  StepStatus = "completed"
	StepStatusFailed     StepStatus = "failed"
	StepStatusSkipped    StepStatus = "skipped"
)

// Thread represents a rulebook execution instance
type Thread struct {
	ID                    string
	RulebookID            *string
	RulebookVersion       *int
	RulebookName          string            // New field for rulebook name
	Refs                  map[string]string // New field for external references
	OwnerID               string
	CompanyID             string // Company ID for multi-tenancy
	Label                 string // New field for user-friendly thread label
	CreatedBy             string // User or service account that created the thread
	Status                ThreadStatus
	Tags                  []string // Tags associated with the thread
	LastHash              string
	HashEventCount        int              `json:"-"`
	IntegritySeal         []byte           `json:"-"`
	Violated              *ThreadViolation // Tracks failed steps and violations
	StartedAt             time.Time
	CompletedAt           *time.Time
	Error                 string
	Teams                 []teams.TeamRef  `json:"-"`
	RefsLoaded            bool             `json:"-"`
	TeamsLoaded           bool             `json:"-"`
	ViewerCanInviteLoaded bool             `json:"-"`
	ViewerCanInvite       bool             `json:"-"`
	HashChainStatusLoaded bool             `json:"-"`
	CachedHashChainStatus *HashChainStatus `json:"-"`
	CachedHashChainErr    error            `json:"-"`
}

// ThreadConnection wraps thread results with pagination metadata
type ThreadConnection struct {
	Threads    []*Thread
	TotalCount int
}

// StepState represents the state of a step in a thread
type StepState struct {
	StepID         string
	StepName       string
	Status         string
	IdempotencyKey string
	Context        map[string]any
	CreatedAt      time.Time
	UpdatedAt      time.Time
	RetryCount     int
}

// NewThread creates a new thread instance
// rulebookID and rulebookVersion can be empty/0 for threads without rulebooks
func NewThread(id, rulebookID string, rulebookVersion int, ownerID string) *Thread {
	return NewThreadWithCompany(id, rulebookID, rulebookVersion, ownerID, "")
}

// NewThreadWithCompany creates a new thread instance with company information
func NewThreadWithCompany(id, rulebookID string, rulebookVersion int, ownerID, companyID string) *Thread {
	thread := &Thread{
		ID:        id,
		OwnerID:   ownerID,
		CompanyID: companyID,
		Status:    ThreadStatusActive,
		StartedAt: time.Now(),
	}

	// Only set rulebook fields if provided
	if rulebookID != "" {
		thread.RulebookID = &rulebookID
	}
	if rulebookVersion >= 0 {
		thread.RulebookVersion = &rulebookVersion
	}

	return thread
}

// Complete marks the thread as completed
func (t *Thread) Complete() {
	now := time.Now()
	t.Status = ThreadStatusCompleted
	t.CompletedAt = &now
}

// Fail marks the thread as failed
func (t *Thread) Fail(errorMsg string) {
	now := time.Now()
	t.Status = ThreadStatusFailed
	t.CompletedAt = &now
	t.Error = errorMsg
}

// Cancel marks the thread as cancelled
func (t *Thread) Cancel() {
	now := time.Now()
	t.Status = ThreadStatusCancelled
	t.CompletedAt = &now
}

// IsActive returns true if the thread is active.
func (t *Thread) IsActive() bool {
	return t.Status == ThreadStatusActive
}

// AcceptsSteps reports whether the thread currently accepts new steps and grants.
func (t *Thread) AcceptsSteps() bool {
	return t.Status.AcceptsSteps()
}

// IsTerminal reports whether the thread has reached a terminal state.
func (t *Thread) IsTerminal() bool {
	return t.Status.IsTerminal()
}

// IsOpen reports whether the thread has not reached a terminal state.
func (t *Thread) IsOpen() bool {
	return t.Status.IsOpen()
}

// IsCompleted returns true if the thread has reached any terminal state.
func (t *Thread) IsCompleted() bool {
	return t.Status.IsTerminal()
}

// ThreadEvent represents an event in a thread's activity queue
type ThreadEvent struct {
	ThreadID  string
	StepName  string
	Action    string // "thread_created", "step_completed", etc.
	UserID    string
	Role      string
	Refs      map[string]string
	Context   map[string]any
	Status    string // "success", "failed", "in_progress"
	Timestamp time.Time
}
