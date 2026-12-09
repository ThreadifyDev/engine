package domain

import (
	"context"
	"errors"
	"time"
)

// ErrThreadTerminal indicates a thread has already reached a terminal state.
var ErrThreadTerminal = errors.New("thread already terminal")

//go:generate mockgen -package=enginemocks -destination=../service/mocks/engine/repository_mocks.go -source=repository.go

type ContractRepository interface {
	CreateContractWithVersion(ctx context.Context, contract *Contract, version *ContractVersion) error
	UpdateAndCreateVersion(ctx context.Context, params UpdateContractParams, v *ContractVersion, replacePrevLive bool) (*Contract, error)

	// GetByID is the canonical single-contract lookup by primary key.
	GetByID(ctx context.Context, contractID string) (*Contract, error)
	GetByIDAndCompany(ctx context.Context, contractID, companyID string) (*Contract, error)
	GetByNameAndCompany(ctx context.Context, name, companyID string) (*Contract, error)

	GetContractAndVersionByID(ctx context.Context, contractID string, version int) (*Contract, *ContractVersion, error)
	GetContractAndVersionByName(ctx context.Context, name, companyID string, version int) (*Contract, *ContractVersion, error)
	GetContractsAndVersionsBatch(ctx context.Context, companyID string, names []string, versions []int) (map[string]ContractWithSelectedVersion, map[string]*Contract, error)
	ListForFlowGraph(ctx context.Context, companyID, contractFilter string, includeDrafts bool, limit int) ([]ContractWithSelectedVersion, error)

	GetAllByCompany(ctx context.Context, companyID string, opts ContractListOptions) (ContractListResult, error)
	GetVersionsPage(ctx context.Context, contractID string, limit, offset int) ([]*ContractVersion, int, error)

	SoftDeleteScoped(ctx context.Context, contractID, companyID string) (int, error)
	SoftDeleteVersionScoped(ctx context.Context, contractID string, version int, companyID string) (int, string, error)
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

// ThreadHashStore atomically advances a thread's HMAC hash chain while verifying
// that the thread is still active (non-terminal).
type ThreadHashStore interface {
	AdvanceHash(ctx context.Context, threadID, version string, compute func(oldHash string) (string, error)) (oldHash, newHash string, err error)
}

type ActivityEventRepository interface {
	RecordAccessGranted(ctx context.Context, threadID, userID string, access *UserAccess, invitedBy, serviceName, runtimeRole string) error
	RecordInvitationUsed(ctx context.Context, threadID, userID, role, invitedBy, serviceName string) error
	RecordThreadCreated(ctx context.Context, threadID, creatorID, creatorRole, serviceName string) error
}

type ActivityArchiveRepository interface {
	ArchiveValidationResults(ctx context.Context, threadID string, stepID string, stepName string, idempotencyKey string, notifications []ValidationNotification, finalStatus string, hasCriticalViolation bool) error
	ArchiveThreadMetadata(ctx context.Context, thread *Thread, status ThreadStatus) error
	ArchiveStepState(ctx context.Context, stepState *StepStateSnapshot) error
	GetActivityLog(ctx context.Context, threadID string) ([]map[string]interface{}, error)
}

type ActivityRepository interface {
	ActivityEventRepository
	ActivityArchiveRepository
}

// OTelTraceCorrelationRepository coordinates the one-to-one mapping between an
// OpenTelemetry trace and a Threadify thread across engine replicas.
type OTelTraceCorrelationRepository interface {
	GetThreadID(ctx context.Context, companyID, traceID string) (string, error)
	GetTraceCorrelation(ctx context.Context, companyID, traceID string) (string, bool, error)
	GetTraceCorrelationsBatch(ctx context.Context, companyIDs, traceIDs []string) (map[[2]string]OTelCorrelationState, error)
	BindOrGetThreadID(ctx context.Context, companyID, traceID, threadID string) (string, error)
	MarkTraceCompleted(ctx context.Context, companyID, traceID string) error
	AcquireCreationLock(ctx context.Context, companyID, traceID, token string) (bool, error)
	ReleaseCreationLock(ctx context.Context, companyID, traceID, token string) error
	ClaimSpanWithTraceCheck(ctx context.Context, companyID, traceID, spanID, token string) (alreadyDone bool, claimed bool, traceCompleted bool, err error)
	ClaimSpansBatch(ctx context.Context, claims []OTelSpanClaimInput) ([]OTelSpanClaimOutcome, error)
	CompleteSpansBatch(ctx context.Context, claims []OTelSpanClaimInput) error
	ReleaseSpansBatch(ctx context.Context, claims []OTelSpanClaimInput) error
}

// NATSClient provides a minimal interface for consuming messages from NATS subjects.
// It is primarily used by NotificationConsumer for thread-level updates.
type NATSClient interface {
	FetchMessage(subject, consumerName string, timeout time.Duration) (*NATSMessage, error)
}
