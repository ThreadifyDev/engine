package auth

import (
	"errors"
	"net/http"
	"strings"

	"threadify-go/shared/teams"
)

// managementActor resolves fresh cookie-session or API-key authority for Engine administration.
func (s *BrowserService) managementActor(r *http.Request) (*TokenClaims, error) {
	var (
		actor *TokenClaims
		err   error
	)
	if key := r.Header.Get("X-API-Key"); key != "" {
		if r.Header.Get("Authorization") != "" {
			return nil, ErrBrowserAuth
		}
		actor, err = s.AuthenticateAPIKey(r.Context(), key)
	} else {
		var token string
		token, err = ExtractBearerToken(r.Header.Get("Authorization"))
		if err != nil {
			return nil, err
		}
		if strings.HasPrefix(token, sessionPrefix) {
			actor, err = s.Authenticate(r.Context(), token)
		} else {
			actor, err = s.AuthenticateAPIKey(r.Context(), token)
		}
	}
	if err != nil || actor == nil {
		return nil, err
	}
	actor.SeesAllTeams = SeesAllTeams(actor.Roles)
	return actor, nil
}

// UserManagement is mounted only by the Engine; browser cookies and integration keys share local authority.
func (s *BrowserService) UserManagement(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isUserManagementMutationRequest(r) {
			next.ServeHTTP(w, r)
			return
		}
		actor, err := s.managementActor(r)
		if err != nil || actor == nil {
			browserError(w, 401, "authentication_required")
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/v1/users")
		switch {
		// Reads are the engineUsers GraphQL query.
		case id == "" && r.Method == http.MethodPost:
			s.handleInviteUser(w, r, actor)
		case isSingleUserIDPath(id) && r.Method == http.MethodPatch:
			s.handlePatchUser(w, r, actor, id[1:])
		default:
			browserError(w, 405, "method_not_allowed")
		}
	})
}

func isUserManagementMutationRequest(r *http.Request) bool {
	if isReadMethod(r) {
		return false
	}
	if r.URL.Path != "/v1/users" && !strings.HasPrefix(r.URL.Path, "/v1/users/") {
		return false
	}
	return !strings.HasSuffix(strings.TrimSuffix(r.URL.Path, "/"), "/team")
}

func isSingleUserIDPath(id string) bool {
	return strings.HasPrefix(id, "/") && len(id) > 1 && !strings.Contains(id[1:], "/")
}

func (s *BrowserService) handleInviteUser(w http.ResponseWriter, r *http.Request, actor *TokenClaims) {
	var body struct {
		Email     string   `json:"email"`
		FullName  string   `json:"full_name"`
		Role      string   `json:"role"`
		Roles     []string `json:"roles"`
		TeamID    string   `json:"team_id"`
		TeamIDAlt string   `json:"teamId"`
	}
	if !decodeBrowserBody(w, r, &body) {
		browserError(w, 400, "invalid_request")
		return
	}
	roles, ok := resolveInviteRoles(body.Role, body.Roles)
	if !ok {
		browserError(w, 400, "invalid_user")
		return
	}
	teamID, ok := resolveInviteTeamID(body.TeamID, body.TeamIDAlt)
	if !ok {
		browserError(w, 400, "invalid_user")
		return
	}
	user, created, err := s.CreateInvitedUserWithRoles(r.Context(), actor, body.Email, body.FullName, roles, teamID)
	if err != nil {
		s.userError(w, err)
		return
	}
	status := 200
	if created {
		status = 201
	}
	browserJSON(w, status, map[string]any{"user": user, "created": created, "login_url": s.requestOrigin(r) + "/login"})
}

func resolveInviteRoles(role string, roles []string) ([]string, bool) {
	if len(roles) == 0 && role != "" {
		return []string{role}, true
	}
	if len(roles) > 0 && role != "" && (len(roles) != 1 || roles[0] != role) {
		return nil, false
	}
	return roles, true
}

func resolveInviteTeamID(teamID, teamIDAlt string) (string, bool) {
	teamID = strings.TrimSpace(teamID)
	teamIDAlt = strings.TrimSpace(teamIDAlt)
	if teamID != "" && teamIDAlt != "" && teamID != teamIDAlt {
		return "", false
	}
	if teamID == "" {
		return teamIDAlt, true
	}
	return teamID, true
}

func (s *BrowserService) handlePatchUser(w http.ResponseWriter, r *http.Request, actor *TokenClaims, userID string) {
	var body UserChange
	if !decodeBrowserBody(w, r, &body) {
		browserError(w, 400, "invalid_request")
		return
	}
	user, err := s.ChangeUser(r.Context(), actor, userID, body)
	if err != nil {
		s.userError(w, err)
		return
	}
	browserJSON(w, 200, map[string]any{"user": user})
}
func classifyUserError(err error) (int, string) {
	switch {
	case errors.Is(err, ErrUserDenied):
		return 403, "user_management_denied"
	case errors.Is(err, ErrUserMissing):
		return 404, "user_not_found"
	case errors.Is(err, ErrLastAdmin):
		return 409, "last_active_admin_required"
	case errors.Is(err, ErrUserConflict):
		return 409, "user_state_conflict"
	case errors.Is(err, ErrInvalidUser):
		return 400, "invalid_user"
	case errors.Is(err, teams.ErrAdminMustBeDefault):
		return 400, "admin_must_be_default_team"
	case errors.Is(err, teams.ErrTeamDeleted):
		return 400, "team_deleted"
	case errors.Is(err, teams.ErrNotFound):
		return 400, "team_not_found"
	default:
		return 503, "user_management_unavailable"
	}
}

func (s *BrowserService) userError(w http.ResponseWriter, err error) {
	status, code := classifyUserError(err)
	browserError(w, status, code)
}
