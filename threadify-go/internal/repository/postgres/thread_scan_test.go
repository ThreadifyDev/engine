package postgres

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/internal/domain"
	sharedauth "threadify-go/shared/auth"
)

type nullableOwnerThreadRow struct {
	ownerID any
}

func (r nullableOwnerThreadRow) Scan(dest ...any) error {
	*(dest[0].(*string)) = "thread-1"
	*(dest[1].(**string)) = nil
	*(dest[2].(**string)) = nil
	*(dest[3].(**string)) = nil
	*(dest[4].(**int)) = nil
	if err := dest[5].(*sql.NullString).Scan(r.ownerID); err != nil {
		return err
	}
	*(dest[6].(*string)) = "company-1"
	*(dest[7].(**string)) = nil
	*(dest[8].(**string)) = nil
	*(dest[9].(*string)) = ""
	*(dest[10].(*int)) = 0
	*(dest[11].(*[]byte)) = nil
	*(dest[12].(*time.Time)) = time.Unix(1, 0)
	*(dest[13].(*time.Time)) = time.Unix(2, 0)
	*(dest[14].(**time.Time)) = nil
	*(dest[15].(*[]string)) = []string{}
	return nil
}

func TestScanThreadRowAcceptsNullableOwnerID(t *testing.T) {
	for _, test := range []struct {
		name    string
		ownerID any
		want    string
	}{
		{name: "deleted service account", ownerID: nil, want: ""},
		{name: "active service account", ownerID: "service-1", want: "service-1"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var thread domain.Thread

			err := scanThreadRow(nullableOwnerThreadRow{ownerID: test.ownerID}, &thread)

			require.NoError(t, err)
			require.Equal(t, test.want, thread.OwnerID)
			require.Equal(t, "company-1", thread.CompanyID)
			require.Equal(t, domain.ThreadStatusActive, thread.Status)
		})
	}
}

func TestBuildDeleteScopeTeamFiltering(t *testing.T) {
	t.Run("admin without team filter adds no team predicate", func(t *testing.T) {
		ctx := context.WithValue(context.Background(), sharedauth.CtxSeesAllTeams, true)
		b := buildDeleteScope(ctx, "co-1", []string{"t-1"}, nil)
		require.Equal(t, "t.company_id = $1 AND t.id = ANY($2::text[])", b.where)
		require.Equal(t, []interface{}{"co-1", []string{"t-1"}}, b.args)
	})

	t.Run("non-admin adds thread_teams semi-join predicate", func(t *testing.T) {
		ctx := context.WithValue(context.Background(), sharedauth.CtxSeesAllTeams, false)
		ctx = context.WithValue(ctx, sharedauth.CtxTeamID, "team-a")
		b := buildDeleteScope(ctx, "co-1", []string{"t-1"}, nil)
		require.Equal(t, "t.company_id = $1 AND EXISTS (SELECT 1 FROM thread_teams _tt WHERE _tt.thread_id = t.id AND _tt.team_id = ANY($2)) AND t.id = ANY($3::text[])", b.where)
		require.Equal(t, []interface{}{"co-1", []string{"team-a"}, []string{"t-1"}}, b.args)
	})

	t.Run("admin with explicit team filter narrows scope", func(t *testing.T) {
		ctx := context.WithValue(context.Background(), sharedauth.CtxSeesAllTeams, true)
		ctx = WithTeamFilter(ctx, "team-b")
		b := buildDeleteScope(ctx, "co-1", nil, nil)
		require.Equal(t, "t.company_id = $1 AND EXISTS (SELECT 1 FROM thread_teams _tt WHERE _tt.thread_id = t.id AND _tt.team_id = ANY($2))", b.where)
		require.Equal(t, []interface{}{"co-1", []string{"team-b"}}, b.args)
	})

	t.Run("non-admin filtering another team requires both caller team and target team", func(t *testing.T) {
		ctx := context.WithValue(context.Background(), sharedauth.CtxSeesAllTeams, false)
		ctx = context.WithValue(ctx, sharedauth.CtxTeamID, "team-a")
		target := "team-b"
		scoped, err := ApplyThreadTeamFilter(ctx, nil, "co-1", &target)
		require.NoError(t, err)
		b := buildDeleteScope(scoped, "co-1", nil, nil)
		require.Equal(
			t,
			"t.company_id = $1 AND EXISTS (SELECT 1 FROM thread_teams _tt WHERE _tt.thread_id = t.id AND _tt.team_id = ANY($2)) AND EXISTS (SELECT 1 FROM thread_teams _ttf WHERE _ttf.thread_id = t.id AND _ttf.team_id = ANY($3))",
			b.where,
		)
		require.Equal(t, []interface{}{"co-1", []string{"team-a"}, []string{"team-b"}}, b.args)
	})
}

func TestApplyThreadTeamFilter(t *testing.T) {
	teamA := "team-a"
	teamB := "team-b"

	adminCtx := context.WithValue(context.Background(), sharedauth.CtxSeesAllTeams, true)
	scopedAdmin, err := ApplyThreadTeamFilter(adminCtx, nil, "co-1", &teamB)
	require.NoError(t, err)
	require.Equal(t, TeamScope{All: false, TeamIDs: []string{"team-b"}}, TeamScopeFromContext(scopedAdmin))

	nonAdminCtx := context.WithValue(context.Background(), sharedauth.CtxSeesAllTeams, false)
	nonAdminCtx = context.WithValue(nonAdminCtx, sharedauth.CtxTeamID, "team-a")

	scopedOwn, err := ApplyThreadTeamFilter(nonAdminCtx, nil, "co-1", &teamA)
	require.NoError(t, err)
	require.Equal(t, TeamScope{All: false, TeamIDs: []string{"team-a"}}, TeamScopeFromContext(scopedOwn))

	scopedCross, err := ApplyThreadTeamFilter(nonAdminCtx, nil, "co-1", &teamB)
	require.NoError(t, err)
	require.Equal(t, TeamScope{
		All:             false,
		TeamIDs:         []string{"team-a"},
		RequiredTeamIDs: []string{"team-b"},
	}, TeamScopeFromContext(scopedCross))

	noTeamCtx := context.WithValue(context.Background(), sharedauth.CtxSeesAllTeams, false)
	scopedNoTeam, err := ApplyThreadTeamFilter(noTeamCtx, nil, "co-1", &teamB)
	require.NoError(t, err)
	require.Equal(t, TeamScope{All: false, TeamIDs: []string{}}, TeamScopeFromContext(scopedNoTeam))
}
