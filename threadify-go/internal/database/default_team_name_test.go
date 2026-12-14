package database_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
	"threadify-go/shared/management/domain"
	"threadify-go/shared/management/repository"
	"threadify-go/shared/teams"
)

func TestDefaultTeamNameMigration(t *testing.T) {
	pool, db := isolatedSchemaPool(t)
	ctx := context.Background()
	require.NoError(t, db.InitSchema(ctx))

	// Recreate an existing installation with a stale signup address on its team.
	_, err := pool.Exec(ctx, `
		ALTER TABLE teams DROP CONSTRAINT teams_default_name_no_email;
		INSERT INTO companies (id, name) VALUES ('co', 'Threadify new@example.test');
		INSERT INTO teams (id, company_id, name, slug, is_default)
		VALUES ('original', 'co', 'Threadify old@example.test', 'default', true);
		INSERT INTO users (id, email, company_id, team_id)
		VALUES ('member', 'member@example.test', 'co', 'original');
	`)
	require.NoError(t, err)
	for i := 0; i < 2; i++ {
		require.NoError(t, db.InitSchema(ctx))
		var name string
		err := pool.QueryRow(ctx, `
			SELECT tm.name FROM teams tm JOIN users u ON u.team_id = tm.id
			WHERE tm.is_default AND tm.id = 'original' AND tm.slug = 'default' AND u.id = 'member'
		`).Scan(&name)
		require.NoError(t, err)
		require.Equal(t, "Default", name)
	}

	_, err = teams.Update(ctx, pool, "co", "original", "Ops <user+ops@example.test>", "", nil)
	require.ErrorIs(t, err, teams.ErrDefaultNameEmail)
	status, ok := teams.HTTPStatus(err)
	require.True(t, ok)
	require.Equal(t, http.StatusBadRequest, status)

	_, err = teams.Update(ctx, pool, "co", "original", "Platform @ HQ", "", nil)
	require.NoError(t, err)
	require.NoError(t, repository.NewCompanyRepository(pool).UpdateName(ctx, "co", "Acme"))
	require.NoError(t, db.InitSchema(ctx))
	team, err := teams.Get(ctx, pool, "co", "original", false)
	require.NoError(t, err)
	require.Equal(t, "Platform @ HQ", team.Name)
}

func TestDefaultTeamNameFollowsSafeCompanyNames(t *testing.T) {
	pool, db := isolatedSchemaPool(t)
	ctx := context.Background()
	require.NoError(t, db.InitSchema(ctx))
	companies := repository.NewCompanyRepository(pool)
	users := repository.NewUserRepository(pool)
	placeholder := "Threadify owner@example.test"
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer tx.Rollback(ctx)
	require.NoError(t, companies.CreateTx(ctx, tx, &domain.Company{ID: "co", Name: placeholder}))
	require.NoError(t, tx.Commit(ctx))
	id, err := teams.DefaultID(ctx, pool, "co")
	require.NoError(t, err)
	checkName := func(want string) {
		t.Helper()
		team, err := teams.Get(ctx, pool, "co", id, false)
		require.NoError(t, err)
		require.Equal(t, want, team.Name)
	}
	checkName("Default")
	require.NoError(t, companies.UpdateName(ctx, "co", "Acme"))
	checkName("Acme")
	require.NoError(t, companies.UpdateName(ctx, "co", placeholder))
	checkName("Default")
	_, err = pool.Exec(ctx, `INSERT INTO users (id, email, company_id, team_id) VALUES ('member', 'user@example.test', 'co', $1)`, id)
	require.NoError(t, err)
	for _, tc := range []struct{ name, want string }{{"Acme", "Acme"}, {"owner@example.test", "Default"}} {
		_, err = users.UpdateProfileAndCompany(ctx, "member", "co", &domain.UpdateProfileCmd{CompanyName: &tc.name})
		require.NoError(t, err)
		checkName(tc.want)
	}
}
