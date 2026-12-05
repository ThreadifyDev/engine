package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	sharedauth "threadify-go/shared/auth"
	"threadify-go/shared/teams"
)

type teamScopeCtxKey string

const (
	ctxTeamFilterKey teamScopeCtxKey = "teamFilterID"
	ctxTeamScopeKey  teamScopeCtxKey = "teamScopeOverride"
)

// TeamScope describes which teams a read or bulk-delete query may access.
// When All is true, no team predicate is added (admin without team filter, or internal call).
type TeamScope struct {
	All     bool
	TeamIDs []string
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

// ContractClause returns a SQL predicate for contracts aliased as `alias` (e.g. "c")
// using placeholder `$argIdx`, along with the arg to bind.
func (s TeamScope) ContractClause(alias string, argIdx int) (string, any, bool) {
	if s.All {
		return "", nil, false
	}
	if alias == "" {
		return fmt.Sprintf("team_id = ANY($%d)", argIdx), s.TeamIDs, true
	}
	return fmt.Sprintf("%s.team_id = ANY($%d)", alias, argIdx), s.TeamIDs, true
}

// ThreadVisible checks whether threadID is visible to this TeamScope via a single SQL query.
func (s TeamScope) ThreadVisible(ctx context.Context, pool *pgxpool.Pool, threadID string) (bool, error) {
	if s.All {
		return true, nil
	}
	if len(s.TeamIDs) == 0 || pool == nil {
		return false, nil
	}
	var ok bool
	err := pool.QueryRow(ctx, `SELECT threadify_thread_in_teams($1, $2)`, threadID, s.TeamIDs).Scan(&ok)
	return ok, err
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
