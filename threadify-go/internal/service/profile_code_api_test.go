package service

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/threadify/engine/internal/repository/postgres"
	sharedauth "threadify-go/shared/auth"
	shareddomain "threadify-go/shared/domain"
	"threadify-go/shared/teams"
)

type memProfileCodeStore struct {
	profiles       map[string]*profileRecord            // by id
	versions       map[string][]*profileVersionRecord   // by profile_type_id
	appliedMetrics map[string][]compiledProfileMetric   // by profile_type_id
	appliedView    map[string]*shareddomain.ProfileViewDefinition
	legacyMetrics  map[string][]legacyMetricRecord
	legacyView     map[string]*shareddomain.ProfileViewDefinition
	templates      map[string]string
	teamRecords    map[string]*teams.Team // by id or slug
	defaultTeam    *teams.Team
	explainErr     error
	discovery      backtestDiscovery
	liveMetrics    map[string][]liveMetricQuery
	evalFunc       func(sqlQuery, refValue string, refKeys []string, params map[string]any) ([]map[string]any, error)
	cacheCleared   int
}

func newMemProfileCodeStore() *memProfileCodeStore {
	t1 := &teams.Team{ID: "team-1", CompanyID: "co-1", Name: "Core", Slug: "core", IsDefault: true}
	t2 := &teams.Team{ID: "team-2", CompanyID: "co-1", Name: "Payments", Slug: "payments"}
	return &memProfileCodeStore{
		profiles:       map[string]*profileRecord{},
		versions:       map[string][]*profileVersionRecord{},
		appliedMetrics: map[string][]compiledProfileMetric{},
		appliedView:    map[string]*shareddomain.ProfileViewDefinition{},
		legacyMetrics:  map[string][]legacyMetricRecord{},
		legacyView:     map[string]*shareddomain.ProfileViewDefinition{},
		templates:      map[string]string{},
		teamRecords: map[string]*teams.Team{
			"team-1":   t1,
			"core":     t1,
			"team-2":   t2,
			"payments": t2,
		},
		defaultTeam: t1,
		liveMetrics: map[string][]liveMetricQuery{},
	}
}

func cloneProfileRec(r *profileRecord) *profileRecord {
	if r == nil {
		return nil
	}
	cp := *r
	cp.Refs = append([]string{}, r.Refs...)
	if r.LiveVersion != nil {
		lv := *r.LiveVersion
		cp.LiveVersion = &lv
	}
	return &cp
}

func cloneVersionRec(v *profileVersionRecord) *profileVersionRecord {
	if v == nil {
		return nil
	}
	cp := *v
	if v.GitCommit != nil {
		gc := *v.GitCommit
		cp.GitCommit = &gc
	}
	if v.PublishedBy != nil {
		pb := *v.PublishedBy
		cp.PublishedBy = &pb
	}
	if v.PublishedAt != nil {
		pa := *v.PublishedAt
		cp.PublishedAt = &pa
	}
	return &cp
}

func (m *memProfileCodeStore) GetProfileAndVersionBySlug(_ context.Context, companyID, slug string, versionSelector int) (*profileRecord, *profileVersionRecord, error) {
	var rec *profileRecord
	for _, p := range m.profiles {
		if p.CompanyID == companyID && p.Slug == slug {
			rec = cloneProfileRec(p)
			break
		}
	}
	if rec == nil || versionSelector == -2 {
		return rec, nil, nil
	}
	vs := m.versions[rec.ID]
	switch {
	case versionSelector > 0:
		for _, v := range vs {
			if v.Version == versionSelector {
				return rec, cloneVersionRec(v), nil
			}
		}
	case versionSelector == 0:
		if rec.LiveVersion != nil && *rec.LiveVersion > 0 {
			for _, v := range vs {
				if v.Version == *rec.LiveVersion {
					return rec, cloneVersionRec(v), nil
				}
			}
		}
	case versionSelector == -1:
		var best *profileVersionRecord
		for _, v := range vs {
			if best == nil || v.Version > best.Version {
				best = v
			}
		}
		return rec, cloneVersionRec(best), nil
	}
	return rec, nil, nil
}

func (m *memProfileCodeStore) GetProfileWithAllVersionsBySlug(_ context.Context, companyID, slug string) (*profileRecord, []*profileVersionRecord, error) {
	var rec *profileRecord
	for _, p := range m.profiles {
		if p.CompanyID == companyID && p.Slug == slug {
			rec = cloneProfileRec(p)
			break
		}
	}
	if rec == nil {
		return nil, nil, nil
	}
	vs := m.versions[rec.ID]
	out := make([]*profileVersionRecord, 0, len(vs))
	for _, v := range vs {
		out = append(out, cloneVersionRec(v))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Version > out[j].Version })
	return rec, out, nil
}

func (m *memProfileCodeStore) ListProfiles(_ context.Context, companyID, search string, scope postgres.TeamScope, limit, offset int) ([]*profileRecord, int, error) {
	var all []*profileRecord
	q := strings.ToLower(search)
	for _, p := range m.profiles {
		if p.CompanyID != companyID {
			continue
		}
		if !scope.AllowsTeam(p.TeamID) {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(p.Name), q) && !strings.Contains(strings.ToLower(p.Slug), q) && !strings.Contains(strings.ToLower(p.Description), q) {
			continue
		}
		all = append(all, cloneProfileRec(p))
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Slug < all[j].Slug })
	total := len(all)
	if offset >= total {
		return []*profileRecord{}, total, nil
	}
	end := offset + limit
	if end > total {
		end = total
	}
	return all[offset:end], total, nil
}

func (m *memProfileCodeStore) GetLegacyProfileState(_ context.Context, profileTypeID string) ([]legacyMetricRecord, *shareddomain.ProfileViewDefinition, error) {
	return m.legacyMetrics[profileTypeID], m.legacyView[profileTypeID], nil
}

func (m *memProfileCodeStore) CreateProfileVersion(_ context.Context, p createProfileParams) (*profileRecord, *profileVersionRecord, error) {
	status := ProfileVersionStatusDraft
	var liveVer *int
	var pubBy *string
	var pubAt *time.Time
	var src, comp, hash string
	if p.Publish {
		status = ProfileVersionStatusLive
		v1 := 1
		liveVer = &v1
		pb := p.ActorID
		pa := p.Now
		pubBy = &pb
		pubAt = &pa
		src, comp, hash = p.Source, p.Compiled, p.ContentHash
	}
	var teamName, teamSlug string
	if tm, ok := m.teamRecords[p.TeamID]; ok {
		teamName, teamSlug = tm.Name, tm.Slug
	}
	rec := &profileRecord{
		ID: p.ProfileID, CompanyID: p.CompanyID, TeamID: p.TeamID, TeamName: teamName, TeamSlug: teamSlug,
		Slug: p.Manifest.Slug, Name: p.Manifest.Name, Description: p.Manifest.Description,
		Refs: append([]string{}, p.Manifest.Refs...), Status: status, LatestVersion: 1, LiveVersion: liveVer,
		Source: src, Compiled: comp, ContentHash: hash, CreatedAt: p.Now, UpdatedAt: p.Now,
	}
	ver := &profileVersionRecord{
		ID: uuid.NewString(), ProfileTypeID: p.ProfileID, CompanyID: p.CompanyID, Slug: p.Manifest.Slug,
		Version: 1, Status: status, Origin: p.Origin, GitCommit: p.GitCommit,
		Source: p.Source, Compiled: p.Compiled, ContentHash: p.ContentHash, Manifest: p.ManifestJSON,
		CreatedBy: p.ActorID, CreatedAt: p.Now, PublishedBy: pubBy, PublishedAt: pubAt,
	}
	m.profiles[rec.ID] = rec
	m.versions[rec.ID] = []*profileVersionRecord{ver}
	if p.Publish {
		m.appliedMetrics[rec.ID] = p.CompiledMetrics
	}
	return cloneProfileRec(rec), cloneVersionRec(ver), nil
}

func (m *memProfileCodeStore) AppendProfileVersion(_ context.Context, p appendProfileVersionParams) (*profileRecord, *profileVersionRecord, error) {
	rec := m.profiles[p.ProfileTypeID]
	status := ProfileVersionStatusDraft
	var pubBy *string
	var pubAt *time.Time
	if p.Publish {
		status = ProfileVersionStatusLive
		pb := p.ActorID
		pa := p.Now
		pubBy = &pb
		pubAt = &pa
		for _, v := range m.versions[p.ProfileTypeID] {
			if v.Status == ProfileVersionStatusLive {
				v.Status = ProfileVersionStatusReplaced
			}
		}
		rec.Name = p.Manifest.Name
		rec.Description = p.Manifest.Description
		rec.Refs = append([]string{}, p.Manifest.Refs...)
		rec.Status = ProfileVersionStatusLive
		lv := p.NextVersion
		rec.LiveVersion = &lv
		rec.Source = p.Source
		rec.Compiled = p.Compiled
		rec.ContentHash = p.ContentHash
		m.appliedMetrics[rec.ID] = p.CompiledMetrics
	}
	rec.LatestVersion = p.NextVersion
	rec.UpdatedAt = p.Now

	ver := &profileVersionRecord{
		ID: uuid.NewString(), ProfileTypeID: p.ProfileTypeID, CompanyID: p.CompanyID, Slug: p.Manifest.Slug,
		Version: p.NextVersion, Status: status, Origin: p.Origin, GitCommit: p.GitCommit,
		Source: p.Source, Compiled: p.Compiled, ContentHash: p.ContentHash, Manifest: p.ManifestJSON,
		CreatedBy: p.ActorID, CreatedAt: p.Now, PublishedBy: pubBy, PublishedAt: pubAt,
	}
	m.versions[p.ProfileTypeID] = append(m.versions[p.ProfileTypeID], ver)
	return cloneProfileRec(rec), cloneVersionRec(ver), nil
}

func (m *memProfileCodeStore) TransitionVersionStatus(_ context.Context, p transitionVersionParams) (*profileRecord, *profileVersionRecord, error) {
	rec := m.profiles[p.ProfileTypeID]
	var targetVer *profileVersionRecord
	for _, v := range m.versions[p.ProfileTypeID] {
		if v.Version == p.Version {
			targetVer = v
		} else if p.TargetStatus == ProfileVersionStatusLive && v.Status == ProfileVersionStatusLive {
			v.Status = ProfileVersionStatusReplaced
		}
	}
	targetVer.Status = p.TargetStatus
	if p.TargetStatus == ProfileVersionStatusLive {
		pb := p.ActorID
		pa := p.Now
		targetVer.PublishedBy = &pb
		targetVer.PublishedAt = &pa
		rec.Name = p.Manifest.Name
		rec.Description = p.Manifest.Description
		rec.Refs = append([]string{}, p.Manifest.Refs...)
		rec.Status = ProfileVersionStatusLive
		lv := p.Version
		rec.LiveVersion = &lv
		rec.Source = p.Source
		rec.Compiled = p.Compiled
		rec.ContentHash = p.ContentHash
		rec.UpdatedAt = p.Now
		m.appliedMetrics[rec.ID] = p.CompiledMetrics
	}
	return cloneProfileRec(rec), cloneVersionRec(targetVer), nil
}

func (m *memProfileCodeStore) ResolveTeam(_ context.Context, _, idOrSlug string) (*teams.Team, error) {
	if tm, ok := m.teamRecords[idOrSlug]; ok {
		return tm, nil
	}
	return nil, teams.ErrNotFound
}

func (m *memProfileCodeStore) ResolveDefaultTeam(_ context.Context, _ string) (*teams.Team, error) {
	return m.defaultTeam, nil
}

func (m *memProfileCodeStore) ListActiveTeamIDs(_ context.Context, _ string) ([]string, error) {
	return []string{"team-1", "team-2"}, nil
}

func (m *memProfileCodeStore) GetTemplatesSQL(_ context.Context, templateIDs []string) (map[string]string, error) {
	out := make(map[string]string, len(templateIDs))
	for _, id := range templateIDs {
		if sql, ok := m.templates[id]; ok {
			out[id] = sql
		}
	}
	return out, nil
}

func (m *memProfileCodeStore) ExplainSQL(_ context.Context, _ string, _ map[string]any) error {
	return m.explainErr
}

func (m *memProfileCodeStore) DiscoverBacktestEntities(_ context.Context, _, _ string, _, _ []string, _, _ time.Time, explicitRef string, _ int) (backtestDiscovery, error) {
	if explicitRef != "" {
		return backtestDiscovery{
			EntitiesMatched:     1,
			ExistingProfiles:    0,
			WouldCreateProfiles: 1,
			Sampled:             []backtestEntityCandidate{{RefValue: explicitRef}},
		}, nil
	}
	return m.discovery, nil
}

func (m *memProfileCodeStore) LoadLiveMetricsForBacktest(_ context.Context, profileTypeID string) ([]liveMetricQuery, error) {
	return m.liveMetrics[profileTypeID], nil
}

func (m *memProfileCodeStore) EvaluateMetricsBatch(_ context.Context, refValue string, refKeys []string, queries []postgres.MetricBatchQuery) (map[string][]map[string]any, map[string]error) {
	rows := make(map[string][]map[string]any, len(queries))
	errs := make(map[string]error)
	for _, q := range queries {
		if m.evalFunc != nil {
			res, err := m.evalFunc(q.SQL, refValue, refKeys, q.Params)
			if err != nil {
				errs[q.Key] = err
			} else {
				rows[q.Key] = res
			}
		} else {
			rows[q.Key] = []map[string]any{{"value": 42}}
		}
	}
	return rows, errs
}

func (m *memProfileCodeStore) ClearMetricCache() {
	m.cacheCleared++
}

func memberCtx(teamID string) context.Context {
	ctx := context.Background()
	ctx = context.WithValue(ctx, sharedauth.CtxUserID, "user-1")
	ctx = context.WithValue(ctx, sharedauth.CtxCompanyID, "co-1")
	ctx = context.WithValue(ctx, sharedauth.CtxTeamID, teamID)
	ctx = context.WithValue(ctx, sharedauth.CtxRoles, []string{"member"})
	ctx = context.WithValue(ctx, sharedauth.CtxSeesAllTeams, false)
	return ctx
}

func adminCtx() context.Context {
	ctx := context.Background()
	ctx = context.WithValue(ctx, sharedauth.CtxUserID, "admin-1")
	ctx = context.WithValue(ctx, sharedauth.CtxCompanyID, "co-1")
	ctx = context.WithValue(ctx, sharedauth.CtxTeamID, "team-1")
	ctx = context.WithValue(ctx, sharedauth.CtxRoles, []string{"admin"})
	ctx = context.WithValue(ctx, sharedauth.CtxSeesAllTeams, true)
	return ctx
}

const sampleCompiledProfileV1 = `
const { profile, query, col, agg, and, view } = require("@threadify/profiles");
const dailyRefunds = query
  .steps("issue_refund")
  .where(and(col.status.eq("success"), col.context("currency").eq("USD")))
  .select({
    period: col.thread.createdAt.bucket("day"),
    value: agg.sum(col.contextNumber("amount")),
  })
  .groupBy("period")
  .orderBy("period", "asc");

module.exports = profile("customers", {
  name: "Customers",
  description: "Customer health",
  refs: ["customer_id"],
  metrics: {
    daily_refunds: {
      label: "Daily refunds",
      unit: "USD",
      query: dailyRefunds,
    },
  },
  overview: view({
    title: "Customer Overview",
    range: "30d",
    columns: 2,
    blocks: [
      { source: "totalDeliveries", title: "Total deliveries" },
      { metric: "daily_refunds", display: "line" },
    ],
  }),
});
`

const sampleCompiledProfileV2 = `
const { profile, query, col, agg } = require("@threadify/profiles");
module.exports = profile("customers", {
  name: "Customers v2",
  description: "Updated customer health",
  refs: ["customer_id", "crm_id"],
  metrics: {
    total_threads: {
      label: "Total threads",
      query: query.threads().select({ value: agg.count() }),
    },
  },
});
`

func TestProfileCodeService_SyncLifecycleAndConflicts(t *testing.T) {
	store := newMemProfileCodeStore()
	svc := newProfileCodeServiceWithStore(store, zap.NewNop())
	ctx := memberCtx("team-1")

	// 1. Create as draft: archiver status stays 'draft', liveVersion is nil, cache untouched.
	code, body := svc.SyncProfile(ctx, "user-1", "co-1", SyncProfileRequest{
		Source:   "// ts v1",
		Compiled: sampleCompiledProfileV1,
		Publish:  false,
	})
	require.Equal(t, 201, code, "%#v", body)
	syncResp := body.(SyncProfileResponse)
	require.True(t, syncResp.Created)
	require.False(t, syncResp.Unchanged)
	require.Equal(t, "customers", syncResp.Profile.Slug)
	require.Equal(t, ProfileVersionStatusDraft, syncResp.Profile.Status)
	require.Equal(t, 1, syncResp.Profile.LatestVersion)
	require.Nil(t, syncResp.Profile.LiveVersion)
	require.Equal(t, ProfileVersionStatusDraft, syncResp.Version.Status)
	require.Empty(t, store.appliedMetrics)
	require.Equal(t, 0, store.cacheCleared)

	// 2. Re-sync identical content without publish -> Unchanged: true.
	code, body = svc.SyncProfile(ctx, "user-1", "co-1", SyncProfileRequest{
		Source:   "// ts v1",
		Compiled: sampleCompiledProfileV1,
	})
	require.Equal(t, 200, code)
	require.True(t, body.(SyncProfileResponse).Unchanged)

	// 3. Re-sync identical content with publish=true -> promotes existing draft v1 to live.
	code, body = svc.SyncProfile(ctx, "user-1", "co-1", SyncProfileRequest{
		Source:   "// ts v1",
		Compiled: sampleCompiledProfileV1,
		Publish:  true,
	})
	require.Equal(t, 200, code)
	syncResp = body.(SyncProfileResponse)
	require.False(t, syncResp.Unchanged)
	require.Equal(t, ProfileVersionStatusLive, syncResp.Profile.Status)
	require.NotNil(t, syncResp.Profile.LiveVersion)
	require.Equal(t, 1, *syncResp.Profile.LiveVersion)
	require.Equal(t, ProfileVersionStatusLive, syncResp.Version.Status)
	require.Equal(t, 1, store.cacheCleared)
	require.Len(t, store.appliedMetrics[syncResp.Profile.ID], 1)

	// 4. Sync v2 draft with matching baseVersion=1.
	b1 := 1
	code, body = svc.SyncProfile(ctx, "user-1", "co-1", SyncProfileRequest{
		Source:      "// ts v2",
		Compiled:    sampleCompiledProfileV2,
		BaseVersion: &b1,
		Publish:     false,
	})
	require.Equal(t, 200, code)
	syncResp = body.(SyncProfileResponse)
	require.Equal(t, 2, syncResp.Profile.LatestVersion)
	require.Equal(t, 1, *syncResp.Profile.LiveVersion)
	require.Equal(t, ProfileVersionStatusDraft, syncResp.Version.Status)

	// 5. Stale baseVersion=1 when latest is 2 -> 409 Conflict with full ProfileConflictResponse.
	code, body = svc.SyncProfile(ctx, "user-1", "co-1", SyncProfileRequest{
		Source:      "// ts v3 stale",
		Compiled:    sampleCompiledProfileV2,
		BaseVersion: &b1,
	})
	require.Equal(t, 409, code)
	conflict := body.(ProfileConflictResponse)
	require.Equal(t, 1, conflict.ExpectedBaseVersion)
	require.Equal(t, 2, conflict.RemoteLatestVersion)
	require.NotNil(t, conflict.RemoteLiveVersion)
	require.Equal(t, 1, *conflict.RemoteLiveVersion)
	require.Equal(t, "// ts v2", conflict.RemoteSource)
	require.Equal(t, ProfileVersionStatusDraft, conflict.RemoteStatus)
	require.Equal(t, "user-1", conflict.RemoteCreatedBy)

	// 6. Force=true bypasses conflict and publishes v3, marking v1 replaced.
	code, body = svc.SyncProfile(ctx, "user-1", "co-1", SyncProfileRequest{
		Source:      "// ts v3 forced",
		Compiled:    sampleCompiledProfileV2,
		BaseVersion: &b1,
		Force:       true,
		Publish:     true,
	})
	require.Equal(t, 200, code)
	syncResp = body.(SyncProfileResponse)
	require.Equal(t, 3, syncResp.Version.Version)
	require.Equal(t, 3, *syncResp.Profile.LiveVersion)
	require.Equal(t, 2, store.cacheCleared)

	code, body = svc.ListProfileVersions(ctx, "co-1", "customers")
	require.Equal(t, 200, code)
	vers := body.(ProfileVersionsDTO).Versions
	require.Len(t, vers, 3)
	require.Equal(t, 3, vers[0].Version)
	require.Equal(t, ProfileVersionStatusLive, vers[0].Status)
	require.Equal(t, 1, vers[2].Version)
	require.Equal(t, ProfileVersionStatusReplaced, vers[2].Status)
}

func TestProfileCodeService_ValidationAndTeamScoping(t *testing.T) {
	store := newMemProfileCodeStore()
	svc := newProfileCodeServiceWithStore(store, zap.NewNop())

	// Missing compiled JS.
	code, _ := svc.SyncProfile(memberCtx("team-1"), "user-1", "co-1", SyncProfileRequest{})
	require.Equal(t, 400, code)

	// Invalid JS syntax.
	code, _ = svc.SyncProfile(memberCtx("team-1"), "user-1", "co-1", SyncProfileRequest{Compiled: "profile("})
	require.Equal(t, 400, code)

	// Missing template ID.
	missingTpl := `
const { profile } = require("@threadify/profiles");
module.exports = profile("orders", {
  name: "Orders",
  refs: ["order_id"],
  metrics: { m1: { label: "M1", templateId: "tpl_missing" } },
});`
	code, body := svc.SyncProfile(memberCtx("team-1"), "user-1", "co-1", SyncProfileRequest{Compiled: missingTpl})
	require.Equal(t, 400, code)
	require.Contains(t, body.(map[string]any)["errors"].([]string)[0], "not found")

	// EXPLAIN failure rejects sync.
	store.explainErr = errors.New("syntax error near FROM")
	code, _ = svc.SyncProfile(memberCtx("team-1"), "user-1", "co-1", SyncProfileRequest{Compiled: sampleCompiledProfileV1})
	require.Equal(t, 400, code)
	store.explainErr = nil

	// Non-admin cannot create in another team.
	code, _ = svc.SyncProfile(memberCtx("team-1"), "user-1", "co-1", SyncProfileRequest{
		Compiled: sampleCompiledProfileV1,
		Team:     "payments",
	})
	require.Equal(t, 403, code)

	// Admin creates profile in team-2.
	code, body = svc.SyncProfile(adminCtx(), "admin-1", "co-1", SyncProfileRequest{
		Compiled: sampleCompiledProfileV1,
		Team:     "payments",
		Publish:  true,
	})
	require.Equal(t, 201, code, "%#v", body)
	require.Equal(t, "team-2", body.(SyncProfileResponse).Profile.TeamID)

	// Non-admin from team-1 cannot modify or read team-2's profile.
	code, _ = svc.SyncProfile(memberCtx("team-1"), "user-1", "co-1", SyncProfileRequest{Compiled: sampleCompiledProfileV2})
	require.Equal(t, 403, code)
	code, _ = svc.GetProfileDefinition(memberCtx("team-1"), "co-1", "customers", nil, "")
	require.Equal(t, 403, code)
	code, _ = svc.TransitionVersionStatus(memberCtx("team-1"), "user-1", "co-1", "customers", 1, ProfileVersionStatusArchived)
	require.Equal(t, 403, code)
}

func TestProfileCodeService_TransitionStatus(t *testing.T) {
	store := newMemProfileCodeStore()
	svc := newProfileCodeServiceWithStore(store, zap.NewNop())
	ctx := memberCtx("team-1")

	code, _ := svc.SyncProfile(ctx, "user-1", "co-1", SyncProfileRequest{
		Source: "// v1", Compiled: sampleCompiledProfileV1, Publish: true,
	})
	require.Equal(t, 201, code)
	code, _ = svc.SyncProfile(ctx, "user-1", "co-1", SyncProfileRequest{
		Source: "// v2", Compiled: sampleCompiledProfileV2, Publish: false,
	})
	require.Equal(t, 200, code)

	// Reject archiving currently live version.
	code, _ = svc.TransitionVersionStatus(ctx, "user-1", "co-1", "customers", 1, ProfileVersionStatusArchived)
	require.Equal(t, 400, code)

	// Reject unsupported status.
	code, _ = svc.TransitionVersionStatus(ctx, "user-1", "co-1", "customers", 2, "testing")
	require.Equal(t, 400, code)

	// Promote v2 to live -> v1 becomes replaced.
	code, body := svc.TransitionVersionStatus(ctx, "user-1", "co-1", "customers", 2, ProfileVersionStatusLive)
	require.Equal(t, 200, code)
	detail := body.(ProfileDetailDTO)
	require.Equal(t, 2, *detail.Profile.LiveVersion)
	require.Equal(t, ProfileVersionStatusLive, detail.Version.Status)

	// Now archiving v1 succeeds.
	code, body = svc.TransitionVersionStatus(ctx, "user-1", "co-1", "customers", 1, ProfileVersionStatusArchived)
	require.Equal(t, 200, code)
	require.Equal(t, ProfileVersionStatusArchived, body.(ProfileDetailDTO).Version.Status)
}

func TestProfileCodeService_LegacyUISynthesis(t *testing.T) {
	store := newMemProfileCodeStore()
	metricUUID := uuid.NewString()
	store.profiles["legacy-1"] = &profileRecord{
		ID:            "legacy-1",
		CompanyID:     "co-1",
		TeamID:        "team-1",
		TeamName:      "Core",
		TeamSlug:      "core",
		Slug:          "merchants",
		Name:          "Merchants",
		Description:   "Legacy UI profile",
		Refs:          []string{"merchant_id", "store_id"},
		Status:        ProfileVersionStatusLive,
		LatestVersion: 0,
		CreatedAt:     time.Now().UTC(),
		UpdatedAt:     time.Now().UTC(),
	}
	store.legacyMetrics["legacy-1"] = []legacyMetricRecord{
		{
			ID:   metricUUID,
			Name: "Daily Successful Payouts",
			CustomDefinition: &shareddomain.MetricDefinition{
				Name:        "Daily Successful Payouts",
				Target:      "step",
				StepName:    "payout",
				Operation:   "COUNT",
				Field:       "steps",
				Filters:     []shareddomain.MetricFilter{{Key: "step outcome", Value: "success"}},
				GroupBy:     "period",
				Granularity: "day",
			},
		},
		{
			ID:         uuid.NewString(),
			TemplateID: "tpl_sla",
			Name:       "SLA Metric",
			Parameters: map[string]any{"threshold": 5000},
		},
	}
	store.legacyView["legacy-1"] = &shareddomain.ProfileViewDefinition{
		SchemaVersion: 1,
		Title:         "Merchant Overview",
		Range:         "30d",
		Columns:       2,
		Blocks: []shareddomain.ProfileViewBlock{
			{ID: "totalDeliveries", Source: "totalDeliveries", Title: "Total deliveries"},
			{ID: "m_payouts", Source: "configuredMetric", Title: "Payouts", MetricID: metricUUID, Display: "line"},
		},
	}

	svc := newProfileCodeServiceWithStore(store, zap.NewNop())
	code, body := svc.GetProfileDefinition(memberCtx("team-1"), "co-1", "merchants", nil, "")
	require.Equal(t, 200, code)
	detail := body.(ProfileDetailDTO)
	require.Equal(t, 0, detail.Version.Version)
	require.Equal(t, ProfileOriginUI, detail.Version.Origin)
	require.Contains(t, detail.Version.Source, `from "@threadify/profiles"`)
	require.Contains(t, detail.Version.Source, `export default profile("merchants"`)
	require.Contains(t, detail.Version.Source, `query.steps("payout")`)
	require.Contains(t, detail.Version.Source, `daily_successful_payouts`)
	require.Contains(t, detail.Version.Source, `templateId: "tpl_sla"`)
	require.Contains(t, detail.Version.Source, `metric: "daily_successful_payouts", display: "line"`)
	require.Len(t, detail.Version.Metrics, 2)
	require.NotEmpty(t, detail.Version.Overview)

	// Requesting an explicit version > 0 on a legacy profile returns 404.
	v1 := 1
	code, _ = svc.GetProfileDefinition(memberCtx("team-1"), "co-1", "merchants", &v1, "")
	require.Equal(t, 404, code)
}

func TestProfileCodeService_BacktestReadOnlyAndLiveDiff(t *testing.T) {
	store := newMemProfileCodeStore()
	svc := newProfileCodeServiceWithStore(store, zap.NewNop())
	ctx := memberCtx("team-1")

	// Publish v1 so we have a live baseline.
	code, body := svc.SyncProfile(ctx, "user-1", "co-1", SyncProfileRequest{
		Source: "// v1", Compiled: sampleCompiledProfileV1, Publish: true,
	})
	require.Equal(t, 201, code)
	profileID := body.(SyncProfileResponse).Profile.ID

	store.liveMetrics[profileID] = []liveMetricQuery{
		{Key: "daily_refunds", Name: "Daily refunds", SQL: "LIVE_SQL", HasGroupBy: true},
	}
	store.discovery = backtestDiscovery{
		EntitiesMatched:     10,
		ExistingProfiles:    7,
		WouldCreateProfiles: 3,
		Sampled: []backtestEntityCandidate{
			{RefValue: "cust-1", ProfileID: "ep-1", ExistsInLive: true, Name: "Acme"},
			{RefValue: "cust-2", ExistsInLive: false},
		},
	}
	store.evalFunc = func(sqlQuery, refValue string, _ []string, _ map[string]any) ([]map[string]any, error) {
		if sqlQuery == "LIVE_SQL" {
			return []map[string]any{{"period": "2026-12-01", "value": float64(100)}}, nil
		}
		if refValue == "cust-1" {
			return []map[string]any{{"period": "2026-12-01", "value": float64(250)}}, nil
		}
		return []map[string]any{{"period": "2026-12-01", "value": float64(100)}}, nil
	}

	code, body = svc.TestProfile(ctx, "co-1", ProfileTestInput{
		Compiled:   sampleCompiledProfileV1,
		Range:      "30d",
		Limit:      5,
		IncludeSQL: true,
	})
	require.Equal(t, 200, code, "%#v", body)
	bt := body.(ProfileBacktestResult)
	require.Equal(t, "customers", bt.Slug)
	require.Equal(t, "30d", bt.Range)
	require.NotNil(t, bt.LiveVersion)
	require.Equal(t, 1, *bt.LiveVersion)
	require.Equal(t, 10, bt.EntitiesMatched)
	require.Equal(t, 7, bt.ExistingProfiles)
	require.Equal(t, 3, bt.WouldCreateProfiles)
	require.True(t, bt.OverviewValid)
	require.Len(t, bt.Metrics, 1)
	require.True(t, bt.Metrics[0].ExplainOk)
	require.NotEmpty(t, bt.Metrics[0].SQL)

	require.Len(t, bt.Entities, 2)
	require.Equal(t, "cust-1", bt.Entities[0].RefValue)
	require.True(t, bt.Entities[0].ExistsInLive)
	require.True(t, bt.Entities[0].Metrics[0].Changed)
	require.NotNil(t, bt.Entities[0].Metrics[0].LiveValue)

	// cust-2 had identical candidate and live values -> Changed=false.
	require.False(t, bt.Entities[1].Metrics[0].Changed)

	// Verify backtest was read-only (still only 1 version).
	require.Len(t, store.versions[profileID], 1)

	// Verify includeSql=false omits SQL.
	code, body = svc.TestProfile(ctx, "co-1", ProfileTestInput{
		Compiled:   sampleCompiledProfileV1,
		IncludeSQL: false,
	})
	require.Equal(t, 200, code)
	require.Empty(t, body.(ProfileBacktestResult).Metrics[0].SQL)

	// Verify JSON serialization matches CLI DTO rulebook field names.
	raw, err := json.Marshal(bt)
	require.NoError(t, err)
	require.Contains(t, string(raw), `"entitiesMatched":10`)
	require.Contains(t, string(raw), `"wouldCreateProfiles":3`)
	require.Contains(t, string(raw), `"overviewValid":true`)
}

func TestProfileCodeService_AllQueryRootsCompileEndToEnd(t *testing.T) {
	store := newMemProfileCodeStore()
	svc := newProfileCodeServiceWithStore(store, zap.NewNop())
	ctx := memberCtx("team-1")

	allRootsJS := `
const { profile, query, agg, col, expr, and, or, not, hasTag, hasStep, hasViolation, view } = require("@threadify/profiles");

const dailyRefunds = query
  .steps("issue_refund")
  .where(and(col.status.eq("success"), col.context("currency").eq("USD")))
  .select({
    period: col.thread.createdAt.bucket("day"),
    value: agg.sum(col.contextNumber("amount")),
  })
  .groupBy("period")
  .orderBy("period", "asc");

const p95Checkout = query
  .threads()
  .where(and(col.rulebook.eq("checkout"), hasTag("vip"), hasStep("pay", "success")))
  .select({
    value: expr.round(agg.percentile(0.95, col.durationMs), 2),
  });

const topRules = query
  .violations()
  .where(or(col.severity.eq("critical"), col.severity.eq("major")))
  .select({
    label: col.rule,
    value: agg.countDistinct(col.threadId),
  })
  .groupBy("label")
  .orderBy("value", "desc")
  .limit(5);

const substepFailRate = query
  .substeps("verify_card")
  .where(and(not(hasViolation("critical")), col.payloadBool("retried").eq(false)))
  .select({
    value: agg.rate(col.status.eq("failed")),
  });

module.exports = profile("all-roots", {
  name: "All Roots",
  description: "End-to-end verification across all 4 query roots",
  refs: ["customer_id", "crm_contact_id"],
  metrics: {
    daily_refunds: { label: "Daily refunds", unit: "USD", query: dailyRefunds },
    p95_checkout: { label: "P95 checkout", unit: "ms", query: p95Checkout },
    top_rules: { label: "Top rules", query: topRules },
    substep_fail_rate: { label: "Substep fail rate", unit: "%", query: substepFailRate },
  },
  overview: view({
    title: "All Roots Overview",
    range: "30d",
    columns: 2,
    blocks: [
      { source: "totalDeliveries", title: "Total deliveries" },
      { metric: "daily_refunds", display: "line" },
      { metric: "p95_checkout", display: "card" },
      { metric: "top_rules", display: "table" },
      { metric: "substep_fail_rate", display: "bar" },
    ],
  }),
});
`
	code, body := svc.TestProfile(ctx, "co-1", ProfileTestInput{
		Compiled:   allRootsJS,
		Range:      "30d",
		IncludeSQL: true,
	})
	require.Equal(t, 200, code, "%#v", body)
	bt := body.(ProfileBacktestResult)
	require.Equal(t, "all-roots", bt.Slug)
	require.True(t, bt.OverviewValid)
	require.Len(t, bt.Metrics, 4)
	for _, m := range bt.Metrics {
		require.True(t, m.ExplainOk, "metric %s failed explain: %s", m.Key, m.ExplainError)
		require.NotEmpty(t, m.SQL, "metric %s missing SQL", m.Key)
		require.Contains(t, m.SQL, "@ref_value")
		require.Contains(t, m.SQL, "@ref_keys")
		require.Contains(t, m.SQL, "@team_ids")
		require.Contains(t, m.SQL, "@start_time")
		require.Contains(t, m.SQL, "@end_time")
	}

	// Also verify the minimal scaffold emitted by `threadify profile init` (empty metrics).
	starterJS := `
const { profile, view } = require("@threadify/profiles");
exports.default = profile("customers", {
  name: "Customers",
  description: "Customers entity profile",
  refs: ["customer_id"],
  metrics: {},
  overview: view({
    title: "Customers Overview",
    range: "30d",
    columns: 2,
    blocks: [
      { source: "totalDeliveries", title: "Total deliveries" },
      { source: "details", title: "Profile details" },
    ],
  }),
});
`
	code, body = svc.TestProfile(ctx, "co-1", ProfileTestInput{Compiled: starterJS})
	require.Equal(t, 200, code, "%#v", body)
	require.True(t, body.(ProfileBacktestResult).OverviewValid)
	require.Empty(t, body.(ProfileBacktestResult).Metrics)
}
