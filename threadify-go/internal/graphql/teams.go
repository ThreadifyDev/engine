package graphql

import (
	"context"
	"errors"
	"fmt"
	"strings"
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
	if r.contractRepo != nil {
		return r.contractRepo.Pool()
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

func attachTeamRefs[T any](ctx context.Context, pool *pgxpool.Pool, companyID string, items []*T, teamSlot func(*T) **generated.TeamRef) {
	if pool == nil || len(items) == 0 {
		return
	}
	seen := make(map[string]struct{}, len(items))
	ids := make([]string, 0, len(items))
	for _, it := range items {
		if it == nil {
			continue
		}
		slot := teamSlot(it)
		if slot == nil || *slot == nil || (*slot).ID == "" {
			continue
		}
		if _, ok := seen[(*slot).ID]; !ok {
			seen[(*slot).ID] = struct{}{}
			ids = append(ids, (*slot).ID)
		}
	}
	if len(ids) == 0 {
		return
	}
	refs, err := teams.GetByIDs(ctx, pool, companyID, ids)
	if err != nil {
		return
	}
	for _, it := range items {
		if it == nil {
			continue
		}
		slot := teamSlot(it)
		if slot != nil && *slot != nil {
			if ref, ok := refs[(*slot).ID]; ok {
				*slot = toGraphTeamRef(ref)
			}
		}
	}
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
	return out, nil
}

func (r *queryResolver) getTeam(ctx context.Context, id *string, slug *string) (*generated.Team, error) {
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
	lookup := ""
	if id != nil && strings.TrimSpace(*id) != "" {
		lookup = strings.TrimSpace(*id)
	} else if slug != nil && strings.TrimSpace(*slug) != "" {
		lookup = strings.TrimSpace(*slug)
	}
	if lookup == "" {
		return nil, gqlerror.Errorf("id or slug is required")
	}
	pool := r.dbPool()
	if pool == nil {
		return nil, nil
	}
	t, err := teams.Get(ctx, pool, authCtx.CompanyID, lookup, sharedauth.CallerSeesAllTeams(ctx))
	if errors.Is(err, teams.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, gqlerror.Errorf("Failed to fetch team")
	}
	return toGraphTeam(*t), nil
}

func (r *teamResolver) teamMembers(ctx context.Context, obj *generated.Team) ([]*generated.TeamMember, error) {
	authCtx, err := getUserInfoFromContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := r.requirePermission(ctx, "member.view"); err != nil {
		return nil, err
	}
	if obj == nil || !canInspectTeam(ctx, obj.ID) {
		return []*generated.TeamMember{}, nil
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
		 ORDER BY lower(u.email) ASC`, authCtx.CompanyID, obj.ID)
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
	authCtx, err := getUserInfoFromContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := r.requirePermission(ctx, "serviceaccount.read"); err != nil {
		return nil, err
	}
	if obj == nil || !canInspectTeam(ctx, obj.ID) {
		return []*generated.TeamServiceAccount{}, nil
	}
	pool := r.dbPool()
	if pool == nil {
		return []*generated.TeamServiceAccount{}, nil
	}
	rows, err := pool.Query(ctx, `
		SELECT id, name, COALESCE(description, ''), is_active
		  FROM service_accounts
		 WHERE company_id = $1 AND team_id = $2
		 ORDER BY lower(name) ASC`, authCtx.CompanyID, obj.ID)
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
	authCtx, err := getUserInfoFromContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := r.requirePermission(ctx, rulebookReadPermission); err != nil {
		return nil, err
	}
	if obj == nil || !canInspectTeam(ctx, obj.ID) {
		return []*generated.Rulebook{}, nil
	}
	pool := r.dbPool()
	if pool == nil {
		return []*generated.Rulebook{}, nil
	}
	rows, err := pool.Query(ctx, `
		SELECT id::text, name, COALESCE(description, ''), latest_version, live_version, company_id, team_id, created_at, updated_at
		  FROM contracts
		 WHERE company_id = $1 AND team_id = $2 AND is_deleted = false
		 ORDER BY lower(name) ASC`, authCtx.CompanyID, obj.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ref := &generated.TeamRef{ID: obj.ID, Name: obj.Name, Slug: obj.Slug, IsDefault: obj.IsDefault, Deleted: obj.Deleted}
	out := make([]*generated.Rulebook, 0)
	for rows.Next() {
		var c domain.Contract
		if err := rows.Scan(&c.ID, &c.Name, &c.Description, &c.LatestVersion, &c.LiveVersion, &c.CompanyID, &c.TeamID, &c.CreatedAt, &c.UpdatedAt); err != nil {
			return nil, err
		}
		rb := toGraphRulebook(&c, authCtx.CompanyID)
		rb.Team = ref
		out = append(out, rb)
	}
	return out, rows.Err()
}

func (r *teamResolver) teamProfileTypes(ctx context.Context, obj *generated.Team) ([]*generated.EntityProfileType, error) {
	authCtx, err := getUserInfoFromContext(ctx)
	if err != nil {
		return nil, err
	}
	if err := r.requirePermission(ctx, "entity_profile_type.read"); err != nil {
		return nil, err
	}
	if obj == nil || !canInspectTeam(ctx, obj.ID) {
		return []*generated.EntityProfileType{}, nil
	}
	pool := r.dbPool()
	if pool == nil {
		return []*generated.EntityProfileType{}, nil
	}
	rows, err := pool.Query(ctx, `
		SELECT id, company_id, name, type, COALESCE(description, ''), created_at, updated_at
		  FROM entity_profile_type
		 WHERE company_id = $1 AND team_id = $2 AND archived_at IS NULL
		 ORDER BY lower(name) ASC`, authCtx.CompanyID, obj.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ref := &generated.TeamRef{ID: obj.ID, Name: obj.Name, Slug: obj.Slug, IsDefault: obj.IsDefault, Deleted: obj.Deleted}
	out := make([]*generated.EntityProfileType, 0)
	for rows.Next() {
		var id, companyID, name, desc string
		var refKeys []string
		var createdAt, updatedAt time.Time
		if err := rows.Scan(&id, &companyID, &name, &refKeys, &desc, &createdAt, &updatedAt); err != nil {
			return nil, err
		}
		d := desc
		out = append(out, &generated.EntityProfileType{
			ID:          id,
			CompanyID:   companyID,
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
	if obj == nil || obj.ID == "" || obj.Status != domain.ThreadStatusActive {
		return false, nil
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

// callerIsPerson reports whether the caller is a person rather than a service
// account, using the same signals as the invite REST handler.
func callerIsPerson(ctx context.Context, pool *pgxpool.Pool) bool {
	if claims, ok := ctx.Value(sharedauth.CtxClaims).(*sharedauth.TokenClaims); ok && claims != nil {
		switch claims.PrincipalType {
		case "user":
			return true
		case "service_account":
			return false
		}
	}
	if session, _ := ctx.Value(sharedauth.CtxSessionAuth).(bool); session {
		return true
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
