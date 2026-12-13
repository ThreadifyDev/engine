package auth

import (
	"context"
	"errors"
	"net/mail"
	"slices"
	"sort"
	"strings"
	"time"

	"threadify-go/shared/rbac"
	"threadify-go/shared/teams"

	"github.com/jackc/pgx/v5"
)

var ErrUserConflict = errors.New("user_state_conflict")
var ErrUserDenied = errors.New("user_management_denied")
var ErrUserMissing = errors.New("user_not_found")
var ErrLastAdmin = errors.New("last_active_admin_required")
var ErrInvalidUser = errors.New("invalid_user")

type EngineUser struct {
	ID       string   `json:"id"`
	Email    string   `json:"email"`
	FullName string   `json:"full_name"`
	Status   string   `json:"status"`
	Roles    []string `json:"roles"`
	TeamID   string   `json:"team_id"`
}
type UserChange struct {
	FullName *string   `json:"full_name,omitempty"`
	Role     *string   `json:"role,omitempty"`
	Roles    *[]string `json:"roles,omitempty"`
	Status   *string   `json:"status,omitempty"`
}

func normalizeUserRoles(roles []string) ([]string, error) {
	if len(roles) == 0 {
		return nil, ErrInvalidUser
	}
	seen := make(map[string]struct{}, len(roles))
	out := make([]string, 0, len(roles))
	for _, raw := range roles {
		role := strings.TrimSpace(raw)
		if !userRoleValid(role) {
			return nil, ErrInvalidUser
		}
		if _, ok := seen[role]; !ok {
			seen[role] = struct{}{}
			out = append(out, role)
		}
	}
	sort.Strings(out)
	return out, nil
}

func userRoleValid(role string) bool {
	loader := rbac.DefaultEmbeddedLoader()
	if loader == nil {
		return role == "admin" || role == "member" || role == "viewer"
	}
	_, ok := loader.GetRolesByLevel("app_level")[role]
	return ok
}

func actorHasPermission(actor *TokenClaims, permission string) bool {
	if actor == nil {
		return false
	}
	loader := rbac.DefaultEmbeddedLoader()
	if loader == nil {
		return false
	}
	return loader.HasPermission(actor.Roles, permission)
}

func rolesGrantingPermission(permission string) []string {
	loader := rbac.DefaultEmbeddedLoader()
	if loader == nil {
		return nil
	}
	return loader.RolesWithPermission(permission)
}

// lockUsers serializes grants and status transitions across Engine replicas, including first sign-in.
func (s *BrowserService) lockUsers(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, s.registry.CompanyID()+":browser-users")
	return err
}

// lockAndAuthorizePermission acquires the company user-lifecycle advisory lock and
// rechecks live actor authority in a single SQL round-trip.
func (s *BrowserService) lockAndAuthorizePermission(ctx context.Context, tx pgx.Tx, actor *TokenClaims, permission string) error {
	if actor == nil || actor.CompanyID != s.registry.CompanyID() {
		return ErrUserDenied
	}
	permittedRoles := rolesGrantingPermission(permission)
	if len(permittedRoles) == 0 {
		return ErrUserDenied
	}
	var allowed bool
	err := tx.QueryRow(ctx, `
		WITH _lock AS (
			SELECT pg_advisory_xact_lock(hashtextextended($1, 0))
		)
		SELECT EXISTS(
			SELECT 1
			  FROM _lock, user_roles r
			 WHERE r.principal_id = $2
			   AND r.principal_type = $3
			   AND r.role_name = ANY($5)
			   AND (
			       ($3 = 'user' AND EXISTS(SELECT 1 FROM users WHERE id = $2 AND company_id = $4 AND status = 'active'))
			       OR ($3 = 'service_account' AND EXISTS(SELECT 1 FROM service_accounts WHERE id = $2 AND company_id = $4 AND is_active))
			   )
		)`,
		s.registry.CompanyID()+":browser-users",
		actor.UserID, actor.PrincipalType, actor.CompanyID, permittedRoles,
	).Scan(&allowed)
	if err != nil {
		return err
	}
	if !allowed {
		return ErrUserDenied
	}
	return nil
}

// ListUsers exposes the installation's local principals and their actual lifecycle states.
func (s *BrowserService) ListUsers(ctx context.Context, actor *TokenClaims) ([]EngineUser, error) {
	if actor == nil || actor.CompanyID != s.registry.CompanyID() || !actorHasPermission(actor, "member.view") {
		return nil, ErrUserDenied
	}
	query := `SELECT u.id,u.email,COALESCE(u.full_name,''),u.status,u.team_id,COALESCE(array_agg(r.role_name ORDER BY r.role_name) FILTER(WHERE r.role_name IS NOT NULL),ARRAY[]::varchar[]) FROM users u LEFT JOIN user_roles r ON r.principal_id=u.id AND r.principal_type='user' WHERE u.company_id=$1`
	args := []any{actor.CompanyID}
	seesAll := actor.SeesAllTeams || SeesAllTeams(actor.Roles)
	if !seesAll {
		teamID := strings.TrimSpace(actor.TeamID)
		if teamID == "" {
			return []EngineUser{}, nil
		}
		query += ` AND u.team_id=$2`
		args = append(args, teamID)
	}
	query += ` GROUP BY u.id ORDER BY lower(u.email),u.id`
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	users := []EngineUser{}
	for rows.Next() {
		var u EngineUser
		if err = rows.Scan(&u.ID, &u.Email, &u.FullName, &u.Status, &u.TeamID, &u.Roles); err != nil {
			return nil, err
		}
		users = append(users, u)
	}
	return users, rows.Err()
}

// CreateInvitedUserWithRoles reserves an email with one or more app_level roles; repeated identical invitations are idempotent.
func (s *BrowserService) CreateInvitedUserWithRoles(ctx context.Context, actor *TokenClaims, email, name string, roles []string, teamID string) (EngineUser, bool, error) {
	email, name, teamID, normalizedRoles, err := normalizeInviteInput(email, name, roles, teamID)
	if err != nil {
		return EngineUser{}, false, err
	}
	permittedRoles, err := s.requireCompanyPermission(actor, "member.invite")
	if err != nil {
		return EngineUser{}, false, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return EngineUser{}, false, err
	}
	defer tx.Rollback(ctx)

	targetTeamID, err := s.authorizeAndResolveInviteTeam(ctx, tx, actor, permittedRoles, normalizedRoles, teamID)
	if err != nil {
		return EngineUser{}, false, err
	}
	existing, found, err := lookupExistingUserByEmail(ctx, tx, actor.CompanyID, email, name, targetTeamID, normalizedRoles)
	if err != nil {
		return EngineUser{}, false, err
	}
	if found {
		return existing, false, tx.Commit(ctx)
	}
	u := EngineUser{ID: newUserID(), Email: email, FullName: name, Status: "invited", Roles: normalizedRoles, TeamID: targetTeamID}
	if err := s.insertInvitedUser(ctx, tx, actor, u, normalizedRoles); err != nil {
		return EngineUser{}, false, err
	}
	return u, true, tx.Commit(ctx)
}

func normalizeInviteInput(email, name string, roles []string, teamID string) (string, string, string, []string, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	name = strings.TrimSpace(name)
	teamID = strings.TrimSpace(teamID)
	address, err := mail.ParseAddress(email)
	normalizedRoles, rolesErr := normalizeUserRoles(roles)
	if err != nil || address.Address != email || len(email) > 255 || len(name) > 255 || rolesErr != nil {
		return "", "", "", nil, ErrInvalidUser
	}
	return email, name, teamID, normalizedRoles, nil
}

func (s *BrowserService) requireCompanyPermission(actor *TokenClaims, perm string) ([]string, error) {
	if actor == nil || actor.CompanyID != s.registry.CompanyID() {
		return nil, ErrUserDenied
	}
	permittedRoles := rolesGrantingPermission(perm)
	if len(permittedRoles) == 0 {
		return nil, ErrUserDenied
	}
	return permittedRoles, nil
}

func (s *BrowserService) authorizeAndResolveInviteTeam(ctx context.Context, tx pgx.Tx, actor *TokenClaims, permittedRoles, normalizedRoles []string, teamID string) (string, error) {
	var (
		authOK        bool
		teamFound     bool
		targetTeamID  string
		teamIsDefault bool
		teamDeleted   bool
	)
	err := tx.QueryRow(ctx, `
		WITH _lock AS (
			SELECT pg_advisory_xact_lock(hashtextextended($1, 0))
		),
		auth_ok AS (
			SELECT 1
			  FROM _lock
			 WHERE EXISTS (
			     SELECT 1 FROM user_roles r
			      WHERE r.principal_id = $2 AND r.principal_type = $3 AND r.role_name = ANY($4)
			        AND (
			            ($3 = 'user' AND EXISTS(SELECT 1 FROM users WHERE id = $2 AND company_id = $5 AND status = 'active'))
			            OR ($3 = 'service_account' AND EXISTS(SELECT 1 FROM service_accounts WHERE id = $2 AND company_id = $5 AND is_active))
			        )
			 )
		),
		resolved_team AS (
			SELECT id, is_default, (deleted_at IS NOT NULL) AS deleted
			  FROM teams
			 WHERE EXISTS (SELECT 1 FROM auth_ok)
			   AND company_id = $5
			   AND (
			       ($6::text <> '' AND (id = $6 OR slug = $6))
			       OR ($6::text = '' AND is_default = true)
			   )
			 ORDER BY (id = $6) DESC, (deleted_at IS NULL) DESC, deleted_at DESC NULLS FIRST
			 LIMIT 1
			 FOR KEY SHARE
		)
		SELECT EXISTS(SELECT 1 FROM auth_ok),
		       EXISTS(SELECT 1 FROM resolved_team),
		       COALESCE((SELECT id FROM resolved_team), ''),
		       COALESCE((SELECT is_default FROM resolved_team), false),
		       COALESCE((SELECT deleted FROM resolved_team), false)`,
		s.registry.CompanyID()+":browser-users",
		actor.UserID, actor.PrincipalType, permittedRoles, actor.CompanyID, teamID,
	).Scan(&authOK, &teamFound, &targetTeamID, &teamIsDefault, &teamDeleted)
	if err != nil {
		return "", err
	}
	if !authOK {
		return "", ErrUserDenied
	}
	if !teamFound {
		return "", teams.ErrNotFound
	}
	if teamDeleted {
		return "", teams.ErrTeamDeleted
	}
	if slices.Contains(normalizedRoles, "admin") && !teamIsDefault {
		return "", teams.ErrAdminMustBeDefault
	}
	return targetTeamID, nil
}

func lookupExistingUserByEmail(ctx context.Context, tx pgx.Tx, companyID, email, name, targetTeamID string, normalizedRoles []string) (EngineUser, bool, error) {
	var u EngineUser
	var company string
	var existingRoles []string
	err := tx.QueryRow(ctx, `
		SELECT u.id,
		       u.email,
		       COALESCE(u.full_name, ''),
		       u.status,
		       COALESCE(u.company_id, ''),
		       u.team_id,
		       ARRAY(
		           SELECT r.role_name
		             FROM user_roles r
		            WHERE r.principal_id = u.id AND r.principal_type = 'user'
		            ORDER BY r.role_name
		       )
		  FROM users u
		 WHERE lower(u.email) = $1
		 FOR UPDATE`,
		email,
	).Scan(&u.ID, &u.Email, &u.FullName, &u.Status, &company, &u.TeamID, &existingRoles)
	if errors.Is(err, pgx.ErrNoRows) {
		return EngineUser{}, false, nil
	}
	if err != nil {
		return EngineUser{}, false, err
	}
	if company != companyID || u.Status != "invited" {
		return EngineUser{}, false, ErrUserConflict
	}
	if !slices.Equal(existingRoles, normalizedRoles) || u.FullName != name || u.TeamID != targetTeamID {
		return EngineUser{}, false, ErrUserConflict
	}
	u.Roles = existingRoles
	return u, true, nil
}

func (s *BrowserService) insertInvitedUser(ctx context.Context, tx pgx.Tx, actor *TokenClaims, u EngineUser, normalizedRoles []string) error {
	_, err := tx.Exec(ctx, `
		WITH ins_user AS (
			INSERT INTO users(id,company_id,email,full_name,status,email_verified,onboarding_completed,first_instrumentation_done,team_id)
			VALUES($1::varchar,$2::varchar,$3::varchar,$4::varchar,'invited',false,true,true,$5::varchar)
		),
		ins_roles AS (
			INSERT INTO user_roles (principal_id, principal_type, role_name, assigned_by)
			SELECT $1::varchar, 'user', r, $7::varchar
			  FROM UNNEST($6::text[]) AS r
		)
		INSERT INTO threadify_user_audit(company_id,actor_id,user_id,action,created_at)
		VALUES($2::text,$7::text,$1::text,'user.invited',$8::timestamptz)`,
		u.ID, actor.CompanyID, u.Email, u.FullName, u.TeamID, normalizedRoles, actor.UserID, s.now().UTC(),
	)
	if err != nil {
		return ErrUserConflict
	}
	return nil
}

type parsedUserChange struct {
	targetRoles   []string
	hasRoleUpdate bool
	requiredPerm  string
}

func (c UserChange) isEmpty() bool {
	return c.FullName == nil && c.Role == nil && c.Roles == nil && c.Status == nil
}

func parseUserChange(change UserChange) (parsedUserChange, error) {
	if change.isEmpty() {
		return parsedUserChange{}, ErrInvalidUser
	}
	if change.FullName != nil && len(strings.TrimSpace(*change.FullName)) > 255 {
		return parsedUserChange{}, ErrInvalidUser
	}
	targetRoles, hasRoleUpdate, err := parseUserChangeRoles(change)
	if err != nil {
		return parsedUserChange{}, err
	}
	requiredPerm, err := parseUserChangeStatus(change.Status)
	if err != nil {
		return parsedUserChange{}, err
	}
	return parsedUserChange{targetRoles: targetRoles, hasRoleUpdate: hasRoleUpdate, requiredPerm: requiredPerm}, nil
}

func parseUserChangeStatus(status *string) (string, error) {
	if status == nil {
		return "member.update", nil
	}
	switch *status {
	case "active", "suspended":
		return "member.update", nil
	case "archived":
		return "member.delete", nil
	default:
		return "", ErrInvalidUser
	}
}

func parseUserChangeRoles(change UserChange) ([]string, bool, error) {
	if change.Roles != nil {
		normalized, err := normalizeUserRoles(*change.Roles)
		if err != nil {
			return nil, false, ErrInvalidUser
		}
		if change.Role != nil && !slices.Equal(normalized, []string{strings.TrimSpace(*change.Role)}) {
			return nil, false, ErrInvalidUser
		}
		return normalized, true, nil
	}
	if change.Role != nil {
		normalized, err := normalizeUserRoles([]string{*change.Role})
		if err != nil {
			return nil, false, ErrInvalidUser
		}
		return normalized, true, nil
	}
	return nil, false, nil
}

// ChangeUser never activates an invitation or resurrects an archived identity; sign-in owns first activation.
func (s *BrowserService) ChangeUser(ctx context.Context, actor *TokenClaims, id string, change UserChange) (EngineUser, error) {
	parsed, err := parseUserChange(change)
	if err != nil {
		return EngineUser{}, err
	}
	permittedRoles, err := s.requireCompanyPermission(actor, parsed.requiredPerm)
	if err != nil {
		return EngineUser{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return EngineUser{}, err
	}
	defer tx.Rollback(ctx)

	u, existingRoles, defaultTeamID, err := s.loadTargetUserForChange(ctx, tx, actor, permittedRoles, id)
	if err != nil {
		return EngineUser{}, err
	}
	if err := applyUserChangeFields(&u, change, parsed, defaultTeamID); err != nil {
		return EngineUser{}, err
	}
	if err := persistUserChangeBatch(ctx, tx, actor, id, &u, existingRoles, parsed); err != nil {
		return EngineUser{}, err
	}
	if err := s.finalizeUserChangeAndAudit(ctx, tx, actor, id, u.Status, change.Status != nil || parsed.hasRoleUpdate); err != nil {
		return EngineUser{}, err
	}
	return u, tx.Commit(ctx)
}

func (s *BrowserService) loadTargetUserForChange(ctx context.Context, tx pgx.Tx, actor *TokenClaims, permittedRoles []string, id string) (EngineUser, []string, string, error) {
	var (
		authOK        bool
		userFound     bool
		u             EngineUser
		existingRoles []string
		defaultTeamID string
	)
	err := tx.QueryRow(ctx, `
		WITH _lock AS (
			SELECT pg_advisory_xact_lock(hashtextextended($1, 0))
		),
		auth_ok AS (
			SELECT 1
			  FROM _lock
			 WHERE EXISTS (
			     SELECT 1 FROM user_roles r
			      WHERE r.principal_id = $2 AND r.principal_type = $3 AND r.role_name = ANY($4)
			        AND (
			            ($3 = 'user' AND EXISTS(SELECT 1 FROM users WHERE id = $2 AND company_id = $5 AND status = 'active'))
			            OR ($3 = 'service_account' AND EXISTS(SELECT 1 FROM service_accounts WHERE id = $2 AND company_id = $5 AND is_active))
			        )
			 )
		),
		target_user AS (
			SELECT u.id, u.email, COALESCE(u.full_name, '') AS full_name, u.status, u.team_id,
			       ARRAY(
			           SELECT r.role_name
			             FROM user_roles r
			            WHERE r.principal_id = u.id AND r.principal_type = 'user'
			            ORDER BY r.role_name
			       ) AS roles
			  FROM users u
			 WHERE EXISTS (SELECT 1 FROM auth_ok)
			   AND u.id = $6 AND u.company_id = $5
			 FOR UPDATE
		)
		SELECT EXISTS(SELECT 1 FROM auth_ok),
		       EXISTS(SELECT 1 FROM target_user),
		       COALESCE((SELECT id FROM target_user), ''),
		       COALESCE((SELECT email FROM target_user), ''),
		       COALESCE((SELECT full_name FROM target_user), ''),
		       COALESCE((SELECT status FROM target_user), ''),
		       COALESCE((SELECT team_id FROM target_user), ''),
		       COALESCE((SELECT roles FROM target_user), ARRAY[]::varchar[]),
		       COALESCE((SELECT id FROM teams WHERE EXISTS (SELECT 1 FROM auth_ok) AND company_id = $5 AND is_default = true LIMIT 1), '')`,
		s.registry.CompanyID()+":browser-users",
		actor.UserID, actor.PrincipalType, permittedRoles, actor.CompanyID, id,
	).Scan(&authOK, &userFound, &u.ID, &u.Email, &u.FullName, &u.Status, &u.TeamID, &existingRoles, &defaultTeamID)
	if err != nil {
		return EngineUser{}, nil, "", err
	}
	if !authOK {
		return EngineUser{}, nil, "", ErrUserDenied
	}
	if !userFound {
		return EngineUser{}, nil, "", ErrUserMissing
	}
	return u, existingRoles, defaultTeamID, nil
}

func applyUserChangeFields(u *EngineUser, change UserChange, parsed parsedUserChange, defaultTeamID string) error {
	if u.Status == "archived" {
		return ErrUserConflict
	}
	if change.Status != nil {
		if !validStatusTransition(u.Status, *change.Status) {
			return ErrUserConflict
		}
		u.Status = *change.Status
	}
	if change.FullName != nil {
		u.FullName = strings.TrimSpace(*change.FullName)
	}
	// Admins must always belong to the Default team.
	if parsed.hasRoleUpdate && slices.Contains(parsed.targetRoles, "admin") {
		if defaultTeamID == "" {
			return teams.ErrNotFound
		}
		u.TeamID = defaultTeamID
	}
	return nil
}

func validStatusTransition(current, next string) bool {
	if next == "active" {
		return current == "suspended" || current == "active"
	}
	if next == "suspended" {
		return current == "active" || current == "suspended"
	}
	return true
}

func persistUserChangeBatch(ctx context.Context, tx pgx.Tx, actor *TokenClaims, id string, u *EngineUser, existingRoles []string, parsed parsedUserChange) error {
	batch := &pgx.Batch{}
	batch.Queue(`UPDATE users SET full_name=$2,status=$3,team_id=$4 WHERE id=$1`, id, u.FullName, u.Status, u.TeamID)
	if parsed.hasRoleUpdate {
		// Keep one round-trip while ensuring retained roles are deleted before reinsertion.
		// Independent data-modifying CTEs do not guarantee that execution order.
		batch.Queue(`DELETE FROM user_roles WHERE principal_id=$1 AND principal_type='user'`, id)
		batch.Queue(`INSERT INTO user_roles(principal_id,principal_type,role_name,assigned_by)
			SELECT $1,'user',r,$3 FROM UNNEST($2::text[]) AS r`, id, parsed.targetRoles, actor.UserID)
		u.Roles = append([]string{}, parsed.targetRoles...)
	} else if existingRoles == nil {
		u.Roles = []string{}
	} else {
		u.Roles = existingRoles
	}
	return tx.SendBatch(ctx, batch).Close()
}

func (s *BrowserService) finalizeUserChangeAndAudit(ctx context.Context, tx pgx.Tx, actor *TokenClaims, id, status string, invalidateSessions bool) error {
	now := s.now().UTC()
	archiveKeys := status == "archived"
	var admins int
	err := tx.QueryRow(ctx, `
		WITH admin_cnt AS (
			SELECT count(*)::int AS cnt
			  FROM users u
			  JOIN user_roles r ON r.principal_id = u.id AND r.principal_type = 'user' AND r.role_name = 'admin'
			 WHERE u.company_id = $1::text AND u.status = 'active'
		),
		rev_sess AS (
			UPDATE threadify_browser_sessions
			   SET revoked_at = $3::timestamptz
			 WHERE $4::boolean
			   AND (SELECT cnt FROM admin_cnt) > 0
			   AND principal_id = $2::text AND principal_type = 'user' AND revoked_at IS NULL
		),
		rev_cli AS (
			UPDATE threadify_cli_credentials
			   SET revoked_at = $3::timestamptz
			 WHERE $4::boolean
			   AND (SELECT cnt FROM admin_cnt) > 0
			   AND principal_id = $2::text AND principal_type = 'user' AND revoked_at IS NULL
		),
		rev_keys AS (
			UPDATE api_keys
			   SET is_active = false, revoked_at = ($3::timestamptz AT TIME ZONE 'UTC')
			 WHERE $5::boolean
			   AND (SELECT cnt FROM admin_cnt) > 0
			   AND user_id = $2::text AND service_account_id IS NULL
		),
		ins_audit AS (
			INSERT INTO threadify_user_audit(company_id,actor_id,user_id,action,created_at)
			SELECT $1::text, $6::text, $2::text, $7::text, $3::timestamptz
			  FROM admin_cnt
			 WHERE cnt > 0
		)
		SELECT cnt FROM admin_cnt`,
		actor.CompanyID, id, now, invalidateSessions, archiveKeys, actor.UserID, "user.updated:"+status,
	).Scan(&admins)
	if err != nil {
		return err
	}
	if admins == 0 {
		return ErrLastAdmin
	}
	return nil
}
func (s *BrowserService) auditUser(ctx context.Context, tx pgx.Tx, actor, id, action string) error {
	_, err := tx.Exec(ctx, `INSERT INTO threadify_user_audit(company_id,actor_id,user_id,action,created_at) VALUES($1,$2,$3,$4,$5)`, s.registry.CompanyID(), actor, id, action, s.now().UTC())
	return err
}

// HasActiveBrowserService reports whether a live BrowserService runtime is mounted.
func HasActiveBrowserService() bool {
	return currentBrowser.Load() != nil
}

// RequireActiveUser is shared by the external API so suspension cannot be bypassed with a raw user key.
func RequireActiveUser(ctx context.Context, id, company string) error {
	s := currentBrowser.Load()
	if s == nil {
		return nil
	}
	var active bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE id=$1 AND company_id=$2 AND status='active')`, id, company).Scan(&active)
	if err != nil || !active {
		return ErrBrowserAuth
	}
	return nil
}

// AuthenticateAPIKey resolves fresh key, principal, team, and roles in a single SQL query.
func (s *BrowserService) AuthenticateAPIKey(ctx context.Context, key string) (*TokenClaims, error) {
	if strings.HasPrefix(key, CLICredentialPrefix) {
		return s.authenticateCLI(ctx, key)
	}
	if len(key) == 0 || len(key) > 8192 {
		return nil, ErrBrowserAuth
	}
	if _, err := s.registry.Snapshot(); err != nil {
		return nil, ErrBrowserAuth
	}
	companyID := s.registry.CompanyID()
	now := s.now().UTC()
	var (
		id, kind      string
		email         string
		fullName      string
		emailVerified bool
		onboardDone   bool
		firstInstDone bool
		teamID        string
		teamName      string
		teamSlug      string
		isDefaultTeam bool
		roles         []string
	)
	err := s.pool.QueryRow(ctx, `
		WITH ak AS (
			SELECT COALESCE(service_account_id, user_id) AS principal_id,
			       CASE WHEN service_account_id IS NOT NULL THEN 'service_account' ELSE 'user' END AS principal_type
			  FROM api_keys
			 WHERE key_hash = $1
			   AND company_id = $2
			   AND is_active
			   AND revoked_at IS NULL
			   AND (expires_at IS NULL OR expires_at > ($3::timestamptz AT TIME ZONE current_setting('TimeZone')))
		),
		principal AS (
			SELECT ak.principal_id,
			       ak.principal_type,
			       u.email,
			       COALESCE(u.full_name, '') AS full_name,
			       u.email_verified,
			       COALESCE(u.onboarding_completed, false) AS onboarding_completed,
			       COALESCE(u.first_instrumentation_done, false) AS first_instrumentation_done,
			       tm.id AS team_id,
			       tm.name AS team_name,
			       tm.slug AS team_slug,
			       tm.is_default
			  FROM ak
			  JOIN users u ON ak.principal_type = 'user' AND u.id = ak.principal_id AND u.company_id = $2 AND u.status = 'active'
			  JOIN teams tm ON tm.id = u.team_id AND tm.deleted_at IS NULL
			UNION ALL
			SELECT ak.principal_id,
			       ak.principal_type,
			       ''::varchar AS email,
			       sa.name AS full_name,
			       false AS email_verified,
			       true AS onboarding_completed,
			       true AS first_instrumentation_done,
			       tm.id AS team_id,
			       tm.name AS team_name,
			       tm.slug AS team_slug,
			       tm.is_default
			  FROM ak
			  JOIN service_accounts sa ON ak.principal_type <> 'user' AND sa.id = ak.principal_id AND sa.company_id = $2 AND sa.is_active
			  JOIN teams tm ON tm.id = sa.team_id AND tm.deleted_at IS NULL
		)
		SELECT p.principal_id,
		       p.principal_type,
		       p.email,
		       p.full_name,
		       p.email_verified,
		       p.onboarding_completed,
		       p.first_instrumentation_done,
		       p.team_id,
		       p.team_name,
		       p.team_slug,
		       p.is_default,
		       ARRAY(
		           SELECT r.role_name
		             FROM user_roles r
		            WHERE r.principal_id = p.principal_id
		              AND r.principal_type = p.principal_type
		       )
		  FROM principal p`,
		browserHash(key), companyID, now,
	).Scan(&id, &kind, &email, &fullName, &emailVerified, &onboardDone, &firstInstDone, &teamID, &teamName, &teamSlug, &isDefaultTeam, &roles)
	if err != nil || len(roles) == 0 {
		return nil, ErrBrowserAuth
	}
	return &TokenClaims{
		UserID:                   id,
		Sub:                      id,
		CompanyID:                companyID,
		Email:                    email,
		FullName:                 fullName,
		EmailVerified:            emailVerified,
		OnboardingCompleted:      onboardDone,
		FirstInstrumentationDone: firstInstDone,
		Roles:                    roles,
		ExpiresAt:                s.now().Add(time.Hour),
		PrincipalType:            kind,
		TeamID:                   teamID,
		TeamName:                 teamName,
		TeamSlug:                 teamSlug,
		IsDefaultTeam:            isDefaultTeam,
		SeesAllTeams:             SeesAllTeams(roles),
		ProfileLoaded:            true,
	}, nil
}
