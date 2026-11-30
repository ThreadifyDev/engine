package auth

import (
	"context"
	"errors"
	"net/http"

	"threadify-go/shared/actionmapping"
	"threadify-go/shared/ingestion"
)

// Settings and account reads are GraphQL queries. The resolvers call these
// functions directly; there are no REST read routes for them.

// ReadError is a refused or failed read: the HTTP status the dashboard and the
// CLI act on, and the error fields ("error", sometimes "message", "required").
type ReadError struct {
	Status int
	Fields map[string]any
}

// NewReadError reports a read refused with status and a stable error code.
func NewReadError(status int, code string) *ReadError {
	return &ReadError{Status: status, Fields: map[string]any{"error": code}}
}

func (e *ReadError) Error() string {
	if message, ok := e.Fields["message"].(string); ok && message != "" {
		return message
	}
	if code, ok := e.Fields["error"].(string); ok && code != "" {
		return code
	}
	return http.StatusText(e.Status)
}

// ReadStatus and ReadFields let GraphQL report the error without importing this package.
func (e *ReadError) ReadStatus() int            { return e.Status }
func (e *ReadError) ReadFields() map[string]any { return e.Fields }
func readFailed(status int, code string) error  { return NewReadError(status, code) }
func authenticationRequired() error {
	return readFailed(http.StatusUnauthorized, "authentication_required")
}
func (s *BrowserService) readUserError(err error) error {
	switch {
	case errors.Is(err, ErrUserDenied):
		return readFailed(403, "user_management_denied")
	case errors.Is(err, ErrUserMissing):
		return readFailed(404, "user_not_found")
	case errors.Is(err, ErrLastAdmin):
		return readFailed(409, "last_active_admin_required")
	case errors.Is(err, ErrUserConflict):
		return readFailed(409, "user_state_conflict")
	case errors.Is(err, ErrInvalidUser):
		return readFailed(400, "invalid_user")
	default:
		return readFailed(503, "user_management_unavailable")
	}
}

func isReadMethod(r *http.Request) bool {
	return r.Method == http.MethodGet || r.Method == http.MethodHead
}

// EngineSettingsFor is the engineSettings query.
func (s *BrowserService) EngineSettingsFor(ctx context.Context, actor *TokenClaims, configured string) (EngineSettings, error) {
	if actor == nil {
		return EngineSettings{}, authenticationRequired()
	}
	result, err := s.engineSettings(ctx, actor, configured)
	if err != nil {
		return EngineSettings{}, s.readUserError(err)
	}
	return result, nil
}

// AISettingsFor is the aiSettings query.
func (s *BrowserService) AISettingsFor(ctx context.Context, actor *TokenClaims, defaults AIGatewayDefaults) (AISettings, error) {
	if actor == nil {
		return AISettings{}, authenticationRequired()
	}
	view, err := s.aiSettings(ctx, actor, defaults)
	if err != nil {
		return AISettings{}, s.readUserError(err)
	}
	return view, nil
}

// IngestionRulesFor is the ingestionRules query.
func (s *BrowserService) IngestionRulesFor(ctx context.Context, actor *TokenClaims, store ingestion.Store) (any, error) {
	if actor == nil {
		return nil, authenticationRequired()
	}
	if actor.CompanyID != s.registry.CompanyID() || !actorHasPermission(actor, "ingestion_rules.read") {
		return nil, readFailed(403, "forbidden")
	}
	result, err := store.Load(ctx, actor.CompanyID)
	if err != nil {
		return nil, readFailed(503, "ingestion_rules_unavailable")
	}
	return struct {
		ingestion.Settings
		CanManage bool `json:"can_manage"`
	}{result, actorHasPermission(actor, "ingestion_rules.update")}, nil
}

// BrowserActionMappingsFor is the browserActionMappings query.
func (s *BrowserService) BrowserActionMappingsFor(ctx context.Context, actor *TokenClaims, store actionmapping.Store) (any, error) {
	if actor == nil {
		return nil, authenticationRequired()
	}
	if actor.CompanyID != s.registry.CompanyID() || !actorHasPermission(actor, "action_mappings.read") {
		return nil, readFailed(403, "forbidden")
	}
	result, err := store.Load(ctx, actor.CompanyID)
	if err != nil {
		return nil, readFailed(503, "action_mappings_unavailable")
	}
	return struct {
		actionmapping.Settings
		CanManage bool `json:"can_manage"`
	}{result, actorHasPermission(actor, "action_mappings.update")}, nil
}

// ObservedBrowserAction is one browser action name recently seen on threads.
type ObservedBrowserAction struct {
	Name     string `json:"name"`
	Contract string `json:"contract"`
	Version  int    `json:"version"`
	Count    int64  `json:"count"`
}

// ObservedBrowserActionsFor is the observedBrowserActions query.
func (s *BrowserService) ObservedBrowserActionsFor(ctx context.Context, actor *TokenClaims) (any, error) {
	if actor == nil {
		return nil, authenticationRequired()
	}
	if actor.CompanyID != s.registry.CompanyID() || !actorHasPermission(actor, "action_mappings.update") {
		return nil, readFailed(403, "forbidden")
	}
	rows, err := s.pool.Query(ctx, `WITH recent AS (
		SELECT a.payload->>'name' AS name, COALESCE(t.contract_name,'') AS contract,
			COALESCE(t.contract_version,0) AS version, a.recorded_at
		FROM thread_activities a JOIN threads t ON t.id=a.thread_id
		WHERE a.activity_type IN ('browser_action', 'trace_input') AND t.company_id=$1
		ORDER BY a.recorded_at DESC LIMIT 2000
	)
	SELECT name,contract,version,COUNT(*) FROM recent WHERE name IS NOT NULL AND name<>''
	GROUP BY name,contract,version ORDER BY MAX(recorded_at) DESC LIMIT 100`, actor.CompanyID)
	if err != nil {
		return nil, readFailed(503, "observed_actions_unavailable")
	}
	defer rows.Close()
	actions := make([]ObservedBrowserAction, 0)
	for rows.Next() {
		var item ObservedBrowserAction
		if err := rows.Scan(&item.Name, &item.Contract, &item.Version, &item.Count); err != nil {
			return nil, readFailed(503, "observed_actions_unavailable")
		}
		actions = append(actions, item)
	}
	if rows.Err() != nil {
		return nil, readFailed(503, "observed_actions_unavailable")
	}
	return map[string]any{"actions": actions}, nil
}

// EngineUsersFor is the engineUsers query. origin gives the dashboard's login URL.
func (s *BrowserService) EngineUsersFor(ctx context.Context, actor *TokenClaims, origin string) (any, error) {
	if actor == nil {
		return nil, authenticationRequired()
	}
	users, err := s.ListUsers(ctx, actor)
	if err != nil {
		return nil, s.readUserError(err)
	}
	if origin == "" {
		origin = s.origin
	}
	canManage := actorHasPermission(actor, "member.invite") || actorHasPermission(actor, "member.update") || actorHasPermission(actor, "member.delete")
	return map[string]any{"users": users, "can_manage": canManage, "login_url": origin + "/login"}, nil
}

// SessionProfile is the userProfile answer for a dashboard session that
// belongs to a service account, which has no person's profile to show.
func (s *BrowserService) SessionProfile(ctx context.Context, claims *TokenClaims) map[string]any {
	return map[string]any{"user": s.profileFor(ctx, claims)}
}
