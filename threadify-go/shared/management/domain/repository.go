package domain

import (
	"context"
	"time"
)

//go:generate mockgen -destination=../service/mocks/repository/user/mock.go -package=repomocks . UserRepository
type UserRepository interface {
	CreateTx(ctx context.Context, tx ExecContext, user *User) error
	FindByEmail(ctx context.Context, email string) (*User, error)
	FindProfileWithCompany(ctx context.Context, userID, companyID string) (*UserProfile, error)
	ListTeamMembersByCompanyID(ctx context.Context, companyID string) ([]*TeamMember, error)
	FindByID(ctx context.Context, id string) (*User, error)
	FindByIDWithRoles(ctx context.Context, id string) (*User, []string, error)
	FindByAuthUserID(ctx context.Context, authUserID string) (*User, error)
	UpdateAuthUserID(ctx context.Context, id, authUserID string) error
	UpdateEmailVerified(ctx context.Context, id string, verified bool) error
	UpdateLastLogin(ctx context.Context, id string) error
	UpdateProfileAndCompany(ctx context.Context, userID, companyID string, req *UpdateProfileCmd) (*User, error)
	MarkFirstInstrumentationDoneReturning(ctx context.Context, id string) (*User, error)
	GetPasswordChangedAt(ctx context.Context, id string) (*time.Time, error)
	GetPasswordHash(ctx context.Context, email string) (string, error)
	ClearPasswordHash(ctx context.Context, userID string) error
	ArchiveUser(ctx context.Context, userID, archivedEmail string) error
	Delete(ctx context.Context, id string) error
	DeleteTx(ctx context.Context, tx ExecContext, id string) error
}

//go:generate mockgen -destination=../service/mocks/repository/company/mock.go -package=repomocks . CompanyRepository
type CompanyRepository interface {
	CreateTx(ctx context.Context, tx ExecContext, company *Company) error
	FindByID(ctx context.Context, id string) (*Company, error)
	UpdateDetails(ctx context.Context, id string, industry, size, useCase *string) error
	UpdateName(ctx context.Context, id, name string) error
	UpdateRetention(ctx context.Context, id string, days int) error
	Delete(ctx context.Context, id string) error
	DeleteTx(ctx context.Context, tx ExecContext, id string) error
}

//go:generate mockgen -destination=../service/mocks/repository/apikey/mock.go -package=repomocks . APIKeyRepository
type APIKeyRepository interface {
	CreateForExistingServiceAccount(ctx context.Context, apiKey *APIKey, restricted bool, callerTeam string) error
	CreateWithNewServiceAccountAndRole(ctx context.Context, sa *ServiceAccount, roleName, assignedBy string, apiKey *APIKey) error
	FindByCompanyID(ctx context.Context, companyID string) ([]*APIKey, error)
	FindByCompanyAndTeamScope(ctx context.Context, companyID, teamID, userID string) ([]*APIKey, error)
	FindByHashWithUserStatus(ctx context.Context, keyHash string) (*APIKey, bool, error)
	RevokeScoped(ctx context.Context, keyID, companyID string, restricted bool, callerTeam, callerUserID string) error
	UpdateLastUsed(ctx context.Context, id string) error
	DeleteExpired(ctx context.Context) error
}

//go:generate mockgen -destination=../service/mocks/repository/invitation/mock.go -package=repomocks . TeamInvitationRepository
type TeamInvitationRepository interface {
	Create(ctx context.Context, invitation *TeamInvitation) error
	CreateTx(ctx context.Context, tx ExecContext, invitation *TeamInvitation) error
	GetByToken(ctx context.Context, token string) (*TeamInvitation, error)
	GetByID(ctx context.Context, id string) (*TeamInvitation, error)
	MarkAccepted(ctx context.Context, invitationID, userID string) error
	MarkAcceptedTx(ctx context.Context, tx ExecContext, invitationID, userID string) error
	UpdateStatus(ctx context.Context, invitationID, status string) error
	Delete(ctx context.Context, invitationID string) error
	DeleteTx(ctx context.Context, tx ExecContext, invitationID string) error
	RefreshInvitation(ctx context.Context, invitationID, newToken string, expiresAt time.Time) error
	GetPendingByCompanyAndEmail(ctx context.Context, companyID, email string) (*TeamInvitation, error)
	ListByCompany(ctx context.Context, companyID string) ([]*TeamInvitation, error)
	DeleteExpired(ctx context.Context) (int64, error)
}

//go:generate mockgen -destination=../service/mocks/repository/outbox/mock.go -package=repomocks . OutboxRepository
type OutboxRepository interface {
	Create(ctx context.Context, event *OutboxEvent) error
	CreateTx(ctx context.Context, tx ExecContext, event *OutboxEvent) error
	FetchPendingDue(ctx context.Context, limit int) ([]*OutboxEvent, error)
	ExistsByReference(ctx context.Context, eventType, referenceID string) (bool, error)
	ExistsPendingByReference(ctx context.Context, eventType, referenceID string) (bool, error)
	MarkDone(ctx context.Context, id string) error
	MarkFailedWithRetry(ctx context.Context, id, lastErr string, nextRunAt time.Time) error
	PruneProcessed(ctx context.Context, before time.Time) (int64, error)
}

//go:generate mockgen -destination=../service/mocks/repository/userrole/mock.go -package=repomocks . UserRoleRepository
type UserRoleRepository interface {
	AssignRoleToUser(ctx context.Context, userID, roleName, assignedBy string) error
	AssignRoleToUserTx(ctx context.Context, tx ExecContext, userID, roleName, assignedBy string) error
	GetUserRoles(ctx context.Context, userID string) ([]string, error)
	RemoveRoleFromUser(ctx context.Context, userID, roleName string) error
	AssignRoleToServiceAccount(ctx context.Context, serviceAccountID, roleName, assignedBy string) error
	GetServiceAccountRoles(ctx context.Context, serviceAccountID string) ([]string, error)
}

//go:generate mockgen -destination=../service/mocks/repository/serviceaccount/mock.go -package=repomocks . ServiceAccountRepository
type ServiceAccountRepository interface {
	CreateWithRole(ctx context.Context, sa *ServiceAccount, roleName, assignedBy string) error
	FindByID(ctx context.Context, id string) (*ServiceAccount, error)
	FindByCompanyID(ctx context.Context, companyID string) ([]*ServiceAccount, error)
	FindByCompanyAndTeamID(ctx context.Context, companyID, teamID string) ([]*ServiceAccount, error)
	UpdateScoped(ctx context.Context, id, companyID, name string, description *string, isActive bool, requestedTeamID string, updatedAt time.Time, restricted bool, callerTeam string) (*ServiceAccount, error)
	DeleteScoped(ctx context.Context, id, companyID string, restricted bool, callerTeam string) error
	UpdateLastUsed(ctx context.Context, id string) error
	IsServiceAccountActive(ctx context.Context, id string) (bool, error)
}

//go:generate mockgen -destination=../service/mocks/repository/agent/mock.go -package=repomocks . AgentRepository
type AgentRepository interface {
	CreateConversation(ctx context.Context, conv *AgentConversation) error
	CreateConversationWithParent(ctx context.Context, conv *AgentConversation, parentConvID string) error
	GetConversations(ctx context.Context, companyID string) ([]AgentConversation, error)
	UpdateConversationStats(ctx context.Context, convID string, messageCount, tokenCount int) error
	GetConversationStats(ctx context.Context, convID string) (messageCount, tokenCount int, err error)
	AddMessage(ctx context.Context, msg *AgentMessage) error
	GetMessages(ctx context.Context, convID string) ([]*AgentMessage, error)
	DeleteConversation(ctx context.Context, convID string, userID string) error
	SaveContext(ctx context.Context, agentCtx *AgentContext) error
	GetContext(ctx context.Context, convID string) ([]*AgentContext, error)
}
