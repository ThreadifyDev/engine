package postgres

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRecordedPreviousStepKey(t *testing.T) {
	pool := actorTestPool(t)
	ctx := context.Background()
	_, err := pool.Exec(ctx, `
		CREATE TABLE threads(id text, company_id text);
		CREATE TABLE thread_step_states(id text, thread_id text, step_name text, idempotency_key text,
			status text, retry_count int, first_seen_at timestamp, last_updated_at timestamp,
			started_at timestamp, finished_at timestamp, previous_step text, actor text,
			actor_service text, latest_context jsonb, required_steps jsonb);
		CREATE TABLE thread_live_step_states(thread_id text, step_name text, idempotency_key text,
			latest_step_id text, previous_step text);
		INSERT INTO threads VALUES ('thread','co-a');
		INSERT INTO thread_step_states VALUES
			('call','thread','risk','k','success',0,now(),now(),NULL,NULL,'stock','user-a',NULL,NULL,'[{"stepName":"stock","idempotencyKey":"item:2","status":"success"}]'),
			('old','stale','risk','k','success',0,now(),now(),NULL,NULL,'stock','user-a',NULL,NULL,NULL);
		INSERT INTO thread_live_step_states VALUES
			('thread','risk','k','call','stock:item:2'),
			('stale','risk','k','retry','stock:retry'),
			('other','risk','k','call','stock:other');`)
	require.NoError(t, err)
	repo := NewStepStateRepository(pool)
	steps, err := repo.GetStepsWithPermissionCheck(ctx, "thread", "co-a", nil, nil, nil, nil)
	require.NoError(t, err)
	require.Len(t, steps, 1)
	require.Equal(t, "stock", steps[0].PreviousStep)
	require.Len(t, steps[0].RequiredSteps, 1)
	require.Equal(t, "item:2", steps[0].RequiredSteps[0].IdempotencyKey)
	require.NotNil(t, steps[0].PreviousStepKey)
	require.Equal(t, "stock:item:2", *steps[0].PreviousStepKey)

	actor := "user-a"
	own, err := repo.GetStepsWithPermissionCheck(ctx, "thread", "co-a", nil, nil, nil, &actor)
	require.NoError(t, err)
	require.Len(t, own, 1)
	require.Nil(t, own[0].PreviousStepKey)
	require.Empty(t, own[0].RequiredSteps)

	batch, err := repo.GetStepsBatch(ctx, []string{"stale"})
	require.NoError(t, err)
	require.Len(t, batch["stale"], 1)
	require.Nil(t, batch["stale"][0].PreviousStepKey)
}
