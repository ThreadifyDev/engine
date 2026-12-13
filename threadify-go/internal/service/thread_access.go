package service

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/metrics"
	"github.com/threadify/engine/internal/perf"
	"go.uber.org/zap"
)

// ThreadAccessService centralises permission and role management with two-tier caching:
// in-memory (mutex-protected) → PostgreSQL.
// Permissions are resolved from runtime_role via the RBAC loader (no per-user storage needed).
type ThreadAccessService struct {
	accessRepo   domain.LiveAccessRepository
	cacheManager domain.CacheManager
	rbacLoader   domain.RBACLoader
	logger       *zap.Logger
}

// NewThreadAccessService creates a new thread access service.
func NewThreadAccessService(
	accessRepo domain.LiveAccessRepository,
	cacheManager domain.CacheManager,
	rbacLoader domain.RBACLoader,
	logger *zap.Logger,
) *ThreadAccessService {
	return &ThreadAccessService{
		accessRepo:   accessRepo,
		cacheManager: cacheManager,
		rbacLoader:   rbacLoader,
		logger:       logger,
	}
}

// GetUserPermissions resolves permissions for a user in a thread:
//  1. Get user's runtime_role from PostgreSQL
//  2. Check global runtime_role permission cache
//  3. On cache miss, resolve from RBAC loader and cache by runtime_role
func (s *ThreadAccessService) GetUserPermissions(ctx context.Context, threadID, userID string) ([]string, error) {
	start := perf.Now()

	access, err := s.accessRepo.GetUserAccess(ctx, threadID, userID)
	if err != nil {
		return nil, err
	}

	cacheCheckStart := perf.Now()
	if perms, exists := s.cacheManager.GetRuntimeRolePermissions(access.RuntimeRole); exists {
		perf.LogStructured("GetUserPermissions.cacheHit",
			zap.Duration("duration", perf.Since(cacheCheckStart)),
			zap.String("runtime_role", access.RuntimeRole),
		)
		return perms, nil
	}

	perms, err := s.resolveAndCachePermissions(access.RuntimeRole)
	if err != nil {
		return nil, err
	}

	perf.LogStructured("GetUserPermissions total",
		zap.Duration("duration", perf.Since(start)),
		zap.String("source", "rbac"),
	)
	return perms, nil
}

// GrantOrUpdateAccess grants or updates user access to a thread.
// The first entry in roles is used as the primary role; multi-role support is planned.
func (s *ThreadAccessService) GrantOrUpdateAccess(
	ctx context.Context,
	threadID, userID string,
	roles []string,
	runtimeRole, invitedBy string,
) error {
	_, err := s.GrantOrUpdateAccessReturning(ctx, threadID, userID, roles, runtimeRole, invitedBy)
	return err
}

// GrantOrUpdateAccessReturning grants or updates user access and returns the updated UserAccess row.
func (s *ThreadAccessService) GrantOrUpdateAccessReturning(
	ctx context.Context,
	threadID, userID string,
	roles []string,
	runtimeRole, invitedBy string,
) (*domain.UserAccess, error) {
	if len(roles) == 0 {
		return nil, fmt.Errorf("at least one role is required")
	}
	role := roles[0]

	permissions, _ := s.resolveAndCachePermissions(runtimeRole)

	timeoutCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	access, err := s.accessRepo.GrantOrUpdateAccess(timeoutCtx, domain.GrantAccessParams{
		ThreadID:    threadID,
		UserID:      userID,
		Role:        role,
		RuntimeRole: runtimeRole,
		Permissions: permissions,
		InvitedBy:   invitedBy,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to grant/update access: %w", err)
	}

	s.cacheManager.SetUserRole(threadID, userID, role)
	return access, nil
}

// GrantAccessWithThreadCreation atomically creates a thread and grants creator access.
// Permissions are resolved from runtime_role before storing.
func (s *ThreadAccessService) GrantAccessWithThreadCreation(
	ctx context.Context,
	threadID, userID, role, runtimeRole string,
	threadData *string,
	threadTTL *int,
) (*domain.UserAccess, error) {
	rbacStart := perf.Now()
	permissions, _ := s.resolveAndCachePermissions(runtimeRole)
	metrics.OperationDuration.WithLabelValues("thread_create", "rbac_permissions").Observe(perf.Since(rbacStart).Seconds())

	repoStart := perf.Now()
	access, err := s.accessRepo.GrantOrUpdateAccess(ctx, domain.GrantAccessParams{
		ThreadID:    threadID,
		UserID:      userID,
		Role:        role,
		RuntimeRole: runtimeRole,
		Permissions: permissions,
		InvitedBy:   "self", // invitedBy for creator
		ThreadData:  threadData,
		ThreadTTL:   threadTTL,
	})
	metrics.OperationDuration.WithLabelValues("thread_create", "db_exec").Observe(perf.Since(repoStart).Seconds())
	if err != nil {
		return nil, fmt.Errorf("failed to grant access with thread creation: %w", err)
	}

	cacheStart := perf.Now()
	s.cacheManager.SetUserRole(threadID, userID, role)
	metrics.OperationDuration.WithLabelValues("thread_create", "cache_update").Observe(perf.Since(cacheStart).Seconds())

	return access, nil
}

// GetUserRole retrieves a user's role with two-tier caching:
// Tier 1: in-memory cache (~0.1ms), Tier 2: PostgreSQL live-state store.
func (s *ThreadAccessService) GetUserRole(ctx context.Context, threadID, userID string) (string, error) {
	if role, exists := s.cacheManager.GetUserRole(threadID, userID); exists {
		return role, nil
	}

	access, err := s.accessRepo.GetUserAccess(ctx, threadID, userID)
	if err != nil {
		return "", err
	}

	role := ""
	if len(access.Roles) > 0 {
		role = access.Roles[0]
	}
	if role != "" {
		s.cacheManager.SetUserRole(threadID, userID, role)
	}
	return role, nil
}

// CheckThreadAccess reports whether a user has the required permission for a thread.
// Thread owners always have implicit full access.
func (s *ThreadAccessService) CheckThreadAccess(ctx context.Context, threadID, userID, requiredPermission string, thread *domain.Thread) (bool, error) {
	start := perf.Now()
	defer func() {
		perf.LogStructured("CheckThreadAccess total",
			zap.Duration("duration", perf.Since(start)),
			zap.String("thread_id", threadID),
			zap.String("user_id", userID),
		)
	}()

	if thread.OwnerID == userID {
		return true, nil
	}

	permissions, err := s.GetUserPermissions(ctx, threadID, userID)
	if err != nil {
		return false, nil
	}

	return slices.Contains(permissions, requiredPermission), nil
}

// HasRuntimeRolePermission checks whether a pre-fetched runtime_role holds requiredPermission
// using the in-memory runtime_role permission cache / RBAC loader (0 DB queries).
func (s *ThreadAccessService) HasRuntimeRolePermission(runtimeRole, requiredPermission string) bool {
	if s == nil || runtimeRole == "" {
		return false
	}
	if s.cacheManager != nil {
		if perms, exists := s.cacheManager.GetRuntimeRolePermissions(runtimeRole); exists {
			return slices.Contains(perms, requiredPermission)
		}
	}
	perms, err := s.resolveAndCachePermissions(runtimeRole)
	if err != nil {
		return false
	}
	return slices.Contains(perms, requiredPermission)
}

// BatchCheckThreadAccess checks access for multiple threads in a single pass.
// Returns a map of threadID → hasAccess.
func (s *ThreadAccessService) BatchCheckThreadAccess(ctx context.Context, threads []*domain.Thread, userID, requiredPermission string) (map[string]bool, error) {
	result := make(map[string]bool, len(threads))
	if len(threads) == 0 {
		return result, nil
	}

	nonOwned := threadAccessPartitionOwned(threads, userID, result)
	if len(nonOwned) == 0 {
		return result, nil
	}

	ids := threadAccessThreadIDs(nonOwned)
	accessMap, err := s.accessRepo.GetUserAccessBatch(ctx, ids, userID)
	if err != nil {
		threadAccessMarkAll(nonOwned, false, result)
		return result, nil
	}
	for _, th := range nonOwned {
		acc := accessMap[th.ID]
		if acc == nil {
			result[th.ID] = false
			continue
		}
		result[th.ID] = s.hasCachedOrResolvedRolePermission(acc.RuntimeRole, requiredPermission)
	}
	return result, nil
}

func (s *ThreadAccessService) hasCachedOrResolvedRolePermission(runtimeRole, requiredPermission string) bool {
	perms, exists := s.cacheManager.GetRuntimeRolePermissions(runtimeRole)
	if !exists {
		perms, _ = s.resolveAndCachePermissions(runtimeRole)
	}
	return slices.Contains(perms, requiredPermission)
}

func threadAccessPartitionOwned(threads []*domain.Thread, userID string, result map[string]bool) []*domain.Thread {
	var nonOwned []*domain.Thread
	for _, thread := range threads {
		if thread.OwnerID == userID {
			result[thread.ID] = true
		} else {
			nonOwned = append(nonOwned, thread)
		}
	}
	return nonOwned
}

func threadAccessThreadIDs(threads []*domain.Thread) []string {
	ids := make([]string, len(threads))
	for i, th := range threads {
		ids[i] = th.ID
	}
	return ids
}

func threadAccessMarkAll(threads []*domain.Thread, allowed bool, result map[string]bool) {
	for _, th := range threads {
		result[th.ID] = allowed
	}
}

// ValidateUserRoleForStep reports whether a user holds the required role for a rulebook step.
func (s *ThreadAccessService) ValidateUserRoleForStep(ctx context.Context, threadID, userID, requiredRole string) (bool, error) {
	userRole, err := s.GetUserRole(ctx, threadID, userID)
	if err != nil {
		return false, err
	}
	return userRole == requiredRole, nil
}

// ClearThreadCache removes all cached roles for a thread.
// Should be called when a thread is completed or deleted.
// Note: permissions are cached globally by runtime_role, not per-thread.
func (s *ThreadAccessService) ClearThreadCache(threadID string) {
	s.cacheManager.ClearThreadRoles(threadID)
}

// GetUserIDsByRuntimeRoles retrieves user IDs for the given runtime_roles.
func (s *ThreadAccessService) GetUserIDsByRuntimeRoles(
	ctx context.Context,
	threadID string,
	runtimeRoles []string,
) ([]string, error) {
	userIDs, err := s.accessRepo.GetUserIDsByRuntimeRoles(ctx, threadID, runtimeRoles)
	if err != nil {
		return nil, fmt.Errorf("failed to get users by runtime role: %w", err)
	}
	return userIDs, nil
}

// GetUsersByPermissions returns users who hold any of the required permissions,
// queried via PostgreSQL (GIN-indexed). Results are not cached since
// the permission→userIDs mapping changes frequently.
func (s *ThreadAccessService) GetUsersByPermissions(
	ctx context.Context,
	threadID string,
	requiredPermissions []string,
) ([]domain.UserPermissionInfo, error) {
	return s.accessRepo.GetUsersByPermissions(ctx, threadID, requiredPermissions)
}

// GetUsersByPermissionsBatch returns users holding any of requiredPermissions for multiple threads in a single query.
func (s *ThreadAccessService) GetUsersByPermissionsBatch(
	ctx context.Context,
	threadIDs []string,
	requiredPermissions []string,
) (map[string][]domain.UserPermissionInfo, error) {
	if len(threadIDs) == 0 {
		return map[string][]domain.UserPermissionInfo{}, nil
	}
	return s.accessRepo.GetUsersByPermissionsBatch(ctx, threadIDs, requiredPermissions)
}

// resolveAndCachePermissions resolves permissions for a runtime_role via the RBAC loader
// and stores the result in the global runtime_role permission cache.
// Returns an empty slice (not an error) if the RBAC loader is unavailable.
func (s *ThreadAccessService) resolveAndCachePermissions(runtimeRole string) ([]string, error) {
	if s.rbacLoader == nil {
		return []string{}, nil
	}

	rbacStart := perf.Now()
	perms := s.rbacLoader.GetPermissionsForRoles([]string{runtimeRole}, "runtime_level")
	perf.LogStructured("GetUserPermissions.rbacResolve",
		zap.Duration("duration", perf.Since(rbacStart)),
		zap.String("runtime_role", runtimeRole),
	)

	s.cacheManager.SetRuntimeRolePermissions(runtimeRole, perms)
	return perms, nil
}
