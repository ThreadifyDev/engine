package domain

import (
	"context"
	"errors"
)

var ErrNangoConnectionNotFound = errors.New("nango connection not found")

// NangoConnection contains only encrypted credentials. Secrets never enter API responses.
type NangoConnection struct {
	CompanyID                   string
	TeamID                      string
	BaseURL                     string
	SecretKeyCiphertext         string `json:"-"`
	WebhookSigningKeyCiphertext string `json:"-"`
	WebhooksEnabled             bool
}

type NangoStore interface {
	WebhookThreadStore
	ResolveTeam(ctx context.Context, companyID, teamRef string) (*FusedTeamInfo, error)
	ResolveTeamBySlugPublic(ctx context.Context, teamSlug string) (*FusedTeamInfo, error)
	GetConnection(ctx context.Context, companyID, teamID string) (*NangoConnection, error)
	UpsertConnection(ctx context.Context, conn *NangoConnection, actorID string) error
	DeleteConnection(ctx context.Context, companyID, teamID string) error
	// UpdateConnection applies credential changes atomically across engine replicas.
	UpdateConnection(ctx context.Context, companyID, teamID, actorID string, update func(*NangoConnection) error) error
	// WithWebhookDelivery serializes duplicate payloads and only marks successful
	// deliveries complete. Failed/crashed attempts can retry with the same step IDs.
	WithWebhookDelivery(ctx context.Context, companyID, teamID, digest string, ingest func(deliveryID string) error) (duplicate bool, err error)
}
