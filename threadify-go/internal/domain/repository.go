package domain

import (
	"context"
	"errors"
	"time"

	shareddomain "threadify-go/shared/domain"
)

// ErrThreadTerminal indicates a thread has already reached a terminal state.
var ErrThreadTerminal = errors.New("thread already terminal")

//go:generate mockgen -package=enginemocks -destination=../service/mocks/engine/repository_mocks.go -source=repository.go

type ContractRepository interface {
	Create(ctx context.Context, contract *Contract) error
	CreateContractWithVersion(ctx context.Context, contract *Contract, version *ContractVersion) error

	// Update applies the fields in params and returns the updated contract.
	Update(ctx context.Context, params UpdateContractParams) (*Contract, error)

	// GetByID is the canonical single-contract lookup by primary key.
	GetByID(ctx context.Context, contractID string) (*Contract, error)
	GetByIDAndCompany(ctx context.Context, contractID, companyID string) (*Contract, error)

	GetByName(ctx context.Context, name string) (*Contract, error)
	// GetByNameSummary returns a contract with only basic fields populated (ID, Name, OwnerID).
	GetByNameSummary(ctx context.Context, name string) (*Contract, error)
	GetByNameAndCompany(ctx context.Context, name, companyID string) (*Contract, error)

	GetAllByCompany(ctx context.Context, companyID string, opts ContractListOptions) (ContractListResult, error)

	CountByCompany(ctx context.Context, companyID string) (int, error)

	SoftDelete(ctx context.Context, contractID string) error

	CreateVersion(ctx context.Context, v *ContractVersion) error
	GetVersion(ctx context.Context, contractID string, version int) (*ContractVersion, error)
	GetLatestVersion(ctx context.Context, contractID string) (*ContractVersion, error)
	GetAllVersions(ctx context.Context, contractID string) ([]*ContractVersion, error)

	SoftDeleteVersion(ctx context.Context, contractID string, version int) error
}

type AuthRepository interface {
	ValidateAPIKey(ctx context.Context, keyHash string) (*AuthInfo, error)
	GetUserRoles(ctx context.Context, principalID string, principalType string) ([]string, error)
}

type ActorRepository interface {
	ResolveActors(ctx context.Context, ids []string) ([]*ActorInfo, error)
}

type BillingRepository interface {
	CreateSnapshot(ctx context.Context, snapshot *shareddomain.BillingSnapshot) error
	FindSnapshotByInvoiceID(ctx context.Context, externalInvoiceID string) (*shareddomain.BillingSnapshot, error)
	UpdateSnapshotInvoiceID(ctx context.Context, snapshotID string, invoiceID string) error
	UpdateSnapshotPaymentStatus(ctx context.Context, snapshotID string, status shareddomain.PaymentStatus) error
	MarkSnapshotPaidByInvoiceID(ctx context.Context, externalInvoiceID string) error
	MarkSnapshotPaidByID(ctx context.Context, snapshotID string, externalInvoiceID string) error
	MarkSnapshotFailedByInvoiceID(ctx context.Context, externalInvoiceID string) error
}

type ThreadRepository interface {
	Save(ctx context.Context, thread *Thread) error
	Delete(ctx context.Context, threadID string) error
	Exists(ctx context.Context, threadID string) (bool, error)
	GetByOwner(ctx context.Context, ownerID string) ([]string, error)
	ExtendTTL(ctx context.Context, threadID string) error
	AddRefs(ctx context.Context, threadID string, refs map[string]string) error

	Get(ctx context.Context, threadID string, opts ...ThreadReadOptions) (*Thread, error)

	GetStepStatus(ctx context.Context, query StepStatusQuery, opts ...ThreadReadOptions) (string, error)
	GetCompletedStepsCount(ctx context.Context, threadID string, opts ...ThreadReadOptions) (int64, error)
	GetCompletedSteps(ctx context.Context, threadID string, opts ...ThreadReadOptions) ([]string, error)

	UpdateThreadStatus(ctx context.Context, threadID string, status string, timestamp time.Time) error
}

type AccessRepository interface {
	GrantOrUpdateAccess(ctx context.Context, params GrantAccessParams) (*UserAccess, error)
	RevokeAccess(ctx context.Context, threadID, userID string) error
	GetUserAccess(ctx context.Context, threadID, userID string, opts ...AccessReadOptions) (*UserAccess, error)
	GetAllAccess(ctx context.Context, threadID string, opts ...AccessReadOptions) (map[string]*UserAccess, error)
}

// LiveAccessRepository extends AccessRepository with role/permission queries
// required by ThreadAccessService and GraphQL resolvers.
type LiveAccessRepository interface {
	AccessRepository
	GetUserIDsByRuntimeRoles(ctx context.Context, threadID string, runtimeRoles []string) ([]string, error)
	PopulateRoleSetsFromPostgres(ctx context.Context, threadID string, runtimeRoles []string) ([]string, error)
	GetUsersByPermissions(ctx context.Context, threadID string, requiredPermissions []string) ([]UserPermissionInfo, error)
	CheckUserReadPermission(ctx context.Context, threadID, userID string) (*PermissionCheckResult, error)
}

// WaitRepository coordinates step permission claims, pending-validation barriers,
// and cross-instance wait wakeups.
type WaitRepository interface {
	Begin(ctx context.Context, req *RecordEventCmd, stepID, owner string) error
	Complete(ctx context.Context, result WaitResult, clearBarrier bool) error
	Result(ctx context.Context, threadID, stepID string) (*WaitResult, error)
	Claim(ctx context.Context, req WaitRequest, owner string, graph *ContractGraph) (*WaitResult, error)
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
	ArchiveThreadMetadata(ctx context.Context, thread *Thread, status string) error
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
	SetThreadIDIfAbsent(ctx context.Context, companyID, traceID, threadID string) (bool, error)
	IsTraceCompleted(ctx context.Context, companyID, traceID string) (bool, error)
	MarkTraceCompleted(ctx context.Context, companyID, traceID string) error
	AcquireCreationLock(ctx context.Context, companyID, traceID, token string) (bool, error)
	ReleaseCreationLock(ctx context.Context, companyID, traceID, token string) error
	GetSpanState(ctx context.Context, companyID, traceID, spanID string) (string, error)
	ClaimSpan(ctx context.Context, companyID, traceID, spanID, token string) (bool, error)
	CompleteSpan(ctx context.Context, companyID, traceID, spanID, token string) error
	ReleaseSpan(ctx context.Context, companyID, traceID, spanID, token string) error
}

// NATSClient provides a minimal interface for consuming messages from NATS subjects.
// It is primarily used by NotificationConsumer for thread-level updates.
type NATSClient interface {
	FetchMessage(subject, consumerName string, timeout time.Duration) (*NATSMessage, error)
}
