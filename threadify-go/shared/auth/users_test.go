package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"threadify-go/shared/teams"
)

func userTestOwner(t *testing.T, s *BrowserService) (*TokenClaims, string) {
	t.Helper()
	token, _, err := s.ExchangeKey(context.Background(), "test-license")
	require.NoError(t, err)
	owner, err := s.Authenticate(context.Background(), token)
	require.NoError(t, err)
	return owner, token
}
func TestEngineInvitationsAreLocalUsers(t *testing.T) {
	s, f := browserFixture(t)
	ctx := context.Background()
	owner, _ := userTestOwner(t, s)
	u, created, err := s.CreateInvitedUserWithRoles(ctx, owner, "Invited@Example.test", "Person", []string{"member"}, "")
	require.NoError(t, err)
	require.True(t, created)
	require.Equal(t, "invited", u.Status)
	again, created, err := s.CreateInvitedUserWithRoles(ctx, owner, "invited@example.test", "Person", []string{"member"}, "")
	require.NoError(t, err)
	require.False(t, created)
	require.Equal(t, u.ID, again.ID)
	_, _, err = s.CreateInvitedUserWithRoles(ctx, owner, u.Email, "Changed", []string{"admin"}, "")
	require.ErrorIs(t, err, ErrUserConflict)
	users, err := s.ListUsers(ctx, owner)
	require.NoError(t, err)
	require.Len(t, users, 2)
	active := "active"
	_, err = s.ChangeUser(ctx, owner, u.ID, UserChange{Status: &active})
	require.ErrorIs(t, err, ErrUserConflict)
	flow, err := s.StartLogin(ctx)
	require.NoError(t, err)
	f.assertion.VerifiedEmail = "someoneelse@example.test"
	_, _, err = s.PollLogin(ctx, flow["transaction_id"].(string), flow["poll_token"].(string))
	require.Error(t, err)
	flow, err = s.StartLogin(ctx)
	require.NoError(t, err)
	f.assertion.VerifiedEmail = u.Email
	token, _, err := s.PollLogin(ctx, flow["transaction_id"].(string), flow["poll_token"].(string))
	require.NoError(t, err)
	member, err := s.Authenticate(ctx, token)
	require.NoError(t, err)
	require.Equal(t, u.ID, member.UserID)
	require.Equal(t, []string{"member"}, member.Roles)
	_, _, err = s.CreateInvitedUserWithRoles(ctx, member, "forbidden@example.test", "", []string{"admin"}, "")
	require.ErrorIs(t, err, ErrUserDenied)
	_, _, err = s.CreateInvitedUserWithRoles(ctx, owner, u.Email, "Person", []string{"member"}, "")
	require.ErrorIs(t, err, ErrUserConflict)
	var legacyRows int
	require.NoError(t, s.pool.QueryRow(ctx, `SELECT count(*) FROM team_invitations`).Scan(&legacyRows))
	require.Zero(t, legacyRows)
}
func TestEngineUserSuspensionArchiveAndKeyAccess(t *testing.T) {
	s, f := browserFixture(t)
	ctx := context.Background()
	owner, _ := userTestOwner(t, s)
	u, _, err := s.CreateInvitedUserWithRoles(ctx, owner, "member@example.test", "Member", []string{"viewer"}, "")
	require.NoError(t, err)
	// An invited principal cannot use a key to skip the verified sign-in transition.
	_, err = s.pool.Exec(ctx, `INSERT INTO api_keys(id,company_id,user_id,key_hash) VALUES('human-key','company',$1,$2)`, u.ID, browserHash("human-key"))
	require.NoError(t, err)
	_, _, err = s.ExchangeKey(ctx, "human-key")
	require.Error(t, err)
	_, err = s.AuthenticateAPIKey(ctx, "human-key")
	require.Error(t, err)
	flow, err := s.StartLogin(ctx)
	require.NoError(t, err)
	f.assertion.VerifiedEmail = u.Email
	token, _, err := s.PollLogin(ctx, flow["transaction_id"].(string), flow["poll_token"].(string))
	require.NoError(t, err)
	_, err = s.AuthenticateAPIKey(ctx, "human-key")
	require.NoError(t, err)
	state := "suspended"
	u, err = s.ChangeUser(ctx, owner, u.ID, UserChange{Status: &state})
	require.NoError(t, err)
	require.Equal(t, state, u.Status)
	_, err = s.Authenticate(ctx, token)
	require.Error(t, err)
	_, err = s.AuthenticateAPIKey(ctx, "human-key")
	require.Error(t, err)
	_, _, err = s.ExchangeKey(ctx, "human-key")
	require.Error(t, err)
	flow, err = s.StartLogin(ctx)
	require.NoError(t, err)
	f.assertion.VerifiedEmail = u.Email
	_, _, err = s.PollLogin(ctx, flow["transaction_id"].(string), flow["poll_token"].(string))
	require.Error(t, err)
	state = "active"
	_, err = s.ChangeUser(ctx, owner, u.ID, UserChange{Status: &state})
	require.NoError(t, err)
	_, err = s.Authenticate(ctx, token)
	require.Error(t, err, "reactivation must not revive sessions")
	_, err = s.AuthenticateAPIKey(ctx, "human-key")
	require.NoError(t, err)
	state = "archived"
	_, err = s.ChangeUser(ctx, owner, u.ID, UserChange{Status: &state})
	require.NoError(t, err)
	state = "active"
	_, err = s.ChangeUser(ctx, owner, u.ID, UserChange{Status: &state})
	require.ErrorIs(t, err, ErrUserConflict)
	_, _, err = s.CreateInvitedUserWithRoles(ctx, owner, u.Email, "Member", []string{"viewer"}, "")
	require.ErrorIs(t, err, ErrUserConflict)
	_, err = s.AuthenticateAPIKey(ctx, "human-key")
	require.Error(t, err)
}
func TestEngineUserLastAdminAndCompanyIsolation(t *testing.T) {
	s, _ := browserFixture(t)
	ctx := context.Background()
	owner, _ := userTestOwner(t, s)
	archived := "archived"
	viewer := "viewer"
	_, err := s.ChangeUser(ctx, owner, owner.UserID, UserChange{Status: &archived})
	require.ErrorIs(t, err, ErrLastAdmin)
	_, err = s.ChangeUser(ctx, owner, owner.UserID, UserChange{Role: &viewer})
	require.ErrorIs(t, err, ErrLastAdmin)
	other := *owner
	other.CompanyID = "other"
	_, _, err = s.CreateInvitedUserWithRoles(ctx, &other, "alien@example.test", "", []string{"member"}, "")
	require.ErrorIs(t, err, ErrUserDenied)
	_, err = s.pool.Exec(ctx, `INSERT INTO users(id,email,company_id,status) VALUES('alien','alien@example.test','other','active')`)
	require.NoError(t, err)
	_, err = s.ChangeUser(ctx, owner, "alien", UserChange{Status: &archived})
	require.ErrorIs(t, err, ErrUserMissing)
	// Concurrent demotions cannot each observe the other administrator as active.
	_, err = s.pool.Exec(ctx, `INSERT INTO users(id,email,company_id,status) VALUES('admin2','admin2@example.test','company','active'); INSERT INTO user_roles VALUES('admin2','user','admin','admin2')`)
	require.NoError(t, err)
	second := &TokenClaims{UserID: "admin2", CompanyID: "company", PrincipalType: "user", Roles: []string{"admin"}}
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for _, actor := range []*TokenClaims{owner, second} {
		wg.Add(1)
		go func(a *TokenClaims) {
			defer wg.Done()
			_, e := s.ChangeUser(ctx, a, a.UserID, UserChange{Role: &viewer})
			results <- e
		}(actor)
	}
	wg.Wait()
	close(results)
	success, denied := 0, 0
	for e := range results {
		if e == nil {
			success++
		} else {
			require.ErrorIs(t, e, ErrLastAdmin)
			denied++
		}
	}
	require.Equal(t, 1, success)
	require.Equal(t, 1, denied)
}
func TestEngineUserHTTPAuthorityAndRetiredAPI(t *testing.T) {
	s, _ := browserFixture(t)
	_, token := userTestOwner(t, s)
	handler := s.Wrap(s.UserManagement(http.NotFoundHandler()))
	send := func(path, body string, csrf bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "http://127.0.0.1:8083"+path, strings.NewReader(body))
		req.Header.Set("Origin", s.origin)
		req.AddCookie(&http.Cookie{Name: "threadify_session_dev", Value: token})
		if csrf {
			proof := s.signed("csrf", token)
			req.AddCookie(&http.Cookie{Name: "threadify_csrf_dev", Value: proof})
			req.Header.Set(BrowserCSRFHeader, proof)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	body := `{"email":"http@example.test","full_name":"HTTP","role":"member"}`
	require.Equal(t, 403, send("/v1/users", body, false).Code)
	created := send("/v1/users", body, true)
	require.Equal(t, 201, created.Code, created.Body.String())
	require.Contains(t, created.Body.String(), `"status":"invited"`)
	require.NotContains(t, created.Body.String(), "invitation_token")
	require.Equal(t, 200, send("/v1/users", body, true).Code)
	require.Equal(t, 410, send("/api/team/invitations", body, true).Code)
}

func TestEngineMultiRoleInviteUpdateAndLastAdmin(t *testing.T) {
	s, _ := browserFixture(t)
	ctx := context.Background()
	owner, token := userTestOwner(t, s)
	handler := s.Wrap(s.UserManagement(http.NotFoundHandler()))
	send := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://127.0.0.1:8083"+path, strings.NewReader(body))
		req.Header.Set("Origin", s.origin)
		req.AddCookie(&http.Cookie{Name: "threadify_session_dev", Value: token})
		proof := s.signed("csrf", token)
		req.AddCookie(&http.Cookie{Name: "threadify_csrf_dev", Value: proof})
		req.Header.Set(BrowserCSRFHeader, proof)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// Invite with multiple roles via HTTP.
	created := send("POST", "/v1/users", `{"email":"multi@example.test","full_name":"Multi","roles":["thread_cleaner","member"]}`)
	require.Equal(t, 201, created.Code, created.Body.String())
	require.Contains(t, created.Body.String(), `"roles":["member","thread_cleaner"]`)

	// Idempotent re-invite with same roles (different order) returns 200.
	again := send("POST", "/v1/users", `{"email":"multi@example.test","full_name":"Multi","roles":["member","thread_cleaner"]}`)
	require.Equal(t, 200, again.Code, again.Body.String())

	// Different role set conflicts.
	conflict := send("POST", "/v1/users", `{"email":"multi@example.test","full_name":"Multi","roles":["member"]}`)
	require.Equal(t, 409, conflict.Code)

	// Invalid or empty roles rejected.
	require.Equal(t, 400, send("POST", "/v1/users", `{"email":"empty@example.test","roles":[]}`).Code)
	require.Equal(t, 400, send("POST", "/v1/users", `{"email":"bad@example.test","roles":["nonexistent"]}`).Code)

	// Update roles via PATCH /v1/users/:id.
	users, err := s.ListUsers(ctx, owner)
	require.NoError(t, err)
	var multiID string
	for _, u := range users {
		if u.Email == "multi@example.test" {
			multiID = u.ID
		}
	}
	require.NotEmpty(t, multiID)
	patched := send("PATCH", "/v1/users/"+multiID, `{"roles":["member","thread_operator","thread_cleaner"]}`)
	require.Equal(t, 200, patched.Code, patched.Body.String())
	require.Contains(t, patched.Body.String(), `"roles":["member","thread_cleaner","thread_operator"]`)
	var storedRoles []string
	require.NoError(t, s.pool.QueryRow(ctx, `SELECT array_agg(role_name ORDER BY role_name)
		FROM user_roles WHERE principal_id=$1 AND principal_type='user'`, multiID).Scan(&storedRoles))
	require.Equal(t, []string{"member", "thread_cleaner", "thread_operator"}, storedRoles)

	// Last-admin protection applies even when admin holds multiple roles.
	_, err = s.ChangeUser(ctx, owner, owner.UserID, UserChange{Roles: &[]string{"admin", "thread_manager"}})
	require.NoError(t, err)
	_, err = s.ChangeUser(ctx, owner, owner.UserID, UserChange{Roles: &[]string{"member", "thread_manager"}})
	require.ErrorIs(t, err, ErrLastAdmin)
}

func TestSeesAllTeamsAndGinContext(t *testing.T) {
	require.True(t, SeesAllTeams([]string{"admin"}))
	require.True(t, SeesAllTeams([]string{"member", "admin"}))
	require.False(t, SeesAllTeams([]string{"member"}))
	require.False(t, SeesAllTeams([]string{"viewer"}))
	require.False(t, SeesAllTeams([]string{"standard_service"}))
	require.False(t, SeesAllTeams([]string{"reader"}))
	require.False(t, SeesAllTeams(nil))

	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	claims := &TokenClaims{
		PrincipalType: "user",
		UserID:        "u1",
		CompanyID:     "c1",
		Roles:         []string{"admin"},
		TeamID:        "default-team",
		IsDefaultTeam: true,
	}
	SetGinContextFromClaims(c, claims)
	require.Equal(t, "default-team", c.GetString(CtxTeamID))
	require.True(t, c.GetBool(CtxIsDefaultTeam))
	require.True(t, c.GetBool(CtxSeesAllTeams))
	require.True(t, claims.SeesAllTeams)

	rec2 := httptest.NewRecorder()
	c2, _ := gin.CreateTestContext(rec2)
	memberClaims := &TokenClaims{
		PrincipalType: "user",
		UserID:        "u2",
		CompanyID:     "c1",
		Roles:         []string{"member"},
		TeamID:        "team-payments",
		IsDefaultTeam: false,
	}
	SetGinContextFromClaims(c2, memberClaims)
	require.Equal(t, "team-payments", c2.GetString(CtxTeamID))
	require.False(t, c2.GetBool(CtxIsDefaultTeam))
	require.False(t, c2.GetBool(CtxSeesAllTeams))
	require.False(t, memberClaims.SeesAllTeams)
}

func TestEngineUserTeamInvitesAdminDefaultInvariantAndSessionTeam(t *testing.T) {
	s, _ := browserFixture(t)
	ctx := context.Background()
	owner, token := userTestOwner(t, s)
	require.Equal(t, "default-team", owner.TeamID)
	require.True(t, owner.IsDefaultTeam)
	require.True(t, owner.SeesAllTeams)

	// /auth/session includes caller's team_id and team metadata.
	sessionRec := browserRequest(s, "GET", "/auth/session", "", []*http.Cookie{{Name: "threadify_session_dev", Value: token}}, false)
	require.Equal(t, 200, sessionRec.Code)
	var sessionBody struct {
		Authenticated bool `json:"authenticated"`
		User          struct {
			TeamID string `json:"team_id"`
			Team   struct {
				ID        string `json:"id"`
				Name      string `json:"name"`
				Slug      string `json:"slug"`
				IsDefault bool   `json:"is_default"`
			} `json:"team"`
		} `json:"user"`
	}
	require.NoError(t, json.Unmarshal(sessionRec.Body.Bytes(), &sessionBody))
	require.True(t, sessionBody.Authenticated)
	require.Equal(t, "default-team", sessionBody.User.TeamID)
	require.Equal(t, "default-team", sessionBody.User.Team.ID)
	require.Equal(t, "Default", sessionBody.User.Team.Name)
	require.Equal(t, "default", sessionBody.User.Team.Slug)
	require.True(t, sessionBody.User.Team.IsDefault)

	// Create a non-default team and a soft-deleted team.
	payments, err := teams.Create(ctx, s.pool, owner.CompanyID, owner.UserID, "Payments", "payments", "")
	require.NoError(t, err)
	deleted, err := teams.Create(ctx, s.pool, owner.CompanyID, owner.UserID, "Legacy", "legacy", "")
	require.NoError(t, err)
	_, err = s.pool.Exec(ctx, `UPDATE teams SET deleted_at=NOW() WHERE id=$1`, deleted.ID)
	require.NoError(t, err)

	// Invite admin into non-default team is rejected.
	_, _, err = s.CreateInvitedUserWithRoles(ctx, owner, "badadmin@example.test", "Bad Admin", []string{"admin"}, payments.ID)
	require.ErrorIs(t, err, teams.ErrAdminMustBeDefault)

	// Invite into deleted or missing team is rejected.
	_, _, err = s.CreateInvitedUserWithRoles(ctx, owner, "del@example.test", "Del", []string{"member"}, deleted.ID)
	require.ErrorIs(t, err, teams.ErrTeamDeleted)
	_, _, err = s.CreateInvitedUserWithRoles(ctx, owner, "missing@example.test", "Missing", []string{"member"}, "no-such-team")
	require.ErrorIs(t, err, teams.ErrNotFound)

	// Invite member into Payments team succeeds and stores team_id.
	u, created, err := s.CreateInvitedUserWithRoles(ctx, owner, "pay@example.test", "Pay User", []string{"member"}, payments.ID)
	require.NoError(t, err)
	require.True(t, created)
	require.Equal(t, payments.ID, u.TeamID)

	// Re-inviting with different team conflicts.
	_, _, err = s.CreateInvitedUserWithRoles(ctx, owner, "pay@example.test", "Pay User", []string{"member"}, "")
	require.ErrorIs(t, err, ErrUserConflict)

	// ListUsers returns team_id for admin (all teams) and filters to own team for non-admins.
	listed, err := s.ListUsers(ctx, owner)
	require.NoError(t, err)
	found := false
	for _, lu := range listed {
		if lu.ID == u.ID {
			require.Equal(t, payments.ID, lu.TeamID)
			found = true
		}
	}
	require.True(t, found)

	paymentsActor := &TokenClaims{
		UserID:       u.ID,
		CompanyID:    owner.CompanyID,
		Roles:        []string{"member"},
		TeamID:       payments.ID,
		SeesAllTeams: false,
	}
	teamListed, err := s.ListUsers(ctx, paymentsActor)
	require.NoError(t, err)
	require.Len(t, teamListed, 1)
	require.Equal(t, u.ID, teamListed[0].ID)

	// Promoting a Payments member to admin automatically moves them to Default team.
	adminRole := "admin"
	promoted, err := s.ChangeUser(ctx, owner, u.ID, UserChange{Role: &adminRole})
	require.NoError(t, err)
	require.Equal(t, "default-team", promoted.TeamID)
	require.Equal(t, []string{"admin"}, promoted.Roles)

	var dbTeamID string
	require.NoError(t, s.pool.QueryRow(ctx, `SELECT team_id FROM users WHERE id=$1`, u.ID).Scan(&dbTeamID))
	require.Equal(t, "default-team", dbTeamID)
}
