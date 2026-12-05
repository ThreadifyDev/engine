package auth

import (
	"context"
	"slices"
	"strings"

	"threadify-go/shared/rbac"
)

const (
	CtxUserID = "userID" // Internal Threadify user ID

	CtxAuthUserID = "authUserID" // External auth subject ID (for RBAC)

	CtxCompanyID = "companyID"

	CtxEmail = "email"

	CtxRoles = "roles"

	CtxAuthSub = "authSub"

	CtxClaims = "claims"

	// CtxOAuthAccess marks a caller using an OAuth access token, which may run
	// thread queries only.
	CtxOAuthAccess = "oauthAccess"

	// CtxSessionAuth marks a caller authenticated with a dashboard session or
	// bearer JWT, as opposed to an integration API key or OAuth token.
	CtxSessionAuth = "sessionAuth"

	CtxOwnerID = "ownerId"

	CtxTeamID = "teamID"

	CtxIsDefaultTeam = "isDefaultTeam"

	CtxSeesAllTeams = "seesAllTeams"
)

// SeesAllTeams reports whether any role in roles grants cross-team access
// (via the team.assign permission, or the admin role as a fallback).
func SeesAllTeams(roles []string) bool {
	if len(roles) == 0 {
		return false
	}
	if loader := rbac.DefaultEmbeddedLoader(); loader != nil {
		return loader.HasPermission(roles, "team.assign")
	}
	return slices.Contains(roles, "admin")
}

// CallerTeamID returns the trimmed team ID attached to ctx, or "".
func CallerTeamID(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	teamID, _ := ctx.Value(CtxTeamID).(string)
	return strings.TrimSpace(teamID)
}

// CallerSeesAllTeams reports whether ctx carries cross-team visibility (explicit
// CtxSeesAllTeams flag, or a role granting team.assign).
func CallerSeesAllTeams(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	if seesAll, ok := ctx.Value(CtxSeesAllTeams).(bool); ok {
		return seesAll
	}
	roles, _ := ctx.Value(CtxRoles).([]string)
	return SeesAllTeams(roles)
}

// CallerTeamScope extracts the caller's effective team scope from ctx.
// When restricted is false, the caller is either an admin with cross-team
// visibility or an internal/unauthenticated call without auth context.
// When restricted is true, teamID is the single team the caller may access
// (empty teamID means fail-closed: access nothing).
func CallerTeamScope(ctx context.Context) (teamID string, restricted bool) {
	if ctx == nil {
		return "", false
	}
	teamID = CallerTeamID(ctx)
	if seesAll, ok := ctx.Value(CtxSeesAllTeams).(bool); ok {
		if seesAll {
			return teamID, false
		}
		return teamID, true
	}
	if roles, ok := ctx.Value(CtxRoles).([]string); ok {
		if SeesAllTeams(roles) {
			return teamID, false
		}
		return teamID, true
	}
	if teamID != "" {
		return teamID, true
	}
	return "", false
}
