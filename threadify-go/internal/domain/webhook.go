package domain

import (
	"context"
	"errors"
	"time"
)

const (
	WebhookVersionStatusDraft    = "draft"
	WebhookVersionStatusLive     = "live"
	WebhookVersionStatusReplaced = "replaced"
	WebhookVersionStatusArchived = "archived"
)

var (
	ErrWebhookHandlerNotFound      = errors.New("webhook handler not found")
	ErrWebhookHandlerAlreadyExists = errors.New("webhook handler already exists")
	ErrWebhookVersionNotFound      = errors.New("webhook handler version not found")
)

// WebhookHandler represents a hosted `@threadify/webhooks` definition scoped to a company and team.
type WebhookHandler struct {
	ID            string    `json:"id"`
	CompanyID     string    `json:"companyId"`
	TeamID        string    `json:"teamId"`
	TeamName      string    `json:"teamName,omitempty"`
	TeamSlug      string    `json:"teamSlug,omitempty"`
	Name          string    `json:"name"`
	Description   string    `json:"description"`
	Enabled       bool      `json:"enabled"`
	LatestVersion int       `json:"latestVersion"`
	LiveVersion   *int      `json:"liveVersion,omitempty"`
	Events        []string  `json:"events"`
	DeclaredSteps []string  `json:"declaredSteps"`
	CreatedBy     string    `json:"createdBy"`
	UpdatedBy     string    `json:"updatedBy,omitempty"`
	CreatedAt     time.Time `json:"createdAt"`
	UpdatedAt     time.Time `json:"updatedAt"`
}

// WebhookHandlerVersion represents one immutable version of a hosted `@threadify/webhooks` handler.
type WebhookHandlerVersion struct {
	ID            string     `json:"id"`
	HandlerID     string     `json:"handlerId"`
	HandlerName   string     `json:"handlerName,omitempty"`
	Version       int        `json:"version"`
	Status        string     `json:"status"`
	Events        []string   `json:"events"`
	DeclaredSteps []string   `json:"declaredSteps"`
	SourceTS      string     `json:"source"`
	CompiledJS    string     `json:"compiled,omitempty"`
	ContentHash   string     `json:"contentHash"`
	Origin        string     `json:"origin,omitempty"`
	GitCommit     *string    `json:"gitCommit,omitempty"`
	CreatedBy     string     `json:"createdBy"`
	PublishedBy   *string    `json:"publishedBy,omitempty"`
	PublishedAt   *time.Time `json:"publishedAt,omitempty"`
	CreatedAt     time.Time  `json:"createdAt"`
}

// LiveWebhookRecord pairs a WebhookHandler with its live (or active) WebhookHandlerVersion.
type LiveWebhookRecord struct {
	Handler WebhookHandler
	Version WebhookHandlerVersion
}

// SaveWebhookVersionParams carries the inputs for creating or idempotently matching a webhook version.
type SaveWebhookVersionParams struct {
	CreateOnly    bool
	CreationID    string
	CompanyID     string
	TeamID        string
	Name          string
	Description   string
	Events        []string
	DeclaredSteps []string
	SourceTS      string
	CompiledJS    string
	ContentHash   string
	Origin        string
	GitCommit     string
	ActorID       string
	Publish       bool
}

// WebhookHandlerStore persists team-scoped `@threadify/webhooks` definitions and immutable versions.
type WebhookHandlerStore interface {
	ResolveTeam(ctx context.Context, companyID, teamRef string) (*FusedTeamInfo, error)

	ListByTeam(ctx context.Context, companyID, teamID string) ([]WebhookHandler, error)
	ListByCompany(ctx context.Context, companyID string) ([]WebhookHandler, error)
	GetByName(ctx context.Context, companyID, name string) (*WebhookHandler, error)
	GetVersion(ctx context.Context, companyID, name string, version int, wantLive bool) (*WebhookHandler, *WebhookHandlerVersion, error)
	ListVersions(ctx context.Context, companyID, name string) (*WebhookHandler, []WebhookHandlerVersion, error)

	SaveVersion(ctx context.Context, p SaveWebhookVersionParams) (*WebhookHandler, *WebhookHandlerVersion, bool, error)
	TransitionVersionStatus(ctx context.Context, companyID, name string, version int, status, actorID string) (*WebhookHandler, *WebhookHandlerVersion, error)
	SetEnabled(ctx context.Context, companyID, teamID, name string, enabled bool, actorID string) (*WebhookHandler, error)

	ListActiveLiveByTeam(ctx context.Context, companyID, teamID string) ([]LiveWebhookRecord, error)
	ListAllActiveLive(ctx context.Context) ([]LiveWebhookRecord, error)
}

// WebhookThreadStore supplies the correlation and team assignment shared by providers.
type WebhookThreadStore interface {
	FindActiveThreadByRef(ctx context.Context, companyID, teamID, rulebookName, refKey, refValue string) (string, error)
	EnsureThreadTeam(ctx context.Context, threadID, teamID string) error
}
