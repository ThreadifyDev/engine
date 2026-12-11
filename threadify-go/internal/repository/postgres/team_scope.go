package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	sharedauth "threadify-go/shared/auth"
	"threadify-go/shared/teams"

	"github.com/threadify/engine/internal/domain"
)

type teamScopeCtxKey string

const (
	ctxTeamFilterKey teamScopeCtxKey = "teamFilterID"
	ctxTeamScopeKey  teamScopeCtxKey = "teamScopeOverride"
)

// TeamScope describes which teams a read or bulk-delete query may access.
// When All is true, no visibility team predicate is added (admin without team filter, or internal call).
// RequiredTeamIDs, when non-empty, adds a second thread_teams membership predicate that threads
// must ALSO satisfy (for example, when a non-admin in Team A filters threads by Team B, only
// threads shared between Team A and Team B are returned).
type TeamScope struct {
	All             bool
	TeamIDs         []string
	RequiredTeamIDs []string
}

// WithTeamFilter narrows an admin query to one specific team ID (active or deleted).
// Non-admins always remain scoped to their own team from auth context.
func WithTeamFilter(ctx context.Context, teamID string) context.Context {
	return context.WithValue(ctx, ctxTeamFilterKey, teamID)
}

// WithTeamScope overrides the computed TeamScope in ctx (useful when a caller
// has already resolved exact visibility, e.g. empty results for an invalid filter).
func WithTeamScope(ctx context.Context, scope TeamScope) context.Context {
	return context.WithValue(ctx, ctxTeamScopeKey, scope)
}

// ApplyTeamFilter resolves an optional team filter argument (ID or slug) into
// the context's TeamScope. Admins may filter to any team (including deleted);
// non-admins may only match their own active team and otherwise get an empty scope.
func ApplyTeamFilter(ctx context.Context, pool *pgxpool.Pool, companyID string, teamArg *string) (context.Context, error) {
	if teamArg == nil {
		return ctx, nil
	}
	lookup := strings.TrimSpace(*teamArg)
	if lookup == "" {
		return ctx, nil
	}
	empty := TeamScope{All: false, TeamIDs: []string{}}
	if sharedauth.CallerSeesAllTeams(ctx) {
		if pool == nil {
			return WithTeamFilter(ctx, lookup), nil
		}
		t, err := teams.Get(ctx, pool, companyID, lookup, true)
		if errors.Is(err, teams.ErrNotFound) {
			return WithTeamScope(ctx, empty), nil
		}
		if err != nil {
			return ctx, err
		}
		return WithTeamFilter(ctx, t.ID), nil
	}
	callerTeam := sharedauth.CallerTeamID(ctx)
	if callerTeam == "" {
		return WithTeamScope(ctx, empty), nil
	}
	if pool == nil {
		if lookup == callerTeam {
			return ctx, nil
		}
		return WithTeamScope(ctx, empty), nil
	}
	t, err := teams.Get(ctx, pool, companyID, lookup, false)
	if errors.Is(err, teams.ErrNotFound) {
		return WithTeamScope(ctx, empty), nil
	}
	if err != nil {
		return ctx, err
	}
	if t.ID == callerTeam {
		return ctx, nil
	}
	return WithTeamScope(ctx, empty), nil
}

// ApplyThreadTeamFilter resolves an optional thread team filter argument (ID, slug, or name)
// into the context's TeamScope.
//   - Admins may filter to any team (active or deleted).
//   - Non-admins remain visibility-scoped to their own team (including threads their team was
//     invited to); filtering by another team intersects their own team with the requested team
//     so they only see threads where both teams participate.
func ApplyThreadTeamFilter(ctx context.Context, pool *pgxpool.Pool, companyID string, teamArg *string) (context.Context, error) {
	if teamArg == nil {
		return ctx, nil
	}
	lookup := strings.TrimSpace(*teamArg)
	if lookup == "" {
		return ctx, nil
	}
	empty := TeamScope{All: false, TeamIDs: []string{}}
	if sharedauth.CallerSeesAllTeams(ctx) {
		if pool == nil {
			return WithTeamFilter(ctx, lookup), nil
		}
		t, err := teams.Lookup(ctx, pool, companyID, lookup, true)
		if errors.Is(err, teams.ErrNotFound) {
			return WithTeamScope(ctx, empty), nil
		}
		if err != nil {
			return ctx, err
		}
		return WithTeamFilter(ctx, t.ID), nil
	}
	callerTeam := sharedauth.CallerTeamID(ctx)
	if callerTeam == "" {
		return WithTeamScope(ctx, empty), nil
	}
	if pool == nil {
		if lookup == callerTeam {
			return ctx, nil
		}
		return WithTeamScope(ctx, TeamScope{
			All:             false,
			TeamIDs:         []string{callerTeam},
			RequiredTeamIDs: []string{lookup},
		}), nil
	}
	t, err := teams.Lookup(ctx, pool, companyID, lookup, true)
	if errors.Is(err, teams.ErrNotFound) {
		return WithTeamScope(ctx, empty), nil
	}
	if err != nil {
		return ctx, err
	}
	if t.ID == callerTeam {
		return ctx, nil
	}
	return WithTeamScope(ctx, TeamScope{
		All:             false,
		TeamIDs:         []string{callerTeam},
		RequiredTeamIDs: []string{t.ID},
	}), nil
}

// TeamScopeFromContext derives the caller's TeamScope from auth context values.
func TeamScopeFromContext(ctx context.Context) TeamScope {
	if ctx == nil {
		return TeamScope{All: true}
	}
	if override, ok := ctx.Value(ctxTeamScopeKey).(TeamScope); ok {
		return override
	}
	teamID, restricted := sharedauth.CallerTeamScope(ctx)
	filter, _ := ctx.Value(ctxTeamFilterKey).(string)
	filter = strings.TrimSpace(filter)
	if !restricted {
		if filter != "" {
			return TeamScope{All: false, TeamIDs: []string{filter}}
		}
		return TeamScope{All: true}
	}
	if teamID == "" {
		return TeamScope{All: false, TeamIDs: []string{}}
	}
	if filter != "" && filter != teamID {
		return TeamScope{All: false, TeamIDs: []string{}}
	}
	return TeamScope{All: false, TeamIDs: []string{teamID}}
}

// ThreadClause returns an inline EXISTS semi-join predicate for threads aliased as
// `alias` (e.g. "t") using placeholder `$argIdx`, along with the arg to bind.
// Inline EXISTS lets PostgreSQL plan an index-only semi-join on
// idx_thread_teams_team_thread instead of invoking a per-row SQL function.
func (s TeamScope) ThreadClause(alias string, argIdx int) (string, any, bool) {
	if s.All {
		return "", nil, false
	}
	return fmt.Sprintf("EXISTS (SELECT 1 FROM thread_teams _tt WHERE _tt.thread_id = %s.id AND _tt.team_id = ANY($%d))", alias, argIdx), s.TeamIDs, true
}

// ThreadClauses returns one or more inline EXISTS semi-join predicates for threads
// aliased as `alias` (e.g. "t") starting at placeholder `$argIdx`, along with the
// arguments to bind. It enforces both caller visibility (TeamIDs) and any additional
// cross-team filter (RequiredTeamIDs).
func (s TeamScope) ThreadClauses(alias string, argIdx int) (string, []any, bool) {
	var parts []string
	var args []any
	if !s.All {
		parts = append(parts, fmt.Sprintf("EXISTS (SELECT 1 FROM thread_teams _tt WHERE _tt.thread_id = %s.id AND _tt.team_id = ANY($%d))", alias, argIdx))
		args = append(args, s.TeamIDs)
		argIdx++
	}
	if len(s.RequiredTeamIDs) > 0 {
		parts = append(parts, fmt.Sprintf("EXISTS (SELECT 1 FROM thread_teams _ttf WHERE _ttf.thread_id = %s.id AND _ttf.team_id = ANY($%d))", alias, argIdx))
		args = append(args, s.RequiredTeamIDs)
	}
	if len(parts) == 0 {
		return "", nil, false
	}
	return strings.Join(parts, " AND "), args, true
}

// RulebookClause returns a SQL predicate for rulebooks aliased as `alias` (e.g. "c")
// using placeholder `$argIdx`, along with the arg to bind.
func (s TeamScope) RulebookClause(alias string, argIdx int) (string, any, bool) {
	if s.All {
		return "", nil, false
	}
	if alias == "" {
		return fmt.Sprintf("team_id = ANY($%d)", argIdx), s.TeamIDs, true
	}
	return fmt.Sprintf("%s.team_id = ANY($%d)", alias, argIdx), s.TeamIDs, true
}

// RulebookReadClause returns a SQL predicate for rulebook reads on rulebooks aliased
// as `alias` (e.g. "c") using placeholder `$argIdx`, along with the arg to bind.
// Matches rulebooks owned by the scope's teams, shared engine-wide, or explicitly
// shared with one of the scope's teams via rulebook_shares. An empty restricted scope
// fails closed and matches nothing.
// RulebookClause must remain unchanged for jobs and entity profile types.
func (s TeamScope) RulebookReadClause(alias string, argIdx int) (string, any, bool) {
	if s.All {
		return "", nil, false
	}
	teamIDs := s.TeamIDs
	if teamIDs == nil {
		teamIDs = []string{}
	}
	if alias == "" {
		return fmt.Sprintf(
			"(cardinality($%d::text[]) > 0 AND (team_id = ANY($%d) OR sharing = 'engine' OR (sharing = 'teams' AND EXISTS (SELECT 1 FROM rulebook_shares _cs WHERE _cs.rulebook_id = id AND _cs.team_id = ANY($%d)))))",
			argIdx, argIdx, argIdx,
		), teamIDs, true
	}
	return fmt.Sprintf(
		"(cardinality($%d::text[]) > 0 AND (%s.team_id = ANY($%d) OR %s.sharing = 'engine' OR (%s.sharing = 'teams' AND EXISTS (SELECT 1 FROM rulebook_shares _cs WHERE _cs.rulebook_id = %s.id AND _cs.team_id = ANY($%d)))))",
		argIdx, alias, argIdx, alias, alias, alias, argIdx,
	), teamIDs, true
}

// AllowsRulebookRead reports whether rulebook c is readable under this TeamScope:
// admin/unrestricted, owned by one of the scope's teams, shared engine-wide, or
// explicitly shared with one of the scope's teams.
func (s TeamScope) AllowsRulebookRead(c *domain.StoredRulebook) bool {
	if c == nil {
		return false
	}
	if s.All {
		return true
	}
	if len(s.TeamIDs) == 0 {
		return false
	}
	for _, id := range s.TeamIDs {
		if c.AllowsTeamImport(id) {
			return true
		}
	}
	return false
}

// ThreadVisible checks whether threadID is visible to this TeamScope in a single SQL query.
func (s TeamScope) ThreadVisible(ctx context.Context, pool *pgxpool.Pool, threadID string) (bool, error) {
	if !s.All && len(s.RequiredTeamIDs) > 0 {
		if len(s.TeamIDs) == 0 || pool == nil {
			return false, nil
		}
		var ok bool
		err := pool.QueryRow(ctx,
			`SELECT threadify_thread_in_teams($1, $2) AND threadify_thread_in_teams($1, $3)`,
			threadID, s.TeamIDs, s.RequiredTeamIDs,
		).Scan(&ok)
		return err == nil && ok, err
	}
	if !s.All {
		if len(s.TeamIDs) == 0 || pool == nil {
			return false, nil
		}
		var ok bool
		err := pool.QueryRow(ctx, `SELECT threadify_thread_in_teams($1, $2)`, threadID, s.TeamIDs).Scan(&ok)
		return err == nil && ok, err
	}
	if len(s.RequiredTeamIDs) > 0 {
		if pool == nil {
			return false, nil
		}
		var ok bool
		err := pool.QueryRow(ctx, `SELECT threadify_thread_in_teams($1, $2)`, threadID, s.RequiredTeamIDs).Scan(&ok)
		return err == nil && ok, err
	}
	return true, nil
}

// AllowsTeam reports whether a resource owned by resourceTeamID is visible/writable under this scope.
func (s TeamScope) AllowsTeam(resourceTeamID string) bool {
	if s.All {
		return true
	}
	for _, id := range s.TeamIDs {
		if id == resourceTeamID {
			return true
		}
	}
	return false
}
