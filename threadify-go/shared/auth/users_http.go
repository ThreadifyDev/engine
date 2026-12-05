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
		trimmedPath := strings.TrimSuffix(r.URL.Path, "/")
		if (r.URL.Path != "/v1/users" && !strings.HasPrefix(r.URL.Path, "/v1/users/")) || strings.HasSuffix(trimmedPath, "/team") || isReadMethod(r) {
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
			roles := body.Roles
			if len(roles) == 0 && body.Role != "" {
				roles = []string{body.Role}
			} else if len(roles) > 0 && body.Role != "" && (len(roles) != 1 || roles[0] != body.Role) {
				browserError(w, 400, "invalid_user")
				return
			}
			teamID := strings.TrimSpace(body.TeamID)
			teamIDAlt := strings.TrimSpace(body.TeamIDAlt)
			if teamID != "" && teamIDAlt != "" && teamID != teamIDAlt {
				browserError(w, 400, "invalid_user")
				return
			}
			if teamID == "" {
				teamID = teamIDAlt
			}
			user, created, e := s.CreateInvitedUserWithRoles(r.Context(), actor, body.Email, body.FullName, roles, teamID)
			if e != nil {
				s.userError(w, e)
				return
			}
			status := 200
			if created {
				status = 201
			}
			browserJSON(w, status, map[string]any{"user": user, "created": created, "login_url": s.requestOrigin(r) + "/login"})
		case strings.HasPrefix(id, "/") && len(id) > 1 && !strings.Contains(id[1:], "/") && r.Method == http.MethodPatch:
			var body UserChange
			if !decodeBrowserBody(w, r, &body) {
				browserError(w, 400, "invalid_request")
				return
			}
			user, e := s.ChangeUser(r.Context(), actor, id[1:], body)
			if e != nil {
				s.userError(w, e)
				return
			}
			browserJSON(w, 200, map[string]any{"user": user})
		default:
			browserError(w, 405, "method_not_allowed")
		}
	})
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
