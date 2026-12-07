package graphql

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/graphql/generated"
	"github.com/threadify/engine/internal/perf"
	"github.com/threadify/engine/internal/repository/postgres"
	sharedauth "threadify-go/shared/auth"
	"threadify-go/shared/teams"
)

func loadMetricTemplatesCached(ctx context.Context, repo *postgres.MetricsRepository, templateIDs []string) (map[string]postgres.MetricsTemplate, error) {
	out := make(map[string]postgres.MetricsTemplate, len(templateIDs))
	if repo == nil || len(templateIDs) == 0 {
		return out, nil
	}
	rc := requestCacheFromContext(ctx)
	var missing []string
	if rc != nil {
		rc.mu.Lock()
		if rc.metricTemplates == nil {
			rc.metricTemplates = make(map[string]postgres.MetricsTemplate)
		}
		seenMissing := make(map[string]struct{})
		for _, id := range templateIDs {
			if id == "" {
				continue
			}
			if tpl, ok := rc.metricTemplates[id]; ok {
				out[id] = tpl
			} else if _, dup := seenMissing[id]; !dup {
				seenMissing[id] = struct{}{}
				missing = append(missing, id)
			}
		}
		rc.mu.Unlock()
	} else {
		missing = templateIDs
	}

	if len(missing) > 0 {
		loaded, err := repo.GetMetricsTemplatesByIDs(ctx, missing)
		if err != nil {
			return nil, err
		}
		if rc != nil {
			rc.mu.Lock()
			for _, tpl := range loaded {
				rc.metricTemplates[tpl.ID] = tpl
			}
			rc.mu.Unlock()
		}
		for _, tpl := range loaded {
			out[tpl.ID] = tpl
		}
	}
	return out, nil
}

func verifyThreadHashChainOnce(ctx context.Context, r *threadResolver, obj *domain.Thread) (*domain.HashChainStatus, error) {
	if obj == nil {
		return nil, fmt.Errorf("thread is nil")
	}
	if obj.HashChainStatusLoaded {
		return obj.CachedHashChainStatus, obj.CachedHashChainErr
	}
	status, err := r.activityRepo.VerifyActivityChain(ctx, obj.ID)
	obj.HashChainStatusLoaded = true
	obj.CachedHashChainStatus = status
	obj.CachedHashChainErr = err
	return status, err
}

func (r *queryResolver) resolveEntityProfileByIDJoined(ctx context.Context, companyID, profileID string) (*generated.EntityProfile, error) {
	profile, pType, err := r.entityProfileRepo.GetProfileWithTypeByID(ctx, companyID, profileID)
	if err != nil || profile == nil || pType == nil {
		return nil, nil
	}
	pt := toGraphQLProfileType(pType)
	r.attachProfileTypeTeams(ctx, companyID, pt)
	name := profile.Name
	return &generated.EntityProfile{
		ID:            profile.ID,
		RefKey:        profile.RefKey,
		CompanyID:     profile.CompanyID,
		ProfileTypeID: profile.ProfileTypeID,
		ProfileType:   pt,
		Name:          &name,
		CreatedAt:     profile.CreatedAt.Format(time.RFC3339),
		LastActiveAt:  profile.LastActiveAt.Format(time.RFC3339),
	}, nil
}

func (r *queryResolver) resolveEntityProfileByTypeNameJoined(ctx context.Context, companyID, typeSlug, refKey string) (*generated.EntityProfile, error) {
	profile, pType, err := r.entityProfileRepo.GetProfileWithTypeByTypeName(ctx, companyID, typeSlug, refKey)
	if err != nil || profile == nil {
		return nil, nil
	}
	var pt *generated.EntityProfileType
	if pType != nil {
		pt = toGraphQLProfileType(pType)
		r.attachProfileTypeTeams(ctx, companyID, pt)
	}
	name := profile.Name
	return &generated.EntityProfile{
		ID:            profile.ID,
		RefKey:        profile.RefKey,
		CompanyID:     profile.CompanyID,
		ProfileTypeID: profile.ProfileTypeID,
		ProfileType:   pt,
		Name:          &name,
		CreatedAt:     profile.CreatedAt.Format(time.RFC3339),
		LastActiveAt:  profile.LastActiveAt.Format(time.RFC3339),
	}, nil
}

func (r *queryResolver) resolveEntityProfilesByTypeJoined(
	ctx context.Context,
	companyID, typeSlug, searchVal string,
	limitVal, offsetVal int,
) (*generated.EntityProfileConnection, error) {
	items, total, pType, err := r.entityProfileRepo.ListProfilesWithType(ctx, companyID, typeSlug, searchVal, limitVal, offsetVal)
	if err != nil {
		return nil, err
	}
	var graphqlPt *generated.EntityProfileType
	if pType != nil {
		graphqlPt = toGraphQLProfileType(pType)
		r.attachProfileTypeTeams(ctx, companyID, graphqlPt)
	}
	out := make([]*generated.EntityProfile, 0, len(items))
	for _, p := range items {
		if p == nil {
			continue
		}
		name := p.Name
		out = append(out, &generated.EntityProfile{
			ID:            p.ID,
			RefKey:        p.RefKey,
			CompanyID:     p.CompanyID,
			ProfileTypeID: p.ProfileTypeID,
			ProfileType:   graphqlPt,
			Name:          &name,
			CreatedAt:     p.CreatedAt.Format(time.RFC3339),
			LastActiveAt:  p.LastActiveAt.Format(time.RFC3339),
		})
	}
	return &generated.EntityProfileConnection{
		Items:       out,
		TotalCount:  total,
		ProfileType: graphqlPt,
	}, nil
}

func (r *queryResolver) loadProfileAndTypeForHistory(ctx context.Context, companyID, profileID string) (refKey, teamID string, refKeys []string, err error) {
	profile, profileType, err := r.entityProfileRepo.GetProfileWithTypeByID(ctx, companyID, profileID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", "", nil, fmt.Errorf("entity profile not found")
		}
		return "", "", nil, fmt.Errorf("failed to get entity profile: %w", err)
	}
	if profile == nil || profile.CompanyID != companyID {
		return "", "", nil, fmt.Errorf("entity profile not found")
	}
	if profileType == nil || profileType.CompanyID != companyID {
		return "", "", nil, fmt.Errorf("entity profile type not found")
	}
	return profile.RefKey, profileType.TeamID, profileType.Type, nil
}

type ThreadQueryOptions struct {
	Limit  *int
	Offset *int
}

func withThreadFetchSelections(ctx context.Context) context.Context {
	sels := ExtractFieldSelections(ctx)
	return postgres.WithThreadFetchOptions(ctx, postgres.ThreadFetchOptions{
		IncludeRefs:  sels.Has("refs"),
		IncludeTeams: sels.Has("teams"),
	})
}

func NormalizePagination(opts *ThreadQueryOptions) (limit, offset int) {
	limit = 50
	if opts.Limit != nil && *opts.Limit > 0 {
		limit = *opts.Limit
		if limit > MaxThreadsPerQuery {
			limit = MaxThreadsPerQuery
		}
	}
	if opts.Offset != nil && *opts.Offset >= 0 {
		offset = *opts.Offset
	}
	return limit, offset
}

func (r *queryResolver) BatchLoadThreadData(ctx context.Context, threads []*domain.Thread) error {
	if len(threads) == 0 {
		return nil
	}

	selectionStart := perf.Now()
	selections := ExtractFieldSelections(ctx)
	perf.Log("[PERF] batchLoad.extractSelections: %v\n", perf.Since(selectionStart))

	batchLoadStart := perf.Now()

	if selections.Has("refs") {
		missingIDs := make([]string, 0, len(threads))
		for _, thread := range threads {
			if !thread.RefsLoaded {
				missingIDs = append(missingIDs, thread.ID)
			}
		}
		if len(missingIDs) > 0 {
			refsStart := perf.Now()
			refsMap, err := r.refsRepo.GetRefsBatch(ctx, missingIDs)
			if err != nil {
				return fmt.Errorf("batch load thread refs: %w", err)
			}
			for _, thread := range threads {
				if thread.RefsLoaded {
					continue
				}
				if refs, ok := refsMap[thread.ID]; ok {
					thread.Refs = refs
				}
				thread.RefsLoaded = true
			}
			perf.Log("[PERF] batchLoad.refs: %v (%d threads)\n", perf.Since(refsStart), len(missingIDs))
		}
	}

	if selections.Has("teams") {
		missingIDs := make([]string, 0, len(threads))
		for _, thread := range threads {
			if !thread.TeamsLoaded {
				missingIDs = append(missingIDs, thread.ID)
			}
		}
		if len(missingIDs) > 0 {
			if pool := r.dbPool(); pool != nil {
				teamsStart := perf.Now()
				teamsMap, err := teams.TeamsForThreads(ctx, pool, missingIDs)
				if err != nil {
					return fmt.Errorf("batch load thread teams: %w", err)
				}
				for _, thread := range threads {
					if thread.TeamsLoaded {
						continue
					}
					if refs := teamsMap[thread.ID]; refs != nil {
						thread.Teams = refs
					} else {
						thread.Teams = []teams.TeamRef{}
					}
					thread.TeamsLoaded = true
				}
				perf.Log("[PERF] batchLoad.teams: %v (%d threads)\n", perf.Since(teamsStart), len(missingIDs))
			}
		}
	}

	if selections.Has("viewerCanInvite") {
		pool := r.dbPool()
		canWrite := r.requirePermission(ctx, "thread.write") == nil && callerIsPerson(ctx, pool)
		if !canWrite {
			for _, th := range threads {
				th.ViewerCanInvite = false
				th.ViewerCanInviteLoaded = true
			}
		} else if sharedauth.CallerSeesAllTeams(ctx) {
			for _, th := range threads {
				th.ViewerCanInvite = th.ID != "" && th.Status == domain.ThreadStatusActive
				th.ViewerCanInviteLoaded = true
			}
		} else {
			callerTeam := sharedauth.CallerTeamID(ctx)
			var activeIDs []string
			for _, th := range threads {
				if th.ID != "" && th.Status == domain.ThreadStatusActive && !th.ViewerCanInviteLoaded {
					activeIDs = append(activeIDs, th.ID)
				} else if !th.ViewerCanInviteLoaded {
					th.ViewerCanInvite = false
					th.ViewerCanInviteLoaded = true
				}
			}
			if len(activeIDs) > 0 && pool != nil && callerTeam != "" {
				writeSet := make(map[string]bool, len(activeIDs))
				rows, err := pool.Query(ctx, `
					SELECT DISTINCT thread_id
					  FROM thread_teams
					 WHERE thread_id = ANY($1::text[])
					   AND team_id = $2
					   AND source NOT IN ('joined_observer', 'joined_external')`,
					activeIDs, callerTeam,
				)
				if err == nil {
					for rows.Next() {
						var tid string
						if rows.Scan(&tid) == nil {
							writeSet[tid] = true
						}
					}
					rows.Close()
					for _, th := range threads {
						if !th.ViewerCanInviteLoaded {
							th.ViewerCanInvite = writeSet[th.ID]
							th.ViewerCanInviteLoaded = true
						}
					}
				}
			} else {
				for _, th := range threads {
					if !th.ViewerCanInviteLoaded {
						th.ViewerCanInvite = false
						th.ViewerCanInviteLoaded = true
					}
				}
			}
		}
	}

	perf.Log("[PERF] batchLoad.total: %v\n", perf.Since(batchLoadStart))
	return nil
}
