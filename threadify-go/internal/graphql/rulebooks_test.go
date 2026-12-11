package graphql

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/99designs/gqlgen/client"
	"github.com/99designs/gqlgen/graphql/handler"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	sharedauth "threadify-go/shared/auth"
	shareddomain "threadify-go/shared/domain"
	sharedErrors "threadify-go/shared/errors"
	"threadify-go/shared/rbac"
	sharedrepo "threadify-go/shared/repository"
	"threadify-go/shared/teams"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/graphql/generated"
	"github.com/threadify/engine/internal/repository/postgres"
	"github.com/threadify/engine/internal/service"
	"github.com/threadify/engine/pkg/rulebook"
)

// rulebookStore knows one rulebook, "refunds", with v1 live and v2 a draft.
// Anything else the service asks of it isn't used by these queries.
type rulebookStore struct {
	service.RulebookStore
}

func (rulebookStore) GetImporters(context.Context, string, string) (*domain.RulebookReach, error) {
	return &domain.RulebookReach{FollowingLatest: []domain.RulebookImporter{}, Pinned: []domain.RulebookImporter{}}, nil
}

func (rulebookStore) GetImportStatusesBatch(context.Context, string, []string) (map[string]domain.RulebookImportStatuses, error) {
	return map[string]domain.RulebookImportStatuses{}, nil
}

func (rulebookStore) GetByNameAndCompany(_ context.Context, name, companyID string) (*domain.StoredRulebook, error) {
	if name != "refunds" || companyID != "co-1" {
		return nil, sharedErrors.ErrRulebookNotFound
	}
	live := 1
	return &domain.StoredRulebook{ID: "c1", Name: "refunds", CompanyID: "co-1", TeamID: "team-1", LatestVersion: 2, LiveVersion: &live}, nil
}

func (rulebookStore) GetRulebookAndVersionByName(_ context.Context, name, companyID string, version int) (*domain.StoredRulebook, *domain.StoredRulebookVersion, error) {
	if name != "refunds" || companyID != "co-1" {
		return nil, nil, sharedErrors.ErrRulebookNotFound
	}
	live := 1
	c := &domain.StoredRulebook{ID: "c1", Name: "refunds", CompanyID: "co-1", TeamID: "team-1", LatestVersion: 2, LiveVersion: &live}
	vNum := version
	if vNum == -1 {
		vNum = c.LatestVersion
	} else if vNum == 0 {
		vNum = live
	}
	if vNum < 1 || vNum > 2 {
		return c, nil, sharedErrors.ErrRulebookNotFound
	}
	return c, &domain.StoredRulebookVersion{RulebookID: "c1", Version: vNum}, nil
}

// threadHistory serves a cohort of finished threads and canned version results.
type threadHistory struct {
	threads []postgres.BacktestThreadData
	asked   []int
}

func (h *threadHistory) QueryThreads(context.Context, string, postgres.BacktestThreadSelector) ([]postgres.BacktestThreadData, error) {
	return h.threads, nil
}

func (h *threadHistory) VersionResults(_ context.Context, _, _ string, version int, _ time.Time, _ int) (*postgres.RulebookResults, error) {
	h.asked = append(h.asked, version)
	at := time.Date(2026, 11, 27, 12, 5, 0, 0, time.UTC)
	return &postgres.RulebookResults{
		Threads: postgres.RulebookResultCounts{Total: 3, Violated: 1, Clean: 1, Running: 1, Failed: 1},
		Rules:   []postgres.RulebookRuleCount{{Rule: "approve-first", Violations: 2, Threads: 1, LastAt: at}},
		Recent:  []postgres.RulebookRecentViolation{{ThreadID: "t-1", StepName: "refund", Rule: "approve-first", Severity: "critical", Message: "No approval", At: at}},
	}, nil
}

// cohort is 25 completed threads on one clean path: create → pay → refund.
func cohort() []postgres.BacktestThreadData {
	base := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	var out []postgres.BacktestThreadData
	for i := 0; i < 25; i++ {
		var steps []rulebook.Step
		for j, name := range []string{"create_order", "take_payment", "issue_refund"} {
			steps = append(steps, rulebook.Step{
				Name: name, Status: "success", Actor: "svc",
				Context: map[string]any{"order_id": fmt.Sprintf("o-%d", i)},
				At:      base.Add(time.Duration(i)*time.Hour + time.Duration(j)*time.Minute).Format(time.RFC3339Nano),
			})
		}
		out = append(out, postgres.BacktestThreadData{
			Thread: &domain.Thread{ID: fmt.Sprintf("t-%02d", i), RulebookName: "refunds", Status: domain.ThreadStatusCompleted},
			Steps:  steps,
		})
	}
	return out
}

func newRulebookClient(t *testing.T, roles []string, withService bool) (*client.Client, *threadHistory) {
	t.Helper()
	history := &threadHistory{threads: cohort()}
	r := &Resolver{logger: zap.NewNop()}
	if withService {
		loader, err := rbac.NewEmbeddedLoader()
		require.NoError(t, err)
		r.SetRulebooks(service.NewRulebookAPIService(rulebookStore{}, nil, nil, history, zap.NewNop()), loader)
	}
	srv := handler.NewDefaultServer(generated.NewExecutableSchema(generated.Config{Resolvers: r}))
	withAuth := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		ctx := context.WithValue(req.Context(), sharedauth.CtxUserID, "user-1")
		ctx = context.WithValue(ctx, sharedauth.CtxCompanyID, "co-1")
		ctx = context.WithValue(ctx, sharedauth.CtxRoles, roles)
		ctx = context.WithValue(ctx, sharedauth.CtxTeamID, "team-1")
		srv.ServeHTTP(w, req.WithContext(ctx))
	})
	return client.New(withAuth), history
}

func TestRulebookResultsQuery(t *testing.T) {
	c, history := newRulebookClient(t, []string{"viewer"}, true)
	var resp struct {
		RulebookResults struct {
			Name    string
			Version int
			Days    int
			Since   string
			Threads struct{ Total, Violated, Clean, Running, Failed int }
			Rules   []struct {
				Rule       string
				Severity   *string
				Violations int
				LastAt     string
			}
			Recent []struct {
				ThreadID    string
				ThreadLabel *string
				Rule        string
				At          string
			}
		}
	}
	c.MustPost(`query { rulebookResults(name: "refunds") {
		name version days since threads { total violated clean running failed }
		rules { rule severity violations lastAt } recent { threadId threadLabel rule at } } }`, &resp)
	got := resp.RulebookResults
	require.Equal(t, "refunds", got.Name)
	require.Equal(t, 1, got.Version, "the live version, not the newer draft")
	require.Equal(t, 30, got.Days)
	require.NotEmpty(t, got.Since)
	require.Equal(t, 1, got.Threads.Violated)
	require.Nil(t, got.Rules[0].Severity, "an empty severity is null")
	require.Equal(t, "2026-11-27T12:05:00Z", got.Rules[0].LastAt)
	require.Nil(t, got.Recent[0].ThreadLabel)
	require.Equal(t, []int{1}, history.asked)

	c.MustPost(`query { rulebookResults(name: "refunds", version: 2, days: 7) { version days } }`, &resp)
	require.Equal(t, 2, resp.RulebookResults.Version)
	require.Equal(t, 7, resp.RulebookResults.Days)

	err := c.Post(`query { rulebookResults(name: "nope") { version } }`, &resp)
	require.ErrorContains(t, err, `Rulebook \"nope\" not found`)
	err = c.Post(`query { rulebookResults(name: "refunds", days: 0) { version } }`, &resp)
	require.ErrorContains(t, err, "days must be between 1 and 365")
	err = c.Post(`query { rulebookResults(name: "refunds", days: 400) { version } }`, &resp)
	require.ErrorContains(t, err, "days must be between 1 and 365")
}

func TestRulebookPathsAndDraftQueries(t *testing.T) {
	c, _ := newRulebookClient(t, []string{"member"}, true)
	var paths struct {
		RulebookPaths struct {
			ThreadsFinished int
			UsualEnd        *string
			LiveVersion     *int
			Warnings        []string
			Paths           []struct {
				ID         string
				Steps      []string
				Score      string
				BreaksLive *int
			}
			Thresholds struct{ MinThreads int }
		}
	}
	c.MustPost(`query($sel: RulebookThreadSelector!) { rulebookPaths(selectors: $sel) {
		threadsFinished usualEnd liveVersion warnings paths { id steps score breaksLive } thresholds { minThreads } } }`,
		&paths, client.Var("sel", map[string]any{"rulebook": "refunds", "since": "2026-11-01T00:00:00.185Z"}))
	require.Equal(t, 25, paths.RulebookPaths.ThreadsFinished)
	require.Equal(t, "issue_refund", *paths.RulebookPaths.UsualEnd)
	require.Equal(t, 20, paths.RulebookPaths.Thresholds.MinThreads)
	require.Len(t, paths.RulebookPaths.Paths, 1)
	require.Equal(t, "right", paths.RulebookPaths.Paths[0].Score)
	require.Equal(t, []string{"create_order", "take_payment", "issue_refund"}, paths.RulebookPaths.Paths[0].Steps)
	require.NotNil(t, paths.RulebookPaths.Warnings, "lists are never null")
	pathID := paths.RulebookPaths.Paths[0].ID

	// Too few threads: the service's message comes through as the error.
	err := c.Post(`query { rulebookPaths(selectors: {rulebook: "refunds"}, thresholds: {minThreads: 100}) { threadsFinished } }`, &paths)
	require.ErrorContains(t, err, "at least 100 are needed to judge paths")
	err = c.Post(`query { rulebookPaths(selectors: {since: "last week"}) { threadsFinished } }`, &paths)
	require.ErrorContains(t, err, "since must be an RFC 3339 time")

	var draft struct {
		RulebookDraft struct {
			Name     string
			Source   string
			Compiled string
			Exists   bool
			BasedOn  struct{ RightThreads int }
			Rules    []struct{ Name, Kind string }
			Backtest *struct {
				ThreadsEvaluated, WouldPass, WouldFail int
				Examples                               []struct {
					ThreadID string
					Added    []struct{ Rule, Message string }
				}
			}
		}
	}
	c.MustPost(`query($in: RulebookDraftInput!) { rulebookDraft(input: $in) {
		name source compiled exists basedOn { rightThreads } rules { name kind }
		backtest { threadsEvaluated wouldPass wouldFail examples { threadId added { rule message } } } } }`,
		&draft, client.Var("in", map[string]any{
			"name":      "refunds",
			"selectors": map[string]any{"rulebook": "refunds"},
			"decisions": []map[string]any{{"pathId": pathID, "decision": "right"}},
		}))
	d := draft.RulebookDraft
	require.Equal(t, "refunds", d.Name)
	require.True(t, d.Exists)
	require.Contains(t, d.Source, `rulebook("refunds"`)
	require.NotEmpty(t, d.Compiled)
	require.Equal(t, 25, d.BasedOn.RightThreads)
	require.NotEmpty(t, d.Rules)
	require.NotNil(t, d.Backtest)
	require.Equal(t, 25, d.Backtest.ThreadsEvaluated)
	require.Equal(t, 25, d.Backtest.WouldPass, "the draft passes the threads it was built from")

	err = c.Post(`query { rulebookDraft(input: {name: "Not A Name", selectors: {}}) { name } }`, &draft)
	require.ErrorContains(t, err, "Name the rulebook with lowercase letters")
	err = c.Post(`query { rulebookDraft(input: {name: "refunds", selectors: {}, decisions: [{pathId: "x", decision: "maybe"}]}) { name } }`, &draft)
	require.ErrorContains(t, err, "must be right or wrong")
}

func TestRulebookQueriesNeedReadPermissionAndTheService(t *testing.T) {
	c, _ := newRulebookClient(t, []string{"not-a-role"}, true)
	var resp map[string]any
	err := c.Post(`query { rulebookResults(name: "refunds") { version } }`, &resp)
	require.ErrorContains(t, err, "You don't have permission to read rulebooks")
	err = c.Post(`query { rulebookPaths(selectors: {}) { threadsFinished } }`, &resp)
	require.ErrorContains(t, err, "You don't have permission to read rulebooks")

	c, _ = newRulebookClient(t, []string{"viewer"}, false)
	err = c.Post(`query { rulebookResults(name: "refunds") { version } }`, &resp)
	require.ErrorContains(t, err, "Rulebooks aren't available on this engine")
}

// rulebookByID adds id lookups across companies, for public and private rulebooks.
type rulebookByID struct{ rulebookStore }

func (rulebookByID) GetByID(_ context.Context, id string) (*domain.StoredRulebook, error) {
	live := 1
	switch id {
	case "c1":
		return &domain.StoredRulebook{ID: "c1", Name: "refunds", CompanyID: "co-1", TeamID: "team-1", LatestVersion: 2, LiveVersion: &live}, nil
	case "other-team":
		return &domain.StoredRulebook{ID: "other-team", Name: "billing", CompanyID: "co-1", TeamID: "team-2", LatestVersion: 1, LiveVersion: &live}, nil
	case "theirs-public":
		return &domain.StoredRulebook{ID: "c1", Name: "refunds", CompanyID: "co-2", TeamID: "team-co2", LatestVersion: 2, IsPublic: true}, nil
	case "theirs-private":
		return &domain.StoredRulebook{ID: "x", Name: "secret", CompanyID: "co-2", TeamID: "team-co2", LatestVersion: 1}, nil
	case "deleted":
		return &domain.StoredRulebook{ID: "d", Name: "gone", CompanyID: "co-1", TeamID: "team-1", LatestVersion: 1, IsDeleted: true}, nil
	}
	return nil, sharedErrors.ErrRulebookNotFound
}

func (b rulebookByID) GetRulebookAndVersionByID(ctx context.Context, id string, version int) (*domain.StoredRulebook, *domain.StoredRulebookVersion, error) {
	c, err := b.GetByID(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	vNum := version
	if vNum == -1 {
		vNum = c.LatestVersion
	} else if vNum == 0 {
		if c.LiveVersion != nil && *c.LiveVersion > 0 {
			vNum = *c.LiveVersion
		} else {
			vNum = c.LatestVersion
		}
	}
	if vNum < 1 || vNum > c.LatestVersion {
		return c, nil, sharedErrors.ErrRulebookNotFound
	}
	return c, &domain.StoredRulebookVersion{RulebookID: c.ID, Version: vNum}, nil
}

func (rulebookByID) GetImporters(context.Context, string, string) (*domain.RulebookReach, error) {
	return &domain.RulebookReach{
		FollowingLatest: []domain.RulebookImporter{{Name: "orders", Version: 3, Status: "live"}},
		HiddenImporters: 2,
	}, nil
}

func TestRulebookReadsByID(t *testing.T) {
	loader, err := rbac.NewEmbeddedLoader()
	require.NoError(t, err)
	r := &Resolver{logger: zap.NewNop()}
	r.SetRulebooks(service.NewRulebookAPIService(rulebookByID{}, nil, nil, &threadHistory{}, zap.NewNop()), loader)
	srv := handler.NewDefaultServer(generated.NewExecutableSchema(generated.Config{Resolvers: r}))
	c := client.New(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		ctx := context.WithValue(req.Context(), sharedauth.CtxUserID, "user-1")
		ctx = context.WithValue(ctx, sharedauth.CtxCompanyID, "co-1")
		ctx = context.WithValue(ctx, sharedauth.CtxRoles, []string{"viewer"})
		ctx = context.WithValue(ctx, sharedauth.CtxTeamID, "team-1")
		srv.ServeHTTP(w, req.WithContext(ctx))
	}))

	var resp struct {
		Rulebook struct {
			Rulebook struct {
				Name    string
				IsOwner bool
			}
			Version struct{ Version int }
			Reach   struct {
				FollowingLatest []struct{ Name string }
				HiddenImporters int
			}
		}
	}
	c.MustPost(`{ rulebook(id: "c1", status: "live") { rulebook { name isOwner } version { version } reach { followingLatest { name } hiddenImporters } } }`, &resp)
	require.True(t, resp.Rulebook.Rulebook.IsOwner)
	require.Equal(t, 1, resp.Rulebook.Version.Version)
	require.Equal(t, "orders", resp.Rulebook.Reach.FollowingLatest[0].Name)
	require.Equal(t, 2, resp.Rulebook.Reach.HiddenImporters)

	c.MustPost(`{ rulebook(id: "theirs-public") { rulebook { name isOwner } version { version } } }`, &resp)
	require.False(t, resp.Rulebook.Rulebook.IsOwner, "another company's public rulebook can be read, not owned")
	require.Equal(t, 2, resp.Rulebook.Version.Version)

	err = c.Post(`{ rulebook(id: "other-team") { version { version } } }`, &resp)
	require.ErrorContains(t, err, "belongs to another team")
	err = c.Post(`{ rulebook(id: "theirs-private") { version { version } } }`, &resp)
	require.ErrorContains(t, err, "This rulebook is private")
	err = c.Post(`{ rulebook(id: "deleted") { version { version } } }`, &resp)
	require.ErrorContains(t, err, "Rulebook not found")
	err = c.Post(`{ rulebook { version { version } } }`, &resp)
	require.ErrorContains(t, err, "Give the rulebook's id or name")
	err = c.Post(`{ rulebook(id: "c1", status: "draft") { version { version } } }`, &resp)
	require.ErrorContains(t, err, `status can only be \"live\"`)
}

func TestTeamScopingHelpersAndChildResolvers(t *testing.T) {
	r := &Resolver{logger: zap.NewNop()}
	tr := &teamResolver{r}

	nonAdminCtx := context.WithValue(context.Background(), sharedauth.CtxUserID, "user-1")
	nonAdminCtx = context.WithValue(nonAdminCtx, sharedauth.CtxCompanyID, "co-1")
	nonAdminCtx = context.WithValue(nonAdminCtx, sharedauth.CtxRoles, []string{"member"})
	nonAdminCtx = context.WithValue(nonAdminCtx, sharedauth.CtxTeamID, "team-1")
	nonAdminCtx = context.WithValue(nonAdminCtx, sharedauth.CtxSeesAllTeams, false)

	otherTeam := &generated.Team{ID: "team-2", Name: "Other", Slug: "other"}
	members, err := tr.teamMembers(nonAdminCtx, otherTeam)
	require.NoError(t, err)
	require.Empty(t, members)
	sas, err := tr.teamServiceAccounts(nonAdminCtx, otherTeam)
	require.NoError(t, err)
	require.Empty(t, sas)
	rbs, err := tr.teamRulebooks(nonAdminCtx, otherTeam)
	require.NoError(t, err)
	require.Empty(t, rbs)
	pts, err := tr.teamProfileTypes(nonAdminCtx, otherTeam)
	require.NoError(t, err)
	require.Empty(t, pts)

	// Non-admin team filter matching another team narrows scope to empty.
	otherFilter := "team-2"
	filteredNonAdmin, err := r.applyTeamFilter(nonAdminCtx, "co-1", &otherFilter)
	require.NoError(t, err)
	scope := postgres.TeamScopeFromContext(filteredNonAdmin)
	require.False(t, scope.All)
	require.Empty(t, scope.TeamIDs)

	// Non-admin team filter matching own team preserves own scope.
	ownFilter := "team-1"
	filteredOwn, err := r.applyTeamFilter(nonAdminCtx, "co-1", &ownFilter)
	require.NoError(t, err)
	scopeOwn := postgres.TeamScopeFromContext(filteredOwn)
	require.False(t, scopeOwn.All)
	require.Equal(t, []string{"team-1"}, scopeOwn.TeamIDs)

	// Admin team filter narrows to the requested team.
	adminCtx := context.WithValue(context.Background(), sharedauth.CtxRoles, []string{"admin"})
	adminCtx = context.WithValue(adminCtx, sharedauth.CtxSeesAllTeams, true)
	filteredAdmin, err := r.applyTeamFilter(adminCtx, "co-1", &otherFilter)
	require.NoError(t, err)
	scopeAdmin := postgres.TeamScopeFromContext(filteredAdmin)
	require.False(t, scopeAdmin.All)
	require.Equal(t, []string{"team-2"}, scopeAdmin.TeamIDs)

	// Thread team filter intersects non-admin caller's team with the searched team
	// so they only see threads their team was invited to / participates in.
	threadCross, err := r.applyThreadTeamFilter(nonAdminCtx, "co-1", &otherFilter)
	require.NoError(t, err)
	threadCrossScope := postgres.TeamScopeFromContext(threadCross)
	require.False(t, threadCrossScope.All)
	require.Equal(t, []string{"team-1"}, threadCrossScope.TeamIDs)
	require.Equal(t, []string{"team-2"}, threadCrossScope.RequiredTeamIDs)

	threadAdmin, err := r.applyThreadTeamFilter(adminCtx, "co-1", &otherFilter)
	require.NoError(t, err)
	threadAdminScope := postgres.TeamScopeFromContext(threadAdmin)
	require.False(t, threadAdminScope.All)
	require.Equal(t, []string{"team-2"}, threadAdminScope.TeamIDs)
	require.Empty(t, threadAdminScope.RequiredTeamIDs)
}

func TestVersionRulesReadsStoredAtThreadEndAsThreadEvent(t *testing.T) {
	rules := versionRules(json.RawMessage(`{"rules":[
		{"name":"legacy","on":[],"before":[],"atThreadEnd":true,"severity":"minor"},
		{"name":"current","on":["pay","$thread.cancelled"],"before":[],"severity":"major"}
	]}`))
	if len(rules) != 2 {
		t.Fatalf("got %d rules", len(rules))
	}
	if got := strings.Join(rules[0].On, ","); got != "$thread.*" {
		t.Fatalf("legacy rule on = %q", got)
	}
	if got := strings.Join(rules[1].On, ","); got != "pay,$thread.cancelled" {
		t.Fatalf("current rule on = %q", got)
	}
}

type stubEntityProfileRepo struct {
	sharedrepo.EntityProfileRepository
	profile *shareddomain.EntityProfile
	pType   *shareddomain.EntityProfileType
	err     error
}

func (s *stubEntityProfileRepo) GetProfileWithTypeByID(context.Context, string, string) (*shareddomain.EntityProfile, *shareddomain.EntityProfileType, error) {
	return s.profile, s.pType, s.err
}

type stubEntityProfileTypeRepo struct {
	sharedrepo.EntityProfileTypeRepository
	pType *shareddomain.EntityProfileType
	err   error
}

func (s *stubEntityProfileTypeRepo) GetProfileTypeByID(context.Context, string) (*shareddomain.EntityProfileType, error) {
	return s.pType, s.err
}

func TestTeamRBACOAuthPreloadedTeamsAndProfileSecurity(t *testing.T) {
	loader, err := rbac.NewEmbeddedLoader()
	require.NoError(t, err)
	r := &Resolver{logger: zap.NewNop(), rbac: loader}
	qr := &queryResolver{r}
	tr := &teamResolver{r}
	thr := &threadResolver{r}

	makeCtx := func(roles []string, teamID string, seesAll, oauth bool) context.Context {
		ctx := context.WithValue(context.Background(), sharedauth.CtxUserID, "user-1")
		ctx = context.WithValue(ctx, sharedauth.CtxCompanyID, "co-1")
		ctx = context.WithValue(ctx, sharedauth.CtxRoles, roles)
		ctx = context.WithValue(ctx, sharedauth.CtxTeamID, teamID)
		ctx = context.WithValue(ctx, sharedauth.CtxSeesAllTeams, seesAll)
		if oauth {
			ctx = context.WithValue(ctx, sharedauth.CtxOAuthAccess, true)
		}
		return ctx
	}

	// 1. OAuth access tokens are rejected on listTeams and getTeam.
	oauthCtx := makeCtx([]string{"admin"}, "team-1", true, true)
	_, err = qr.listTeams(oauthCtx, nil)
	require.ErrorContains(t, err, "OAuth scope")
	idArg := "team-1"
	_, err = qr.getTeam(oauthCtx, &idArg, nil)
	require.ErrorContains(t, err, "OAuth scope")

	// 2. Team.* child resolvers enforce RBAC permissions.
	ownTeam := &generated.Team{ID: "team-1", Name: "Team 1", Slug: "team-1"}
	viewerCtx := makeCtx([]string{"viewer"}, "team-1", false, false)
	_, err = tr.teamServiceAccounts(viewerCtx, ownTeam)
	require.ErrorContains(t, err, "Insufficient permissions")
	_, err = tr.teamMembers(viewerCtx, ownTeam)
	require.NoError(t, err)
	_, err = tr.teamRulebooks(viewerCtx, ownTeam)
	require.NoError(t, err)
	_, err = tr.teamProfileTypes(viewerCtx, ownTeam)
	require.NoError(t, err)

	svcCtx := makeCtx([]string{"standard_service"}, "team-1", false, false)
	_, err = tr.teamMembers(svcCtx, ownTeam)
	require.ErrorContains(t, err, "Insufficient permissions")
	_, err = tr.teamServiceAccounts(svcCtx, ownTeam)
	require.ErrorContains(t, err, "Insufficient permissions")
	_, err = tr.teamRulebooks(svcCtx, ownTeam)
	require.ErrorContains(t, err, "Insufficient permissions")
	_, err = tr.teamProfileTypes(svcCtx, ownTeam)
	require.NoError(t, err)

	// 3. threadTeams returns preloaded obj.Teams directly (including empty non-nil) without hitting DB.
	preloaded := &domain.Thread{
		ID:    "th-1",
		Teams: []teams.TeamRef{{ID: "team-1", Name: "Team 1", Slug: "team-1"}},
	}
	gotTeams, err := thr.threadTeams(viewerCtx, preloaded)
	require.NoError(t, err)
	require.Len(t, gotTeams, 1)
	require.Equal(t, "team-1", gotTeams[0].ID)

	// 4. DeliveryHealth returns nil, nil (never fake score 55) on missing/mismatched/other-team profileType.
	metricsRepo := postgres.NewMetricsRepository(nil, zap.NewNop())
	r.metricsRepo = metricsRepo
	r.entityProfileTypeRepo = &stubEntityProfileTypeRepo{err: sharedErrors.ErrEntityProfileTypeNotFound}
	epr := &entityProfileResolver{r}

	val, err := epr.DeliveryHealth(viewerCtx, &generated.EntityProfile{ID: "ep-1", CompanyID: "co-1", ProfileTypeID: "pt-missing"}, nil)
	require.NoError(t, err)
	require.Nil(t, val)
	_, cached := metricsRepo.GetCachedEntityMetrics(viewerCtx, "ep-1", "7d", "delivery_health_v3_daily_outcomes_"+time.Now().UTC().Format("2006-01-02"))
	require.False(t, cached, "missing profileType must never cache fake score 55")

	// Cross-team preloaded profileType is also rejected cleanly.
	val, err = epr.DeliveryHealth(viewerCtx, &generated.EntityProfile{
		ID:        "ep-2",
		CompanyID: "co-1",
		ProfileType: &generated.EntityProfileType{
			ID:        "pt-b",
			CompanyID: "co-1",
			Type:      []string{"customer_id"},
			Team:      &generated.TeamRef{ID: "team-2"},
		},
	}, nil)
	require.NoError(t, err)
	require.Nil(t, val)

	// 5. EntityProfileHistory fails closed when profileType is missing or belongs to another team.
	r.entityProfileRepo = &stubEntityProfileRepo{
		profile: &shareddomain.EntityProfile{ID: "ep-1", CompanyID: "co-1", ProfileTypeID: "pt-b", RefKey: "cust-1"},
		pType:   &shareddomain.EntityProfileType{ID: "pt-b", CompanyID: "co-1", TeamID: "team-2", Type: []string{"customer_id"}},
	}
	_, err = qr.EntityProfileHistory(viewerCtx, "ep-1", nil, nil, nil, nil, nil)
	require.ErrorContains(t, err, "belongs to another team")

	r.entityProfileRepo = &stubEntityProfileRepo{
		profile: &shareddomain.EntityProfile{ID: "ep-1", CompanyID: "co-1", ProfileTypeID: "pt-b", RefKey: "cust-1"},
	}
	_, err = qr.EntityProfileHistory(viewerCtx, "ep-1", nil, nil, nil, nil, nil)
	require.Error(t, err)
}
