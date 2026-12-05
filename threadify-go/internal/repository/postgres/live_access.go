package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/threadify/engine/internal/domain"
	"go.uber.org/zap"
	"threadify-go/shared/teams"
)

// LiveAccessRepository implements domain.LiveAccessRepository directly against
// PostgreSQL. Atomic thread creation + creator access happens in a single
// PostgreSQL transaction.
type LiveAccessRepository struct {
	pool       *pgxpool.Pool
	base       *AccessRepository
	mirror     *ThreadMirrorStore
	rbacLoader domain.RBACLoader
	logger     *zap.Logger
}

func NewLiveAccessRepository(pool *pgxpool.Pool, base *AccessRepository, mirror *ThreadMirrorStore, logger *zap.Logger) *LiveAccessRepository {
	if logger == nil {
		logger = zap.NewNop()
	}
	if base == nil {
		base = NewAccessRepository(pool)
	}
	return &LiveAccessRepository{
		pool:   pool,
		base:   base,
		mirror: mirror,
		logger: logger,
	}
}

func (r *LiveAccessRepository) SetRBACLoader(loader domain.RBACLoader) {
	r.rbacLoader = loader
}

type threadCreatePayload struct {
	ID              string            `json:"id"`
	ContractID      *string           `json:"contractId"`
	ContractVersion *int              `json:"contractVersion"`
	ContractName    string            `json:"contractName"`
	Refs            map[string]string `json:"refs"`
	OwnerID         string            `json:"ownerId"`
	CompanyID       string            `json:"companyId"`
	Label           string            `json:"label"`
	Status          string            `json:"status"`
	LastHash        string            `json:"lastHash"`
	StartedAt       time.Time         `json:"startedAt"`
	Error           string            `json:"error"`
	Tags            []string          `json:"tags"`
}

func (r *LiveAccessRepository) GrantOrUpdateAccess(ctx context.Context, params domain.GrantAccessParams) (*domain.UserAccess, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	now := time.Now().UTC()
	var createdThread *domain.Thread
	creating := false
	contractName := ""
	companyID := ""

	// 1. Atomic thread creation if ThreadData was provided.
	if params.ThreadData != nil && *params.ThreadData != "" {
		creating = true
		var payload threadCreatePayload
		if err := json.Unmarshal([]byte(*params.ThreadData), &payload); err != nil {
			return nil, fmt.Errorf("failed to parse thread creation payload: %w", err)
		}
		if payload.ID == "" {
			payload.ID = params.ThreadID
		}
		contractName = payload.ContractName
		companyID = payload.CompanyID
		if payload.Status == "" {
			payload.Status = "active"
		}
		startedAt := payload.StartedAt
		if startedAt.IsZero() {
			startedAt = now
		}

		createdThread = &domain.Thread{
			ID:              payload.ID,
			Label:           payload.Label,
			ContractID:      payload.ContractID,
			ContractName:    payload.ContractName,
			ContractVersion: payload.ContractVersion,
			OwnerID:         payload.OwnerID,
			CompanyID:       payload.CompanyID,
			Status:          domain.ThreadStatus(payload.Status),
			LastHash:        payload.LastHash,
			Refs:            payload.Refs,
			Tags:            payload.Tags,
			StartedAt:       startedAt.UTC(),
			Error:           payload.Error,
		}

		var ownerID interface{}
		if payload.OwnerID != "" {
			ownerID = payload.OwnerID
		}
		var contractID interface{}
		if payload.ContractID != nil && *payload.ContractID != "" {
			contractID = *payload.ContractID
		}
		var contractName interface{}
		if payload.ContractName != "" {
			contractName = payload.ContractName
		}
		var label interface{}
		if payload.Label != "" {
			label = payload.Label
		}

		var insertedID string
		err := tx.QueryRow(ctx, `
			INSERT INTO threads (
				id, label, contract_id, contract_name, contract_version,
				owner_id, company_id, status, error, last_hash, created_at, updated_at
			) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$11)
			ON CONFLICT (id) DO NOTHING
			RETURNING id`,
			payload.ID, label, contractID, contractName, payload.ContractVersion,
			ownerID, payload.CompanyID, payload.Status, payload.Error, payload.LastHash, startedAt.UTC(),
		).Scan(&insertedID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, errors.New("THREAD_ALREADY_EXISTS")
		}
		if err != nil {
			return nil, fmt.Errorf("create thread row: %w", err)
		}

		// Clear any prior deletion tombstone so a reused threadKey is not dropped by the archiver.
		if _, err := tx.Exec(ctx, `DELETE FROM thread_retention_tombstones WHERE thread_id = $1 AND company_id = $2`, payload.ID, payload.CompanyID); err != nil {
			return nil, fmt.Errorf("clear thread tombstone: %w", err)
		}

		if len(payload.Tags) > 0 {
			placeholders := make([]string, 0, len(payload.Tags))
			args := make([]interface{}, 0, len(payload.Tags)*3)
			idx := 1
			for _, tag := range payload.Tags {
				placeholders = append(placeholders, fmt.Sprintf("($%d,$%d,$%d)", idx, idx+1, idx+2))
				args = append(args, payload.ID, tag, payload.CompanyID)
				idx += 3
			}
			_, err := tx.Exec(ctx,
				`INSERT INTO thread_tags (thread_id, tag, company_id) VALUES `+
					strings.Join(placeholders, ", ")+
					` ON CONFLICT (thread_id, tag) DO NOTHING`,
				args...,
			)
			if err != nil {
				return nil, fmt.Errorf("insert thread tags: %w", err)
			}
		}

		if len(payload.Refs) > 0 {
			placeholders := make([]string, 0, len(payload.Refs))
			args := make([]interface{}, 0, len(payload.Refs)*3)
			idx := 1
			for k, v := range payload.Refs {
				placeholders = append(placeholders, fmt.Sprintf("($%d,$%d,$%d,NOW(),NOW())", idx, idx+1, idx+2))
				args = append(args, payload.ID, k, v)
				idx += 3
			}
			_, err := tx.Exec(ctx,
				`INSERT INTO thread_refs (thread_id, ref_key, ref_value, created_at, updated_at) VALUES `+
					strings.Join(placeholders, ", ")+
					` ON CONFLICT (thread_id, ref_key) DO UPDATE SET ref_value = EXCLUDED.ref_value, updated_at = NOW()`,
				args...,
			)
			if err != nil {
				return nil, fmt.Errorf("insert thread refs: %w", err)
			}
		}
	}

	// 2. Enforce unique role ownership per thread.
	var existingOwner string
	err = tx.QueryRow(ctx, `
		INSERT INTO thread_role_assignments (thread_id, role, user_id)
		VALUES ($1, $2, $3)
		ON CONFLICT (thread_id, role) DO NOTHING
		RETURNING user_id`,
		params.ThreadID, params.Role, params.UserID,
	).Scan(&existingOwner)
	if errors.Is(err, pgx.ErrNoRows) {
		if err := tx.QueryRow(ctx, `
			SELECT user_id FROM thread_role_assignments
			WHERE thread_id = $1 AND role = $2`,
			params.ThreadID, params.Role,
		).Scan(&existingOwner); err != nil {
			return nil, fmt.Errorf("check role owner: %w", err)
		}
		if existingOwner != params.UserID {
			return nil, fmt.Errorf("role already assigned to another user: ROLE_ALREADY_ASSIGNED:%s", existingOwner)
		}
	} else if err != nil {
		return nil, fmt.Errorf("claim role assignment: %w", err)
	}

	// 3. Upsert thread_access row (preserving multi-role accumulation).
	perms := params.Permissions
	if perms == nil {
		perms = []string{}
	}

	var curRolesRaw []byte
	var curRuntimeRole, curGrantedBy, curStatus string
	var curPerms []string
	var curGrantedAt time.Time
	var curUpdatedAt sql.NullTime

	err = tx.QueryRow(ctx, `
		SELECT roles, runtime_role, permissions, granted_by, granted_at, updated_at, status
		FROM thread_access
		WHERE thread_id = $1 AND user_id = $2
		FOR UPDATE`,
		params.ThreadID, params.UserID,
	).Scan(&curRolesRaw, &curRuntimeRole, &curPerms, &curGrantedBy, &curGrantedAt, &curUpdatedAt, &curStatus)

	var access *domain.UserAccess
	if errors.Is(err, pgx.ErrNoRows) {
		roles := []string{params.Role}
		rolesJSON, err := json.Marshal(roles)
		if err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO thread_access (
				thread_id, user_id, roles, runtime_role, permissions, granted_by, granted_at, updated_at, status
			) VALUES ($1,$2,$3::jsonb,$4,$5,$6,$7,$7,'active')`,
			params.ThreadID, params.UserID, rolesJSON, params.RuntimeRole, perms, params.InvitedBy, now,
		); err != nil {
			return nil, fmt.Errorf("insert thread access: %w", err)
		}
		access = &domain.UserAccess{
			Roles:       roles,
			RuntimeRole: params.RuntimeRole,
			Permissions: perms,
			GrantedBy:   params.InvitedBy,
			GrantedAt:   now,
			Status:      "active",
		}
	} else if err != nil {
		return nil, fmt.Errorf("query existing access: %w", err)
	} else {
		var roles []string
		_ = json.Unmarshal(curRolesRaw, &roles)
		changed := false
		if !slices.Contains(roles, params.Role) {
			roles = append(roles, params.Role)
			changed = true
		}
		nextRuntimeRole := curRuntimeRole
		nextPerms := curPerms
		if curRuntimeRole != params.RuntimeRole && params.RuntimeRole != "" {
			nextRuntimeRole = params.RuntimeRole
			nextPerms = perms
			changed = true
		}
		if curStatus != "active" {
			changed = true
		}
		if changed {
			rolesJSON, err := json.Marshal(roles)
			if err != nil {
				return nil, err
			}
			if _, err := tx.Exec(ctx, `
				UPDATE thread_access
				SET roles = $3::jsonb, runtime_role = $4, permissions = $5, status = 'active', updated_at = $6
				WHERE thread_id = $1 AND user_id = $2`,
				params.ThreadID, params.UserID, rolesJSON, nextRuntimeRole, nextPerms, now,
			); err != nil {
				return nil, fmt.Errorf("update thread access: %w", err)
			}
			updatedAt := now
			access = &domain.UserAccess{
				Roles:       roles,
				RuntimeRole: nextRuntimeRole,
				Permissions: nextPerms,
				GrantedBy:   curGrantedBy,
				GrantedAt:   curGrantedAt,
				UpdatedAt:   &updatedAt,
				Status:      "active",
			}
		} else {
			access = &domain.UserAccess{
				Roles:       roles,
				RuntimeRole: curRuntimeRole,
				Permissions: curPerms,
				GrantedBy:   curGrantedBy,
				GrantedAt:   curGrantedAt,
				Status:      curStatus,
			}
			if curUpdatedAt.Valid {
				t := curUpdatedAt.Time
				access.UpdatedAt = &t
			}
		}
	}

	// 4. Record thread team membership (starter/joined + rulebook + default fallback).
	source := "joined"
	if creating {
		source = "starter"
	} else {
		accessLevel := params.RuntimeRole
		if accessLevel == "" && access != nil {
			accessLevel = access.RuntimeRole
		}
		switch {
		case accessLevel == domain.AccessLevelObserver || params.Role == domain.AccessLevelObserver:
			source = "joined_observer"
		case accessLevel == domain.AccessLevelExternal || params.Role == domain.AccessLevelExternal:
			source = "joined_external"
		}
	}
	if err := teams.RecordThreadTeams(ctx, tx, companyID, params.ThreadID, params.UserID, source, contractName, creating); err != nil {
		return nil, fmt.Errorf("insert thread teams: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	if createdThread != nil && r.mirror != nil {
		r.mirror.SeedCreated(createdThread)
	}
	return access, nil
}

func (r *LiveAccessRepository) RevokeAccess(ctx context.Context, threadID, userID string) error {
	_, err := r.pool.Exec(ctx, `
		UPDATE thread_access
		SET status = 'revoked', revoked_at = NOW(), updated_at = NOW()
		WHERE thread_id = $1 AND user_id = $2`,
		threadID, userID,
	)
	return err
}

func (r *LiveAccessRepository) GetUserAccess(ctx context.Context, threadID, userID string, _ ...domain.AccessReadOptions) (*domain.UserAccess, error) {
	return r.base.GetUserAccess(ctx, threadID, userID)
}

func (r *LiveAccessRepository) GetAllAccess(ctx context.Context, threadID string, _ ...domain.AccessReadOptions) (map[string]*domain.UserAccess, error) {
	return r.base.GetAllAccess(ctx, threadID)
}

func (r *LiveAccessRepository) GetUserIDsByRuntimeRoles(ctx context.Context, threadID string, runtimeRoles []string) ([]string, error) {
	if len(runtimeRoles) == 0 {
		return []string{}, nil
	}
	users, err := r.base.GetUsersByRuntimeRoles(ctx, threadID, runtimeRoles)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(users))
	for _, u := range users {
		ids = append(ids, u.UserID)
	}
	return ids, nil
}

func (r *LiveAccessRepository) PopulateRoleSetsFromPostgres(ctx context.Context, threadID string, runtimeRoles []string) ([]string, error) {
	return r.GetUserIDsByRuntimeRoles(ctx, threadID, runtimeRoles)
}

func (r *LiveAccessRepository) GetUsersByPermissions(ctx context.Context, threadID string, requiredPermissions []string) ([]domain.UserPermissionInfo, error) {
	if len(requiredPermissions) == 0 {
		return []domain.UserPermissionInfo{}, nil
	}
	// Exact GIN-indexed overlap query plus wildcard matching over active members.
	allAccess, err := r.base.GetAllAccess(ctx, threadID)
	if err != nil {
		return nil, err
	}
	var matched []domain.UserPermissionInfo
	for userID, acc := range allAccess {
		if acc == nil || acc.Status != "active" {
			continue
		}
		if liveHasAnyPermission(acc.Permissions, requiredPermissions) {
			matched = append(matched, domain.UserPermissionInfo{
				UserID:      userID,
				Permissions: acc.Permissions,
			})
		}
	}
	return matched, nil
}

func (r *LiveAccessRepository) CheckUserReadPermission(ctx context.Context, threadID, userID string) (*domain.PermissionCheckResult, error) {
	acc, err := r.base.GetUserAccess(ctx, threadID, userID)
	if err != nil || acc == nil {
		return &domain.PermissionCheckResult{HasAccess: false}, nil
	}
	res := &domain.PermissionCheckResult{
		Permissions: acc.Permissions,
		RuntimeRole: acc.RuntimeRole,
	}
	if acc.Status != "active" {
		return res, nil
	}
	for _, perm := range acc.Permissions {
		if perm == "thread.read.*" {
			res.HasAccess = true
			res.HasFullRead = true
			return res, nil
		}
		if perm == "thread.read.own" {
			res.HasAccess = true
			res.HasOwnRead = true
		}
	}
	return res, nil
}

func liveHasAnyPermission(userPerms, requiredPerms []string) bool {
	for _, up := range userPerms {
		for _, rp := range requiredPerms {
			if up == rp {
				return true
			}
			if strings.HasSuffix(up, ".*") {
				prefix := strings.TrimSuffix(up, ".*")
				if strings.HasPrefix(rp, prefix) {
					return true
				}
			}
		}
	}
	return false
}
