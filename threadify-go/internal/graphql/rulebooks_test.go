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
	sharedErrors "threadify-go/shared/errors"
	"threadify-go/shared/rbac"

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

func (rulebookStore) GetByNameAndCompany(_ context.Context, name, companyID string) (*domain.Contract, error) {
	if name != "refunds" || companyID != "co-1" {
		return nil, sharedErrors.ErrContractNotFound
	}
	live := 1
	return &domain.Contract{ID: "c1", Name: "refunds", CompanyID: "co-1", LatestVersion: 2, LiveVersion: &live}, nil
}

func (rulebookStore) GetVersion(_ context.Context, contractID string, version int) (*domain.ContractVersion, error) {
	if contractID != "c1" || version < 1 || version > 2 {
		return nil, sharedErrors.ErrContractNotFound
	}
	return &domain.ContractVersion{ContractID: contractID, Version: version}, nil
}

func (s rulebookStore) GetLatestVersion(ctx context.Context, contractID string) (*domain.ContractVersion, error) {
	return s.GetVersion(ctx, contractID, 2)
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
			Thread: &domain.Thread{ID: fmt.Sprintf("t-%02d", i), ContractName: "refunds", Status: domain.ThreadStatusCompleted},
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
		&paths, client.Var("sel", map[string]any{"contract": "refunds", "since": "2026-11-01T00:00:00.185Z"}))
	require.Equal(t, 25, paths.RulebookPaths.ThreadsFinished)
	require.Equal(t, "issue_refund", *paths.RulebookPaths.UsualEnd)
	require.Equal(t, 20, paths.RulebookPaths.Thresholds.MinThreads)
	require.Len(t, paths.RulebookPaths.Paths, 1)
	require.Equal(t, "right", paths.RulebookPaths.Paths[0].Score)
	require.Equal(t, []string{"create_order", "take_payment", "issue_refund"}, paths.RulebookPaths.Paths[0].Steps)
	require.NotNil(t, paths.RulebookPaths.Warnings, "lists are never null")
	pathID := paths.RulebookPaths.Paths[0].ID

	// Too few threads: the service's message comes through as the error.
	err := c.Post(`query { rulebookPaths(selectors: {contract: "refunds"}, thresholds: {minThreads: 100}) { threadsFinished } }`, &paths)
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
			"selectors": map[string]any{"contract": "refunds"},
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

func (rulebookByID) GetByID(_ context.Context, id string) (*domain.Contract, error) {
	live := 1
	switch id {
	case "c1":
		return &domain.Contract{ID: "c1", Name: "refunds", CompanyID: "co-1", LatestVersion: 2, LiveVersion: &live}, nil
	case "theirs-public":
		return &domain.Contract{ID: "c1", Name: "refunds", CompanyID: "co-2", LatestVersion: 2, IsPublic: true}, nil
	case "theirs-private":
		return &domain.Contract{ID: "x", Name: "secret", CompanyID: "co-2", LatestVersion: 1}, nil
	case "deleted":
		return &domain.Contract{ID: "d", Name: "gone", CompanyID: "co-1", LatestVersion: 1, IsDeleted: true}, nil
	}
	return nil, sharedErrors.ErrContractNotFound
}

func (rulebookByID) GetImporters(context.Context, string, string) (*domain.RulebookReach, error) {
	return &domain.RulebookReach{FollowingLatest: []domain.RulebookImporter{{Name: "orders", Version: 3, Status: "live"}}}, nil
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
		srv.ServeHTTP(w, req.WithContext(ctx))
	}))

	var resp struct {
		Rulebook struct {
			Rulebook struct {
				Name    string
				IsOwner bool
			}
			Version struct{ Version int }
			Reach   struct{ FollowingLatest []struct{ Name string } }
		}
	}
	c.MustPost(`{ rulebook(id: "c1", status: "live") { rulebook { name isOwner } version { version } reach { followingLatest { name } } } }`, &resp)
	require.True(t, resp.Rulebook.Rulebook.IsOwner)
	require.Equal(t, 1, resp.Rulebook.Version.Version)
	require.Equal(t, "orders", resp.Rulebook.Reach.FollowingLatest[0].Name)

	c.MustPost(`{ rulebook(id: "theirs-public") { rulebook { name isOwner } version { version } } }`, &resp)
	require.False(t, resp.Rulebook.Rulebook.IsOwner, "another company's public rulebook can be read, not owned")
	require.Equal(t, 2, resp.Rulebook.Version.Version)

	err = c.Post(`{ rulebook(id: "theirs-private") { version { version } } }`, &resp)
	require.ErrorContains(t, err, "This rulebook is private")
	err = c.Post(`{ rulebook(id: "deleted") { version { version } } }`, &resp)
	require.ErrorContains(t, err, "Rulebook not found")
	err = c.Post(`{ rulebook { version { version } } }`, &resp)
	require.ErrorContains(t, err, "Give the rulebook's id or name")
	err = c.Post(`{ rulebook(id: "c1", status: "draft") { version { version } } }`, &resp)
	require.ErrorContains(t, err, `status can only be \"live\"`)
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
