package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/threadify/engine/internal/domain"
	"go.uber.org/zap"
)

// LiveAccessRepository implements domain.LiveAccessRepository directly against
// PostgreSQL with Engine-local ThreadMirror access caching and pipelined/CTE writes.
type LiveAccessRepository struct {
	pool       *pgxpool.Pool
	base       *AccessRepository
	mirror     *ThreadMirrorStore
	notifier   *LiveNotifier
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

func (r *LiveAccessRepository) SetNotifier(notifier *LiveNotifier) {
	r.notifier = notifier
}

type threadCreatePayload struct {
	ID              string            `json:"id"`
	RulebookID      *string           `json:"rulebookId"`
	RulebookVersion *int              `json:"rulebookVersion"`
	RulebookName    string            `json:"rulebookName"`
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
	now := time.Now().UTC()
	perms := params.Permissions
	if perms == nil {
		perms = []string{}
	}
	if params.ThreadData != nil && *params.ThreadData != "" {
		return r.createThreadWithAccess(ctx, params, perms, now)
	}
	return r.joinOrUpdateThreadAccess(ctx, params, perms, now)
}

func parseThreadCreatePayload(raw, fallbackID string, now time.Time) (threadCreatePayload, time.Time, *domain.Thread, error) {
	var payload threadCreatePayload
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		return payload, time.Time{}, nil, fmt.Errorf("failed to parse thread creation payload: %w", err)
	}
	if payload.ID == "" {
		payload.ID = fallbackID
	}
	if payload.Status == "" {
		payload.Status = "active"
	}
	startedAt := payload.StartedAt
	if startedAt.IsZero() {
		startedAt = now
	}
	createdThread := &domain.Thread{
		ID:              payload.ID,
		Label:           payload.Label,
		RulebookID:      payload.RulebookID,
		RulebookName:    payload.RulebookName,
		RulebookVersion: payload.RulebookVersion,
		OwnerID:         payload.OwnerID,
		CompanyID:       payload.CompanyID,
		Status:          domain.ThreadStatus(payload.Status),
		LastHash:        payload.LastHash,
		Refs:            payload.Refs,
		Tags:            payload.Tags,
		StartedAt:       startedAt.UTC(),
		Error:           payload.Error,
	}
	return payload, startedAt, createdThread, nil
}

func nullableNonEmptyString(s string) interface{} {
	if s == "" {
		return nil
	}
	return s
}

func nullableNonEmptyStringPtr(s *string) interface{} {
	if s == nil || *s == "" {
		return nil
	}
	return *s
}

func dedupeSortedStrings(items []string) []string {
	out := make([]string, 0, len(items))
	if len(items) == 0 {
		return out
	}
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		if _, dup := seen[item]; !dup {
			seen[item] = struct{}{}
			out = append(out, item)
		}
	}
	sort.Strings(out)
	return out
}

func sortedRefKeyValues(refs map[string]string) ([]string, []string) {
	keys := make([]string, 0, len(refs))
	vals := make([]string, 0, len(refs))
	for k := range refs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		vals = append(vals, refs[k])
	}
	return keys, vals
}

func scanSeededTeamRows(br pgx.BatchResults) ([]MirrorThreadTeam, error) {
	teamRows, err := br.Query()
	if err != nil {
		return nil, err
	}
	defer teamRows.Close()

	var seededTeams []MirrorThreadTeam
	for teamRows.Next() {
		var tm MirrorThreadTeam
		if scanErr := teamRows.Scan(&tm.TeamID, &tm.Write); scanErr != nil {
			return nil, scanErr
		}
		seededTeams = append(seededTeams, tm)
	}
	return seededTeams, teamRows.Err()
}

func validateCreateThreadBatch(errBegin, errThread, errChildren, errCommit, errClose error) error {
	if errBegin != nil {
		return errBegin
	}
	if errThread != nil {
		var pgErr *pgconn.PgError
		if errors.As(errThread, &pgErr) && pgErr.Code == pgerrcode.UniqueViolation {
			return errors.New("THREAD_ALREADY_EXISTS")
		}
		return fmt.Errorf("create thread row: %w", errThread)
	}
	if errChildren != nil {
		return fmt.Errorf("populate initial thread state: %w", errChildren)
	}
	if errCommit != nil {
		return errCommit
	}
	return errClose
}

// Fast Path A: Thread creation + creator access + tags + refs + teams in 1 pipelined round-trip.
func (r *LiveAccessRepository) createThreadWithAccess(
	ctx context.Context,
	params domain.GrantAccessParams,
	perms []string,
	now time.Time,
) (*domain.UserAccess, error) {
	payload, startedAt, createdThread, err := parseThreadCreatePayload(*params.ThreadData, params.ThreadID, now)
	if err != nil {
		return nil, err
	}

	tags := dedupeSortedStrings(payload.Tags)
	refKeys, refVals := sortedRefKeyValues(payload.Refs)
	roles := []string{params.Role}
	rolesJSON, err := json.Marshal(roles)
	if err != nil {
		return nil, err
	}

	batch := &pgx.Batch{}
	batch.Queue("BEGIN")
	batch.Queue(`
		INSERT INTO threads (
			id, label, rulebook_id, rulebook_name, rulebook_version,
			owner_id, company_id, status, error, last_hash, created_at, updated_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$11)`,
		payload.ID, nullableNonEmptyString(payload.Label), nullableNonEmptyStringPtr(payload.RulebookID),
		nullableNonEmptyString(payload.RulebookName), payload.RulebookVersion,
		nullableNonEmptyString(payload.OwnerID), payload.CompanyID, payload.Status, payload.Error, payload.LastHash, startedAt.UTC(),
	)
	batch.Queue(`
		WITH del_tomb AS (
			DELETE FROM thread_retention_tombstones
			WHERE thread_id = $1 AND company_id = $2
		),
		ins_tags AS (
			INSERT INTO thread_tags (thread_id, tag, company_id)
			SELECT $1, t, $2
			FROM unnest($3::text[]) AS t
			ON CONFLICT (thread_id, tag) DO NOTHING
		),
		ins_refs AS (
			INSERT INTO thread_refs (thread_id, ref_key, ref_value, created_at, updated_at)
			SELECT $1, r.k, r.v, NOW(), NOW()
			FROM unnest($4::text[], $5::text[]) AS r(k, v)
			ON CONFLICT (thread_id, ref_key) DO UPDATE
			SET ref_value = EXCLUDED.ref_value, updated_at = NOW()
		),
		ins_role AS (
			INSERT INTO thread_role_assignments (thread_id, role, user_id)
			VALUES ($1, $6, $7)
			ON CONFLICT (thread_id, role) DO NOTHING
		),
		ins_access AS (
			INSERT INTO thread_access (
				thread_id, user_id, roles, runtime_role, permissions, granted_by, granted_at, updated_at, status
			) VALUES ($1, $7, $8::jsonb, $9, $10::text[], $11, $12, $12, 'active')
		),
		p AS (
			SELECT CASE WHEN $7::text <> '' THEN threadify_principal_team($7::text) END AS team_id
		),
		explicit_candidates AS (
			SELECT p.team_id, 'starter'::text AS source, 1 AS prio
			  FROM p
			 WHERE p.team_id IS NOT NULL
			UNION ALL
			SELECT c.team_id, 'rulebook'::text AS source, 2 AS prio
			  FROM rulebooks c
			 WHERE $13::text <> '' AND c.name = $13::text AND NOT c.is_deleted
			   AND c.team_id IS NOT NULL
			   AND ($2::text = '' OR c.company_id = $2::text)
		),
		all_candidates AS (
			SELECT team_id, source, prio FROM explicit_candidates
			UNION ALL
			SELECT tm.id AS team_id, 'default'::text AS source, 3 AS prio
			  FROM teams tm
			 WHERE NOT EXISTS (SELECT 1 FROM explicit_candidates)
			   AND tm.is_default = true
			   AND ($2::text = '' OR tm.company_id = $2::text)
		)
		INSERT INTO thread_teams (thread_id, team_id, source)
		SELECT DISTINCT ON (team_id) $1, team_id, source
		  FROM all_candidates
		 ORDER BY team_id, prio
		ON CONFLICT (thread_id, team_id) DO NOTHING
		RETURNING team_id, (source NOT IN ('joined_observer', 'joined_external'))`,
		payload.ID, payload.CompanyID, tags, refKeys, refVals,
		params.Role, params.UserID, rolesJSON, params.RuntimeRole, perms, params.InvitedBy, now,
		payload.RulebookName,
	)
	batch.Queue("COMMIT")

	br := r.pool.SendBatch(ctx, batch)
	_, errBegin := br.Exec()
	_, errThread := br.Exec()
	seededTeams, errChildren := scanSeededTeamRows(br)
	_, errCommit := br.Exec()
	errClose := br.Close()

	if err := validateCreateThreadBatch(errBegin, errThread, errChildren, errCommit, errClose); err != nil {
		return nil, err
	}

	access := &domain.UserAccess{
		Roles:       roles,
		RuntimeRole: params.RuntimeRole,
		Permissions: perms,
		GrantedBy:   params.InvitedBy,
		GrantedAt:   now,
		Status:      "active",
	}
	if r.mirror != nil {
		r.mirror.SeedCreatedWithAccess(createdThread, params.UserID, access, seededTeams...)
	}
	return access, nil
}

// Fast Path B: Join / update access on an existing thread in 1 single autocommit CTE.
func (r *LiveAccessRepository) joinOrUpdateThreadAccess(
	ctx context.Context,
	params domain.GrantAccessParams,
	perms []string,
	now time.Time,
) (*domain.UserAccess, error) {
	rolesJSON, err := json.Marshal([]string{params.Role})
	if err != nil {
		return nil, err
	}
	notifyPayload := ""
	if r.notifier != nil {
		notifyPayload = r.notifier.Payload(params.ThreadID)
	}

	var (
		roleOwnerID    string
		outRolesRaw    []byte
		outRuntime     sql.NullString
		outPerms       []string
		outGranted     sql.NullString
		outGrantAt     sql.NullTime
		outUpdAt       sql.NullTime
		outStatus      sql.NullString
		addedTeamID    string
		addedTeamWrite bool
	)

	err = r.pool.QueryRow(ctx, `
		WITH role_claim AS (
			INSERT INTO thread_role_assignments (thread_id, role, user_id)
			VALUES ($1, $2, $3)
			ON CONFLICT (thread_id, role) DO NOTHING
			RETURNING user_id
		),
		role_owner AS (
			SELECT COALESCE(
				(SELECT user_id FROM role_claim),
				(SELECT user_id FROM thread_role_assignments WHERE thread_id = $1 AND role = $2)
			) AS owner_id
		),
		upsert_access AS (
			INSERT INTO thread_access (
				thread_id, user_id, roles, runtime_role, permissions, granted_by, granted_at, updated_at, status
			)
			SELECT $1, $3, $4::jsonb, $5, $6::text[], $7, $8, NULL, 'active'
			FROM role_owner
			WHERE role_owner.owner_id = $3
			ON CONFLICT (thread_id, user_id) DO UPDATE SET
				roles = CASE
					WHEN thread_access.roles @> to_jsonb($2::text) THEN thread_access.roles
					ELSE thread_access.roles || to_jsonb($2::text)
				END,
				runtime_role = CASE
					WHEN thread_access.runtime_role = 'owner' THEN 'owner'
					WHEN $5::text <> '' AND thread_access.runtime_role IS DISTINCT FROM $5::text THEN $5::text
					ELSE thread_access.runtime_role
				END,
				permissions = CASE
					WHEN thread_access.runtime_role = 'owner' THEN thread_access.permissions
					WHEN $5::text <> '' AND thread_access.runtime_role IS DISTINCT FROM $5::text THEN $6::text[]
					ELSE thread_access.permissions
				END,
				status = 'active',
				updated_at = CASE
					WHEN NOT (thread_access.roles @> to_jsonb($2::text))
					  OR (thread_access.runtime_role IS DISTINCT FROM 'owner' AND $5::text <> '' AND thread_access.runtime_role IS DISTINCT FROM $5::text)
					  OR thread_access.status <> 'active'
					THEN $8::timestamp
					ELSE thread_access.updated_at
				END
			RETURNING roles, COALESCE(runtime_role, '') AS runtime_role, permissions,
			          COALESCE(granted_by, '') AS granted_by, granted_at, updated_at,
			          COALESCE(status, 'active') AS status
		),
		ins_teams AS (
			INSERT INTO thread_teams (thread_id, team_id, source)
			SELECT $1, p.team_id,
			       CASE
			           WHEN COALESCE((SELECT runtime_role FROM upsert_access), $5::text) = 'observer' OR $2::text = 'observer' THEN 'joined_observer'
			           WHEN COALESCE((SELECT runtime_role FROM upsert_access), $5::text) = 'external' OR $2::text = 'external' THEN 'joined_external'
			           ELSE 'joined'
			       END
			FROM role_owner,
			     (SELECT CASE WHEN $3::text <> '' THEN threadify_principal_team($3::text) END AS team_id) p
			WHERE role_owner.owner_id = $3
			  AND p.team_id IS NOT NULL
			ON CONFLICT (thread_id, team_id) DO UPDATE
			   SET source = EXCLUDED.source
			 WHERE thread_teams.source IN ('joined_observer', 'joined_external')
			   AND EXCLUDED.source NOT IN ('joined_observer', 'joined_external')
			RETURNING team_id, (source NOT IN ('joined_observer', 'joined_external')) AS write_ok
		)
		SELECT COALESCE(ro.owner_id, ''),
		       ua.roles,
		       ua.runtime_role,
		       ua.permissions,
		       ua.granted_by,
		       ua.granted_at,
		       ua.updated_at,
		       ua.status,
		       COALESCE((SELECT team_id FROM ins_teams LIMIT 1), ''),
		       COALESCE((SELECT write_ok FROM ins_teams LIMIT 1), false),
		       CASE WHEN ro.owner_id = $3 AND $10::text <> '' THEN pg_notify($9, $10) END
		FROM role_owner ro
		LEFT JOIN upsert_access ua ON true`,
		params.ThreadID, params.Role, params.UserID, rolesJSON, params.RuntimeRole, perms, params.InvitedBy, now,
		waitChangesChannel, notifyPayload,
	).Scan(&roleOwnerID, &outRolesRaw, &outRuntime, &outPerms, &outGranted, &outGrantAt, &outUpdAt, &outStatus, &addedTeamID, &addedTeamWrite, new(interface{}))
	if err != nil {
		return nil, fmt.Errorf("grant or update access: %w", err)
	}
	if roleOwnerID != params.UserID {
		return nil, fmt.Errorf("role already assigned to another user: ROLE_ALREADY_ASSIGNED:%s", roleOwnerID)
	}

	var outRoles []string
	_ = json.Unmarshal(outRolesRaw, &outRoles)
	access := &domain.UserAccess{
		Roles:       outRoles,
		RuntimeRole: outRuntime.String,
		Permissions: outPerms,
		GrantedBy:   outGranted.String,
		GrantedAt:   outGrantAt.Time,
		Status:      outStatus.String,
	}
	if outUpdAt.Valid {
		t := outUpdAt.Time
		access.UpdatedAt = &t
	}
	if r.mirror != nil {
		r.mirror.UpsertCachedAccess(params.ThreadID, params.UserID, access)
		if addedTeamID != "" {
			r.mirror.AddCachedTeam(params.ThreadID, addedTeamID, addedTeamWrite)
		}
	}
	return access, nil
}

func (r *LiveAccessRepository) loadOrGetAccessMap(ctx context.Context, threadID string) (map[string]domain.UserAccess, error) {
	if r.mirror != nil {
		if cached, ok := r.mirror.GetCleanAccess(threadID); ok {
			return cached, nil
		}
	}
	startEpoch := uint64(0)
	if r.mirror != nil {
		startEpoch = r.mirror.Epoch()
	}
	allPtrs, err := r.base.GetAllAccess(ctx, threadID)
	if err != nil {
		return nil, err
	}
	if r.mirror != nil {
		r.mirror.StoreAccess(threadID, allPtrs, startEpoch)
	}
	out := make(map[string]domain.UserAccess, len(allPtrs))
	for uid, acc := range allPtrs {
		if acc != nil {
			out[uid] = cloneUserAccess(*acc)
		}
	}
	return out, nil
}

func (r *LiveAccessRepository) GetUserAccess(ctx context.Context, threadID, userID string, _ ...domain.AccessReadOptions) (*domain.UserAccess, error) {
	if r.mirror != nil {
		if cached, ok := r.mirror.GetCleanAccess(threadID); ok {
			if acc, exists := cached[userID]; exists && acc.Status == "active" {
				cp := acc
				return &cp, nil
			}
			return nil, fmt.Errorf("user does not have access")
		}
	}
	all, err := r.loadOrGetAccessMap(ctx, threadID)
	if err != nil {
		return nil, err
	}
	if acc, exists := all[userID]; exists && acc.Status == "active" {
		cp := acc
		return &cp, nil
	}
	return nil, fmt.Errorf("user does not have access")
}

func (r *LiveAccessRepository) lookupCachedActiveAccess(threadID, userID string) (*domain.UserAccess, bool) {
	if r.mirror == nil {
		return nil, false
	}
	cached, ok := r.mirror.GetCleanAccess(threadID)
	if !ok {
		return nil, false
	}
	if acc, exists := cached[userID]; exists && acc.Status == "active" {
		cp := acc
		return &cp, true
	}
	return nil, true
}

func (r *LiveAccessRepository) GetUserAccessBatch(ctx context.Context, threadIDs []string, userID string) (map[string]*domain.UserAccess, error) {
	res := make(map[string]*domain.UserAccess, len(threadIDs))
	if len(threadIDs) == 0 || userID == "" {
		return res, nil
	}
	var misses []string
	for _, tid := range threadIDs {
		acc, hit := r.lookupCachedActiveAccess(tid, userID)
		if !hit {
			misses = append(misses, tid)
			continue
		}
		if acc != nil {
			res[tid] = acc
		}
	}
	if len(misses) == 0 {
		return res, nil
	}
	fetched, err := r.base.GetUserAccessBatch(ctx, misses, userID)
	if err != nil {
		return nil, err
	}
	for tid, acc := range fetched {
		res[tid] = acc
	}
	return res, nil
}

func (r *LiveAccessRepository) GetAllAccess(ctx context.Context, threadID string, _ ...domain.AccessReadOptions) (map[string]*domain.UserAccess, error) {
	all, err := r.loadOrGetAccessMap(ctx, threadID)
	if err != nil {
		return nil, err
	}
	res := make(map[string]*domain.UserAccess, len(all))
	for uid, acc := range all {
		cp := acc
		res[uid] = &cp
	}
	return res, nil
}

func (r *LiveAccessRepository) GetUserIDsByRuntimeRoles(ctx context.Context, threadID string, runtimeRoles []string) ([]string, error) {
	if len(runtimeRoles) == 0 {
		return []string{}, nil
	}
	all, err := r.loadOrGetAccessMap(ctx, threadID)
	if err != nil {
		return nil, err
	}
	roleSet := make(map[string]struct{}, len(runtimeRoles))
	for _, rr := range runtimeRoles {
		roleSet[rr] = struct{}{}
	}
	ids := make([]string, 0, len(all))
	for uid, acc := range all {
		if acc.Status == "active" {
			if _, ok := roleSet[acc.RuntimeRole]; ok {
				ids = append(ids, uid)
			}
		}
	}
	return ids, nil
}

func (r *LiveAccessRepository) GetUsersByPermissions(ctx context.Context, threadID string, requiredPermissions []string) ([]domain.UserPermissionInfo, error) {
	if len(requiredPermissions) == 0 {
		return []domain.UserPermissionInfo{}, nil
	}
	candidates := expandPermissionWildcards(requiredPermissions)
	if len(candidates) == 0 {
		return []domain.UserPermissionInfo{}, nil
	}
	all, err := r.loadOrGetAccessMap(ctx, threadID)
	if err != nil {
		return nil, err
	}
	candSet := make(map[string]struct{}, len(candidates))
	for _, c := range candidates {
		candSet[c] = struct{}{}
	}
	users := make([]domain.UserPermissionInfo, 0, len(all))
	for uid, acc := range all {
		if acc.Status != "active" {
			continue
		}
		matched := false
		for _, p := range acc.Permissions {
			if _, ok := candSet[p]; ok {
				matched = true
				break
			}
		}
		if matched {
			users = append(users, domain.UserPermissionInfo{
				UserID:      uid,
				Permissions: acc.Permissions,
			})
		}
	}
	return users, nil
}

func matchUsersWithPermissions(all map[string]domain.UserAccess, candSet map[string]struct{}) []domain.UserPermissionInfo {
	var matched []domain.UserPermissionInfo
	for uid, acc := range all {
		if acc.Status != "active" || !hasAnyPermission(acc.Permissions, candSet) {
			continue
		}
		matched = append(matched, domain.UserPermissionInfo{
			UserID:      uid,
			Permissions: acc.Permissions,
		})
	}
	return matched
}

func hasAnyPermission(perms []string, candSet map[string]struct{}) bool {
	for _, p := range perms {
		if _, match := candSet[p]; match {
			return true
		}
	}
	return false
}

func (r *LiveAccessRepository) collectCachedUsersByPermissions(
	threadIDs []string,
	candSet map[string]struct{},
	out map[string][]domain.UserPermissionInfo,
) []string {
	missing := make([]string, 0, len(threadIDs))
	for _, tid := range threadIDs {
		all, ok := r.mirror.GetCleanAccess(tid)
		if !ok {
			missing = append(missing, tid)
			continue
		}
		if matched := matchUsersWithPermissions(all, candSet); len(matched) > 0 {
			out[tid] = append(out[tid], matched...)
		}
	}
	return missing
}

func (r *LiveAccessRepository) GetUsersByPermissionsBatch(
	ctx context.Context,
	threadIDs []string,
	requiredPermissions []string,
) (map[string][]domain.UserPermissionInfo, error) {
	out := make(map[string][]domain.UserPermissionInfo, len(threadIDs))
	if len(threadIDs) == 0 || len(requiredPermissions) == 0 {
		return out, nil
	}
	candidates := expandPermissionWildcards(requiredPermissions)
	if len(candidates) == 0 {
		return out, nil
	}
	candSet := make(map[string]struct{}, len(candidates))
	for _, c := range candidates {
		candSet[c] = struct{}{}
	}

	missing := r.collectCachedUsersByPermissions(threadIDs, candSet, out)
	if len(missing) == 0 {
		return out, nil
	}

	rows, err := r.pool.Query(ctx, `
		SELECT thread_id, user_id, permissions
		FROM thread_access
		WHERE thread_id = ANY($1)
		  AND status = 'active'
		  AND permissions && $2
	`, missing, candidates)
	if err != nil {
		return nil, fmt.Errorf("batch query users by permissions: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var tid string
		var u domain.UserPermissionInfo
		if err := rows.Scan(&tid, &u.UserID, &u.Permissions); err != nil {
			return nil, fmt.Errorf("scan batch user permissions: %w", err)
		}
		out[tid] = append(out[tid], u)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate batch user permissions: %w", err)
	}
	return out, nil
}

func (r *LiveAccessRepository) CheckUserReadPermission(ctx context.Context, threadID, userID string) (*domain.PermissionCheckResult, error) {
	all, err := r.loadOrGetAccessMap(ctx, threadID)
	if err != nil {
		return &domain.PermissionCheckResult{HasAccess: false}, nil
	}
	acc, exists := all[userID]
	if !exists {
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
