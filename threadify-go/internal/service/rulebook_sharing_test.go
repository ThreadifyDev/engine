package service

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	sharedauth "threadify-go/shared/auth"
	"threadify-go/shared/teams"

	"github.com/threadify/engine/internal/config"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/dto"
	"github.com/threadify/engine/pkg/rulebook"
)

// notifyingRulebookStore wraps teamAwareRulebookStore with contractMutateNotifier
// and rulebookSharingReader so tests exercise the live sharing cache and invalidation.
type notifyingRulebookStore struct {
	*teamAwareRulebookStore
	mu        sync.Mutex
	listeners []func()
	reads     int
}

func newNotifyingRulebookStore(teamMap map[string]*teams.Team) *notifyingRulebookStore {
	return &notifyingRulebookStore{
		teamAwareRulebookStore: &teamAwareRulebookStore{
			memoryRulebookStore: newMemoryRulebookStore(),
			teamsBySlug:         teamMap,
		},
	}
}

func (s *notifyingRulebookStore) OnMutate(fn func()) {
	s.mu.Lock()
	s.listeners = append(s.listeners, fn)
	s.mu.Unlock()
}

func (s *notifyingRulebookStore) notify() {
	s.mu.Lock()
	fns := append(([]func())(nil), s.listeners...)
	s.mu.Unlock()
	for _, fn := range fns {
		fn()
	}
}

func (s *notifyingRulebookStore) CreateContractWithVersion(ctx context.Context, c *domain.Contract, v *domain.ContractVersion) error {
	if c.TeamID != "" {
		for _, tm := range s.teamsBySlug {
			if tm.ID == c.TeamID {
				c.TeamName = tm.Name
				c.TeamSlug = tm.Slug
			}
		}
	}
	err := s.teamAwareRulebookStore.CreateContractWithVersion(ctx, c, v)
	if err == nil {
		s.notify()
	}
	return err
}

func (s *notifyingRulebookStore) UpdateAndCreateVersion(ctx context.Context, p domain.UpdateContractParams, v *domain.ContractVersion, replacePrevLive bool) (*domain.Contract, error) {
	c, err := s.teamAwareRulebookStore.UpdateAndCreateVersion(ctx, p, v, replacePrevLive)
	if err == nil {
		s.notify()
	}
	return c, err
}

func (s *notifyingRulebookStore) UpdateRulebookSharing(ctx context.Context, companyID, contractID, sharing string, teamIDs []string, actorID string) (*domain.Contract, []domain.RulebookImporter, error) {
	c, affected, err := s.teamAwareRulebookStore.UpdateRulebookSharing(ctx, companyID, contractID, sharing, teamIDs, actorID)
	if err == nil {
		s.notify()
	}
	return c, affected, err
}

func (s *notifyingRulebookStore) GetRulebookSharing(ctx context.Context, companyID, name string) (domain.RulebookSharingState, error) {
	s.mu.Lock()
	s.reads++
	s.mu.Unlock()
	c, err := s.GetByNameAndCompany(ctx, name, companyID)
	if err != nil {
		return domain.RulebookSharingState{}, err
	}
	return c.SharingState(), nil
}

func sharingTestCtx(teamID string, admin bool) context.Context {
	ctx := context.Background()
	if teamID != "" {
		ctx = context.WithValue(ctx, sharedauth.CtxTeamID, teamID)
	}
	ctx = context.WithValue(ctx, sharedauth.CtxSeesAllTeams, admin)
	return ctx
}

func simpleRulebookJS(name string, imports ...string) string {
	if len(imports) == 0 {
		return fmt.Sprintf(`const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook(%q, [buildRule("ok", { on: "take_payment", check() {} })]);`, name)
	}
	quoted := ""
	for i, imp := range imports {
		if i > 0 {
			quoted += ", "
		}
		quoted += fmt.Sprintf("%q", imp)
	}
	return fmt.Sprintf(`const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook(%q, [buildRule("ok", { on: "take_payment", check() {} })], { imports: [%s] });`, name, quoted)
}

func TestRulebookSharing_ImportPermissionsAndAdminNoBypass(t *testing.T) {
	store := newNotifyingRulebookStore(map[string]*teams.Team{
		"team-a": {ID: "team-a-id", Name: "Team A", Slug: "team-a"},
		"team-b": {ID: "team-b-id", Name: "Team B", Slug: "team-b"},
		"team-c": {ID: "team-c-id", Name: "Team C", Slug: "team-c"},
	})
	codeSvc := NewCodeRulebookService(store, memoryStepLog{}, zap.NewNop())
	api := NewRulebookAPIService(store, nil, codeSvc, &memoryBacktestReader{}, zap.NewNop())

	adminCtx := sharingTestCtx("", true)
	teamACtx := sharingTestCtx("team-a-id", false)
	teamBCtx := sharingTestCtx("team-b-id", false)
	teamCCtx := sharingTestCtx("team-c-id", false)

	// Team A publishes a private rulebook "base_a".
	st, resp := api.SyncRulebook(teamACtx, "u-a", "co", "u-a", SyncRulebookRequest{
		Compiled: simpleRulebookJS("base_a"),
		Publish:  true,
	})
	require.Equal(t, 200, st, "%v", resp)

	// 1. Team B cannot import private "base_a".
	st, resp = api.SyncRulebook(teamBCtx, "u-b", "co", "u-b", SyncRulebookRequest{
		Compiled: simpleRulebookJS("use_b", "base_a"),
		Publish:  true,
	})
	require.Equal(t, 403, st, "%v", resp)
	require.Contains(t, fmt.Sprint(resp), "base_a is no longer shared with your team. Remove the import to publish.")

	// 2. Admin does NOT bypass sharing: syncing Team B's rulebook importing private "base_a" is refused.
	st, resp = api.SyncRulebook(adminCtx, "admin", "co", "admin", SyncRulebookRequest{
		Compiled: simpleRulebookJS("use_b", "base_a"),
		Publish:  true,
		Team:     "team-b",
	})
	require.Equal(t, 403, st, "%v", resp)

	// 3. Non-admin cannot set sharing to "engine".
	st, _ = api.UpdateSharing(teamACtx, "co", "u-a", "base_a", UpdateRulebookSharingRequest{
		Sharing: domain.RulebookSharingEngine,
	})
	require.Equal(t, 403, st)

	// 4. Non-owner cannot change sharing.
	st, _ = api.UpdateSharing(teamBCtx, "co", "u-b", "base_a", UpdateRulebookSharingRequest{
		Sharing: domain.RulebookSharingTeams,
		Teams:   []string{"team-b"},
	})
	require.Equal(t, 403, st)

	// 5. Owning team shares "base_a" with Team B.
	st, resp = api.UpdateSharing(teamACtx, "co", "u-a", "base_a", UpdateRulebookSharingRequest{
		Sharing: domain.RulebookSharingTeams,
		Teams:   []string{"team-b"},
	})
	require.Equal(t, 200, st, "%v", resp)

	// Now Team B can sync & publish importing "base_a", while Team C is still refused.
	st, resp = api.SyncRulebook(teamBCtx, "u-b", "co", "u-b", SyncRulebookRequest{
		Compiled: simpleRulebookJS("use_b", "base_a"),
		Publish:  true,
	})
	require.Equal(t, 200, st, "%v", resp)

	st, _ = api.SyncRulebook(teamCCtx, "u-c", "co", "u-c", SyncRulebookRequest{
		Compiled: simpleRulebookJS("use_c", "base_a"),
		Publish:  true,
	})
	require.Equal(t, 403, st)

	// 6. Admin sets sharing to "engine"; now Team C can import "base_a" too.
	st, resp = api.UpdateSharing(adminCtx, "co", "admin", "base_a", UpdateRulebookSharingRequest{
		Sharing: domain.RulebookSharingEngine,
	})
	require.Equal(t, 200, st, "%v", resp)

	st, resp = api.SyncRulebook(teamCCtx, "u-c", "co", "u-c", SyncRulebookRequest{
		Compiled: simpleRulebookJS("use_c", "base_a"),
		Publish:  true,
	})
	require.Equal(t, 200, st, "%v", resp)
}

func TestRulebookSharing_TransitiveEdgeByEdge(t *testing.T) {
	store := newNotifyingRulebookStore(map[string]*teams.Team{
		"team-a": {ID: "team-a-id", Name: "Team A", Slug: "team-a"},
		"team-b": {ID: "team-b-id", Name: "Team B", Slug: "team-b"},
		"team-c": {ID: "team-c-id", Name: "Team C", Slug: "team-c"},
	})
	codeSvc := NewCodeRulebookService(store, memoryStepLog{}, zap.NewNop())
	api := NewRulebookAPIService(store, nil, codeSvc, &memoryBacktestReader{}, zap.NewNop())

	teamACtx := sharingTestCtx("team-a-id", false)
	teamBCtx := sharingTestCtx("team-b-id", false)
	teamCCtx := sharingTestCtx("team-c-id", false)

	// Team C publishes "z" and shares with Team B ONLY (not Team A).
	st, _ := api.SyncRulebook(teamCCtx, "u-c", "co", "u-c", SyncRulebookRequest{Compiled: simpleRulebookJS("z"), Publish: true})
	require.Equal(t, 200, st)
	st, _ = api.UpdateSharing(teamCCtx, "co", "u-c", "z", UpdateRulebookSharingRequest{Sharing: domain.RulebookSharingTeams, Teams: []string{"team-b"}})
	require.Equal(t, 200, st)

	// Team B publishes "y" importing "z", and shares "y" with Team A.
	st, resp := api.SyncRulebook(teamBCtx, "u-b", "co", "u-b", SyncRulebookRequest{Compiled: simpleRulebookJS("y", "z"), Publish: true})
	require.Equal(t, 200, st, "%v", resp)
	st, _ = api.UpdateSharing(teamBCtx, "co", "u-b", "y", UpdateRulebookSharingRequest{Sharing: domain.RulebookSharingTeams, Teams: []string{"team-a"}})
	require.Equal(t, 200, st)

	// Team A publishes "x" importing "y": edges x(A)->y(B) and y(B)->z(C) are BOTH valid!
	st, resp = api.SyncRulebook(teamACtx, "u-a", "co", "u-a", SyncRulebookRequest{Compiled: simpleRulebookJS("x", "y"), Publish: true})
	require.Equal(t, 200, st, "%v", resp)

	// Starting a thread under "x" succeeds.
	_, _, err := codeSvc.Resolve(context.Background(), "x", 0, "co")
	require.NoError(t, err)

	// Now Team C unshares "z" from Team B.
	st, raw := api.UpdateSharing(teamCCtx, "co", "u-c", "z", UpdateRulebookSharingRequest{Sharing: domain.RulebookSharingPrivate})
	require.Equal(t, 200, st)
	shareResp := raw.(UpdateRulebookSharingResponse)
	require.Len(t, shareResp.AffectedImporters, 1)
	require.Equal(t, "y", shareResp.AffectedImporters[0].Name)

	// Starting a thread under "x" now fails because transitive edge y -> z is no longer shared with Team B.
	_, _, err = codeSvc.Resolve(context.Background(), "x", 0, "co")
	require.Error(t, err)
	require.Contains(t, err.Error(), "y imports z, which is no longer shared with team Team B.")

	// Publishing a new version of "x" also fails on the broken transitive edge.
	st, resp = api.SyncRulebook(teamACtx, "u-a", "co", "u-a", SyncRulebookRequest{
		Compiled: simpleRulebookJS("x", "y") + "\n// v2",
		Publish:  true,
	})
	require.Equal(t, 403, st, "%v", resp)
	require.Contains(t, fmt.Sprint(resp), "y imports z, which is no longer shared with team Team B.")
}

func TestRulebookSharing_UnshareLifecycleCacheAndRunningThreads(t *testing.T) {
	store := newNotifyingRulebookStore(map[string]*teams.Team{
		"team-a": {ID: "team-a-id", Name: "Team A", Slug: "team-a"},
		"team-b": {ID: "team-b-id", Name: "Team B", Slug: "team-b"},
		"team-c": {ID: "team-c-id", Name: "Team C", Slug: "team-c"},
	})
	codeSvc := NewCodeRulebookService(store, memoryStepLog{}, zap.NewNop())
	api := NewRulebookAPIService(store, nil, codeSvc, &memoryBacktestReader{}, zap.NewNop())

	adminCtx := sharingTestCtx("", true)
	teamACtx := sharingTestCtx("team-a-id", false)
	teamBCtx := sharingTestCtx("team-b-id", false)
	teamCCtx := sharingTestCtx("team-c-id", false)

	// Team A publishes "shared_base" v1 and admin shares it engine-wide.
	st, _ := api.SyncRulebook(teamACtx, "u-a", "co", "u-a", SyncRulebookRequest{Compiled: simpleRulebookJS("shared_base"), Publish: true})
	require.Equal(t, 200, st)
	st, _ = api.UpdateSharing(adminCtx, "co", "admin", "shared_base", UpdateRulebookSharingRequest{Sharing: domain.RulebookSharingEngine})
	require.Equal(t, 200, st)

	// Team B and Team C both import "shared_base" (Team C pins v1 to test immutable bundleCache invalidation!).
	st, _ = api.SyncRulebook(teamBCtx, "u-b", "co", "u-b", SyncRulebookRequest{Compiled: simpleRulebookJS("app_b", "shared_base"), Publish: true})
	require.Equal(t, 200, st)
	st, _ = api.SyncRulebook(teamCCtx, "u-c", "co", "u-c", SyncRulebookRequest{Compiled: simpleRulebookJS("app_c", "shared_base@1"), Publish: true})
	require.Equal(t, 200, st)
	// Team C also creates a v2 draft and publishes it so v1 becomes 'replaced', and creates a v3 draft then archives v3.
	st, _ = api.SyncRulebook(teamCCtx, "u-c", "co", "u-c", SyncRulebookRequest{Compiled: simpleRulebookJS("app_c", "shared_base@1") + "\n// v2", Publish: true})
	require.Equal(t, 200, st)
	st, _ = api.SyncRulebook(teamCCtx, "u-c", "co", "u-c", SyncRulebookRequest{Compiled: simpleRulebookJS("app_c", "shared_base@1") + "\n// v3", Publish: false})
	require.Equal(t, 200, st)
	st, _ = api.TransitionStatus(teamCCtx, "co", "u-c", "app_c", 3, domain.ContractVersionStatusArchived)
	require.Equal(t, 200, st)

	// Warm caches with a thread start under app_c v2 (pinned -> immutable bundleCache entry!).
	verC, _, err := codeSvc.Resolve(context.Background(), "app_c", 2, "co")
	require.NoError(t, err)
	require.Equal(t, 2, verC)

	// Hot-path second start hits sharingCache without extra DB reads.
	readsBefore := store.reads
	_, _, err = codeSvc.Resolve(context.Background(), "app_c", 2, "co")
	require.NoError(t, err)
	require.Equal(t, readsBefore, store.reads, "hot path start should use cached sharing state")

	// Existing running thread pinned to app_c v2.
	runningThread := &domain.Thread{ID: "th-running", CompanyID: "co", ContractName: "app_c", ContractVersion: &verC}

	// Narrow "shared_base" from engine -> teams:[team-b]. Team C loses access; Team B keeps access.
	st, raw := api.UpdateSharing(teamACtx, "co", "u-a", "shared_base", UpdateRulebookSharingRequest{
		Sharing: domain.RulebookSharingTeams,
		Teams:   []string{"team-b"},
	})
	require.Equal(t, 200, st, "%v", raw)
	shareResp := raw.(UpdateRulebookSharingResponse)
	// Only active version (v2 live) of app_c is reported; replaced v1 and archived v3 are ignored!
	require.Len(t, shareResp.AffectedImporters, 1)
	require.Equal(t, "app_c", shareResp.AffectedImporters[0].Name)
	require.Equal(t, 2, shareResp.AffectedImporters[0].Version)
	require.Equal(t, domain.ContractVersionStatusLive, shareResp.AffectedImporters[0].Status)

	// Team B's new threads still start.
	_, _, err = codeSvc.Resolve(context.Background(), "app_b", 0, "co")
	require.NoError(t, err)

	// Team C's new threads are IMMEDIATELY refused (even for cached pinned v2!) with the exact spec message.
	_, _, err = codeSvc.Resolve(context.Background(), "app_c", 2, "co")
	require.Error(t, err)
	require.Equal(t, "app_c imports shared_base, which is no longer shared with team Team C.", err.Error())

	// Already-running thread under app_c v2 continues evaluating via ForThread!
	bundle, err := codeSvc.ForThread(context.Background(), runningThread)
	require.NoError(t, err)
	require.NotNil(t, bundle)
	require.Len(t, bundle.Members, 2)

	// Team C cannot make replaced v1 live while it still imports shared_base.
	st, resp := api.TransitionStatus(teamCCtx, "co", "u-c", "app_c", 1, domain.ContractVersionStatusLive)
	require.Equal(t, 403, st, "%v", resp)
	require.Contains(t, fmt.Sprint(resp), "shared_base is no longer shared with your team. Remove the import to publish.")

	// Team C cannot sync a new version while keeping the import.
	st, resp = api.SyncRulebook(teamCCtx, "u-c", "co", "u-c", SyncRulebookRequest{
		Compiled: simpleRulebookJS("app_c", "shared_base@1") + "\n// v4",
		Publish:  true,
	})
	require.Equal(t, 403, st, "%v", resp)
	require.Contains(t, fmt.Sprint(resp), "shared_base is no longer shared with your team. Remove the import to publish.")

	// Removing the import lets Team C publish again, and new threads start!
	st, resp = api.SyncRulebook(teamCCtx, "u-c", "co", "u-c", SyncRulebookRequest{
		Compiled: simpleRulebookJS("app_c") + "\n// v4 without import",
		Publish:  true,
	})
	require.Equal(t, 200, st, "%v", resp)
	_, _, err = codeSvc.Resolve(context.Background(), "app_c", 0, "co")
	require.NoError(t, err)
}

func TestRulebookSharing_SharedReaderAndWriteRestrictions(t *testing.T) {
	store := newNotifyingRulebookStore(map[string]*teams.Team{
		"team-a": {ID: "team-a-id", Name: "Team A", Slug: "team-a"},
		"team-b": {ID: "team-b-id", Name: "Team B", Slug: "team-b"},
	})
	codeSvc := NewCodeRulebookService(store, memoryStepLog{}, zap.NewNop())
	reader := &memoryBacktestReader{threads: refundsCohort()}
	api := NewRulebookAPIService(store, nil, codeSvc, reader, zap.NewNop())
	contractSvc := NewContractService(store, nil, zap.NewNop())

	teamACtx := sharingTestCtx("team-a-id", false)
	teamBCtx := sharingTestCtx("team-b-id", false)

	// Team A publishes a private helper, a private secret, and a shared rulebook importing the private helper.
	st, _ := api.SyncRulebook(teamACtx, "u-a", "co", "u-a", SyncRulebookRequest{Compiled: simpleRulebookJS("helper_a"), Publish: true})
	require.Equal(t, 200, st)
	st, _ = api.SyncRulebook(teamACtx, "u-a", "co", "u-a", SyncRulebookRequest{Compiled: simpleRulebookJS("secret_a"), Publish: true})
	require.Equal(t, 200, st)
	sharedJS := simpleRulebookJS("shared_a", "helper_a")
	st, raw := api.SyncRulebook(teamACtx, "u-a", "co", "u-a", SyncRulebookRequest{Compiled: sharedJS, Publish: true})
	require.Equal(t, 200, st)
	sharedID := raw.(SyncRulebookResponse).Contract.ID

	// Before sharing, Team B cannot read shared_a.
	st, _ = api.GetRulebook(teamBCtx, "co", "shared_a", nil, "")
	require.Equal(t, 403, st)
	st, _ = contractSvc.GetContract(teamBCtx, sharedID, "co", nil)
	require.Equal(t, 403, st)

	// Team A shares shared_a with Team B.
	st, _ = api.UpdateSharing(teamACtx, "co", "u-a", "shared_a", UpdateRulebookSharingRequest{
		Sharing: domain.RulebookSharingTeams,
		Teams:   []string{"team-b"},
	})
	require.Equal(t, 200, st)

	// Team B can read shared_a via all read paths (GetRulebook, GetReach, GetContract, GetAllContractVersions, GetContractVersion, GetAllContracts).
	st, _ = api.GetRulebook(teamBCtx, "co", "shared_a", nil, "")
	require.Equal(t, 200, st)
	st, _ = api.GetReach(teamBCtx, "co", "shared_a")
	require.Equal(t, 200, st)
	st, _ = contractSvc.GetContract(teamBCtx, sharedID, "co", nil)
	require.Equal(t, 200, st)
	st, _ = contractSvc.GetAllContractVersions(teamBCtx, sharedID, "co", 20, 0)
	require.Equal(t, 200, st)
	st, _ = contractSvc.GetContractVersion(teamBCtx, sharedID, 1, "co")
	require.Equal(t, 200, st)
	st, listRaw := contractSvc.GetAllContracts(teamBCtx, "co", "", 50, 0)
	require.Equal(t, 200, st)
	listResp := listRaw.(dto.ContractListResponse)
	require.Len(t, listResp.Contracts, 1)
	require.Equal(t, "shared_a", listResp.Contracts[0].Name)

	// Team B can run `rule test` (BacktestRulebook) against shared_a (even though shared_a imports Team A's helper_a).
	st, resp := api.BacktestRulebook(teamBCtx, "co", BacktestRulebookRequest{Compiled: sharedJS})
	require.Equal(t, 200, st, "%v", resp)

	// Security: Team B CANNOT craft a modified candidate named "shared_a" that imports Team A's private "secret_a"!
	st, _ = api.BacktestRulebook(teamBCtx, "co", BacktestRulebookRequest{Compiled: simpleRulebookJS("shared_a", "secret_a")})
	require.Equal(t, 403, st)

	// Team B CANNOT mutate shared_a: sync, transition status, change sharing, or delete are all 403.
	st, _ = api.SyncRulebook(teamBCtx, "u-b", "co", "u-b", SyncRulebookRequest{Compiled: sharedJS + "\n// hijack", Publish: false})
	require.Equal(t, 403, st)
	st, _ = api.TransitionStatus(teamBCtx, "co", "u-b", "shared_a", 1, domain.ContractVersionStatusArchived)
	require.Equal(t, 403, st)
	st, _ = api.UpdateSharing(teamBCtx, "co", "u-b", "shared_a", UpdateRulebookSharingRequest{Sharing: domain.RulebookSharingPrivate})
	require.Equal(t, 403, st)
	st, _ = contractSvc.DeleteContract(teamBCtx, sharedID, "co")
	require.Equal(t, 403, st)
	st, _ = contractSvc.DeleteContractVersion(teamBCtx, sharedID, 1, "co")
	require.Equal(t, 403, st)
}

func TestRulebookSharing_DeleteGuards(t *testing.T) {
	store := newNotifyingRulebookStore(map[string]*teams.Team{
		"team-a": {ID: "team-a-id", Name: "Team A", Slug: "team-a"},
		"team-b": {ID: "team-b-id", Name: "Team B", Slug: "team-b"},
	})
	codeSvc := NewCodeRulebookService(store, memoryStepLog{}, zap.NewNop())
	api := NewRulebookAPIService(store, nil, codeSvc, &memoryBacktestReader{}, zap.NewNop())
	contractSvc := NewContractService(store, nil, zap.NewNop())

	teamACtx := sharingTestCtx("team-a-id", false)
	teamBCtx := sharingTestCtx("team-b-id", false)

	// Team A publishes target v1 (live), v2 (live -> v1 replaced), and v3 (draft).
	st, raw := api.SyncRulebook(teamACtx, "u-a", "co", "u-a", SyncRulebookRequest{Compiled: simpleRulebookJS("target"), Publish: true})
	require.Equal(t, 200, st)
	targetID := raw.(SyncRulebookResponse).Contract.ID
	st, _ = api.SyncRulebook(teamACtx, "u-a", "co", "u-a", SyncRulebookRequest{Compiled: simpleRulebookJS("target") + "\n// v2", Publish: true})
	require.Equal(t, 200, st)
	st, _ = api.SyncRulebook(teamACtx, "u-a", "co", "u-a", SyncRulebookRequest{Compiled: simpleRulebookJS("target") + "\n// v3", Publish: false})
	require.Equal(t, 200, st)

	// Same-team importer pins v1; Team B (after sharing) follows live.
	st, _ = api.SyncRulebook(teamACtx, "u-a", "co", "u-a", SyncRulebookRequest{Compiled: simpleRulebookJS("same_team_imp", "target@1"), Publish: true})
	require.Equal(t, 200, st)
	st, _ = api.UpdateSharing(teamACtx, "co", "u-a", "target", UpdateRulebookSharingRequest{Sharing: domain.RulebookSharingTeams, Teams: []string{"team-b"}})
	require.Equal(t, 200, st)
	st, _ = api.SyncRulebook(teamBCtx, "u-b", "co", "u-b", SyncRulebookRequest{Compiled: simpleRulebookJS("other_team_imp", "target"), Publish: true})
	require.Equal(t, 200, st)

	// Deleting target rulebook is refused with 409 + both active importers.
	st, body := contractSvc.DeleteContract(teamACtx, targetID, "co")
	require.Equal(t, 409, st)
	respMap := body.(map[string]any)
	require.Equal(t, "rulebook_has_importers", respMap["error"])
	importers := respMap["importers"].([]domain.RulebookImporter)
	require.Len(t, importers, 2)

	// Deleting v1 (pinned by same_team_imp) is refused with 409.
	st, body = contractSvc.DeleteContractVersion(teamACtx, targetID, 1, "co")
	require.Equal(t, 409, st)
	require.Equal(t, "rulebook_has_importers", body.(map[string]any)["error"])

	// Deleting live v2 (followed by other_team_imp) is refused with 409.
	st, body = contractSvc.DeleteContractVersion(teamACtx, targetID, 2, "co")
	require.Equal(t, 409, st)
	require.Equal(t, "rulebook_has_importers", body.(map[string]any)["error"])

	// Deleting unpinned non-live draft v3 succeeds with 200!
	st, _ = contractSvc.DeleteContractVersion(teamACtx, targetID, 3, "co")
	require.Equal(t, 200, st)

	// Remove the imports by publishing v2 without imports on both importers (old v1 becomes 'replaced', which doesn't block delete).
	st, _ = api.SyncRulebook(teamACtx, "u-a", "co", "u-a", SyncRulebookRequest{Compiled: simpleRulebookJS("same_team_imp") + "\n// clean", Publish: true})
	require.Equal(t, 200, st)
	st, _ = api.SyncRulebook(teamBCtx, "u-b", "co", "u-b", SyncRulebookRequest{Compiled: simpleRulebookJS("other_team_imp") + "\n// clean", Publish: true})
	require.Equal(t, 200, st)

	// Now deleting target succeeds!
	st, _ = contractSvc.DeleteContract(teamACtx, targetID, "co")
	require.Equal(t, 200, st)
}

func TestRulebookSharing_StartThreadForIngestionRefusesUnsharedImport(t *testing.T) {
	store := newNotifyingRulebookStore(map[string]*teams.Team{
		"team-a": {ID: "team-a-id", Name: "Team A", Slug: "team-a"},
		"team-b": {ID: "team-b-id", Name: "Team B", Slug: "team-b"},
	})
	codeSvc := NewCodeRulebookService(store, memoryStepLog{}, zap.NewNop())
	api := NewRulebookAPIService(store, nil, codeSvc, &memoryBacktestReader{}, zap.NewNop())

	teamACtx := sharingTestCtx("team-a-id", false)
	teamBCtx := sharingTestCtx("team-b-id", false)

	// Team A publishes "base", shares with Team B; Team B publishes "checkout" importing "base".
	st, _ := api.SyncRulebook(teamACtx, "u-a", "co", "u-a", SyncRulebookRequest{Compiled: simpleRulebookJS("base"), Publish: true})
	require.Equal(t, 200, st)
	st, _ = api.UpdateSharing(teamACtx, "co", "u-a", "base", UpdateRulebookSharingRequest{Sharing: domain.RulebookSharingTeams, Teams: []string{"team-b"}})
	require.Equal(t, 200, st)
	st, _ = api.SyncRulebook(teamBCtx, "u-b", "co", "u-b", SyncRulebookRequest{Compiled: simpleRulebookJS("checkout", "base"), Publish: true})
	require.Equal(t, 200, st)

	// Unshare "base".
	st, _ = api.UpdateSharing(teamACtx, "co", "u-a", "base", UpdateRulebookSharingRequest{Sharing: domain.RulebookSharingPrivate})
	require.Equal(t, 200, st)

	// Minimal ThreadService exercising StartThreadForIngestion (the exact path used by OTel and Fused connectors).
	threadSvc := &ThreadService{
		planService:   noopPlanService{},
		codeRulebooks: codeSvc,
		logger:        zap.NewNop(),
	}
	resp := threadSvc.StartThreadForIngestion(context.Background(), &domain.StartThreadCmd{
		Action:       ActionStartThread,
		ContractName: "checkout",
		Role:         "owner",
	}, "svc-b", "co")
	require.Equal(t, StepStatusError, resp.Status)
	require.Equal(t, "Failed to load rulebook: checkout imports base, which is no longer shared with team Team B.", resp.Message)
}

type noopPlanService struct{}

func (noopPlanService) CheckCompany(context.Context, string) error { return nil }
func (noopPlanService) EnforceRulebooks(context.Context, string) error { return nil }
func (noopPlanService) EnforceWorkflows(context.Context, string) error { return nil }
func (noopPlanService) EnforceThreads(context.Context, string) error { return nil }
func (noopPlanService) EnforceUsers(context.Context, string) error { return nil }
func (noopPlanService) EnforceServiceAccounts(context.Context, string) error { return nil }
func (noopPlanService) EnforceRetentionDays(context.Context, string, int) (int, error) { return 0, nil }

// Compile-time check that *rulebook.Bundle is referenced properly.
var _ *rulebook.Bundle

func TestRulebookSharing_DeprecationWarningsAndImpact(t *testing.T) {
	store := newNotifyingRulebookStore(map[string]*teams.Team{
		"team-a": {ID: "team-a-id", Name: "Team A", Slug: "team-a"},
		"team-b": {ID: "team-b-id", Name: "Team B", Slug: "team-b"},
	})
	codeSvc := NewCodeRulebookService(store, memoryStepLog{}, zap.NewNop())
	api := NewRulebookAPIService(store, nil, codeSvc, &memoryBacktestReader{threads: refundsCohort()}, zap.NewNop())

	teamACtx := sharingTestCtx("team-a-id", false)
	teamBCtx := sharingTestCtx("team-b-id", false)

	// Team A publishes "legacy_base" and shares with Team B.
	st, _ := api.SyncRulebook(teamACtx, "u-a", "co", "u-a", SyncRulebookRequest{Compiled: simpleRulebookJS("legacy_base"), Publish: true})
	require.Equal(t, 200, st)
	st, _ = api.UpdateSharing(teamACtx, "co", "u-a", "legacy_base", UpdateRulebookSharingRequest{
		Sharing: domain.RulebookSharingTeams,
		Teams:   []string{"team-b"},
	})
	require.Equal(t, 200, st)

	// Validation on SetDeprecation: non-owner 403, empty message 400, bad date 400.
	st, _ = api.SetDeprecation(teamBCtx, "co", "u-b", "legacy_base", SetRulebookDeprecationRequest{Message: "nope"})
	require.Equal(t, 403, st)
	st, _ = api.SetDeprecation(teamACtx, "co", "u-a", "legacy_base", SetRulebookDeprecationRequest{Message: "   "})
	require.Equal(t, 400, st)
	badDate := "31-01-2027"
	st, _ = api.SetDeprecation(teamACtx, "co", "u-a", "legacy_base", SetRulebookDeprecationRequest{Message: "Use v2", Date: &badDate})
	require.Equal(t, 400, st)

	// Owner deprecates "legacy_base" with message and date.
	depDate := "2027-01-31"
	st, depRaw := api.SetDeprecation(teamACtx, "co", "u-a", "legacy_base", SetRulebookDeprecationRequest{
		Message: "Use refunds-v2; stops being shared soon",
		Date:    &depDate,
	})
	require.Equal(t, 200, st, "%v", depRaw)
	depResp := depRaw.(RulebookDeprecationResponse)
	require.NotNil(t, depResp.Deprecation)
	require.Equal(t, "Use refunds-v2; stops being shared soon", depResp.Deprecation.Message)
	require.NotNil(t, depResp.Deprecation.Date)
	require.Equal(t, "2027-01-31", *depResp.Deprecation.Date)

	// Adding a NEW import of a deprecated rulebook still succeeds and returns the warning.
	importerJS := simpleRulebookJS("imp_b", "legacy_base")
	st, syncRaw := api.SyncRulebook(teamBCtx, "u-b", "co", "u-b", SyncRulebookRequest{Compiled: importerJS, Publish: true})
	require.Equal(t, 200, st, "%v", syncRaw)
	syncResp := syncRaw.(SyncRulebookResponse)
	require.Len(t, syncResp.DeprecatedImports, 1)
	require.Equal(t, "legacy_base", syncResp.DeprecatedImports[0].Name)
	require.Len(t, syncResp.Warnings, 1)
	require.Contains(t, syncResp.Warnings[0], "legacy_base")
	require.Contains(t, syncResp.Warnings[0], "Use refunds-v2")
	require.Contains(t, syncResp.Warnings[0], "2027-01-31")

	// Backtest (`rule test`) also returns the deprecation warning (never blocks).
	st, btRaw := api.BacktestRulebook(teamBCtx, "co", BacktestRulebookRequest{Compiled: importerJS})
	require.Equal(t, 200, st, "%v", btRaw)
	btResp := btRaw.(BacktestRulebookResponse)
	require.Len(t, btResp.DeprecatedImports, 1)
	require.Len(t, btResp.Warnings, 1)

	// Thread start still works (deprecation is notice-only).
	_, _, err := codeSvc.Resolve(context.Background(), "imp_b", 0, "co")
	require.NoError(t, err)

	// Read-only GetSharingImpact reports imp_b when proposing private, without mutating sharing!
	st, impRaw := api.GetSharingImpact(teamACtx, "co", "legacy_base", domain.RulebookSharingPrivate, nil)
	require.Equal(t, 200, st, "%v", impRaw)
	impact := impRaw.([]domain.RulebookImporter)
	require.Len(t, impact, 1)
	require.Equal(t, "imp_b", impact[0].Name)
	require.Equal(t, "team-b-id", impact[0].TeamID)
	// Non-owner cannot query sharing impact (403).
	st, _ = api.GetSharingImpact(teamBCtx, "co", "legacy_base", domain.RulebookSharingPrivate, nil)
	require.Equal(t, 403, st)

	// Removing deprecation clears warnings on both sync and backtest.
	st, clearRaw := api.ClearDeprecation(teamACtx, "co", "legacy_base")
	require.Equal(t, 200, st, "%v", clearRaw)
	require.Nil(t, clearRaw.(RulebookDeprecationResponse).Deprecation)

	st, syncRaw = api.SyncRulebook(teamBCtx, "u-b", "co", "u-b", SyncRulebookRequest{Compiled: importerJS, Publish: true})
	require.Equal(t, 200, st)
	require.Empty(t, syncRaw.(SyncRulebookResponse).DeprecatedImports)
	require.Empty(t, syncRaw.(SyncRulebookResponse).Warnings)

	st, btRaw = api.BacktestRulebook(teamBCtx, "co", BacktestRulebookRequest{Compiled: importerJS})
	require.Equal(t, 200, st)
	require.Empty(t, btRaw.(BacktestRulebookResponse).DeprecatedImports)
	require.Empty(t, btRaw.(BacktestRulebookResponse).Warnings)
}

func TestRulebookSharing_SharedRuleWorkflowTriggerSkippedOnImporterThread(t *testing.T) {
	store := newNotifyingRulebookStore(map[string]*teams.Team{
		"team-a": {ID: "team-a-id", Name: "Team A", Slug: "team-a"},
		"team-b": {ID: "team-b-id", Name: "Team B", Slug: "team-b"},
	})
	codeSvc := NewCodeRulebookService(store, memoryStepLog{}, zap.NewNop())
	api := NewRulebookAPIService(store, nil, codeSvc, &memoryBacktestReader{}, zap.NewNop())

	teamACtx := sharingTestCtx("team-a-id", false)
	teamBCtx := sharingTestCtx("team-b-id", false)

	// Team A's shared rulebook calls ctx.triggerWorkflow("owner_wf").
	sharedJS := `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("shared_wf_rb", [
  buildRule("trigger_owner", {
    on: "take_payment",
    check(ctx) { ctx.triggerWorkflow("owner_wf", { ok: true }); }
  })
]);`
	// Team B's importing rulebook calls ctx.triggerWorkflow("importer_wf").
	importerJS := `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("importer_wf_rb", [
  buildRule("trigger_importer", {
    on: "take_payment",
    check(ctx) { ctx.triggerWorkflow("importer_wf", { ok: true }); }
  })
], { imports: ["shared_wf_rb"] });`

	st, resp := api.SyncRulebook(teamACtx, "u-a", "co", "u-a", SyncRulebookRequest{Compiled: sharedJS, Publish: true})
	require.Equal(t, 200, st, "%v", resp)
	st, _ = api.UpdateSharing(teamACtx, "co", "u-a", "shared_wf_rb", UpdateRulebookSharingRequest{
		Sharing: domain.RulebookSharingTeams,
		Teams:   []string{"team-b"},
	})
	require.Equal(t, 200, st)
	st, resp = api.SyncRulebook(teamBCtx, "u-b", "co", "u-b", SyncRulebookRequest{Compiled: importerJS, Publish: true})
	require.Equal(t, 200, st, "%v", resp)

	// Evaluate the importer's thread bundle.
	v1 := 1
	th := &domain.Thread{ID: "th-b", CompanyID: "co", ContractName: "importer_wf_rb", ContractVersion: &v1, Status: domain.ThreadStatusActive}
	bundle, err := codeSvc.ForThread(context.Background(), th)
	require.NoError(t, err)
	evalRes, err := codeSvc.EvaluateStep(context.Background(), bundle, th, &domain.RecordEventCmd{
		ThreadID: "th-b", StepName: "take_payment", Status: StepStatusSuccess,
	}, "svc-b")
	require.NoError(t, err)
	require.Len(t, evalRes.Triggers, 2)

	// Register owner_wf (Team A) and importer_wf (Team B) in workflow store; thread th-b belongs only to Team B.
	wfStore := newMemWorkflowStore()
	live1 := 1
	wfJS := func(name string) string {
		return fmt.Sprintf(`const { workflow } = require("@threadify/workflows");
module.exports = workflow(%q, { run() { return { ok: true }; } });`, name)
	}
	wfStore.wfs["wf-a"] = &domain.Workflow{ID: "wf-a", Name: "owner_wf", CompanyID: "co", TeamID: "team-a-id", LatestVersion: 1, LiveVersion: &live1}
	wfStore.versions["wf-a"] = map[int]*domain.WorkflowVersion{1: {ID: "wv-a1", WorkflowID: "wf-a", Version: 1, Status: domain.WorkflowVersionStatusLive, CompiledJS: wfJS("owner_wf")}}
	wfStore.wfs["wf-b"] = &domain.Workflow{ID: "wf-b", Name: "importer_wf", CompanyID: "co", TeamID: "team-b-id", LatestVersion: 1, LiveVersion: &live1}
	wfStore.versions["wf-b"] = map[int]*domain.WorkflowVersion{1: {ID: "wv-b1", WorkflowID: "wf-b", Version: 1, Status: domain.WorkflowVersionStatusLive, CompiledJS: wfJS("importer_wf")}}

	baseLedger := newMemWorkflowLedger()
	baseLedger.threads["th-b"] = th
	ledger := &teamScopedWorkflowLedger{
		memWorkflowLedger: baseLedger,
		teams:             map[string][]string{"th-b": {"team-b-id"}},
	}
	wfSvc := NewWorkflowService(wfStore, ledger, nil, nil, nil, config.WorkflowsConfig{}, zap.NewNop())

	var events []domain.WorkflowTriggerEvent
	for i, tr := range evalRes.Triggers {
		events = append(events, domain.WorkflowTriggerEvent{
			CompanyID:    "co",
			ThreadID:     "th-b",
			TeamID:       "team-b-id",
			ContractName: "importer_wf_rb",
			RulebookName: tr.SourceRulebook,
			Rule:         tr.Rule,
			WorkflowName: tr.Workflow,
			EventID:      fmt.Sprintf("ev-%d", i),
			Input:        tr.Input,
		})
	}
	runs := wfSvc.PrepareRuns(context.Background(), events)
	require.Len(t, runs, 2)

	byName := map[string]domain.WorkflowRun{}
	for _, r := range runs {
		byName[r.WorkflowName] = r
	}
	require.Equal(t, domain.WorkflowRunStatusSkipped, byName["owner_wf"].Status, "owner's workflow must be skipped on importer's thread")
	require.Contains(t, byName["owner_wf"].Error, "belongs to a team")
	require.Equal(t, domain.WorkflowRunStatusQueued, byName["importer_wf"].Status, "importer's own workflow must run as normal")
}

type teamScopedWorkflowLedger struct {
	*memWorkflowLedger
	teams map[string][]string
}

func (l *teamScopedWorkflowLedger) ThreadTeamIDs(_ context.Context, threadID string) ([]string, error) {
	return l.teams[threadID], nil
}
