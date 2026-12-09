package postgres

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/threadify/engine/internal/database"
	"github.com/threadify/engine/internal/domain"
	sharedauth "threadify-go/shared/auth"
)

func TestTeamScope_ContractClauseUnchangedVsRulebookReadClause(t *testing.T) {
	scope := TeamScope{All: false, TeamIDs: []string{"team-b"}}

	// ContractClause must stay team_id-only for workflows and entity profile types.
	cClause, cArg, cOK := scope.ContractClause("w", 2)
	require.True(t, cOK)
	require.Equal(t, "w.team_id = ANY($2)", cClause)
	require.Equal(t, []string{"team-b"}, cArg)

	// RulebookReadClause allows own team, engine, or explicit contract_shares.
	rClause, rArg, rOK := scope.RulebookReadClause("c", 2)
	require.True(t, rOK)
	require.Contains(t, rClause, "c.team_id = ANY($2)")
	require.Contains(t, rClause, "c.sharing = 'engine'")
	require.Contains(t, rClause, "contract_shares")
	require.Contains(t, rClause, "cardinality($2::text[]) > 0")
	require.Equal(t, []string{"team-b"}, rArg)

	// Unrestricted scope adds no clause.
	_, _, ok := (TeamScope{All: true}).RulebookReadClause("c", 2)
	require.False(t, ok)

	// Empty restricted scope fails closed for AllowsRulebookRead even on engine-shared rulebooks.
	emptyScope := TeamScope{All: false, TeamIDs: []string{}}
	engineContract := &domain.Contract{TeamID: "team-a", Sharing: domain.RulebookSharingEngine}
	require.False(t, emptyScope.AllowsRulebookRead(engineContract))
	require.True(t, scope.AllowsRulebookRead(engineContract))
}

func TestRulebookSharingAndDeleteGuardPostgres(t *testing.T) {
	dsn := os.Getenv("THREADIFY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set THREADIFY_TEST_DATABASE_URL to test real PostgreSQL")
	}

	ctx := context.Background()
	admin, err := pgxpool.New(ctx, dsn)
	require.NoError(t, err)
	defer admin.Close()

	schema := fmt.Sprintf("rulebook_sharing_test_%d", time.Now().UnixNano())
	_, err = admin.Exec(ctx, "CREATE SCHEMA "+schema)
	require.NoError(t, err)
	defer func() { _, _ = admin.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE") }()

	cfg, err := pgxpool.ParseConfig(dsn)
	require.NoError(t, err)
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	defer pool.Close()

	// 1. Run full schema migration TWICE to verify idempotency.
	db := &database.PostgresDB{Pool: pool}
	require.NoError(t, db.InitSchema(ctx))
	require.NoError(t, db.InitSchema(ctx))

	// Seed company and three teams.
	_, err = pool.Exec(ctx, `INSERT INTO companies (id, name) VALUES ('co-1', 'Acme')`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `
		INSERT INTO teams (id, company_id, name, slug, is_default) VALUES
			('team-a', 'co-1', 'Team A', 'team-a', true),
			('team-b', 'co-1', 'Team B', 'team-b', false),
			('team-c', 'co-1', 'Team C', 'team-c', false)`)
	require.NoError(t, err)

	// Verify CHECK constraint rejects invalid sharing values.
	_, err = pool.Exec(ctx, `
		INSERT INTO contracts (id, name, company_id, team_id, description, owner_id, sharing)
		VALUES ($1, 'bad_share', 'co-1', 'team-a', '', 'u-a', 'public')`, uuid.NewString())
	require.Error(t, err, "contracts_sharing_check must reject invalid sharing values")

	repo := NewContractRepository(pool)
	mutateCount := 0
	repo.OnMutate(func() { mutateCount++ })

	now := time.Now().UTC()
	makeContract := func(name, teamID string, imports []domain.RulebookImport) *domain.Contract {
		lv := 1
		c := &domain.Contract{
			ID:            uuid.NewString(),
			Name:          name,
			CompanyID:     "co-1",
			TeamID:        teamID,
			LatestVersion: 1,
			LiveVersion:   &lv,
			OwnerID:       "u-owner",
			CreatedAt:     now,
			UpdatedAt:     now,
		}
		v := &domain.ContractVersion{
			ID:          uuid.NewString(),
			Version:     1,
			Content:     "module.exports = {};",
			Source:      "// src",
			ContentHash: "h1-" + name,
			ContractID:  c.ID,
			CreatedBy:   "u-owner",
			Graph:       []byte(`{"format":"code","rulebook":"` + name + `","rules":[]}`),
			Status:      domain.ContractVersionStatusLive,
			Origin:      domain.ContractVersionOriginCLI,
			Imports:     imports,
			CreatedAt:   now,
			UpdatedAt:   now,
		}
		require.NoError(t, repo.CreateContractWithVersion(ctx, c, v))
		return c
	}

	// Create target (Team A) with v1 live, v2 live (v1 becomes replaced), v3 draft.
	target := makeContract("shared_core", "team-a", nil)
	v2Num := 2
	target, err = repo.UpdateAndCreateVersion(ctx, domain.UpdateContractParams{
		ContractID:      target.ID,
		ContentHash:     "h2-shared_core",
		LatestVersion:   2,
		LiveVersion:     &v2Num,
		ExpectedVersion: 1,
		UpdatedAt:       now,
	}, &domain.ContractVersion{
		ID:          uuid.NewString(),
		Version:     2,
		Content:     "module.exports = {}; // v2",
		Source:      "// v2",
		ContentHash: "h2-shared_core",
		ContractID:  target.ID,
		CreatedBy:   "u-owner",
		Graph:       []byte(`{"format":"code","rulebook":"shared_core","rules":[]}`),
		Status:      domain.ContractVersionStatusLive,
		Origin:      domain.ContractVersionOriginCLI,
		CreatedAt:   now,
		UpdatedAt:   now,
	}, true)
	require.NoError(t, err)
	target, err = repo.UpdateAndCreateVersion(ctx, domain.UpdateContractParams{
		ContractID:      target.ID,
		ContentHash:     "h3-shared_core",
		LatestVersion:   3,
		ExpectedVersion: 2,
		UpdatedAt:       now,
	}, &domain.ContractVersion{
		ID:          uuid.NewString(),
		Version:     3,
		Content:     "module.exports = {}; // v3",
		Source:      "// v3",
		ContentHash: "h3-shared_core",
		ContractID:  target.ID,
		CreatedBy:   "u-owner",
		Graph:       []byte(`{"format":"code","rulebook":"shared_core","rules":[]}`),
		Status:      domain.ContractVersionStatusDraft,
		Origin:      domain.ContractVersionOriginCLI,
		CreatedAt:   now,
		UpdatedAt:   now,
	}, false)
	require.NoError(t, err)

	// Private rulebook owned by Team A (never shared).
	_ = makeContract("private_a", "team-a", nil)

	teamACtx := context.WithValue(context.WithValue(ctx, sharedauth.CtxTeamID, "team-a"), sharedauth.CtxSeesAllTeams, false)
	teamBCtx := context.WithValue(context.WithValue(ctx, sharedauth.CtxTeamID, "team-b"), sharedauth.CtxSeesAllTeams, false)
	teamCCtx := context.WithValue(context.WithValue(ctx, sharedauth.CtxTeamID, "team-c"), sharedauth.CtxSeesAllTeams, false)
	emptyCtx := WithTeamScope(ctx, TeamScope{All: false, TeamIDs: []string{}})

	// 2. Before sharing: Team B sees neither shared_core nor private_a.
	res, err := repo.GetAllByCompany(teamBCtx, "co-1", domain.ContractListOptions{Limit: 50})
	require.NoError(t, err)
	require.Empty(t, res.Contracts)

	// Share shared_core with Team B.
	beforeMut := mutateCount
	updated, affected, err := repo.UpdateRulebookSharing(ctx, "co-1", target.ID, domain.RulebookSharingTeams, []string{"team-b"}, "u-owner")
	require.NoError(t, err)
	require.Equal(t, domain.RulebookSharingTeams, updated.Sharing)
	require.Equal(t, []string{"team-b"}, updated.SharedTeamIDs)
	require.Empty(t, affected)
	require.Greater(t, mutateCount, beforeMut, "UpdateRulebookSharing must notify mutation listeners")

	// Lightweight GetRulebookSharing returns the updated sharing state.
	st, err := repo.GetRulebookSharing(ctx, "co-1", "shared_core")
	require.NoError(t, err)
	require.Equal(t, "team-a", st.TeamID)
	require.Equal(t, "Team A", st.TeamName)
	require.Equal(t, domain.RulebookSharingTeams, st.Sharing)
	require.Equal(t, []string{"team-b"}, st.SharedTeamIDs)
	require.True(t, st.AllowsTeamImport("team-b"))
	require.False(t, st.AllowsTeamImport("team-c"))

	// RulebookReadClause in GetAllByCompany & ListForFlowGraph: Team B sees shared_core (not private_a); Team C sees nothing.
	resB, err := repo.GetAllByCompany(teamBCtx, "co-1", domain.ContractListOptions{Limit: 50})
	require.NoError(t, err)
	require.Len(t, resB.Contracts, 1)
	require.Equal(t, "shared_core", resB.Contracts[0].Name)

	fgB, err := repo.ListForFlowGraph(teamBCtx, "co-1", "", false, 50)
	require.NoError(t, err)
	require.Len(t, fgB, 1)
	require.Equal(t, "shared_core", fgB[0].Contract.Name)

	resC, err := repo.GetAllByCompany(teamCCtx, "co-1", domain.ContractListOptions{Limit: 50})
	require.NoError(t, err)
	require.Empty(t, resC.Contracts)

	// Share engine-wide: Team C now sees shared_core, while empty fail-closed scope STILL sees nothing!
	_, _, err = repo.UpdateRulebookSharing(ctx, "co-1", target.ID, domain.RulebookSharingEngine, nil, "u-admin")
	require.NoError(t, err)

	resC, err = repo.GetAllByCompany(teamCCtx, "co-1", domain.ContractListOptions{Limit: 50})
	require.NoError(t, err)
	require.Len(t, resC.Contracts, 1)
	require.Equal(t, "shared_core", resC.Contracts[0].Name)

	resEmpty, err := repo.GetAllByCompany(emptyCtx, "co-1", domain.ContractListOptions{Limit: 50})
	require.NoError(t, err)
	require.Empty(t, resEmpty.Contracts, "empty TeamScope must fail closed even for engine-shared rulebooks")

	// 3. Create importers:
	// - same_team_pin (Team A, v1 live, pins shared_core@1)
	// - team_b_live (Team B, v1 live, follows live)
	// - team_c_live (Team C, v1 replaced + v2 live following live + v3 archived following live)
	pinV1 := 1
	impA := makeContract("same_team_pin", "team-a", []domain.RulebookImport{{TargetName: "shared_core", PinnedVersion: &pinV1}})
	impB := makeContract("team_b_live", "team-b", []domain.RulebookImport{{TargetName: "shared_core"}})
	impC := makeContract("team_c_live", "team-c", []domain.RulebookImport{{TargetName: "shared_core"}})
	v2C := 2
	_, err = repo.UpdateAndCreateVersion(ctx, domain.UpdateContractParams{
		ContractID:      impC.ID,
		ContentHash:     "h2-c",
		LatestVersion:   2,
		LiveVersion:     &v2C,
		ExpectedVersion: 1,
		UpdatedAt:       now,
	}, &domain.ContractVersion{
		ID:          uuid.NewString(),
		Version:     2,
		Content:     "module.exports = {};",
		Source:      "// v2",
		ContentHash: "h2-c",
		ContractID:  impC.ID,
		CreatedBy:   "u-c",
		Graph:       []byte(`{"format":"code","rulebook":"team_c_live","rules":[]}`),
		Status:      domain.ContractVersionStatusLive,
		Origin:      domain.ContractVersionOriginCLI,
		Imports:     []domain.RulebookImport{{TargetName: "shared_core"}},
		CreatedAt:   now,
		UpdatedAt:   now,
	}, true)
	require.NoError(t, err)
	_, err = repo.UpdateAndCreateVersion(ctx, domain.UpdateContractParams{
		ContractID:      impC.ID,
		ContentHash:     "h3-c",
		LatestVersion:   3,
		ExpectedVersion: 2,
		UpdatedAt:       now,
	}, &domain.ContractVersion{
		ID:          uuid.NewString(),
		Version:     3,
		Content:     "module.exports = {};",
		Source:      "// v3",
		ContentHash: "h3-c",
		ContractID:  impC.ID,
		CreatedBy:   "u-c",
		Graph:       []byte(`{"format":"code","rulebook":"team_c_live","rules":[]}`),
		Status:      domain.ContractVersionStatusArchived,
		Origin:      domain.ContractVersionOriginCLI,
		Imports:     []domain.RulebookImport{{TargetName: "shared_core"}},
		CreatedAt:   now,
		UpdatedAt:   now,
	}, false)
	require.NoError(t, err)

	// 4. Narrow sharing from engine -> teams:[team-b]: only team_c_live v2 (live) is reported as affected (not replaced v1 or archived v3!).
	_, affected, err = repo.UpdateRulebookSharing(ctx, "co-1", target.ID, domain.RulebookSharingTeams, []string{"team-b"}, "u-owner")
	require.NoError(t, err)
	require.Len(t, affected, 1)
	require.Equal(t, "team_c_live", affected[0].Name)
	require.Equal(t, 2, affected[0].Version)
	require.Equal(t, "team-c", affected[0].TeamID)
	require.Equal(t, "Team C", affected[0].TeamName)

	// 4b. Reach visibility: owning team (Team A) sees ALL 3 importers by name with their teams (0 hidden);
	// non-owner shared reader (Team B) sees only its own importer (team_b_live) and 2 hidden!
	ownerReach, err := repo.GetImporters(teamACtx, "co-1", "shared_core")
	require.NoError(t, err)
	require.Equal(t, 0, ownerReach.HiddenImporters)
	require.Len(t, ownerReach.FollowingLatest, 2)
	require.Len(t, ownerReach.Pinned, 1)
	require.Equal(t, "Team A", ownerReach.Pinned[0].TeamName)
	require.Equal(t, "Team B", ownerReach.FollowingLatest[0].TeamName)
	require.Equal(t, "Team C", ownerReach.FollowingLatest[1].TeamName)

	readerReach, err := repo.GetImporters(teamBCtx, "co-1", "shared_core")
	require.NoError(t, err)
	require.Equal(t, 2, readerReach.HiddenImporters)
	require.Len(t, readerReach.FollowingLatest, 1)
	require.Equal(t, "team_b_live", readerReach.FollowingLatest[0].Name)
	require.Empty(t, readerReach.Pinned)

	// 4c. Deprecation & batch import statuses (deprecated + unshared in one query):
	depDate := "2027-01-31"
	depC, err := repo.SetRulebookDeprecation(ctx, "co-1", target.ID, "Use shared_core_v2", &depDate, "u-owner")
	require.NoError(t, err)
	require.NotNil(t, depC.Deprecation())
	require.Equal(t, "Use shared_core_v2", depC.Deprecation().Message)
	require.Equal(t, "2027-01-31", *depC.Deprecation().Date)

	statuses, err := repo.GetImportStatusesBatch(ctx, "co-1", []string{impB.ID, impC.ID})
	require.NoError(t, err)
	require.Len(t, statuses[impB.ID].Deprecated, 1)
	require.Equal(t, "shared_core", statuses[impB.ID].Deprecated[0].Name)
	require.Empty(t, statuses[impB.ID].Unshared)
	require.Len(t, statuses[impC.ID].Deprecated, 1)
	require.Len(t, statuses[impC.ID].Unshared, 1)
	require.Equal(t, "shared_core", statuses[impC.ID].Unshared[0].Name)

	clearedC, err := repo.ClearRulebookDeprecation(ctx, "co-1", target.ID)
	require.NoError(t, err)
	require.Nil(t, clearedC.Deprecation())
	statuses, err = repo.GetImportStatusesBatch(ctx, "co-1", []string{impB.ID, impC.ID})
	require.NoError(t, err)
	require.Empty(t, statuses[impB.ID].Deprecated)
	require.Len(t, statuses[impC.ID].Unshared, 1)

	// 5. Transactional delete guards in real PostgreSQL:
	// - Deleting shared_core is refused with 409 + 3 active importers (same_team_pin v1, team_b_live v1, team_c_live v2).
	code, delErr := repo.SoftDeleteScoped(teamACtx, target.ID, "co-1")
	require.Equal(t, 409, code)
	var impErr *domain.RulebookHasImportersError
	require.True(t, errors.As(delErr, &impErr))
	require.Len(t, impErr.Importers, 3)

	// - Deleting pinned v1 is refused with 409 (same_team_pin pins v1).
	code, _, delErr = repo.SoftDeleteVersionScoped(teamACtx, target.ID, 1, "co-1")
	require.Equal(t, 409, code)
	require.True(t, errors.As(delErr, &impErr))
	require.Len(t, impErr.Importers, 1)
	require.Equal(t, "same_team_pin", impErr.Importers[0].Name)

	// - Deleting live v2 is refused with 409 (team_b_live and team_c_live follow live).
	code, _, delErr = repo.SoftDeleteVersionScoped(teamACtx, target.ID, 2, "co-1")
	require.Equal(t, 409, code)
	require.True(t, errors.As(delErr, &impErr))
	require.Len(t, impErr.Importers, 2)

	// - Deleting unpinned non-live draft v3 succeeds with 200!
	code, verID, delErr := repo.SoftDeleteVersionScoped(teamACtx, target.ID, 3, "co-1")
	require.Equal(t, 200, code)
	require.NoError(t, delErr)
	require.NotEmpty(t, verID)

	// - Non-owner (Team B) still gets 403 trying to delete shared_core.
	code, delErr = repo.SoftDeleteScoped(teamBCtx, target.ID, "co-1")
	require.Equal(t, 403, code)
	require.NoError(t, delErr)

	// - Once all active importers are replaced with versions without imports, shared_core deletes cleanly!
	clearImports := func(c *domain.Contract, nextVer int) {
		lv := nextVer
		_, uErr := repo.UpdateAndCreateVersion(ctx, domain.UpdateContractParams{
			ContractID:      c.ID,
			ContentHash:     fmt.Sprintf("clean-%s-%d", c.Name, nextVer),
			LatestVersion:   nextVer,
			LiveVersion:     &lv,
			ExpectedVersion: c.LatestVersion,
			UpdatedAt:       now,
		}, &domain.ContractVersion{
			ID:          uuid.NewString(),
			Version:     nextVer,
			Content:     "module.exports = {};",
			Source:      "// clean",
			ContentHash: fmt.Sprintf("clean-%s-%d", c.Name, nextVer),
			ContractID:  c.ID,
			CreatedBy:   "u-owner",
			Graph:       []byte(`{"format":"code","rulebook":"` + c.Name + `","rules":[]}`),
			Status:      domain.ContractVersionStatusLive,
			Origin:      domain.ContractVersionOriginCLI,
			CreatedAt:   now,
			UpdatedAt:   now,
		}, true)
		require.NoError(t, uErr)
	}
	clearImports(impA, 2)
	clearImports(impB, 2)
	impC.LatestVersion = 3
	clearImports(impC, 4)

	code, delErr = repo.SoftDeleteScoped(teamACtx, target.ID, "co-1")
	require.Equal(t, 200, code)
	require.NoError(t, delErr)
}
