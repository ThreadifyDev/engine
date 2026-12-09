package auth

import (
	"context"
	"net/http"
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
	status, code := classifyUserError(err)
	return readFailed(status, code)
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
