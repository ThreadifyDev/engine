package postgres

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestQualifyRunColsPreservesCoalesceArguments(t *testing.T) {
	got := qualifyRunCols("w")
	require.Contains(t, got, "COALESCE(w.workflow_id::text, '')")
	require.NotContains(t, got, "w.''")
	require.Contains(t, got, "w.id, w.company_id, w.team_id")
	require.Contains(t, got, "w.created_at")
}
