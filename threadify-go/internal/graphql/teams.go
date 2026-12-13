package graphql

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/vektah/gqlparser/v2/gqlerror"

	sharedauth "threadify-go/shared/auth"
	"threadify-go/shared/teams"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/graphql/generated"
	"github.com/threadify/engine/internal/repository/postgres"
)

func (r *Resolver) dbPool() *pgxpool.Pool {
	if r.rulebookRepo != nil {
		return r.rulebookRepo.Pool()
	}
	if r.threadRepo != nil {
		if pg := r.threadRepo.GetPostgresRepo(); pg != nil {
			return pg.GetPool()
		}
	}
	return nil
}

func toGraphTeamRef(ref teams.TeamRef) *generated.TeamRef {
	return &generated.TeamRef{
		ID:        ref.ID,
		Name:      ref.Name,
		Slug:      ref.Slug,
		IsDefault: ref.IsDefault,
		Deleted:   ref.Deleted,
	}
}

func toGraphTeam(t teams.Team) *generated.Team {
	var desc *string
	if t.Description != "" {
		d := t.Description
		desc = &d
	}
	var deletedAt *string
	if t.DeletedAt != nil {
		s := t.DeletedAt.UTC().Format(time.RFC3339)
		deletedAt = &s
	}
	return &generated.Team{
		ID:          t.ID,
		Name:        t.Name,
		Slug:        t.Slug,
		Description: desc,
		IsDefault:   t.IsDefault,
		Deleted:     t.DeletedAt != nil,
		DeletedAt:   deletedAt,
	}
}

func collectUnresolvedTeamRefIDs[T any](items []*T, teamSlot func(*T) **generated.TeamRef) []string {
	seen := make(map[string]struct{}, len(items))
	ids := make([]string, 0, len(items))
	for _, it := range items {
		if it == nil {
			continue
		}
		slot := teamSlot(it)
		if slot == nil || *slot == nil || (*slot).ID == "" || (*slot).Name != "" {
			continue
		}
		if _, ok := seen[(*slot).ID]; !ok {
			seen[(*slot).ID] = struct{}{}
			ids = append(ids, (*slot).ID)
		}
	}
	return ids
}

func applyResolvedTeamRefs[T any](items []*T, refs map[string]teams.TeamRef, teamSlot func(*T) **generated.TeamRef) {
	for _, it := range items {
		if it == nil {
			continue
		}
		slot := teamSlot(it)
		if slot == nil || *slot == nil {
			continue
		}
		if ref, ok := refs[(*slot).ID]; ok {
			*slot = toGraphTeamRef(ref)
		}
	}
}

func attachTeamRefs[T any](ctx context.Context, pool *pgxpool.Pool, companyID string, items []*T, teamSlot func(*T) **generated.TeamRef) {
	if pool == nil || len(items) == 0 {
		return
	}
	ids := collectUnresolvedTeamRefIDs(items, teamSlot)
	if len(ids) == 0 {
		return
	}
	refs, err := teams.GetByIDs(ctx, pool, companyID, ids)
	if err != nil {
		return
	}
	applyResolvedTeamRefs(items, refs, teamSlot)
}

func (r *Resolver) attachRulebookTeams(ctx context.Context, companyID string, items ...*generated.Rulebook) {
	attachTeamRefs(ctx, r.dbPool(), companyID, items, func(it *generated.Rulebook) **generated.TeamRef { return &it.Team })
}

func (r *Resolver) attachProfileTypeTeams(ctx context.Context, companyID string, items ...*generated.EntityProfileType) {
	attachTeamRefs(ctx, r.dbPool(), companyID, items, func(it *generated.EntityProfileType) **generated.TeamRef { return &it.Team })
}

func canInspectTeam(ctx context.Context, teamID string) bool {
	if sharedauth.CallerSeesAllTeams(ctx) {
		return true
	}
	ct := sharedauth.CallerTeamID(ctx)
	return ct != "" && ct == teamID
}

func rejectOAuthTeamQuery(ctx context.Context) error {
	if granted, _ := ctx.Value(sharedauth.CtxOAuthAccess).(bool); granted {
		return &gqlerror.Error{
			Message: "OAuth scope does not permit reading teams",
			Extensions: map[string]any{
				"status": 403,
				"code":   "FORBIDDEN",
			},
		}
	}
	return nil
}

// applyTeamFilter resolves an optional GraphQL team filter argument (ID or slug)
// into the context's TeamScope. Admins may filter to any team (including deleted);
// non-admins may only match their own active team and otherwise get an empty scope.
func (r *Resolver) applyTeamFilter(ctx context.Context, companyID string, teamArg *string) (context.Context, error) {
	return postgres.ApplyTeamFilter(ctx, r.dbPool(), companyID, teamArg)
}

// applyThreadTeamFilter resolves an optional GraphQL team filter argument (ID, slug, or name)
// for thread queries. Admins may filter to any team; non-admins remain scoped to their own
// team and intersect with the requested team so only shared/invited threads are returned.
func (r *Resolver) applyThreadTeamFilter(ctx context.Context, companyID string, teamArg *string) (context.Context, error) {
	return postgres.ApplyThreadTeamFilter(ctx, r.dbPool(), companyID, teamArg)
}

func (r *queryResolver) listTeams(ctx context.Context, includeDeleted *bool) ([]*generated.Team, error) {
	authCtx, err := getUserInfoFromContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("authentication required: %w", err)
	}
	if err := rejectOAuthTeamQuery(ctx); err != nil {
		return nil, err
	}
	if err := r.requirePermission(ctx, "team.read"); err != nil {
		return nil, err
	}
	pool := r.dbPool()
	if pool == nil {
		return []*generated.Team{}, nil
	}
	inc := includeDeleted != nil && *includeDeleted && sharedauth.CallerSeesAllTeams(ctx)
	list, err := teams.List(ctx, pool, authCtx.CompanyID, inc)
	if err != nil {
		return nil, gqlerror.Errorf("Failed to list teams")
	}
	out := make([]*generated.Team, 0, len(list))
	for _, t := range list {
		out = append(out, toGraphTeam(t))
	}
	r.preloadTeamChildren(ctx, pool, authCtx.CompanyID, out)
	return out, nil
}

func (r *queryResolver) authorizeTeamRead(ctx context.Context) (string, error) {
	authCtx, err := getUserInfoFromContext(ctx)
	if err != nil {
		return "", fmt.Errorf("authentication required: %w", err)
	}
	if err := rejectOAuthTeamQuery(ctx); err != nil {
		return "", err
	}
	if err := r.requirePermission(ctx, "team.read"); err != nil {
		return "", err
	}
	return authCtx.CompanyID, nil
}

func resolveTeamLookupKey(id, slug *string) string {
	if s := optionalString(id); s != "" {
		return s
	}
	return optionalString(slug)
}

func (r *queryResolver) getTeam(ctx context.Context, id *string, slug *string) (*generated.Team, error) {
	companyID, err := r.authorizeTeamRead(ctx)
	if err != nil {
		return nil, err
	}
	lookup := resolveTeamLookupKey(id, slug)
	if lookup == "" {
		return nil, gqlerror.Errorf("id or slug is required")
	}
	pool := r.dbPool()
	if pool == nil {
		return nil, nil
	}
	t, err := teams.Get(ctx, pool, companyID, lookup, sharedauth.CallerSeesAllTeams(ctx))
	if errors.Is(err, teams.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, gqlerror.Errorf("Failed to fetch team")
	}
	gt := toGraphTeam(*t)
	r.preloadTeamChildren(ctx, pool, companyID, []*generated.Team{gt})
	return gt, nil
}

type teamChildrenSelection struct {
	members         bool
	serviceAccounts bool
	rulebooks       bool
	profileTypes    bool
}

func (s teamChildrenSelection) any() bool {
	return s.members || s.serviceAccounts || s.rulebooks || s.profileTypes
}

func (r *Resolver) selectedTeamChildren(ctx context.Context) teamChildrenSelection {
	sels := ExtractFieldSelections(ctx)
	return teamChildrenSelection{
		members:         sels.Has("members") && r.requirePermission(ctx, "member.view") == nil,
		serviceAccounts: sels.Has("serviceAccounts") && r.requirePermission(ctx, "serviceaccount.read") == nil,
		rulebooks:       sels.Has("rulebooks") && r.requirePermission(ctx, rulebookReadPermission) == nil,
		profileTypes:    sels.Has("profileTypes") && r.requirePermission(ctx, "entity_profile_type.read") == nil,
	}
}

func collectInspectableTeams(ctx context.Context, teamItems []*generated.Team) ([]string, map[string]*generated.TeamRef) {
	inspectableIDs := make([]string, 0, len(teamItems))
	teamRefs := make(map[string]*generated.TeamRef, len(teamItems))
	for _, tm := range teamItems {
		if tm == nil || tm.ID == "" || !canInspectTeam(ctx, tm.ID) {
			continue
		}
		inspectableIDs = append(inspectableIDs, tm.ID)
		teamRefs[tm.ID] = &generated.TeamRef{
			ID:        tm.ID,
			Name:      tm.Name,
			Slug:      tm.Slug,
			IsDefault: tm.IsDefault,
			Deleted:   tm.Deleted,
		}
	}
	return inspectableIDs, teamRefs
}

func queryTeamChildrenRaw(ctx context.Context, pool *pgxpool.Pool, companyID string, inspectableIDs []string, sel teamChildrenSelection) (membersRaw, saRaw, rbRaw, ptRaw []byte, err error) {
	err = pool.QueryRow(ctx, `
			SELECT
				CASE WHEN $3::boolean THEN COALESCE((
					SELECT jsonb_agg(jsonb_build_object(
						'team_id', sub.team_id,
						'id', sub.id,
						'email', sub.email,
						'full_name', sub.full_name,
						'status', sub.status,
						'roles', sub.roles
					) ORDER BY sub.team_id, lower(sub.email) ASC)
					FROM (
						SELECT u.team_id, u.id, u.email, COALESCE(u.full_name, '') AS full_name,
						       COALESCE(u.status, 'active') AS status,
						       COALESCE(ARRAY_AGG(ur.role_name ORDER BY ur.role_name) FILTER (WHERE ur.role_name IS NOT NULL), '{}') AS roles
						  FROM users u
						  LEFT JOIN user_roles ur ON ur.principal_id = u.id AND ur.principal_type = 'user'
						 WHERE u.company_id = $1 AND u.team_id = ANY($2::text[])
						 GROUP BY u.team_id, u.id, u.email, u.full_name, u.status
					) sub
				), '[]'::jsonb) ELSE '[]'::jsonb END AS members_json,
				CASE WHEN $4::boolean THEN COALESCE((
					SELECT jsonb_agg(jsonb_build_object(
						'team_id', sa.team_id,
						'id', sa.id,
						'name', sa.name,
						'description', COALESCE(sa.description, ''),
						'is_active', sa.is_active
					) ORDER BY sa.team_id, lower(sa.name) ASC)
					FROM service_accounts sa
					WHERE sa.company_id = $1 AND sa.team_id = ANY($2::text[])
				), '[]'::jsonb) ELSE '[]'::jsonb END AS sas_json,
				CASE WHEN $5::boolean THEN COALESCE((
					SELECT jsonb_agg(jsonb_build_object(
						'id', c.id::text,
						'name', c.name,
						'description', COALESCE(c.description, ''),
						'latest_version', c.latest_version,
						'live_version', c.live_version,
						'company_id', c.company_id,
						'team_id', c.team_id,
						'created_at', (c.created_at AT TIME ZONE 'UTC'),
						'updated_at', (c.updated_at AT TIME ZONE 'UTC')
					) ORDER BY c.team_id, lower(c.name) ASC)
					FROM rulebooks c
					WHERE c.company_id = $1 AND c.team_id = ANY($2::text[]) AND c.is_deleted = false
				), '[]'::jsonb) ELSE '[]'::jsonb END AS rbs_json,
				CASE WHEN $6::boolean THEN COALESCE((
					SELECT jsonb_agg(jsonb_build_object(
						'team_id', ept.team_id,
						'id', ept.id,
						'company_id', ept.company_id,
						'name', ept.name,
						'type', ept.type,
						'description', COALESCE(ept.description, ''),
						'created_at', (ept.created_at AT TIME ZONE 'UTC'),
						'updated_at', (ept.updated_at AT TIME ZONE 'UTC')
					) ORDER BY ept.team_id, lower(ept.name) ASC)
					FROM entity_profile_type ept
					WHERE ept.company_id = $1 AND ept.team_id = ANY($2::text[]) AND ept.archived_at IS NULL
				), '[]'::jsonb) ELSE '[]'::jsonb END AS pts_json`,
		companyID, inspectableIDs, sel.members, sel.serviceAccounts, sel.rulebooks, sel.profileTypes,
	).Scan(&membersRaw, &saRaw, &rbRaw, &ptRaw)
	return membersRaw, saRaw, rbRaw, ptRaw, err
}

func decodePreloadedTeamMembers(raw []byte, out map[string][]*generated.TeamMember) {
	if len(raw) == 0 {
		return
	}
	var rows []struct {
		TeamID   string   `json:"team_id"`
		ID       string   `json:"id"`
		Email    string   `json:"email"`
		FullName string   `json:"full_name"`
		Status   string   `json:"status"`
		Roles    []string `json:"roles"`
	}
	if json.Unmarshal(raw, &rows) != nil {
		return
	}
	for _, m := range rows {
		roles := m.Roles
		if roles == nil {
			roles = []string{}
		}
		out[m.TeamID] = append(out[m.TeamID], &generated.TeamMember{
			ID:       m.ID,
			Email:    m.Email,
			FullName: strPtr(m.FullName),
			Status:   m.Status,
			Roles:    roles,
		})
	}
}

func decodePreloadedTeamServiceAccounts(raw []byte, out map[string][]*generated.TeamServiceAccount) {
	if len(raw) == 0 {
		return
	}
	var rows []struct {
		TeamID      string `json:"team_id"`
		ID          string `json:"id"`
		Name        string `json:"name"`
		Description string `json:"description"`
		IsActive    bool   `json:"is_active"`
	}
	if json.Unmarshal(raw, &rows) != nil {
		return
	}
	for _, sa := range rows {
		out[sa.TeamID] = append(out[sa.TeamID], &generated.TeamServiceAccount{
			ID:          sa.ID,
			Name:        sa.Name,
			Description: strPtr(sa.Description),
			IsActive:    sa.IsActive,
		})
	}
}

func decodePreloadedTeamRulebooks(ctx context.Context, companyID string, raw []byte, teamRefs map[string]*generated.TeamRef, out map[string][]*generated.Rulebook) {
	if len(raw) == 0 {
		return
	}
	var rows []struct {
		ID            string    `json:"id"`
		Name          string    `json:"name"`
		Description   string    `json:"description"`
		LatestVersion int       `json:"latest_version"`
		LiveVersion   *int      `json:"live_version"`
		CompanyID     string    `json:"company_id"`
		TeamID        string    `json:"team_id"`
		CreatedAt     time.Time `json:"created_at"`
		UpdatedAt     time.Time `json:"updated_at"`
	}
	if json.Unmarshal(raw, &rows) != nil {
		return
	}
	scope := postgres.TeamScopeFromContext(ctx)
	for _, row := range rows {
		c := domain.StoredRulebook{
			ID:            row.ID,
			Name:          row.Name,
			Description:   row.Description,
			LatestVersion: row.LatestVersion,
			LiveVersion:   row.LiveVersion,
			CompanyID:     row.CompanyID,
			TeamID:        row.TeamID,
			CreatedAt:     row.CreatedAt,
			UpdatedAt:     row.UpdatedAt,
		}
		rb := toGraphRulebook(&c, companyID, scope)
		if ref := teamRefs[row.TeamID]; ref != nil {
			rb.Team = ref
		}
		out[row.TeamID] = append(out[row.TeamID], rb)
	}
}

func decodePreloadedTeamProfileTypes(raw []byte, teamRefs map[string]*generated.TeamRef, out map[string][]*generated.EntityProfileType) {
	if len(raw) == 0 {
		return
	}
	var rows []struct {
		TeamID      string    `json:"team_id"`
		ID          string    `json:"id"`
		CompanyID   string    `json:"company_id"`
		Name        string    `json:"name"`
		Type        []string  `json:"type"`
		Description string    `json:"description"`
		CreatedAt   time.Time `json:"created_at"`
		UpdatedAt   time.Time `json:"updated_at"`
	}
	if json.Unmarshal(raw, &rows) != nil {
		return
	}
	for _, row := range rows {
		d := row.Description
		out[row.TeamID] = append(out[row.TeamID], &generated.EntityProfileType{
			ID:          row.ID,
			CompanyID:   row.CompanyID,
			Name:        row.Name,
			Type:        row.Type,
			Description: &d,
			Team:        teamRefs[row.TeamID],
			CreatedAt:   row.CreatedAt.Format(time.RFC3339),
			UpdatedAt:   row.UpdatedAt.Format(time.RFC3339),
		})
	}
}

type preloadedTeamChildren struct {
	members         map[string][]*generated.TeamMember
	serviceAccounts map[string][]*generated.TeamServiceAccount
	rulebooks       map[string][]*generated.Rulebook
	profileTypes    map[string][]*generated.EntityProfileType
}

func newPreloadedTeamChildren(inspectableIDs []string) preloadedTeamChildren {
	out := preloadedTeamChildren{
		members:         make(map[string][]*generated.TeamMember, len(inspectableIDs)),
		serviceAccounts: make(map[string][]*generated.TeamServiceAccount, len(inspectableIDs)),
		rulebooks:       make(map[string][]*generated.Rulebook, len(inspectableIDs)),
		profileTypes:    make(map[string][]*generated.EntityProfileType, len(inspectableIDs)),
	}
	for _, tid := range inspectableIDs {
		out.members[tid] = []*generated.TeamMember{}
		out.serviceAccounts[tid] = []*generated.TeamServiceAccount{}
		out.rulebooks[tid] = []*generated.Rulebook{}
		out.profileTypes[tid] = []*generated.EntityProfileType{}
	}
	return out
}

func (p *preloadedTeamChildren) decode(ctx context.Context, companyID string, sel teamChildrenSelection, membersRaw, saRaw, rbRaw, ptRaw []byte, teamRefs map[string]*generated.TeamRef) {
	if sel.members {
		decodePreloadedTeamMembers(membersRaw, p.members)
	}
	if sel.serviceAccounts {
		decodePreloadedTeamServiceAccounts(saRaw, p.serviceAccounts)
	}
	if sel.rulebooks {
		decodePreloadedTeamRulebooks(ctx, companyID, rbRaw, teamRefs, p.rulebooks)
	}
	if sel.profileTypes {
		decodePreloadedTeamProfileTypes(ptRaw, teamRefs, p.profileTypes)
	}
}

func (p *preloadedTeamChildren) store(rc *RequestCache, sel teamChildrenSelection) {
	rc.mu.Lock()
	if sel.members {
		rc.teamMembers = p.members
		rc.teamMembersLoaded = true
	}
	if sel.serviceAccounts {
		rc.teamServiceAccts = p.serviceAccounts
		rc.teamServiceAcctsLoaded = true
	}
	if sel.rulebooks {
		rc.teamRulebooks = p.rulebooks
		rc.teamRulebooksLoaded = true
	}
	if sel.profileTypes {
		rc.teamProfileTypes = p.profileTypes
		rc.teamProfileTypesLoaded = true
	}
	rc.mu.Unlock()
}

// preloadTeamChildren batch-loads selected Team child collections (members, serviceAccounts,
// rulebooks, profileTypes) across all visible teams in a single SQL CTE round-trip, eliminating
// 1 + 4N per-team N+1 queries on the Teams page.
func (r *Resolver) preloadTeamChildren(ctx context.Context, pool *pgxpool.Pool, companyID string, teamItems []*generated.Team) {
	rc := requestCacheFromContext(ctx)
	if rc == nil || pool == nil || len(teamItems) == 0 {
		return
	}
	sel := r.selectedTeamChildren(ctx)
	if !sel.any() {
		return
	}

	inspectableIDs, teamRefs := collectInspectableTeams(ctx, teamItems)
	children := newPreloadedTeamChildren(inspectableIDs)
	if len(inspectableIDs) > 0 {
		membersRaw, saRaw, rbRaw, ptRaw, err := queryTeamChildrenRaw(ctx, pool, companyID, inspectableIDs, sel)
		if err != nil {
			return
		}
		children.decode(ctx, companyID, sel, membersRaw, saRaw, rbRaw, ptRaw, teamRefs)
	}
	children.store(rc, sel)
}

func (r *teamResolver) authorizeTeamChild(ctx context.Context, obj *generated.Team, permission string) (string, bool, error) {
	authCtx, err := getUserInfoFromContext(ctx)
	if err != nil {
		return "", false, err
	}
	if err := r.requirePermission(ctx, permission); err != nil {
		return "", false, err
	}
	if obj == nil || !canInspectTeam(ctx, obj.ID) {
		return "", false, nil
	}
	return authCtx.CompanyID, true, nil
}

func lookupCachedTeamChild[T any](ctx context.Context, teamID string, read func(*RequestCache) (bool, map[string][]*T)) ([]*T, bool) {
	rc := requestCacheFromContext(ctx)
	if rc == nil {
		return nil, false
	}
	rc.mu.Lock()
	loaded, byTeam := read(rc)
	var cached []*T
	if loaded {
		cached = byTeam[teamID]
	}
	rc.mu.Unlock()
	if !loaded {
		return nil, false
	}
	if cached == nil {
		return []*T{}, true
	}
	return cached, true
}

func (r *teamResolver) teamMembers(ctx context.Context, obj *generated.Team) ([]*generated.TeamMember, error) {
	companyID, ok, err := r.authorizeTeamChild(ctx, obj, "member.view")
	if err != nil || !ok {
		return []*generated.TeamMember{}, err
	}
	if cached, hit := lookupCachedTeamChild(ctx, obj.ID, func(rc *RequestCache) (bool, map[string][]*generated.TeamMember) {
		return rc.teamMembersLoaded, rc.teamMembers
	}); hit {
		return cached, nil
	}
	pool := r.dbPool()
	if pool == nil {
		return []*generated.TeamMember{}, nil
	}
	rows, err := pool.Query(ctx, `
		SELECT u.id, u.email, COALESCE(u.full_name, ''), COALESCE(u.status, 'active'),
		       COALESCE(ARRAY_AGG(ur.role_name ORDER BY ur.role_name) FILTER (WHERE ur.role_name IS NOT NULL), '{}')
		  FROM users u
		  LEFT JOIN user_roles ur ON ur.principal_id = u.id AND ur.principal_type = 'user'
		 WHERE u.company_id = $1 AND u.team_id = $2
		 GROUP BY u.id, u.email, u.full_name, u.status
		 ORDER BY lower(u.email) ASC`, companyID, obj.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]*generated.TeamMember, 0)
	for rows.Next() {
		var id, email, fullName, status string
		var roles []string
		if err := rows.Scan(&id, &email, &fullName, &status, &roles); err != nil {
			return nil, err
		}
		if roles == nil {
			roles = []string{}
		}
		out = append(out, &generated.TeamMember{
			ID:       id,
			Email:    email,
			FullName: strPtr(fullName),
			Status:   status,
			Roles:    roles,
		})
	}
	return out, rows.Err()
}

func (r *teamResolver) teamServiceAccounts(ctx context.Context, obj *generated.Team) ([]*generated.TeamServiceAccount, error) {
	companyID, ok, err := r.authorizeTeamChild(ctx, obj, "serviceaccount.read")
	if err != nil || !ok {
		return []*generated.TeamServiceAccount{}, err
	}
	if cached, hit := lookupCachedTeamChild(ctx, obj.ID, func(rc *RequestCache) (bool, map[string][]*generated.TeamServiceAccount) {
		return rc.teamServiceAcctsLoaded, rc.teamServiceAccts
	}); hit {
		return cached, nil
	}
	pool := r.dbPool()
	if pool == nil {
		return []*generated.TeamServiceAccount{}, nil
	}
	rows, err := pool.Query(ctx, `
		SELECT id, name, COALESCE(description, ''), is_active
		  FROM service_accounts
		 WHERE company_id = $1 AND team_id = $2
		 ORDER BY lower(name) ASC`, companyID, obj.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]*generated.TeamServiceAccount, 0)
	for rows.Next() {
		var id, name, desc string
		var active bool
		if err := rows.Scan(&id, &name, &desc, &active); err != nil {
			return nil, err
		}
		out = append(out, &generated.TeamServiceAccount{
			ID:          id,
			Name:        name,
			Description: strPtr(desc),
			IsActive:    active,
		})
	}
	return out, rows.Err()
}

func (r *teamResolver) teamRulebooks(ctx context.Context, obj *generated.Team) ([]*generated.Rulebook, error) {
	companyID, ok, err := r.authorizeTeamChild(ctx, obj, rulebookReadPermission)
	if err != nil || !ok {
		return []*generated.Rulebook{}, err
	}
	if cached, hit := lookupCachedTeamChild(ctx, obj.ID, func(rc *RequestCache) (bool, map[string][]*generated.Rulebook) {
		return rc.teamRulebooksLoaded, rc.teamRulebooks
	}); hit {
		return cached, nil
	}
	pool := r.dbPool()
	if pool == nil {
		return []*generated.Rulebook{}, nil
	}
	rows, err := pool.Query(ctx, `
		SELECT id::text, name, COALESCE(description, ''), latest_version, live_version, company_id, team_id, created_at, updated_at
		  FROM rulebooks
		 WHERE company_id = $1 AND team_id = $2 AND is_deleted = false
		 ORDER BY lower(name) ASC`, companyID, obj.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ref := &generated.TeamRef{ID: obj.ID, Name: obj.Name, Slug: obj.Slug, IsDefault: obj.IsDefault, Deleted: obj.Deleted}
	out := make([]*generated.Rulebook, 0)
	for rows.Next() {
		var c domain.StoredRulebook
		if err := rows.Scan(&c.ID, &c.Name, &c.Description, &c.LatestVersion, &c.LiveVersion, &c.CompanyID, &c.TeamID, &c.CreatedAt, &c.UpdatedAt); err != nil {
			return nil, err
		}
		rb := toGraphRulebook(&c, companyID, postgres.TeamScopeFromContext(ctx))
		rb.Team = ref
		out = append(out, rb)
	}
	return out, rows.Err()
}

func (r *teamResolver) teamProfileTypes(ctx context.Context, obj *generated.Team) ([]*generated.EntityProfileType, error) {
	companyID, ok, err := r.authorizeTeamChild(ctx, obj, "entity_profile_type.read")
	if err != nil || !ok {
		return []*generated.EntityProfileType{}, err
	}
	if cached, hit := lookupCachedTeamChild(ctx, obj.ID, func(rc *RequestCache) (bool, map[string][]*generated.EntityProfileType) {
		return rc.teamProfileTypesLoaded, rc.teamProfileTypes
	}); hit {
		return cached, nil
	}
	pool := r.dbPool()
	if pool == nil {
		return []*generated.EntityProfileType{}, nil
	}
	rows, err := pool.Query(ctx, `
		SELECT id, company_id, name, type, COALESCE(description, ''), created_at, updated_at
		  FROM entity_profile_type
		 WHERE company_id = $1 AND team_id = $2 AND archived_at IS NULL
		 ORDER BY lower(name) ASC`, companyID, obj.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ref := &generated.TeamRef{ID: obj.ID, Name: obj.Name, Slug: obj.Slug, IsDefault: obj.IsDefault, Deleted: obj.Deleted}
	out := make([]*generated.EntityProfileType, 0)
	for rows.Next() {
		var id, rowCompanyID, name, desc string
		var refKeys []string
		var createdAt, updatedAt time.Time
		if err := rows.Scan(&id, &rowCompanyID, &name, &refKeys, &desc, &createdAt, &updatedAt); err != nil {
			return nil, err
		}
		d := desc
		out = append(out, &generated.EntityProfileType{
			ID:          id,
			CompanyID:   rowCompanyID,
			Name:        name,
			Type:        refKeys,
			Description: &d,
			Team:        ref,
			CreatedAt:   createdAt.Format(time.RFC3339),
			UpdatedAt:   updatedAt.Format(time.RFC3339),
		})
	}
	return out, rows.Err()
}

// viewerCanInvite mirrors the checks of POST /v1/threads/:id/invites for a
// signed-in person, so the dashboard only offers invites that will succeed.
func (r *threadResolver) viewerCanInvite(ctx context.Context, obj *domain.Thread) (bool, error) {
	if obj == nil || obj.ID == "" || !obj.AcceptsSteps() {
		return false, nil
	}
	if obj.ViewerCanInviteLoaded {
		return obj.ViewerCanInvite, nil
	}
	if err := r.requirePermission(ctx, "thread.write"); err != nil {
		return false, nil
	}
	pool := r.dbPool()
	if !callerIsPerson(ctx, pool) {
		return false, nil
	}
	if sharedauth.CallerSeesAllTeams(ctx) {
		return true, nil
	}
	if pool == nil {
		return false, nil
	}
	return teams.ThreadHasWriteTeam(ctx, pool, obj.ID, sharedauth.CallerTeamID(ctx))
}

func callerPrincipalIsPerson(ctx context.Context) (val, known bool) {
	claims, ok := ctx.Value(sharedauth.CtxClaims).(*sharedauth.TokenClaims)
	if !ok || claims == nil {
		return false, false
	}
	switch claims.PrincipalType {
	case "user":
		return true, true
	case "service_account":
		return false, true
	default:
		return false, false
	}
}

func cachedCallerIsPerson(ctx context.Context) (val, known bool) {
	rc := requestCacheFromContext(ctx)
	if rc == nil {
		return false, false
	}
	rc.mu.Lock()
	val, known = rc.callerIsPersonVal, rc.callerIsPersonKnown
	rc.mu.Unlock()
	return val, known
}

func cacheCallerIsPerson(ctx context.Context, val bool) {
	rc := requestCacheFromContext(ctx)
	if rc == nil {
		return
	}
	rc.mu.Lock()
	rc.callerIsPersonKnown = true
	rc.callerIsPersonVal = val
	rc.mu.Unlock()
}

// callerIsPerson reports whether the caller is a person rather than a service
// account, using the same signals as the invite REST handler, memoized per GraphQL request.
func callerIsPerson(ctx context.Context, pool *pgxpool.Pool) bool {
	if isPerson, known := callerPrincipalIsPerson(ctx); known {
		return isPerson
	}
	if session, _ := ctx.Value(sharedauth.CtxSessionAuth).(bool); session {
		return true
	}
	if val, known := cachedCallerIsPerson(ctx); known {
		return val
	}
	userID, _ := ctx.Value(sharedauth.CtxUserID).(string)
	companyID, _ := ctx.Value(sharedauth.CtxCompanyID).(string)
	if userID == "" || companyID == "" || pool == nil {
		return false
	}
	var exists bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE id = $1 AND company_id = $2)`, userID, companyID).Scan(&exists); err != nil {
		return false
	}
	cacheCallerIsPerson(ctx, exists)
	return exists
}

func (r *threadResolver) threadTeams(ctx context.Context, obj *domain.Thread) ([]*generated.TeamRef, error) {
	if obj == nil || obj.ID == "" {
		return []*generated.TeamRef{}, nil
	}
	var refs []teams.TeamRef
	if obj.Teams != nil {
		refs = obj.Teams
	} else {
		pool := r.dbPool()
		if pool == nil {
			return []*generated.TeamRef{}, nil
		}
		byThread, err := teams.TeamsForThreads(ctx, pool, []string{obj.ID})
		if err != nil {
			return nil, err
		}
		refs = byThread[obj.ID]
	}
	out := make([]*generated.TeamRef, 0, len(refs))
	for _, ref := range refs {
		out = append(out, toGraphTeamRef(ref))
	}
	return out, nil
}
