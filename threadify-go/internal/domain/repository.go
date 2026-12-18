package domain

import (
	"context"
	"errors"
	"time"
)

// ErrThreadTerminal indicates a thread has already reached a terminal state.
var ErrThreadTerminal = errors.New("thread already terminal")

//go:generate mockgen -package=enginemocks -destination=../service/mocks/engine/repository_mocks.go -source=repository.go

type RulebookRepository interface {
	CreateRulebookWithVersion(ctx context.Context, rulebook *StoredRulebook, version *StoredRulebookVersion) error
	UpdateAndCreateVersion(ctx context.Context, params UpdateRulebookParams, v *StoredRulebookVersion, replacePrevLive bool) (*StoredRulebook, error)

	// GetByID is the canonical single-rulebook lookup by primary key.
	GetByID(ctx context.Context, rulebookID string) (*StoredRulebook, error)
	GetByIDAndCompany(ctx context.Context, rulebookID, companyID string) (*StoredRulebook, error)
	GetByNameAndCompany(ctx context.Context, name, companyID string) (*StoredRulebook, error)

	GetRulebookAndVersionByID(ctx context.Context, rulebookID string, version int) (*StoredRulebook, *StoredRulebookVersion, error)
	GetRulebookAndVersionByName(ctx context.Context, name, companyID string, version int) (*StoredRulebook, *StoredRulebookVersion, error)
	GetRulebooksAndVersionsBatch(ctx context.Context, companyID string, names []string, versions []int) (map[string]RulebookWithSelectedVersion, map[string]*StoredRulebook, error)
	ListForFlowGraph(ctx context.Context, companyID, rulebookFilter string, includeDrafts bool, limit int) ([]RulebookWithSelectedVersion, error)

	GetAllByCompany(ctx context.Context, companyID string, opts RulebookListOptions) (RulebookListResult, error)
	GetVersionsPage(ctx context.Context, rulebookID string, limit, offset int) ([]*StoredRulebookVersion, int, error)

	SoftDeleteScoped(ctx context.Context, rulebookID, companyID string) (int, error)
	SoftDeleteVersionScoped(ctx context.Context, rulebookID string, version int, companyID string) (int, string, error)
}

type AuthRepository interface {
	ValidateAPIKey(ctx context.Context, keyHash string) (*AuthInfo, error)
	GetUserRoles(ctx context.Context, principalID string, principalType string) ([]string, error)
}

type ActorRepository interface {
	ResolveActors(ctx context.Context, ids []string) ([]*ActorInfo, error)
}

type ThreadRepository interface {
	Save(ctx context.Context, thread *Thread) error
	Delete(ctx context.Context, threadID string) error
	Exists(ctx context.Context, threadID string) (bool, error)
	AddRefs(ctx context.Context, threadID string, refs map[string]string) error

	Get(ctx context.Context, threadID string, opts ...ThreadReadOptions) (*Thread, error)

	GetStepStatus(ctx context.Context, query StepStatusQuery, opts ...ThreadReadOptions) (string, error)
	GetCompletedSteps(ctx context.Context, threadID string, opts ...ThreadReadOptions) ([]string, error)

	UpdateThreadStatus(ctx context.Context, threadID string, status ThreadStatus, timestamp time.Time) error
}

type AccessRepository interface {
	GrantOrUpdateAccess(ctx context.Context, params GrantAccessParams) (*UserAccess, error)
	GetUserAccess(ctx context.Context, threadID, userID string, opts ...AccessReadOptions) (*UserAccess, error)
	GetAllAccess(ctx context.Context, threadID string, opts ...AccessReadOptions) (map[string]*UserAccess, error)
}

// LiveAccessRepository extends AccessRepository with role/permission queries
// required by ThreadAccessService and GraphQL resolvers.
type LiveAccessRepository interface {
	AccessRepository
	GetUserAccessBatch(ctx context.Context, threadIDs []string, userID string) (map[string]*UserAccess, error)
	GetUserIDsByRuntimeRoles(ctx context.Context, threadID string, runtimeRoles []string) ([]string, error)
	GetUsersByPermissions(ctx context.Context, threadID string, requiredPermissions []string) ([]UserPermissionInfo, error)
	GetUsersByPermissionsBatch(ctx context.Context, threadIDs []string, requiredPermissions []string) (map[string][]UserPermissionInfo, error)
	CheckUserReadPermission(ctx context.Context, threadID, userID string) (*PermissionCheckResult, error)
}

// WaitRepository coordinates step permission claims, pending-validation barriers,
// and cross-instance wait wakeups.
type WaitRepository interface {
	Begin(ctx context.Context, req *RecordEventCmd, stepID, owner string) error
	Complete(ctx context.Context, result WaitResult, clearBarrier bool) error
	Result(ctx context.Context, threadID, stepID string) (*WaitResult, error)
	Latest(ctx context.Context, threadID, stepName string) (*WaitResult, error)
	Claim(ctx context.Context, req WaitRequest, owner string) (*WaitResult, error)
	Watch(ctx context.Context, threadID string) (<-chan interface{}, func(), error)
}

// ThreadHashStore commits a live step and advances its thread's hash chain
// together, including any refs, invocation grant and validation barrier.
type ThreadHashStore interface {
	CommitStepEvent(ctx context.Context, event StepEvent, ownerID, version string, compute func(oldHash string) (string, error)) (oldHash, newHash string, err error)
}

// LedgerHashStore atomically advances a thread's hash chain and re-seals its
// hybrid PQ integrity seal for system ledger events (such as validation_result
// and step_denied) on any thread status, including terminal threads (e.g.
// post-completion rulebook hooks).
type LedgerHashStore interface {
	AdvanceLedgerHash(ctx context.Context, threadID, version string, compute func(oldHash string) (string, error)) (oldHash, newHash string, err error)
}

type ActivityEventRepository interface {
	RecordAccessGranted(ctx context.Context, threadID, userID string, access *UserAccess, invitedBy, serviceName, runtimeRole string) error
	RecordInvitationUsed(ctx context.Context, threadID, userID, role, invitedBy, serviceName string) error
	RecordThreadCreated(ctx context.Context, threadID, creatorID, creatorRole, serviceName string) error
}

type ActivityArchiveRepository interface {
	ArchiveValidationResults(ctx context.Context, threadID string, stepID string, stepName string, idempotencyKey string, notifications []ValidationNotification, finalStatus string, hasCriticalViolation bool) error
	ArchiveThreadMetadata(ctx context.Context, thread *Thread, status ThreadStatus) error
	SignalStepCommitted(ctx context.Context, threadID, stepName, idempotencyKey, actor string)
	GetActivityLog(ctx context.Context, threadID string) ([]map[string]interface{}, error)
}

type ActivityRepository interface {
	ActivityEventRepository
	ActivityArchiveRepository
}

// ThreadKeyCorrelationRepository coordinates atomic mapping between a caller's
// team-scoped threadKey and a Threadify thread across engine replicas.
type ThreadKeyCorrelationRepository interface {
	GetThreadID(ctx context.Context, companyID, key string) (string, error)
	BindOrGetThreadID(ctx context.Context, companyID, key, threadID string) (string, error)
	AcquireCreationLock(ctx context.Context, companyID, key, token string) (bool, error)
	ReleaseCreationLock(ctx context.Context, companyID, key, token string) error
}

// NATSClient provides a minimal interface for consuming messages from NATS subjects.
// It is primarily used by NotificationConsumer for thread-level updates.
type NATSClient interface {
	FetchMessage(subject, consumerName string, timeout time.Duration) (*NATSMessage, error)
}
