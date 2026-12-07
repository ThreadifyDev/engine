package graphql

import (
	"context"
	"errors"
	"net/http"

	"github.com/vektah/gqlparser/v2/gqlerror"

	"github.com/threadify/engine/internal/graphql/scalars"
)

// SettingsReads serves the settings and account queries. The Engine wires in
// the functions behind them; each finds the caller in ctx and answers with the
// JSON document the dashboard and the CLI read.
type SettingsReads interface {
	EngineSettings(ctx context.Context) (any, error)
	AISettings(ctx context.Context) (any, error)
	IngestionRules(ctx context.Context) (any, error)
	BrowserActionMappings(ctx context.Context) (any, error)
	ObservedBrowserActions(ctx context.Context) (any, error)
	EngineUsers(ctx context.Context) (any, error)
	UserProfile(ctx context.Context, minimal bool) (any, error)
	ServiceAccounts(ctx context.Context) (any, error)
	Roles(ctx context.Context, level string) (any, error)
	APIKeys(ctx context.Context) (any, error)
	CodeSamples(ctx context.Context, codeType string) (any, error)
	BillingPlan(ctx context.Context) (any, error)
	EntityProfileView(ctx context.Context, typeID string) (any, error)
	EntityProfileTypes(ctx context.Context) (any, error)
	MetricsTemplates(ctx context.Context) (any, error)
	AgentStatus(ctx context.Context) (any, error)
	FusedConnector(ctx context.Context, team string) (any, error)
	FusedOpenAPI(ctx context.Context, team string) (any, error)
	FusedEventMappings(ctx context.Context, team string) (any, error)
}

// SetSettings wires in the settings and account queries.
func (r *Resolver) SetSettings(settings SettingsReads) { r.settings = settings }

type requestOriginKey struct{}

// WithRequestOrigin stores the request origin for reads that build dashboard URLs.
func WithRequestOrigin(ctx context.Context, origin string) context.Context {
	return context.WithValue(ctx, requestOriginKey{}, origin)
}

// RequestOriginFrom returns the request origin kept by WithRequestOrigin.
func RequestOriginFrom(ctx context.Context) string {
	origin, _ := ctx.Value(requestOriginKey{}).(string)
	return origin
}

// readFailure is a refused or failed read: the HTTP status the dashboard and
// the CLI act on, and its error fields ("error", sometimes "message").
type readFailure interface {
	ReadStatus() int
	ReadFields() map[string]any
}

func (r *queryResolver) settingsRead(ctx context.Context, read func(SettingsReads) (any, error)) (scalars.JSON, error) {
	if r.settings == nil {
		return nil, gqlerror.Errorf("This read isn't available on this engine")
	}
	value, err := read(r.settings)
	if err == nil {
		return value, nil
	}
	var failure readFailure
	if !errors.As(err, &failure) {
		return nil, &gqlerror.Error{Message: "An internal error occurred.", Extensions: map[string]any{"status": http.StatusInternalServerError}}
	}
	status, fields := failure.ReadStatus(), failure.ReadFields()
	message, _ := fields["message"].(string)
	code, _ := fields["error"].(string)
	if message == "" {
		message = code
	}
	if message == "" {
		message = http.StatusText(status)
	}
	extensions := map[string]any{"status": status}
	if code != "" {
		extensions["code"] = code
	}
	for key, value := range fields {
		if key != "message" && key != "error" {
			extensions[key] = value
		}
	}
	return nil, &gqlerror.Error{Message: message, Extensions: extensions}
}
