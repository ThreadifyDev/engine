package graphql

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	sharedauth "threadify-go/shared/auth"
	shareddomain "threadify-go/shared/domain"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/graphql/generated"
	"github.com/vektah/gqlparser/v2/gqlerror"
)

// Context keys for caching
type contextKey string

const (
	accessCacheKey  contextKey = "thread_access_cache"
	requestCacheKey contextKey = "graphql_request_cache"
)

// RequestCache holds per-GraphQL-request memoized lookups and batch preloads
// so list resolvers share a single mutable cache across sibling child resolvers.
type RequestCache struct {
	mu                     sync.Mutex
	callerIsPersonKnown    bool
	callerIsPersonVal      bool
	teamMembersLoaded      bool
	teamMembers            map[string][]*generated.TeamMember
	teamServiceAcctsLoaded bool
	teamServiceAccts       map[string][]*generated.TeamServiceAccount
	teamRulebooksLoaded    bool
	teamRulebooks          map[string][]*generated.Rulebook
	teamProfileTypesLoaded bool
	teamProfileTypes       map[string][]*generated.EntityProfileType
}

// WithRequestCache attaches a fresh per-request GraphQL memoization cache to ctx
// if one is not already present.
func WithRequestCache(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, ok := ctx.Value(requestCacheKey).(*RequestCache); ok {
		return ctx
	}
	return context.WithValue(ctx, requestCacheKey, &RequestCache{})
}

func requestCacheFromContext(ctx context.Context) *RequestCache {
	if ctx == nil {
		return nil
	}
	rc, _ := ctx.Value(requestCacheKey).(*RequestCache)
	return rc
}

// getUserInfoFromContext extracts user info from GraphQL context
func getUserInfoFromContext(ctx context.Context) (*domain.AuthContext, error) {
	ownerIDVal := ctx.Value(sharedauth.CtxUserID)
	companyIDVal := ctx.Value(sharedauth.CtxCompanyID)
	rolesVal := ctx.Value(sharedauth.CtxRoles)

	if ownerIDVal == nil || companyIDVal == nil || rolesVal == nil {
		return nil, fmt.Errorf("user authentication context not found")
	}

	ownerID, ownerOK := ownerIDVal.(string)
	companyID, companyOK := companyIDVal.(string)
	roles, rolesOK := rolesVal.([]string)

	if !ownerOK || !companyOK || !rolesOK {
		return nil, fmt.Errorf("invalid user authentication context types")
	}

	extractedRole := ""
	if len(roles) > 0 {
		extractedRole = roles[0]
	}

	return &domain.AuthContext{
		OwnerID:   ownerID,
		CompanyID: companyID,
		Role:      extractedRole,
	}, nil
}

// requirePermission verifies the caller's roles (across app_level and api_level)
// grant the required permission, returning a structured 403 GraphQL error otherwise.
func (r *Resolver) requirePermission(ctx context.Context, permission string) error {
	if r.rbac == nil {
		return nil
	}
	roles, _ := ctx.Value(sharedauth.CtxRoles).([]string)
	for _, level := range []string{"app_level", "api_level"} {
		levelRoles := r.rbac.GetRolesByLevel(level)
		for _, name := range roles {
			if role, ok := levelRoles[name]; ok && r.rbac.CheckPermission(role.Permissions, permission) {
				return nil
			}
		}
	}
	return &gqlerror.Error{
		Message: "Insufficient permissions",
		Extensions: map[string]any{
			"status":   403,
			"code":     "Insufficient permissions",
			"required": permission,
		},
	}
}

// cacheAccessCheck stores an access check result in the context
func cacheAccessCheck(ctx context.Context, threadID string, hasAccess bool) context.Context {
	cache, ok := ctx.Value(accessCacheKey).(map[string]bool)
	if !ok {
		cache = make(map[string]bool)
	}
	cache[threadID] = hasAccess
	return context.WithValue(ctx, accessCacheKey, cache)
}

// getCachedAccessCheck retrieves a cached access check result
func getCachedAccessCheck(ctx context.Context, threadID string) (hasAccess bool, found bool) {
	cache, ok := ctx.Value(accessCacheKey).(map[string]bool)
	if !ok {
		return false, false
	}
	hasAccess, found = cache[threadID]
	return hasAccess, found
}

func toGraphQLProfileType(t *shareddomain.EntityProfileType) *generated.EntityProfileType {
	if t == nil {
		return nil
	}
	desc := t.Description
	return &generated.EntityProfileType{
		ID:          t.ID,
		CompanyID:   t.CompanyID,
		Slug:        strPtr(t.Slug),
		Name:        t.Name,
		Type:        t.Type,
		Description: &desc,
		Team: &generated.TeamRef{
			ID:        t.TeamID,
			Name:      t.TeamName,
			Slug:      t.TeamSlug,
			IsDefault: t.TeamIsDefault,
			Deleted:   t.TeamDeleted,
		},
		CreatedAt: t.CreatedAt.Format(time.RFC3339),
		UpdatedAt: t.UpdatedAt.Format(time.RFC3339),
	}
}

func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func optionalString(value *string) string {
	if value == nil {
		return ""
	}
	return strings.TrimSpace(*value)
}
