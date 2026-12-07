package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/threadify/engine/internal/domain"
)

// AccessRepository handles access control retrieval from PostgreSQL
type AccessRepository struct {
	pool *pgxpool.Pool
}

// NewAccessRepository creates a new PostgreSQL access repository
func NewAccessRepository(pool *pgxpool.Pool) *AccessRepository {
	return &AccessRepository{
		pool: pool,
	}
}

// GetUserAccess retrieves user access from thread_access table
func (r *AccessRepository) GetUserAccess(ctx context.Context, threadID, userID string) (*domain.UserAccess, error) {
	query := `
		SELECT roles, runtime_role, permissions, granted_by, granted_at, updated_at, status
		FROM thread_access
		WHERE thread_id = $1 AND user_id = $2 AND status = 'active'
	`

	var rolesJSON []byte
	var runtimeRole string
	var permissions []string
	var grantedBy, status string
	var grantedAt time.Time
	var updatedAt sql.NullTime

	err := r.pool.QueryRow(ctx, query, threadID, userID).Scan(
		&rolesJSON,
		&runtimeRole,
		&permissions,
		&grantedBy,
		&grantedAt,
		&updatedAt,
		&status,
	)

	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("user does not have access")
		}
		return nil, fmt.Errorf("failed to get user access: %w", err)
	}

	// Parse JSON array for roles
	var roles []string
	if err := json.Unmarshal(rolesJSON, &roles); err != nil {
		return nil, fmt.Errorf("failed to parse roles: %w", err)
	}

	access := &domain.UserAccess{
		Roles:       roles,
		RuntimeRole: runtimeRole,
		Permissions: permissions,
		GrantedBy:   grantedBy,
		GrantedAt:   grantedAt,
		Status:      status,
	}

	if updatedAt.Valid {
		access.UpdatedAt = &updatedAt.Time
	}

	return access, nil
}

// GetUserAccessBatch retrieves active user access for a user across multiple threads in 1 SQL query.
func (r *AccessRepository) GetUserAccessBatch(ctx context.Context, threadIDs []string, userID string) (map[string]*domain.UserAccess, error) {
	result := make(map[string]*domain.UserAccess, len(threadIDs))
	if len(threadIDs) == 0 || userID == "" {
		return result, nil
	}
	rows, err := r.pool.Query(ctx, `
		SELECT thread_id, roles, runtime_role, permissions, granted_by, granted_at, updated_at, status
		FROM thread_access
		WHERE thread_id = ANY($1::text[]) AND user_id = $2 AND status = 'active'`,
		threadIDs, userID,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to batch get user access: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var threadID string
		var rolesJSON []byte
		var runtimeRole, grantedBy, status string
		var permissions []string
		var grantedAt time.Time
		var updatedAt sql.NullTime
		if err := rows.Scan(&threadID, &rolesJSON, &runtimeRole, &permissions, &grantedBy, &grantedAt, &updatedAt, &status); err != nil {
			continue
		}
		var roles []string
		if err := json.Unmarshal(rolesJSON, &roles); err != nil {
			continue
		}
		acc := &domain.UserAccess{
			Roles:       roles,
			RuntimeRole: runtimeRole,
			Permissions: permissions,
			GrantedBy:   grantedBy,
			GrantedAt:   grantedAt,
			Status:      status,
		}
		if updatedAt.Valid {
			t := updatedAt.Time
			acc.UpdatedAt = &t
		}
		result[threadID] = acc
	}
	return result, rows.Err()
}

// GetAllAccess retrieves all user access for a thread from thread_access table
func (r *AccessRepository) GetAllAccess(ctx context.Context, threadID string) (map[string]*domain.UserAccess, error) {
	query := `
		SELECT user_id, roles, runtime_role, permissions, granted_by, granted_at, updated_at, status
		FROM thread_access
		WHERE thread_id = $1
	`

	rows, err := r.pool.Query(ctx, query, threadID)
	if err != nil {
		return nil, fmt.Errorf("failed to query thread access: %w", err)
	}
	defer rows.Close()

	result := make(map[string]*domain.UserAccess)

	for rows.Next() {
		var userID string
		var rolesJSON []byte
		var runtimeRole string
		var permissions []string
		var grantedBy, status string
		var grantedAt time.Time
		var updatedAt sql.NullTime

		err := rows.Scan(
			&userID,
			&rolesJSON,
			&runtimeRole,
			&permissions,
			&grantedBy,
			&grantedAt,
			&updatedAt,
			&status,
		)

		if err != nil {
			continue // Skip invalid entries
		}

		// Parse JSON array for roles
		var roles []string
		if err := json.Unmarshal(rolesJSON, &roles); err != nil {
			continue
		}

		result[userID] = &domain.UserAccess{
			Roles:       roles,
			RuntimeRole: runtimeRole,
			Permissions: permissions,
			GrantedBy:   grantedBy,
			GrantedAt:   grantedAt,
			Status:      status,
		}

		if updatedAt.Valid {
			result[userID].UpdatedAt = &updatedAt.Time
		}
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rows error: %w", err)
	}

	return result, nil
}

// GetUsersByRuntimeRoles retrieves users filtered by runtime_role for a thread
// Returns minimal data (user_id, runtime_role) for efficient notification routing
func (r *AccessRepository) GetUsersByRuntimeRoles(
	ctx context.Context,
	threadID string,
	runtimeRoles []string,
) ([]domain.UserRoleInfo, error) {
	query := `
		SELECT user_id, runtime_role
		FROM thread_access
		WHERE thread_id = $1
		  AND status = 'active'
		  AND runtime_role = ANY($2)
	`

	rows, err := r.pool.Query(ctx, query, threadID, runtimeRoles)
	if err != nil {
		return nil, fmt.Errorf("failed to query users by runtime roles: %w", err)
	}
	defer rows.Close()

	var users []domain.UserRoleInfo

	for rows.Next() {
		var user domain.UserRoleInfo
		if err := rows.Scan(&user.UserID, &user.RuntimeRole); err != nil {
			continue // Skip invalid entries
		}
		users = append(users, user)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rows error: %w", err)
	}

	return users, nil
}

func expandPermissionWildcards(required []string) []string {
	seen := make(map[string]struct{}, len(required)*3+1)
	out := make([]string, 0, len(required)*3+1)
	add := func(p string) {
		if p == "" {
			return
		}
		if _, ok := seen[p]; !ok {
			seen[p] = struct{}{}
			out = append(out, p)
		}
	}
	for _, rp := range required {
		rp = strings.TrimSpace(rp)
		if rp == "" {
			continue
		}
		add(rp)
		cur := strings.TrimSuffix(rp, ".*")
		for {
			idx := strings.LastIndexByte(cur, '.')
			if idx <= 0 {
				break
			}
			add(cur[:idx] + ".*")
			cur = cur[:idx]
		}
		add(".*")
	}
	return out
}

// GetUsersByPermissions retrieves users who have ANY of the required permissions
// (including ancestor `.*` wildcards) using the GIN index on thread_access.permissions.
func (r *AccessRepository) GetUsersByPermissions(
	ctx context.Context,
	threadID string,
	requiredPermissions []string,
) ([]domain.UserPermissionInfo, error) {
	candidates := expandPermissionWildcards(requiredPermissions)
	if len(candidates) == 0 {
		return []domain.UserPermissionInfo{}, nil
	}
	query := `
		SELECT user_id, permissions
		FROM thread_access
		WHERE thread_id = $1
		  AND status = 'active'
		  AND permissions && $2
	`

	rows, err := r.pool.Query(ctx, query, threadID, candidates)
	if err != nil {
		return nil, fmt.Errorf("failed to query users by permissions: %w", err)
	}
	defer rows.Close()

	var users []domain.UserPermissionInfo

	for rows.Next() {
		var user domain.UserPermissionInfo
		if err := rows.Scan(&user.UserID, &user.Permissions); err != nil {
			continue // Skip invalid entries
		}
		users = append(users, user)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rows error: %w", err)
	}

	return users, nil
}

// GetUsersByPermissionsBatch retrieves users holding ANY of requiredPermissions across multiple threads in one SQL query.
func (r *AccessRepository) GetUsersByPermissionsBatch(
	ctx context.Context,
	threadIDs []string,
	requiredPermissions []string,
) (map[string][]domain.UserPermissionInfo, error) {
	out := make(map[string][]domain.UserPermissionInfo, len(threadIDs))
	if len(threadIDs) == 0 {
		return out, nil
	}
	candidates := expandPermissionWildcards(requiredPermissions)
	if len(candidates) == 0 {
		return out, nil
	}
	rows, err := r.pool.Query(ctx, `
		SELECT thread_id, user_id, permissions
		FROM thread_access
		WHERE thread_id = ANY($1)
		  AND status = 'active'
		  AND permissions && $2
	`, threadIDs, candidates)
	if err != nil {
		return nil, fmt.Errorf("failed to batch query users by permissions: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var tid string
		var user domain.UserPermissionInfo
		if err := rows.Scan(&tid, &user.UserID, &user.Permissions); err != nil {
			continue
		}
		out[tid] = append(out[tid], user)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rows error: %w", err)
	}
	return out, nil
}
