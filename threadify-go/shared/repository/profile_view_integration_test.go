package repository

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	shareddb "threadify-go/shared/database"
	"threadify-go/shared/domain"
	serror "threadify-go/shared/errors"
)

func TestProfileViewPostgres(t *testing.T) {
	dsn := os.Getenv("THREADIFY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set THREADIFY_TEST_DATABASE_URL for isolated-schema PostgreSQL integration tests")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, dsn)
	require.NoError(t, err)
	defer admin.Close()
	schema := "profile_view_" + uuid.NewString()[:8]
	_, err = admin.Exec(ctx, "CREATE SCHEMA "+schema)
	require.NoError(t, err)
	defer admin.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE")
	cfg, err := pgxpool.ParseConfig(dsn)
	require.NoError(t, err)
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	defer pool.Close()
	_, err = pool.Exec(ctx, `CREATE TABLE entity_profile_type(id text PRIMARY KEY, company_id text NOT NULL, name text, archived_at timestamptz);
 INSERT INTO entity_profile_type(id,company_id,name) VALUES('customers','company-a','Customers'),('other','company-b','Other');`)
	require.NoError(t, err)
	// The actual startup migration must work against existing rows and be repeatable.
	for i := 0; i < 2; i++ {
		_, err = pool.Exec(ctx, shareddb.ProfileViewSchema)
		require.NoError(t, err)
	}
	repo := NewProfileViewRepository(pool)
	initial, err := repo.Get(ctx, "company-a", "customers")
	require.NoError(t, err)
	require.Nil(t, initial.Definition)
	require.Zero(t, initial.Revision)

	input := domain.ProfileViewDefinition{SchemaVersion: 1, Title: "Health", Range: "30d", Columns: 2, Blocks: []domain.ProfileViewBlock{{ID: "health", Source: "deliveryHealth", Title: "Health"}}}
	compiledDef, compiledReqs, err := domain.CompileProfileView(input)
	require.NoError(t, err)
	defJSON, err := json.Marshal(compiledDef)
	require.NoError(t, err)
	reqJSON, err := json.Marshal(compiledReqs)
	require.NoError(t, err)

	_, err = pool.Exec(ctx, `UPDATE entity_profile_type SET view_definition=$1::jsonb, view_requests=$2::jsonb, view_revision=1, view_updated_at=NOW(), view_updated_by='editor-a' WHERE id='customers'`, defJSON, reqJSON)
	require.NoError(t, err)

	read, err := repo.Get(ctx, "company-a", "customers")
	require.NoError(t, err)
	require.EqualValues(t, 1, read.Revision)
	require.Equal(t, "editor-a", read.UpdatedBy)
	require.NotNil(t, read.UpdatedAt)
	require.Equal(t, &compiledDef, read.Definition)
	require.Equal(t, "$entity.refKey", read.Requests[0].Parameters["refKey"])

	_, err = repo.Get(ctx, "company-b", "customers")
	require.ErrorIs(t, err, serror.ErrEntityProfileTypeNotFound)

	_, err = pool.Exec(ctx, `UPDATE entity_profile_type SET archived_at=NOW() WHERE id='customers'`)
	require.NoError(t, err)
	_, err = repo.Get(ctx, "company-a", "customers")
	require.ErrorIs(t, err, serror.ErrEntityProfileTypeNotFound)
}
