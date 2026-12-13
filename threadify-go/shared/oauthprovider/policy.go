package oauthprovider

import (
	"context"
	"errors"
	"fmt"

	"threadify-go/shared/rbac"

	"github.com/Usefused/fused-open-core/oauthserver"
	"github.com/jackc/pgx/v5/pgxpool"
)

// RoleSource resolves a user's current active membership and roles. It returns
// an error for a suspended, archived, invited, or missing user.
type RoleSource func(context.Context, string) ([]string, error)

// DatabaseRoleSource reads roles at authorization time, constrained to one
// Threadify company. OAuth grants are for human users, never service accounts.
func DatabaseRoleSource(pool *pgxpool.Pool, companyID string) (RoleSource, error) {
	if pool == nil || companyID == "" {
		return nil, errors.New("invalid Threadify role source")
	}
	return func(ctx context.Context, userID string) ([]string, error) {
		if userID == "" {
			return nil, errors.New("active Threadify membership required")
		}
		rows, err := pool.Query(ctx, `SELECT r.role_name FROM users u JOIN user_roles r ON r.principal_id=u.id AND r.principal_type='user' WHERE u.id=$1 AND u.company_id=$2 AND u.status='active'`, userID, companyID)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var roles []string
		for rows.Next() {
			var role string
			if err := rows.Scan(&role); err != nil {
				return nil, err
			}
			roles = append(roles, role)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		if len(roles) == 0 {
			return nil, errors.New("active Threadify membership required")
		}
		return roles, nil
	}, nil
}

// Policy maps live Threadify role permissions to delegated OAuth scopes. Its
// allowlist is smaller than the full app permission set so admin permissions
// cannot become delegable merely by changing a role.
type Policy struct {
	loader  *rbac.Loader
	roles   RoleSource
	allowed map[string]struct{}
}

func NewPolicy(loader *rbac.Loader, roles RoleSource, allowedScopes []string) (*Policy, error) {
	if loader == nil || roles == nil || len(allowedScopes) == 0 {
		return nil, errors.New("invalid Threadify OAuth policy")
	}
	known := map[string]bool{}
	for _, role := range loader.GetRolesByLevel("app_level") {
		for _, permission := range role.Permissions {
			known[permission] = true
		}
	}
	allowed := make(map[string]struct{}, len(allowedScopes))
	for _, scope := range allowedScopes {
		if !known[scope] || scope == "" {
			return nil, fmt.Errorf("unknown Threadify OAuth scope %q", scope)
		}
		if _, duplicate := allowed[scope]; duplicate {
			return nil, fmt.Errorf("duplicate Threadify OAuth scope %q", scope)
		}
		allowed[scope] = struct{}{}
	}
	return &Policy{loader: loader, roles: roles, allowed: allowed}, nil
}

func (p *Policy) ValidateScope(scope string) error {
	if p == nil {
		return errors.New("OAuth policy unavailable")
	}
	if _, ok := p.allowed[scope]; !ok {
		return fmt.Errorf("Threadify OAuth scope %q is not delegable", scope)
	}
	return nil
}

func (p *Policy) CanGrant(ctx context.Context, userID, scope string) (bool, error) {
	if err := p.ValidateScope(scope); err != nil {
		return false, err
	}
	roles, err := p.roles(ctx, userID)
	if err != nil || len(roles) == 0 {
		return false, errors.New("active Threadify membership required")
	}
	permissions := p.loader.GetPermissionsForRoles(roles, "app_level")
	return p.loader.CheckPermission(permissions, scope), nil
}

// CanUseWithRoles evaluates CanUse against already-loaded live user roles without additional DB queries.
func (p *Policy) CanUseWithRoles(roles []string, granted []string, required string) bool {
	if p == nil || required == "" || len(roles) == 0 || len(granted) == 0 {
		return false
	}
	permissions := p.loader.GetPermissionsForRoles(roles, "app_level")
	for _, scope := range granted {
		if p.ValidateScope(scope) != nil || !p.loader.CheckPermission([]string{scope}, required) {
			continue
		}
		if p.loader.CheckPermission(permissions, scope) {
			return true
		}
	}
	return false
}

// CanUse applies the stored grant ceiling and the user's current roles to a
// concrete permission, such as rulebook.read.<rulebook_id>.
func (p *Policy) CanUse(ctx context.Context, userID string, granted []string, required string) bool {
	if p == nil || required == "" || len(granted) == 0 {
		return false
	}
	hasCandidate := false
	for _, scope := range granted {
		if p.ValidateScope(scope) == nil && p.loader.CheckPermission([]string{scope}, required) {
			hasCandidate = true
			break
		}
	}
	if !hasCandidate {
		return false
	}
	roles, err := p.roles(ctx, userID)
	if err != nil || len(roles) == 0 {
		return false
	}
	return p.CanUseWithRoles(roles, granted, required)
}

type requestRoleCacheKey struct{}

type requestRoleCache struct {
	loaded bool
	roles  []string
	err    error
}

// WithRequestRoleCache scopes role-lookup memoization to a single HTTP request context.
func WithRequestRoleCache(ctx context.Context) context.Context {
	return context.WithValue(ctx, requestRoleCacheKey{}, &requestRoleCache{})
}

func (p *Policy) Actor(userID, credentialHash string) oauthserver.Actor[string] {
	return p.ActorWithRoles(userID, credentialHash, nil)
}

func (p *Policy) ActorWithRoles(userID, credentialHash string, preloadedRoles []string) oauthserver.Actor[string] {
	var preloadedPerms []string
	if len(preloadedRoles) > 0 && p != nil && p.loader != nil {
		preloadedPerms = p.loader.GetPermissionsForRoles(preloadedRoles, "app_level")
	}
	return oauthserver.Actor[string]{
		SubjectID: userID, CredentialID: credentialHash, IsBrowserSession: true,
		CanGrant: func(ctx context.Context, scope string) (bool, error) {
			return p.canGrantScope(ctx, userID, preloadedRoles, preloadedPerms, scope)
		},
	}
}

func (p *Policy) canGrantScope(ctx context.Context, userID string, preloadedRoles, preloadedPerms []string, scope string) (bool, error) {
	if err := p.ValidateScope(scope); err != nil {
		return false, err
	}
	if len(preloadedRoles) > 0 {
		return p.loader.CheckPermission(preloadedPerms, scope), nil
	}
	roles, err := p.loadRolesCached(ctx, userID)
	if err != nil || len(roles) == 0 {
		return false, errors.New("active Threadify membership required")
	}
	permissions := p.loader.GetPermissionsForRoles(roles, "app_level")
	return p.loader.CheckPermission(permissions, scope), nil
}

func (p *Policy) loadRolesCached(ctx context.Context, userID string) ([]string, error) {
	cache, ok := ctx.Value(requestRoleCacheKey{}).(*requestRoleCache)
	if !ok || cache == nil {
		return p.roles(ctx, userID)
	}
	if !cache.loaded {
		cache.roles, cache.err = p.roles(ctx, userID)
		cache.loaded = true
	}
	return cache.roles, cache.err
}
