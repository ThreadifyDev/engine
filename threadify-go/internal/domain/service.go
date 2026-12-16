package domain

import (
	"context"
	"time"

	"threadify-go/shared/rbac"

	sharedauth "threadify-go/shared/auth"
)

//go:generate mockgen -package=enginemocks -destination=../service/mocks/engine/service_mocks.go -source=service.go

// StepEventProcessor defines the interface for step event processing
type StepEventProcessor interface {
	RecordStepEventDirect(ctx context.Context, event StepEvent, ownerID, serviceName string, subSteps []SubStepCmd) error
	Start() error
	Stop() error
}

// ConnectionManager defines the interface for SDK connection management
type ConnectionManager interface {
	ConnectWithOwnerAndCompany(ownerID, apiKey, serviceName, companyID string) error
	Disconnect(ownerID string) error
	GetClient(ownerID string) (*ConnectedClient, bool)
	IsConnected(ownerID string) bool
	GetClientCompany(ownerID string) (string, bool)
}

// CacheManager defines the interface for caching operations
type CacheManager interface {
	// Thread caching
	GetThread(threadID string) (*Thread, bool)
	SetThread(threadID string, thread *Thread)
	ClearThreadCache(threadID string)

	// Role caching (per-user per-thread)
	GetUserRole(threadID, userID string) (string, bool)
	SetUserRole(threadID, userID, role string)

	ClearThreadRoles(threadID string)

	// Rulebook graph caching
	GetRulebookGraph(rulebookName string, version int, companyID string) (*RulebookGraph, bool)
	SetRulebookGraph(rulebookName string, version int, companyID string, graph *RulebookGraph)
	ClearRulebookCache(rulebookName string, version int, companyID string)

	// Step status caching (for duplicate detection)
	GetStepStatus(stepHashKey string) (string, bool)
	SetStepStatus(stepHashKey, status string)
	ClearStepStatus(stepHashKey string)

	// Runtime role permission caching (global, not per-user)
	GetRuntimeRolePermissions(runtimeRole string) ([]string, bool)
	SetRuntimeRolePermissions(runtimeRole string, permissions []string)
}

// BackgroundService defines the interface for services that run in the background.
type BackgroundService interface {
	Start() error
	Stop() error
}

// TimeoutMonitor defines the interface for thread timeouts
type TimeoutMonitor interface {
	ScheduleTimeout(ctx context.Context, event TimeoutEvent) error
	CancelTimeout(ctx context.Context, timeoutID, threadID, reason string) error
}

// RulebookService defines the interface for rulebook management
type RulebookService interface {
	GetAllRulebooks(ctx context.Context, companyID string, search string, limit, offset int) (int, interface{})
	CreateRulebook(ctx context.Context, ownerID, companyID, createdBy, source string) (int, interface{})
	GetRulebook(ctx context.Context, rulebookID, companyID string, version *int) (int, interface{})
	UpdateRulebook(ctx context.Context, rulebookID, companyID, createdBy, source string) (int, interface{})
	DeleteRulebook(ctx context.Context, rulebookID, companyID string) (int, interface{})
	GetAllRulebookVersions(ctx context.Context, rulebookID, companyID string, limit, offset int) (int, interface{})
	GetRulebookVersion(ctx context.Context, rulebookID string, version int, companyID string) (int, interface{})
	DeleteRulebookVersion(ctx context.Context, rulebookID string, version int, companyID string) (int, interface{})
}

// ThreadService defines the interface for thread-related operations
type ThreadService interface {
	HandleConnect(ctx context.Context, req *ConnectCmd) *ConnectResponse
	HandleStartThread(ctx context.Context, req *StartThreadCmd, ownerID, companyID string) *StartThreadResponse
	HandleRecordEvent(ctx context.Context, req *RecordEventCmd, ownerID, companyID string) *RecordEventResponse
	HandleAddRefs(ctx context.Context, req *AddRefsCmd, ownerID string) *AddRefsResponse
	HandleInviteParty(ctx context.Context, req *InvitePartyCmd, ownerID, companyID string, threadIDs []string) (*InvitePartyResponse, error)
	HandleJoinThread(ctx context.Context, req *JoinThreadCmd, userID, companyID string) (*JoinThreadResponse, error)
	HandleClose(ownerID string) *CloseConnectionResponse
	EndThread(ctx context.Context, threadID, actorID, actorService string, status ThreadStatus, reason string, recordedAt time.Time) error
}

// ThreadKeyWriter exposes thread lookup and creation for keyed thread resolution.
type ThreadKeyWriter interface {
	LookupThreadForIngestion(ctx context.Context, threadID, ownerID, companyID string) (*Thread, error)
	StartThreadForIngestion(ctx context.Context, req *StartThreadCmd, ownerID, companyID string) *StartThreadResponse
}

// InvitationTokenService defines the interface for invitation JWT token operations
type InvitationTokenService interface {
	CreateToken(threadID, userID, role, accessLevel string, expiry time.Duration) (string, error)
	ValidateToken(tokenString string) (*ThreadInvitationClaims, error)
	ValidateAccessLevel(accessLevel string) error
	ParseExpiry(expiresIn string) (time.Duration, error)
}

// NotificationConsumer defines the interface for thread-level notification subscriptions
type NotificationConsumer interface {
	Unsubscribe(threadID, ownerID string) error
}

// NotificationRouter defines the interface for internal notification routing
type NotificationRouter interface {
	HandleConnect(sessionID, ownerID string, maxInFlight int, conn SDKConnection, connMutex SDKMutex) error
	HandleDisconnect(sessionID string) error
	HandleSubscribe(sessionID, stepName, rulebook string, eventTypes []string) error
	HandleUnsubscribe(sessionID, stepName, rulebook string) error
	HandleAck(ackToken string) error
}

// NotificationPublisher defines the interface for publishing notifications.
type NotificationPublisher interface {
	PublishNotification(ctx context.Context, notification ValidationNotification) error
}

type UserInfo struct {
	Roles         []string
	OwnerID       string
	CompanyID     string
	Role          string
	TeamID        string
	IsDefaultTeam bool
	Claims        *sharedauth.TokenClaims
}

type AuthService interface {
	ValidateApiKey(apiKey string) (*UserInfo, error)
	VerifyToken(ctx context.Context, token string) (*sharedauth.TokenClaims, error)
	GetUserRoles(ctx context.Context, userID, scope string, expiresAt time.Time) ([]string, error)
}

// RBACLoader defines the interface for RBAC operations
type RBACLoader interface {
	CheckPermission(userPermissions []string, required string) bool
	GetRolesByLevel(level string) map[string]rbac.Role
	GetPermissionsForRoles(roleNames []string, scopeLevel string) []string
}

// SDKConnection is a mockable transport writer for server-pushed SDK session messages.
type SDKConnection interface {
	WriteJSON(v interface{}) error
}

// SDKMutex is a mockable subset of sync.Mutex for connection writing.
type SDKMutex interface {
	Lock()
	Unlock()
}
