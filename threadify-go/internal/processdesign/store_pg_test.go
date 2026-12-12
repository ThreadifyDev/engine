package processdesign

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/internal/config"
	"github.com/threadify/engine/internal/database"
	"github.com/threadify/engine/internal/repository/postgres"
	"github.com/threadify/engine/internal/service"
	sharedauth "threadify-go/shared/auth"
)

func processTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("THREADIFY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set THREADIFY_TEST_DATABASE_URL to test real PostgreSQL")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, dsn)
	require.NoError(t, err)
	schema := fmt.Sprintf("process_design_test_%d", time.Now().UnixNano())
	_, err = admin.Exec(ctx, "CREATE SCHEMA "+schema)
	require.NoError(t, err)
	cfg, err := pgxpool.ParseConfig(dsn)
	require.NoError(t, err)
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(func() {
		pool.Close()
		_, _ = admin.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE")
		admin.Close()
	})
	require.NoError(t, (&database.PostgresDB{Pool: pool}).InitSchema(ctx))
	_, err = pool.Exec(ctx, `INSERT INTO companies (id,name) VALUES ('co-1','Process test')`)
	require.NoError(t, err)
	require.NoError(t, (&database.PostgresDB{Pool: pool}).InitSchema(ctx))
	return pool
}

// Exercise JSONB projection and row locking against PostgreSQL, where JSON
// key ordering and concurrent writers differ from the in-memory handler tests.
func TestStoreProgressAndClaimsPostgres(t *testing.T) {
	pool := processTestPool(t)
	ctx := context.Background()
	store := &PGStore{Pool: pool}
	p := approved(t)
	require.NoError(t, p.Start(Start{Revision: p.Revision, Phase: "generation", Tasks: []Task{{ID: "job", Role: "jobs"}, {ID: "review", Role: "review"}}}))
	require.NoError(t, store.Create(ctx, "co-1", "u1", p))
	for _, scope := range [][2]string{{"other", "u1"}, {"co-1", "other"}} {
		_, err := store.Get(ctx, scope[0], scope[1], p.ID)
		require.ErrorIs(t, err, ErrNotFound)
		_, err = store.Progress(ctx, scope[0], scope[1], p.ID)
		require.ErrorIs(t, err, ErrNotFound)
		_, err = store.Mutate(ctx, scope[0], scope[1], p.ID, func(*Process) error { t.Fatal("cross-scope mutation"); return nil })
		require.ErrorIs(t, err, ErrNotFound)
	}
	claims := []string{uuid.NewString(), uuid.NewString()}
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for _, claim := range claims {
		wg.Add(1)
		go func(claim string) {
			defer wg.Done()
			_, err := store.Mutate(ctx, "co-1", "u1", p.ID, func(current *Process) error {
				return current.UpdateTask(p.Run.ID, "job", TaskUpdate{Claim: claim, Status: "running"})
			})
			results <- err
		}(claim)
	}
	wg.Wait()
	close(results)
	successes := 0
	for err := range results {
		if err == nil {
			successes++
		} else {
			require.ErrorContains(t, err, "another invocation")
		}
	}
	require.Equal(t, 1, successes, "only one concurrent worker owns the task")
	p, err := store.Get(ctx, "co-1", "u1", p.ID)
	require.NoError(t, err)
	completion := TaskUpdate{Claim: p.Run.Tasks[0].Claim, Status: "completed", Result: json.RawMessage(`{"source":"private source","contracts":"private contracts"}`)}
	for range 2 {
		_, err = store.Mutate(ctx, "co-1", "u1", p.ID, func(current *Process) error { return current.UpdateTask(p.Run.ID, "job", completion) })
		require.NoError(t, err, "JSONB reordering must not break idempotent completion")
	}
	_, err = store.Mutate(ctx, "co-1", "u1", p.ID, func(current *Process) error {
		claim := uuid.NewString()
		if err := current.UpdateTask(p.Run.ID, "review", TaskUpdate{Claim: claim, Status: "running"}); err != nil {
			return err
		}
		return current.UpdateTask(p.Run.ID, "review", TaskUpdate{Claim: claim, Status: "completed", Result: json.RawMessage(`{"review":"Needs an integration binding","other":"private analysis"}`)})
	})
	require.NoError(t, err)
	progress, err := store.Progress(ctx, "co-1", "u1", p.ID)
	require.NoError(t, err)
	b, err := json.Marshal(progress)
	require.NoError(t, err)
	require.NotContains(t, string(b), "private")
	require.NotContains(t, string(b), "description")
	require.Contains(t, string(b), "Needs an integration binding")
	list, err := store.List(ctx, "co-1", "u1")
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.Empty(t, list[0].Description)
	require.True(t, list[0].HasUnderstanding)
	require.NotNil(t, list[0].Run)
	require.Equal(t, p.Run.ID, list[0].Run.ID)
	require.Empty(t, list[0].Run.Tasks)
}

// Use the production services and schema to verify create-only draft writes,
// response receipts, and exact-provenance recovery for every resource kind.
func TestResourceDraftWriteAndRecoveryPostgres(t *testing.T) {
	pool := processTestPool(t)
	ctx := context.Background()
	jobs := postgres.NewJobRepository(pool)
	team, err := jobs.DefaultTeamID(ctx)
	require.NoError(t, err)
	ctx = context.WithValue(ctx, sharedauth.CtxTeamID, team)
	writer := &EngineWriter{
		Pool:      pool,
		Rulebooks: service.NewRulebookAPIService(postgres.NewRulebookRepository(pool), nil, nil, nil, nil),
		Jobs:      service.NewJobService(jobs, nil, nil, nil, nil, config.JobsConfig{}, nil),
		Profiles:  service.NewProfileCodeService(pool, nil, nil, nil),
		Webhooks:  service.NewWebhookService(postgres.NewWebhookHandlerRepository(pool), nil),
	}
	sources := map[string]string{
		"rulebook": `import {rulebook,buildRule} from "@threadify/rules"; export default rulebook("process_rulebook", [buildRule("required", {on:"verified",check(){}})]);`,
		"job":      `import {job} from "@threadify/jobs"; export default job("process_job", {run(){throw new Error("must never execute")}});`,
		"profile":  `import {profile} from "@threadify/profiles"; export default profile("process_profile", {name:"Suppliers",refs:["supplier_id"],metrics:{}});`,
		"webhook":  `import {webhook} from "@threadify/webhooks"; export default webhook("process_webhook", {on:["test.verified"],handle(){throw new Error("must never execute")}});`,
	}
	for kind, source := range sources {
		t.Run(kind, func(t *testing.T) {
			a := Artifact{ArtifactPlan: ArtifactPlan{Kind: kind, Name: "process_" + kind}, Source: source}
			c, err := compile(a)
			require.NoError(t, err)
			c.CreationID = uuid.NewString()
			exists, err := writer.Exists(ctx, "co-1", a)
			require.NoError(t, err)
			require.False(t, exists)
			receipt, err := writer.Write(ctx, "co-1", "u1", c)
			require.NoError(t, err)
			require.Equal(t, c.CreationID, receipt.ID)
			require.Equal(t, 1, receipt.Version)
			exists, err = writer.Exists(ctx, "co-1", a)
			require.NoError(t, err)
			require.True(t, exists)
			recovered, err := writer.Recover(ctx, "co-1", "u1", c)
			require.NoError(t, err)
			require.Equal(t, &receipt, recovered)
			_, err = writer.Write(ctx, "co-1", "u1", c)
			require.Error(t, err, "an existing name must never create a second version")
			for _, changed := range []CompiledArtifact{
				{Artifact: a, JavaScript: c.JavaScript, CreationID: uuid.NewString()},
				{Artifact: a, JavaScript: c.JavaScript + "\n// edited", CreationID: c.CreationID},
				{Artifact: Artifact{ArtifactPlan: a.ArtifactPlan, Source: source + "\n// edited"}, JavaScript: c.JavaScript, CreationID: c.CreationID},
			} {
				recovered, err := writer.Recover(ctx, "co-1", "u1", changed)
				require.NoError(t, err)
				require.Nil(t, recovered, "cannot adopt another resource or edited source")
			}
			for _, scope := range [][2]string{{"other", "u1"}, {"co-1", "other"}} {
				recovered, err := writer.Recover(ctx, scope[0], scope[1], c)
				require.NoError(t, err)
				require.Nil(t, recovered)
			}
			recovered, err = writer.Recover(context.WithValue(ctx, sharedauth.CtxTeamID, "other-team"), "co-1", "u1", c)
			require.NoError(t, err)
			require.Nil(t, recovered)
			// Recovery only accepts untouched draft v1, never a published resource.
			table := map[string]string{"rulebook": "rulebooks", "job": "jobs", "profile": "entity_profile_type", "webhook": "webhook_handlers"}[kind]
			_, err = pool.Exec(ctx, "UPDATE "+table+" SET live_version=1 WHERE id::text=$1", c.CreationID)
			require.NoError(t, err)
			recovered, err = writer.Recover(ctx, "co-1", "u1", c)
			require.NoError(t, err)
			require.Nil(t, recovered)
		})
	}
}
