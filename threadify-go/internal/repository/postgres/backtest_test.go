package postgres

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBacktestPreservesRecordedStatusAndOccurrence(t *testing.T) {
	steps := decodeBacktestSteps([]byte(`[
		{"status":"failed","payload":{"step_name":"Card payment","idempotency_key":"card-1047"}},
		{"status":"success","payload":{"step_name":"Cash payment","idempotency_key":"cash-1047"}},
		{"status":"success","payload":{"step_name":"Card payment","status":"failed","idempotency_key":"retry"}},
		{"status":null,"payload":{"step_name":"Legacy","status":"skipped"}},
		{"payload":{"step_name":"No status"}}
	]`))
	require.Len(t, steps, 5)
	require.Equal(t, "failed", steps[0].Status)
	require.Equal(t, "card-1047", steps[0].IdempotencyKey)
	require.Equal(t, "success", steps[1].Status)
	require.Equal(t, 0, steps[1].Retries)
	require.Equal(t, "success", steps[2].Status)
	require.Equal(t, 1, steps[2].Retries)
	require.Equal(t, "skipped", steps[3].Status)
	require.Equal(t, "success", steps[4].Status)
}
