package service

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/internal/domain"
)

func TestLookBackDecision(t *testing.T) {
	req := domain.WaitRequest{Action: domain.WaitActionWaitFor, ThreadID: "thread", StepName: "funds_settled"}
	reply := func() *domain.WaitResult {
		return &domain.WaitResult{Action: domain.WaitActionWaitFor, Status: "success", ThreadID: "thread", StepName: "funds_settled", Decision: "denied"}
	}
	judged := func(decision, stepStatus string) *domain.WaitResult {
		return &domain.WaitResult{Action: "waitFor", ThreadID: "thread", StepName: "funds_settled", StepID: "event-1", StepStatus: stepStatus, Decision: decision}
	}

	// Not reported yet: wait while the thread is active, give up once it ended.
	require.Equal(t, "pending", lookBackDecision(req, domain.ThreadStatusActive, nil, reply()).Decision)
	ended := lookBackDecision(req, "completed", nil, reply())
	require.Equal(t, "unavailable", ended.Decision)
	require.Contains(t, ended.Message, "completed")

	// Reported but still being judged.
	pending := lookBackDecision(req, domain.ThreadStatusActive, judged("pending", "success"), reply())
	require.Equal(t, "pending", pending.Decision)
	require.Equal(t, "event-1", pending.StepID)

	// Correct = succeeded and every rule passed.
	passed := lookBackDecision(req, domain.ThreadStatusActive, judged("passed", "success"), reply())
	require.Equal(t, "passed", passed.Decision)
	require.Equal(t, "event-1", passed.StepID)
	require.Equal(t, domain.WaitActionWaitFor, passed.Action)

	require.Equal(t, "violated", lookBackDecision(req, domain.ThreadStatusActive, judged("violated", "success"), reply()).Decision)
	require.Equal(t, "violated", lookBackDecision(req, domain.ThreadStatusActive, judged("violated", "failed"), reply()).Decision)

	failed := lookBackDecision(req, domain.ThreadStatusActive, judged("passed", "failed"), reply())
	require.Equal(t, "failed", failed.Decision)
	require.Equal(t, "event-1", failed.StepID)
	require.Equal(t, "failed", lookBackDecision(req, domain.ThreadStatusActive, judged("passed", "error"), reply()).Decision)

	require.Equal(t, "unavailable", lookBackDecision(req, domain.ThreadStatusActive, judged("passed", ""), reply()).Decision)
	require.Equal(t, "unavailable", lookBackDecision(req, "completed", judged("cancelled", "success"), reply()).Decision)
	require.Equal(t, "unvalidated", lookBackDecision(req, domain.ThreadStatusActive, judged("unvalidated", "success"), reply()).Decision)
}

func TestHandleWaitRejectsUnknownAction(t *testing.T) {
	result := (&ThreadService{}).HandleWait(t.Context(), domain.WaitRequest{Action: "should", ThreadID: "thread", StepName: "charge"}, "owner", "company")
	require.Equal(t, "denied", result.Decision)
	require.Equal(t, "Unknown wait action", result.Message)
}
