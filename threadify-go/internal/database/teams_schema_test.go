package database_test

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/threadify/engine/internal/archiver"
	"github.com/threadify/engine/internal/database"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/repository/postgres"
	mgmtdomain "threadify-go/shared/management/domain"
	mgmtrepo "threadify-go/shared/management/repository"
	"threadify-go/shared/teams"
)

func isolatedSchemaPool(t *testing.T) (*pgxpool.Pool, *database.PostgresDB) {
	t.Helper()
	dsn := os.Getenv("THREADIFY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set THREADIFY_TEST_DATABASE_URL to run PostgreSQL teams schema tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	admin, err := pgxpool.New(ctx, dsn)
	require.NoError(t, err)
	schema := "teams_schema_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	_, err = admin.Exec(ctx, "CREATE SCHEMA "+pgx.Identifier{schema}.Sanitize())
	require.NoError(t, err)

	cfg, err := pgxpool.ParseConfig(dsn)
	require.NoError(t, err)
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)

	t.Cleanup(func() {
		pool.Close()
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanupCancel()
		_, _ = admin.Exec(cleanupCtx, "DROP SCHEMA "+pgx.Identifier{schema}.Sanitize()+" CASCADE")
		admin.Close()
	})

	return pool, &database.PostgresDB{Pool: pool}
}

func TestTeamsSchemaMigrationAndIdempotency(t *testing.T) {
	pool, db := isolatedSchemaPool(t)
	ctx := context.Background()

	// Seed users, service accounts and rulebooks created before team assignment.
	_, err := pool.Exec(ctx, `
		CREATE TABLE companies (
			id VARCHAR(255) PRIMARY KEY,
			name VARCHAR(255) NOT NULL,
			created_at TIMESTAMP NOT NULL DEFAULT NOW(),
			updated_at TIMESTAMP NOT NULL DEFAULT NOW()
		);
		CREATE TABLE users (
			id VARCHAR(255) PRIMARY KEY,
			email VARCHAR(255) UNIQUE NOT NULL,
			company_id VARCHAR(255) REFERENCES companies(id) ON DELETE CASCADE,
			created_at TIMESTAMP NOT NULL DEFAULT NOW(),
			updated_at TIMESTAMP NOT NULL DEFAULT NOW()
		);
		CREATE TABLE service_accounts (
			id VARCHAR(255) PRIMARY KEY,
			company_id VARCHAR(255) NOT NULL REFERENCES companies(id) ON DELETE CASCADE,
			name VARCHAR(255) NOT NULL,
			created_at TIMESTAMP NOT NULL DEFAULT NOW(),
			updated_at TIMESTAMP NOT NULL DEFAULT NOW()
		);
		CREATE TABLE rulebooks (
			id UUID PRIMARY KEY,
			name VARCHAR(255) NOT NULL,
			company_id VARCHAR(255) NOT NULL REFERENCES companies(id),
			description TEXT NOT NULL,
			latest_version INT NOT NULL DEFAULT 1,
			owner_id VARCHAR(255) NOT NULL,
			is_deleted BOOLEAN NOT NULL DEFAULT FALSE,
			created_at TIMESTAMP NOT NULL DEFAULT NOW(),
			updated_at TIMESTAMP NOT NULL DEFAULT NOW()
		);
		CREATE TABLE threads (
			id VARCHAR(255) PRIMARY KEY,
			rulebook_id VARCHAR(255),
			rulebook_name VARCHAR(255),
			rulebook_version INT,
			company_id VARCHAR(255) NOT NULL REFERENCES companies(id) ON DELETE CASCADE,
			owner_id VARCHAR(255),
			status VARCHAR(50) DEFAULT 'active',
			created_at TIMESTAMP NOT NULL DEFAULT NOW(),
			updated_at TIMESTAMP NOT NULL DEFAULT NOW()
		);
		INSERT INTO companies(id, name) VALUES('co-1', 'Acme');
		INSERT INTO users(id, email, company_id) VALUES('u-1', 'a@acme.test', 'co-1');
		INSERT INTO service_accounts(id, company_id, name) VALUES('sa-1', 'co-1', 'Worker');
		INSERT INTO rulebooks(id, name, company_id, description, owner_id) VALUES('11111111-1111-1111-1111-111111111111', 'orders', 'co-1', 'desc', 'sa-1');
		INSERT INTO threads(id, company_id, owner_id) VALUES('t-legacy', 'co-1', 'sa-1');
	`)
	require.NoError(t, err)

	// Run InitSchema to upgrade the legacy database.
	require.NoError(t, db.InitSchema(ctx))

	defaultTeamID, err := teams.DefaultID(ctx, pool, "co-1")
	require.NoError(t, err)
	require.NotEmpty(t, defaultTeamID)

	// Verify the backfilled tables require team membership.
	for _, tbl := range []string{"users", "service_accounts", "rulebooks"} {
		var teamID string
		require.NoError(t, pool.QueryRow(ctx, "SELECT team_id FROM "+tbl+" LIMIT 1").Scan(&teamID))
		require.Equal(t, defaultTeamID, teamID, tbl)

		var isNullable string
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT is_nullable FROM information_schema.columns
			 WHERE table_schema = current_schema() AND table_name = $1 AND column_name = 'team_id'`, tbl).Scan(&isNullable))
		require.Equal(t, "NO", isNullable, tbl)
	}

	// Verify legacy thread was backfilled into thread_teams with source = 'backfill'.
	var source string
	require.NoError(t, pool.QueryRow(ctx, `SELECT source FROM thread_teams WHERE thread_id = 't-legacy' AND team_id = $1`, defaultTeamID).Scan(&source))
	require.Equal(t, "backfill", source)

	// Verify helper SQL functions.
	var principalTeam string
	require.NoError(t, pool.QueryRow(ctx, `SELECT threadify_principal_team('u-1')`).Scan(&principalTeam))
	require.Equal(t, defaultTeamID, principalTeam)
	require.NoError(t, pool.QueryRow(ctx, `SELECT threadify_principal_team('sa-1')`).Scan(&principalTeam))
	require.Equal(t, defaultTeamID, principalTeam)

	var inTeams bool
	require.NoError(t, pool.QueryRow(ctx, `SELECT threadify_thread_in_teams('t-legacy', ARRAY[$1]::text[])`, defaultTeamID).Scan(&inTeams))
	require.True(t, inTeams)

	require.NoError(t, db.InitSchema(ctx))
}

func TestLiveAccessAndArchiverThreadTeamsWrites(t *testing.T) {
	pool, db := isolatedSchemaPool(t)
	ctx := context.Background()
	require.NoError(t, db.InitSchema(ctx))

	// CompanyRepository.CreateTx must create the Default team in the same transaction.
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	companyRepo := mgmtrepo.NewCompanyRepository(pool)
	require.NoError(t, companyRepo.CreateTx(ctx, tx, &mgmtdomain.Company{ID: "co-1", Name: "Acme"}))
	require.NoError(t, tx.Commit(ctx))

	defaultTeamID, err := teams.DefaultID(ctx, pool, "co-1")
	require.NoError(t, err)
	teamA, err := teams.Create(ctx, pool, "co-1", "", "Team A", "team-a", "")
	require.NoError(t, err)
	teamB, err := teams.Create(ctx, pool, "co-1", "", "Team B", "team-b", "")
	require.NoError(t, err)

	_, err = pool.Exec(ctx, `INSERT INTO service_accounts(id, company_id, team_id, name) VALUES ('sa-a', 'co-1', $1, 'SA A')`, teamA.ID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO users(id, email, company_id, team_id) VALUES ('user-b', 'b@acme.test', 'co-1', $1)`, teamB.ID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO rulebooks(id, name, company_id, team_id, description, owner_id) VALUES ($1, 'rb-b', 'co-1', $2, 'd', 'sa-a')`, uuid.New(), teamB.ID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO rulebooks(id, name, company_id, team_id, description, owner_id) VALUES ($1, 'rb-a', 'co-1', $2, 'd', 'sa-a')`, uuid.New(), teamA.ID)
	require.NoError(t, err)

	liveAccess := postgres.NewLiveAccessRepository(pool, nil, nil, zap.NewNop())

	// 1. Live creation with starter in Team A + rulebook in Team B.
	td1, err := json.Marshal(map[string]any{
		"id": "t-live-1", "companyId": "co-1", "ownerId": "sa-a", "rulebookName": "rb-b", "status": "active",
	})
	require.NoError(t, err)
	td1Str := string(td1)
	_, err = liveAccess.GrantOrUpdateAccess(ctx, domain.GrantAccessParams{
		ThreadID: "t-live-1", UserID: "sa-a", Role: "owner", RuntimeRole: "owner", ThreadData: &td1Str,
	})
	require.NoError(t, err)

	var srcA, srcB string
	require.NoError(t, pool.QueryRow(ctx, `SELECT source FROM thread_teams WHERE thread_id='t-live-1' AND team_id=$1`, teamA.ID).Scan(&srcA))
	require.NoError(t, pool.QueryRow(ctx, `SELECT source FROM thread_teams WHERE thread_id='t-live-1' AND team_id=$1`, teamB.ID).Scan(&srcB))
	require.Equal(t, "starter", srcA)
	require.Equal(t, "rulebook", srcB)

	// 2. Live creation when starter & rulebook share Team A -> starter source wins; joining from Team B adds 'joined'.
	td2, err := json.Marshal(map[string]any{
		"id": "t-live-2", "companyId": "co-1", "ownerId": "sa-a", "rulebookName": "rb-a", "status": "active",
	})
	require.NoError(t, err)
	td2Str := string(td2)
	_, err = liveAccess.GrantOrUpdateAccess(ctx, domain.GrantAccessParams{
		ThreadID: "t-live-2", UserID: "sa-a", Role: "owner", RuntimeRole: "owner", ThreadData: &td2Str,
	})
	require.NoError(t, err)
	require.NoError(t, pool.QueryRow(ctx, `SELECT source FROM thread_teams WHERE thread_id='t-live-2' AND team_id=$1`, teamA.ID).Scan(&srcA))
	require.Equal(t, "starter", srcA)

	_, err = liveAccess.GrantOrUpdateAccess(ctx, domain.GrantAccessParams{
		ThreadID: "t-live-2", UserID: "user-b", Role: "reviewer", RuntimeRole: "participant",
	})
	require.NoError(t, err)
	require.NoError(t, pool.QueryRow(ctx, `SELECT source FROM thread_teams WHERE thread_id='t-live-2' AND team_id=$1`, teamB.ID).Scan(&srcB))
	require.Equal(t, "joined", srcB)

	// 3. Live creation with unknown principal and no rulebook -> falls back to Default team ('default').
	td3, err := json.Marshal(map[string]any{
		"id": "t-live-3", "companyId": "co-1", "ownerId": "unknown-principal", "status": "active",
	})
	require.NoError(t, err)
	td3Str := string(td3)
	_, err = liveAccess.GrantOrUpdateAccess(ctx, domain.GrantAccessParams{
		ThreadID: "t-live-3", UserID: "unknown-principal", Role: "owner", RuntimeRole: "owner", ThreadData: &td3Str,
	})
	require.NoError(t, err)
	var srcDef string
	require.NoError(t, pool.QueryRow(ctx, `SELECT source FROM thread_teams WHERE thread_id='t-live-3' AND team_id=$1`, defaultTeamID).Scan(&srcDef))
	require.Equal(t, "default", srcDef)

	// 4. Archiver replay preserves human user owner_id and populates thread_teams idempotently.
	writer := archiver.NewPostgresWriter(pool, zap.NewNop())
	metaEvents := []archiver.StreamEvent{
		{Data: map[string]string{"threadId": "t-arch-human", "companyId": "co-1", "ownerId": "user-b", "rulebookName": "rb-a", "status": "active"}},
		{Data: map[string]string{"threadId": "t-arch-default", "companyId": "co-1", "ownerId": "ghost", "status": "active"}},
	}
	_, err = writer.WriteThreadMetadata(ctx, metaEvents)
	require.NoError(t, err)
	// Replay again to verify idempotency.
	_, err = writer.WriteThreadMetadata(ctx, metaEvents)
	require.NoError(t, err)

	var savedOwner string
	require.NoError(t, pool.QueryRow(ctx, `SELECT owner_id FROM threads WHERE id='t-arch-human'`).Scan(&savedOwner))
	require.Equal(t, "user-b", savedOwner, "human owner_id must not be nulled on archiver replay")

	require.NoError(t, pool.QueryRow(ctx, `SELECT source FROM thread_teams WHERE thread_id='t-arch-human' AND team_id=$1`, teamB.ID).Scan(&srcB))
	require.Equal(t, "starter", srcB)
	require.NoError(t, pool.QueryRow(ctx, `SELECT source FROM thread_teams WHERE thread_id='t-arch-human' AND team_id=$1`, teamA.ID).Scan(&srcA))
	require.Equal(t, "rulebook", srcA)
	require.NoError(t, pool.QueryRow(ctx, `SELECT source FROM thread_teams WHERE thread_id='t-arch-default' AND team_id=$1`, defaultTeamID).Scan(&srcDef))
	require.Equal(t, "default", srcDef)
}
