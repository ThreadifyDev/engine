package domain

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

var (
	ErrFusedConnectionNotFound   = errors.New("fused connection not found")
	ErrFusedOAuthSessionNotFound = errors.New("fused oauth session not found or expired")
	ErrFusedMappingNotFound      = errors.New("fused event mapping not found")
)

// FusedConnection stores a team's connection to their Fused Engine and active Fused App version.
// All secret fields are stored encrypted at rest and must never be serialized to API responses.
type FusedConnection struct {
	ID                         string          `json:"id"`
	CompanyID                  string          `json:"companyId"`
	TeamID                     string          `json:"teamId"`
	TeamName                   string          `json:"teamName,omitempty"`
	TeamSlug                   string          `json:"teamSlug,omitempty"`
	EngineURL                  string          `json:"engineUrl"`
	GRPCURL                    string          `json:"grpcUrl,omitempty"`
	AppFamilyID                string          `json:"appFamilyId,omitempty"`
	AppName                    string          `json:"appName,omitempty"`
	ActiveVersionID            string          `json:"activeVersionId"`
	ActiveVersionLabel         string          `json:"activeVersionLabel,omitempty"`
	ExecutionTokenCiphertext   string          `json:"-"`
	ExecutionTokenPreview      string          `json:"executionTokenPreview,omitempty"`
	OAuthClientID              string          `json:"oauthClientId,omitempty"`
	OAuthClientSecretCipher    string          `json:"-"`
	OAuthAccessTokenCipher     string          `json:"-"`
	OAuthRefreshTokenCipher    string          `json:"-"`
	OAuthTokenExpiresAt        *time.Time      `json:"oauthTokenExpiresAt,omitempty"`
	WebhookSecretCiphertext    string          `json:"-"`
	WebhooksEnabled            bool            `json:"webhooksEnabled"`
	CachedOpenAPIJSON          json.RawMessage `json:"-"`
	CachedWebhooksJSON         json.RawMessage `json:"-"`
	LastHealthStatus           string          `json:"lastHealthStatus,omitempty"`
	LastHealthError            string          `json:"lastHealthError,omitempty"`
	LastHealthCheckedAt        *time.Time      `json:"lastHealthCheckedAt,omitempty"`
	CreatedBy                  string          `json:"createdBy"`
	UpdatedBy                  string          `json:"updatedBy"`
	CreatedAt                  time.Time       `json:"createdAt"`
	UpdatedAt                  time.Time       `json:"updatedAt"`
}

// FusedOAuthSession stores transient PKCE state for browser OAuth authorization against a Fused Engine.
type FusedOAuthSession struct {
	State                  string    `json:"state"`
	CompanyID              string    `json:"companyId"`
	TeamID                 string    `json:"teamId"`
	UserID                 string    `json:"userId"`
	EngineURL              string    `json:"engineUrl"`
	ClientID               string    `json:"clientId"`
	ClientSecretCiphertext string    `json:"-"`
	RedirectURI            string    `json:"redirectUri"`
	CodeVerifierCiphertext string    `json:"-"`
	ExpiresAt              time.Time `json:"expiresAt"`
	CreatedAt              time.Time `json:"createdAt"`
}

// FusedEventMapping routes inbound Fused webhook events (service_slug, event_name) onto a
// Threadify rulebook step, correlating onto an existing or new thread via (ThreadRefKey, ThreadKeyPath).
type FusedEventMapping struct {
	ID              string            `json:"id"`
	CompanyID       string            `json:"companyId"`
	TeamID          string            `json:"teamId"`
	TeamSlug        string            `json:"teamSlug,omitempty"`
	Name            string            `json:"name"`
	ServiceSlug     string            `json:"service"`
	EventName       string            `json:"event"`
	RulebookName    string            `json:"rulebook"`
	StepName        string            `json:"step"`
	ThreadRefKey    string            `json:"threadRefKey,omitempty"`
	ThreadKeyPath   string            `json:"threadKeyPath,omitempty"`
	RefMappings     map[string]string `json:"refs,omitempty"`
	ContextMappings map[string]string `json:"context,omitempty"`
	Status          string            `json:"status"`
	Enabled         bool              `json:"enabled"`
	CreatedBy       string            `json:"createdBy,omitempty"`
	UpdatedBy       string            `json:"updatedBy,omitempty"`
	CreatedAt       time.Time         `json:"createdAt"`
	UpdatedAt       time.Time         `json:"updatedAt"`
}

// FusedWebhookDelivery records a deduplicated inbound Fused webhook event delivery.
type FusedWebhookDelivery struct {
	ID              string    `json:"id"`
	CompanyID       string    `json:"companyId"`
	TeamID          string    `json:"teamId"`
	DeliveryID      string    `json:"deliveryId"`
	ServiceSlug     string    `json:"service"`
	EventName       string    `json:"event"`
	Source          string    `json:"source"`
	MatchedMappings int       `json:"matchedMappings"`
	ThreadIDs       []string  `json:"threadIds"`
	ReceivedAt      time.Time `json:"receivedAt"`
}

// FusedTeamInfo resolves team metadata for Fused connections and mappings.
type FusedTeamInfo struct {
	CompanyID string
	ID        string
	Name      string
	Slug      string
	IsDefault bool
}

// FusedStore persists team-scoped Fused connections, OAuth PKCE sessions, event mappings, and webhook deliveries.
type FusedStore interface {
	ResolveTeam(ctx context.Context, companyID, teamRef string) (*FusedTeamInfo, error)
	ResolveTeamBySlugPublic(ctx context.Context, teamSlug string) (*FusedTeamInfo, error)
	ResolveDefaultTeamPublic(ctx context.Context) (*FusedTeamInfo, error)

	GetConnection(ctx context.Context, companyID, teamID string) (*FusedConnection, error)
	ListConnectionsByCompany(ctx context.Context, companyID string) ([]*FusedConnection, error)
	ListActiveGRPCWebhookConnections(ctx context.Context) ([]*FusedConnection, error)
	UpsertConnection(ctx context.Context, conn *FusedConnection) (*FusedConnection, error)
	// UpsertOAuthConnection preserves an existing webhook secret even on concurrent sign-ins.
	UpsertOAuthConnection(ctx context.Context, conn *FusedConnection) (*FusedConnection, error)
	UpdateHealthStatus(ctx context.Context, companyID, teamID, status, errMsg string, checkedAt time.Time) error
	DeleteConnection(ctx context.Context, companyID, teamID string) error

	CreateOAuthSession(ctx context.Context, sess *FusedOAuthSession) error
	ConsumeOAuthSession(ctx context.Context, state string, now time.Time) (*FusedOAuthSession, error)

	ListEventMappings(ctx context.Context, companyID, teamID string) ([]FusedEventMapping, error)
	ListAllEventMappingsByCompany(ctx context.Context, companyID string) ([]FusedEventMapping, error)
	MatchEventMappings(ctx context.Context, companyID, teamID, serviceSlug, eventName string) ([]FusedEventMapping, error)
	SyncEventMappings(ctx context.Context, companyID, teamID, actorID string, mappings []FusedEventMapping, replaceAll bool) ([]FusedEventMapping, error)
	DeleteEventMapping(ctx context.Context, companyID, teamID, mappingID string) error

	ClaimWebhookDelivery(ctx context.Context, delivery *FusedWebhookDelivery) (claimed bool, err error)
	FinalizeWebhookDelivery(ctx context.Context, companyID, teamID, deliveryID string, matched int, threadIDs []string) error
	ReleaseWebhookDelivery(ctx context.Context, companyID, teamID, deliveryID string) error
	FindActiveThreadByRef(ctx context.Context, companyID, teamID, rulebookName, refKey, refValue string) (string, error)
	EnsureThreadTeam(ctx context.Context, threadID, teamID string) error
}
