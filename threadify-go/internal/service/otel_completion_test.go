package service

import (
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/internal/domain"
	"testing"
)

func TestOTelLifecycleOnlyOwnsContractFreeCorrelatedThreads(t *testing.T) {
	traceID := "01020304050607080910111213141516"
	thread := &domain.Thread{ID: uuid.NewSHA1(uuid.NameSpaceOID, []byte("company:"+traceID)).String(), CompanyID: "company", Refs: map[string]string{"otel_trace_id": traceID}}
	require.True(t, isOwnedOTelThread(thread, "company", "", true, traceID))
	require.True(t, isOwnedOTelThread(thread, "company", "team-default", true, traceID))
	require.False(t, isOwnedOTelThread(thread, "company", "team-a", false, traceID))
	require.False(t, isOwnedOTelThread(thread, "other", "", true, traceID))
	require.False(t, isOwnedOTelThread(thread, "company", "", true, ""))
	require.False(t, isOwnedOTelThread(thread, "company", "", true, "another-trace"))
	thread.ContractName = "workflow"
	require.False(t, isOwnedOTelThread(thread, "company", "", true, traceID))
	thread.ContractName = ""
	contractID := "contract"
	thread.ContractID = &contractID
	require.False(t, isOwnedOTelThread(thread, "company", "", true, traceID))
	thread.ContractID = nil
	thread.ID = uuid.NewString()
	require.False(t, isOwnedOTelThread(thread, "company", "", true, traceID), "explicit existing workflows must not auto-close")
}

func TestOTelLifecyclePerTeamOwnership(t *testing.T) {
	traceID := "01020304050607080910111213141516"

	// Non-default team trace-correlated thread
	traceThread := &domain.Thread{
		ID:        correlatedThreadID("company", "team-a", false, traceID),
		CompanyID: "company",
		Refs:      map[string]string{"otel_trace_id": traceID},
	}
	require.True(t, isOwnedOTelThread(traceThread, "company", "team-a", false, traceID))
	require.False(t, isOwnedOTelThread(traceThread, "company", "team-b", false, traceID))
	require.False(t, isOwnedOTelThread(traceThread, "company", "team-default", true, traceID))

	// Non-default team threadKey-correlated thread
	keyThread := &domain.Thread{
		ID:        correlatedThreadID("company", "team-a", false, threadKeyCorrelationID("order-42")),
		CompanyID: "company",
		Refs:      map[string]string{"threadify.thread_key": "order-42"},
	}
	require.True(t, isOwnedOTelThread(keyThread, "company", "team-a", false, traceID))
	require.False(t, isOwnedOTelThread(keyThread, "company", "team-b", false, traceID))
	require.False(t, isOwnedOTelThread(keyThread, "company", "team-default", true, traceID))
}
