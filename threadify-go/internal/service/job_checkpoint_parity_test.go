package service

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/internal/domain"
	"go.uber.org/zap"
)

func TestCheckpointResultDoesNotChangeAfterLedgerFlush(t *testing.T) {
	ctx := context.Background()
	store, ledger := newMemJobStore(), newMemJobLedger()
	svc := NewJobService(store, ledger, nil, nil, nil, loopbackJobsConfig(), zap.NewNop())
	output := json.RawMessage(`{"number":42,"bool":false,"nil":null}`)
	require.NoError(t, store.UpsertRunStep(ctx, domain.JobRunStep{
		RunID: "run", Seq: 1, Status: domain.JobStepStatusCompleted,
		OutputJSON: output, ContextJSON: json.RawMessage(`{"summary":"saved"}`),
	}))
	for _, flushed := range []bool{false, true} {
		if flushed {
			ledger.entries["thread"] = []memLedgerEntry{{stepName: "checkpoint", idempotencyKey: "once", context: map[string]any{"summary": "saved"}}}
		}
		hit, result, err := svc.loadCheckpoint(ctx, "thread", "run", 1, "checkpoint", "once")
		require.NoError(t, err)
		require.True(t, hit)
		require.JSONEq(t, string(output), string(result), "flushed=%v", flushed)
	}
}
