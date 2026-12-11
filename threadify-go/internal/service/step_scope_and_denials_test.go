package service

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/repository/postgres"
	enginemocks "github.com/threadify/engine/internal/service/mocks/engine"
	"github.com/threadify/engine/pkg/rulebook"
)

type memoryGuardrailStore struct {
	mu        sync.Mutex
	omitted   map[string]map[string]int64
	denials   map[string][]rulebook.StepDenial
	nextSteps map[string][]rulebook.NextStepExpectation
}

func newMemoryGuardrailStore() *memoryGuardrailStore {
	return &memoryGuardrailStore{
		omitted:   make(map[string]map[string]int64),
		denials:   make(map[string][]rulebook.StepDenial),
		nextSteps: make(map[string][]rulebook.NextStepExpectation),
	}
}

func (m *memoryGuardrailStore) RecordOmittedStep(_ context.Context, threadID, stepName string) (map[string]int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.omitted[threadID] = rulebook.IncrementOmittedStep(m.omitted[threadID], stepName)
	cp := make(map[string]int64, len(m.omitted[threadID]))
	for k, v := range m.omitted[threadID] {
		cp[k] = v
	}
	return cp, nil
}

func (m *memoryGuardrailStore) GetOmittedSteps(_ context.Context, threadID string) (map[string]int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := make(map[string]int64, len(m.omitted[threadID]))
	for k, v := range m.omitted[threadID] {
		cp[k] = v
	}
	return cp, nil
}

func (m *memoryGuardrailStore) RecordDenial(_ context.Context, threadID string, denial rulebook.StepDenial) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	list := m.denials[threadID]
	if denial.Count <= 0 {
		denial.Count = 1
	}
	if n := len(list); n > 0 && list[n-1].Step == denial.Step && list[n-1].Rule == denial.Rule && list[n-1].Actor == denial.Actor {
		list[n-1].Count += denial.Count
		list[n-1].LastAt = denial.LastAt
		if denial.Message != "" {
			list[n-1].Message = denial.Message
		}
		m.denials[threadID] = list
		return false, nil
	}
	m.denials[threadID] = append(list, denial)
	return true, nil
}

func (m *memoryGuardrailStore) ListDenials(_ context.Context, threadID string) ([]rulebook.StepDenial, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]rulebook.StepDenial(nil), m.denials[threadID]...), nil
}

func (m *memoryGuardrailStore) SetNextSteps(_ context.Context, threadID string, next []rulebook.NextStepExpectation) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := make([]rulebook.NextStepExpectation, len(next))
	copy(cp, next)
	m.nextSteps[threadID] = cp
	return nil
}

func (m *memoryGuardrailStore) GetNextSteps(_ context.Context, threadID string) ([]rulebook.NextStepExpectation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]rulebook.NextStepExpectation(nil), m.nextSteps[threadID]...), nil
}

type namedFakeRulebooks struct {
	byName map[string]*domain.StoredRulebookVersion
}

func (f *namedFakeRulebooks) GetRulebookAndVersionByName(_ context.Context, name, _ string, _ int) (*domain.StoredRulebook, *domain.StoredRulebookVersion, error) {
	v, ok := f.byName[name]
	if !ok {
		return nil, nil, errors.New("not found")
	}
	live := 1
	return &domain.StoredRulebook{ID: "c-" + name, Name: name, LatestVersion: 1, LiveVersion: &live}, v, nil
}

func TestHandleCodeCanRecordsDenialsAndTripsCircuitBreaker(t *testing.T) {
	const agentRulebook = `
const { rulebook, buildRule, threadify } = require("@threadify/rules");
module.exports = rulebook("agent_guard", [
  buildRule("Stripe refund cap", {
    before: "mcp:stripe:*",
    check({ step, deny }) {
      if (Number(step.context.amount || 0) > 100) {
        deny("Refund over 100 blocked");
      }
    }
  }),
  buildRule("Circuit breaker after 3 denials", {
    before: "*",
    check({ thread, deny }) {
      if (thread.denialCount() >= 3) {
        deny("Agent blocked after 3 denials");
      }
    }
  })
], {
  steps: {
    allow: threadify.DECLARED,
    ignore: ["llm.token"],
    onUnknown: threadify.DENY
  }
});`

	rulebooks := &namedFakeRulebooks{
		byName: map[string]*domain.StoredRulebookVersion{
			"agent_guard": codeVersion(t, agentRulebook),
		},
	}
	guardrails := newMemoryGuardrailStore()
	codeSvc := NewCodeRulebookService(rulebooks, memoryStepLog{}, zap.NewNop())
	codeSvc.SetGuardrailStore(guardrails)

	ts := &ThreadService{
		codeRulebooks: codeSvc,
		logger:        zap.NewNop(),
	}
	v := 1
	thread := &domain.Thread{
		ID:              "t-can-1",
		RulebookName:    "agent_guard",
		RulebookVersion: &v,
		CompanyID:       "co",
		Status:          domain.ThreadStatusActive,
	}

	callCan := func(step string, ctx map[string]any) *domain.WaitResult {
		reply := &domain.WaitResult{Action: domain.WaitActionCan, Status: "success", ThreadID: thread.ID, StepName: step, Decision: "denied"}
		return ts.handleCodeCan(context.Background(), domain.WaitRequest{
			Action:   domain.WaitActionCan,
			ThreadID: thread.ID,
			StepName: step,
			Context:  ctx,
		}, "agent-key", thread, reply)
	}

	// 1) Denied twice by stripe cap -> coalesces into 1 denial entry with count=2.
	r1 := callCan("mcp:stripe:refund", map[string]any{"amount": 250})
	require.Equal(t, "denied", r1.Decision)
	require.Equal(t, "Refund over 100 blocked", r1.Message)

	r2 := callCan("mcp:stripe:refund", map[string]any{"amount": 300})
	require.Equal(t, "denied", r2.Decision)

	denials, err := guardrails.ListDenials(context.Background(), thread.ID)
	require.NoError(t, err)
	require.Len(t, denials, 1)
	require.Equal(t, 2, denials[0].Count)
	require.Equal(t, "Stripe refund cap", denials[0].Rule)

	// 2) Third denial: unlisted step blocked by $steps.allow.
	r3 := callCan("mcp:github:delete_repo", nil)
	require.Equal(t, "denied", r3.Decision)
	require.Contains(t, r3.Message, "not allowed")

	denials, err = guardrails.ListDenials(context.Background(), thread.ID)
	require.NoError(t, err)
	require.Len(t, denials, 2)
	require.Equal(t, rulebook.StepScopeRuleName, denials[1].Rule)

	// 3) Fourth call: even a normally-valid mcp:stripe:refund (amount=10) is now
	// blocked by the `before: "*"` circuit breaker seeing denialCount() == 3!
	r4 := callCan("mcp:stripe:refund", map[string]any{"amount": 10})
	require.Equal(t, "denied", r4.Decision)
	require.Equal(t, "Agent blocked after 3 denials", r4.Message)
}

func TestRecordEventEnforcesStepScopeIgnoreAndDeny(t *testing.T) {
	const scopedRulebook = `
const { rulebook, buildRule, threadify } = require("@threadify/rules");
module.exports = rulebook("scoped_ingest", [
  buildRule("Audit charge", {
    on: "mcp:stripe:*",
    check() {}
  })
], {
  steps: {
    allow: threadify.DECLARED,
    ignore: ["llm.*", "mcp:fs:read_*"],
    onUnknown: threadify.DENY
  }
});`

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockThreadRepo := enginemocks.NewMockThreadRepository(ctrl)
	mockPlan := enginemocks.NewMockPlanService(ctrl)
	mockStepEvent := enginemocks.NewMockStepEventProcessor(ctrl)

	v := 1
	thread := &domain.Thread{
		ID:              "t-ingest-1",
		RulebookName:    "scoped_ingest",
		RulebookVersion: &v,
		OwnerID:         "owner-1",
		CompanyID:       "co",
		Status:          domain.ThreadStatusActive,
	}

	rulebooks := &namedFakeRulebooks{
		byName: map[string]*domain.StoredRulebookVersion{
			"scoped_ingest": codeVersion(t, scopedRulebook),
		},
	}
	guardrails := newMemoryGuardrailStore()
	codeSvc := NewCodeRulebookService(rulebooks, memoryStepLog{}, zap.NewNop())
	codeSvc.SetGuardrailStore(guardrails)

	ts := &ThreadService{
		repo:             mockThreadRepo,
		accessService:    NewThreadAccessService(nil, nil, nil, zap.NewNop()),
		planService:      mockPlan,
		stepEventService: mockStepEvent,
		codeRulebooks:    codeSvc,
		logger:           zap.NewNop(),
	}

	mockPlan.EXPECT().CheckCompany(gomock.Any(), "co").Return(nil).AnyTimes()
	mockThreadRepo.EXPECT().Get(gomock.Any(), thread.ID, gomock.Any()).Return(thread, nil).AnyTimes()
	// Neither ignored nor denied steps should EVER write to stepEventService!

	now := time.Now().UTC().Format(time.RFC3339Nano)
	// 1) Ignored steps bump capped omittedSteps and return success with code="step_omitted".
	for i := 0; i < rulebook.MaxOmittedStepKeys+3; i++ {
		resp := ts.RecordEventForIngestion(context.Background(), &domain.RecordEventCmd{
			ThreadID:   thread.ID,
			StepName:   fmt.Sprintf("llm.noise_%02d", i),
			Status:     StepStatusSuccess,
			StartedAt:  now,
			FinishedAt: now,
			Context:    map[string]string{},
		}, "owner-1", "co")
		require.Equal(t, StepStatusSuccess, resp.Status)
		require.Equal(t, "step_omitted", resp.Code)
	}
	omitted, err := guardrails.GetOmittedSteps(context.Background(), thread.ID)
	require.NoError(t, err)
	require.Len(t, omitted, rulebook.MaxOmittedStepKeys+1)
	require.Equal(t, int64(3), omitted[rulebook.OmittedStepsOverflowKey])

	// 2) Unlisted step with onUnknown: threadify.DENY is rejected and logged in denials.
	denyResp := ts.RecordEventForIngestion(context.Background(), &domain.RecordEventCmd{
		ThreadID:   thread.ID,
		StepName:   "mcp:github:delete_repo",
		Status:     StepStatusSuccess,
		StartedAt:  now,
		FinishedAt: now,
		Context:    map[string]string{},
	}, "owner-1", "co")
	require.Equal(t, StepStatusError, denyResp.Status)
	require.Equal(t, "step_not_allowed", denyResp.Code)

	denials, err := guardrails.ListDenials(context.Background(), thread.ID)
	require.NoError(t, err)
	require.Len(t, denials, 1)
	require.Equal(t, "mcp:github:delete_repo", denials[0].Step)
	require.Equal(t, rulebook.StepScopeRuleName, denials[0].Rule)
}

func TestBacktestReplayRespectsStepScope(t *testing.T) {
	const code = `
const { rulebook, buildRule, threadify } = require("@threadify/rules");
module.exports = rulebook("bt_scope", [
  buildRule("Only mcp stripe", {
    on: "mcp:stripe:*",
    check({ thread, violate }) {
      if ((thread.omittedSteps["llm.token"] || 0) !== 2) {
        violate("expected 2 omitted llm.token steps before stripe call");
      }
    }
  })
], {
  steps: {
    allow: threadify.DECLARED,
    ignore: ["llm.*"],
    onUnknown: threadify.DENY
  }
});`

	rb, err := rulebook.Compile(code, rulebook.DefaultLimits)
	require.NoError(t, err)
	bundle := &rulebook.Bundle{
		Root:    rulebook.VersionedRulebook{Version: 1, Rulebook: rb},
		Members: []rulebook.VersionedRulebook{{Version: 1, Rulebook: rb}},
	}

	item := postgres.BacktestThreadData{
		Thread: &domain.Thread{ID: "t-bt", RulebookName: "bt_scope", Status: domain.ThreadStatusActive},
		Steps: []rulebook.Step{
			{Name: "llm.token", Status: "success", At: "2026-01-01T00:00:01Z"},
			{Name: "llm.token", Status: "success", At: "2026-01-01T00:00:02Z"},
			{Name: "mcp:stripe:charge", Status: "success", At: "2026-01-01T00:00:03Z"},
			{Name: "rogue_step", Status: "success", At: "2026-01-01T00:00:04Z"},
		},
	}

	violations, err := replayThreadWithRelations(context.Background(), bundle, item, nil, "co", nil)
	require.NoError(t, err)
	require.Len(t, violations, 1)
	require.Equal(t, "rogue_step", violations[0].Step)
	require.Equal(t, rulebook.StepScopeRuleName, violations[0].Rule)
	require.Equal(t, rulebook.OutcomeDenied, violations[0].Outcome)
}

func TestStrictNextStepEnforcesCanAndRecordEvent(t *testing.T) {
	const strictFlowRulebook = `
const { rulebook, buildRule, threadify } = require("@threadify/rules");
module.exports = rulebook("strict_flow", [
  buildRule("Must start with lookup", {
    on: "$thread.started",
    check({ next }) {
      next("lookup_order", { mode: threadify.STRICT, reason: "Must look up order first" });
    }
  }),
  buildRule("After lookup require approval", {
    on: "lookup_order",
    check({ next }) {
      next("human_approval", { mode: threadify.STRICT, reason: "Approval must follow lookup" });
    }
  })
], {
  steps: {
    allow: threadify.ALL,
    ignore: ["llm.*"]
  }
});`

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	mockThreadRepo := enginemocks.NewMockThreadRepository(ctrl)
	mockPlan := enginemocks.NewMockPlanService(ctrl)
	mockStepEvent := enginemocks.NewMockStepEventProcessor(ctrl)

	v := 1
	thread := &domain.Thread{
		ID:              "t-strict-1",
		RulebookName:    "strict_flow",
		RulebookVersion: &v,
		OwnerID:         "owner-1",
		CompanyID:       "co",
		Status:          domain.ThreadStatusActive,
		StartedAt:       time.Now().UTC(),
	}

	rulebooks := &namedFakeRulebooks{
		byName: map[string]*domain.StoredRulebookVersion{
			"strict_flow": codeVersion(t, strictFlowRulebook),
		},
	}
	guardrails := newMemoryGuardrailStore()
	codeSvc := NewCodeRulebookService(rulebooks, memoryStepLog{}, zap.NewNop())
	codeSvc.SetGuardrailStore(guardrails)

	ts := &ThreadService{
		repo:             mockThreadRepo,
		accessService:    NewThreadAccessService(nil, nil, nil, zap.NewNop()),
		planService:      mockPlan,
		stepEventService: mockStepEvent,
		codeRulebooks:    codeSvc,
		logger:           zap.NewNop(),
	}

	mockPlan.EXPECT().CheckCompany(gomock.Any(), "co").Return(nil).AnyTimes()
	mockThreadRepo.EXPECT().Get(gomock.Any(), thread.ID, gomock.Any()).Return(thread, nil).AnyTimes()

	// 1) Simulate $thread.started setting STRICT next step = lookup_order.
	rb, err := codeSvc.ForThread(context.Background(), thread)
	require.NoError(t, err)
	startRes, err := codeSvc.EvaluateThreadStart(context.Background(), rb, thread)
	require.NoError(t, err)
	require.NoError(t, codeSvc.ApplyNextStepTransition(context.Background(), thread.ID, nil, startRes.NextSteps, thread.StartedAt))

	// 2) `can("issue_refund")` is denied by $next.strict and returns reply.NextSteps.
	reply := &domain.WaitResult{Action: domain.WaitActionCan, Status: "success", ThreadID: thread.ID, StepName: "issue_refund", Decision: "denied"}
	canRes := ts.handleCodeCan(context.Background(), domain.WaitRequest{
		Action:   domain.WaitActionCan,
		ThreadID: thread.ID,
		StepName: "issue_refund",
	}, "owner-1", thread, reply)
	require.Equal(t, "denied", canRes.Decision)
	require.Contains(t, canRes.Message, `Expected next step "lookup_order"`)
	require.Len(t, canRes.NextSteps, 1)
	require.Equal(t, []string{"lookup_order"}, canRes.NextSteps[0].Steps)

	// 3) Direct recording of wrong step is rejected with code="unexpected_next_step".
	now := time.Now().UTC().Format(time.RFC3339Nano)
	recErr := ts.RecordEventForIngestion(context.Background(), &domain.RecordEventCmd{
		ThreadID:   thread.ID,
		StepName:   "issue_refund",
		Status:     StepStatusSuccess,
		StartedAt:  now,
		FinishedAt: now,
		Context:    map[string]string{},
	}, "owner-1", "co")
	require.Equal(t, StepStatusError, recErr.Status)
	require.Equal(t, "unexpected_next_step", recErr.Code)

	// 4) Ignored noise step (`llm.token`) is STILL omitted cleanly without tripping STRICT!
	recOmit := ts.RecordEventForIngestion(context.Background(), &domain.RecordEventCmd{
		ThreadID:   thread.ID,
		StepName:   "llm.token",
		Status:     StepStatusSuccess,
		StartedAt:  now,
		FinishedAt: now,
		Context:    map[string]string{},
	}, "owner-1", "co")
	require.Equal(t, StepStatusSuccess, recOmit.Status)
	require.Equal(t, "step_omitted", recOmit.Code)

	// Both the can denial and direct-record denial coalesced into 1 entry with count=2.
	denials, err := guardrails.ListDenials(context.Background(), thread.ID)
	require.NoError(t, err)
	require.Len(t, denials, 1)
	require.Equal(t, rulebook.NextStepStrictRuleName, denials[0].Rule)
	require.Equal(t, 2, denials[0].Count)

	// 5) Backtest replay catches an out-of-order step when STRICT next step is active.
	btItem := postgres.BacktestThreadData{
		Thread: thread,
		Steps: []rulebook.Step{
			{Name: "lookup_order", Status: "success", At: "2026-01-01T00:00:01Z"},
			{Name: "issue_refund", Status: "success", At: "2026-01-01T00:00:02Z"},
		},
	}
	btViolations, err := replayThreadWithRelations(context.Background(), rb, btItem, nil, "co", nil)
	require.NoError(t, err)
	require.Len(t, btViolations, 1)
	require.Equal(t, "issue_refund", btViolations[0].Step)
	require.Equal(t, rulebook.NextStepStrictRuleName, btViolations[0].Rule)
	require.Equal(t, rulebook.OutcomeDenied, btViolations[0].Outcome)
}
