package service

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/threadify/engine/internal/domain"
	enginemocks "github.com/threadify/engine/internal/service/mocks/engine"
	"github.com/threadify/engine/pkg/rulebook"
)

const refundsRulebook = `
const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("refunds", [
  buildRule("Refund no more than paid", {
    on: "issue_refund",
    severity: "critical",
    check({ thread, step, violate }) {
      const pay = thread.step("take_payment");
      const paid = pay ? Number(pay.context.amount) : 0;
      if (Number(step.context.amount) > paid) violate("Refund is more than the " + paid + " paid", { evidence: { paid } });
    },
  }),
  buildRule("Ship only after payment", {
    before: "ship_order",
    check({ thread, deny }) { if (!thread.succeeded("take_payment")) deny("Payment not taken yet"); },
  }),
  buildRule("Receipt sent", {
    on: "$thread.completed",
    severity: "minor",
    check({ thread, violate }) { if (!thread.has("send_receipt")) violate("No receipt was sent"); },
  }),
]);`

// fakeRulebooks serves rulebook versions by name.
type fakeRulebooks struct {
	latest   int
	versions map[int]*domain.StoredRulebookVersion
	lookups  int
}

func (f *fakeRulebooks) GetRulebookAndVersionByName(_ context.Context, name, _ string, version int) (*domain.StoredRulebook, *domain.StoredRulebookVersion, error) {
	f.lookups++
	if name != "refunds" {
		return nil, nil, errors.New("not found")
	}
	c := &domain.StoredRulebook{ID: "c1", Name: name, LatestVersion: f.latest}
	vNum := version
	if vNum <= 0 {
		vNum = f.latest
	}
	v, ok := f.versions[vNum]
	if !ok {
		return c, nil, errors.New("no such version")
	}
	return c, v, nil
}

func codeVersion(t *testing.T, code string) *domain.StoredRulebookVersion {
	t.Helper()
	rb, err := rulebook.Compile(code, rulebook.DefaultLimits)
	require.NoError(t, err)
	graph, err := codeRulebookGraphJSON(rb)
	require.NoError(t, err)
	return &domain.StoredRulebookVersion{Content: code, Source: code, Graph: graph}
}

// memoryStepLog is an in-memory rulebook step log.
type memoryStepLog map[string][]rulebook.Step

func (m memoryStepLog) Append(_ context.Context, threadID string, step rulebook.Step) error {
	m[threadID] = append(m[threadID], step)
	return nil
}

func (m memoryStepLog) List(_ context.Context, threadID string) ([]rulebook.Step, error) {
	return append([]rulebook.Step(nil), m[threadID]...), nil
}

func newCodeRulebooks(t *testing.T) (*CodeRulebookService, *fakeRulebooks, memoryStepLog) {
	t.Helper()
	rulebooks := &fakeRulebooks{latest: 2, versions: map[int]*domain.StoredRulebookVersion{
		2: codeVersion(t, refundsRulebook),
	}}
	steps := memoryStepLog{}
	return NewCodeRulebookService(rulebooks, steps, zap.NewNop()), rulebooks, steps
}

func codeThread() *domain.Thread {
	v := 2
	return &domain.Thread{ID: "t1", RulebookName: "refunds", RulebookVersion: &v, CompanyID: "co", Status: domain.ThreadStatusActive}
}

func TestResolvePinsLatestVersionAndCaches(t *testing.T) {
	svc, rulebooks, _ := newCodeRulebooks(t)
	version, rb, err := svc.Resolve(context.Background(), "refunds", 0, "co")
	require.NoError(t, err)
	require.Equal(t, 2, version)
	require.Equal(t, "refunds", rb.Name)
	require.Len(t, rb.Rules, 3)

	lookups := rulebooks.lookups
	_, again, err := svc.Resolve(context.Background(), "refunds", 2, "co")
	require.NoError(t, err)
	require.Same(t, rb, again, "a pinned version is compiled once")
	require.Equal(t, lookups, rulebooks.lookups, "a cached pinned version needs no database lookup")

	ver, bundle, err := svc.ResolveBundle(context.Background(), "refunds", 2, "co", nil)
	require.NoError(t, err)
	require.Equal(t, 2, ver)
	require.Equal(t, "c1", bundle.Root.ID)

	ts := &ThreadService{codeRulebooks: svc, logger: zap.NewNop()}
	name, id, resolvedVer, errResp := ts.resolveStartRulebook(context.Background(), "refunds", "co")
	require.Nil(t, errResp)
	require.Equal(t, "refunds", name)
	require.Equal(t, "c1", id)
	require.Equal(t, 2, resolvedVer)
}

func TestResolveValidatesStoredRulebookSource(t *testing.T) {
	svc, store, _ := newCodeRulebooks(t)
	store.versions[1] = &domain.StoredRulebookVersion{Content: "module.exports = {"}
	_, _, err := svc.Resolve(context.Background(), "refunds", 1, "co")
	require.ErrorIs(t, err, rulebook.ErrInvalidRulebook)
	require.ErrorContains(t, err, `"refunds" v1`)
	_, _, err = svc.Resolve(context.Background(), "missing", 0, "co")
	require.Error(t, err)
}

func TestEvaluateStepSeesHistoryAndRecordsTheStep(t *testing.T) {
	svc, _, steps := newCodeRulebooks(t)
	thread := codeThread()
	rb, err := svc.ForThread(context.Background(), thread)
	require.NoError(t, err)

	pay := &domain.RecordEventCmd{StepName: "take_payment", Status: "success", Context: map[string]string{"amount": "50"}, ServiceName: "payments"}
	res, err := svc.EvaluateStep(context.Background(), rb, thread, pay, "owner")
	require.NoError(t, err)
	require.Empty(t, res.Verdicts, "no rule watches take_payment")

	refund := &domain.RecordEventCmd{StepName: "issue_refund", Status: "success", Context: map[string]string{"amount": "80"}}
	res, err = svc.EvaluateStep(context.Background(), rb, thread, refund, "owner")
	require.NoError(t, err)
	require.Len(t, res.Verdicts, 1)
	require.Equal(t, rulebook.OutcomeViolated, res.Verdicts[0].Outcome)
	require.Equal(t, "Refund is more than the 50 paid", res.Verdicts[0].Message)

	log := steps["t1"]
	require.Len(t, log, 2)
	require.Equal(t, "take_payment", log[0].Name)
	require.Equal(t, "payments", log[0].Service)
	require.Equal(t, "owner", log[0].Actor)
	require.Equal(t, float64(50), log[0].Context["amount"], "context values are typed the same way as elsewhere in the engine")
	require.NotEmpty(t, log[0].At)
}

func TestEvaluateStepCountsRetries(t *testing.T) {
	svc, _, steps := newCodeRulebooks(t)
	thread := codeThread()
	rb, _ := svc.ForThread(context.Background(), thread)
	for _, status := range []string{"failed", "error", "success"} {
		_, err := svc.EvaluateStep(context.Background(), rb, thread, &domain.RecordEventCmd{StepName: "take_payment", Status: status}, "owner")
		require.NoError(t, err)
	}
	require.Equal(t, []int{0, 1, 2}, []int{steps["t1"][0].Retries, steps["t1"][1].Retries, steps["t1"][2].Retries})
}

func TestEvaluateBeforeDecides(t *testing.T) {
	svc, _, _ := newCodeRulebooks(t)
	thread := codeThread()
	rb, _ := svc.ForThread(context.Background(), thread)

	res, err := svc.EvaluateBefore(context.Background(), rb, thread, "ship_order", "owner", nil)
	require.NoError(t, err)
	require.Equal(t, rulebook.DecisionDeny, res.Decision)

	_, err = svc.EvaluateStep(context.Background(), rb, thread, &domain.RecordEventCmd{StepName: "take_payment", Status: "success"}, "owner")
	require.NoError(t, err)
	res, err = svc.EvaluateBefore(context.Background(), rb, thread, "ship_order", "owner", nil)
	require.NoError(t, err)
	require.Equal(t, rulebook.DecisionAllow, res.Decision)
}

func TestEvaluateBeforeSeesCanContext(t *testing.T) {
	const limits = `
const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("refunds", [
  buildRule("Refunds over 200 need review", {
    before: "issue_refund",
    check({ step, deny }) { if (Number(step.context.amount) > 200) deny("Refund over 200 needs review"); },
  }),
]);`
	rulebooks := &fakeRulebooks{latest: 2, versions: map[int]*domain.StoredRulebookVersion{2: codeVersion(t, limits)}}
	svc := NewCodeRulebookService(rulebooks, memoryStepLog{}, zap.NewNop())
	thread := codeThread()
	rb, err := svc.ForThread(context.Background(), thread)
	require.NoError(t, err)

	res, err := svc.EvaluateBefore(context.Background(), rb, thread, "issue_refund", "owner", map[string]any{"amount": 250})
	require.NoError(t, err)
	require.Equal(t, rulebook.DecisionDeny, res.Decision)

	res, err = svc.EvaluateBefore(context.Background(), rb, thread, "issue_refund", "owner", map[string]any{"amount": 50})
	require.NoError(t, err)
	require.Equal(t, rulebook.DecisionAllow, res.Decision)
}

func TestEvaluateThreadEnd(t *testing.T) {
	svc, _, _ := newCodeRulebooks(t)
	thread := codeThread()
	thread.Status = domain.ThreadStatusCompleted
	rb, _ := svc.ForThread(context.Background(), thread)
	res, err := svc.EvaluateThreadEnd(context.Background(), rb, thread)
	require.NoError(t, err)
	require.Len(t, res.Verdicts, 1)
	require.Equal(t, rulebook.OutcomeViolated, res.Verdicts[0].Outcome)

	// `on: "$thread.completed"` rules don't judge a cancelled thread.
	thread.Status = domain.ThreadStatusCancelled
	res, err = svc.EvaluateThreadEnd(context.Background(), rb, thread)
	require.NoError(t, err)
	require.Empty(t, res.Verdicts)
}

func TestRuleViolationsKeepOnlyFailures(t *testing.T) {
	out := ruleViolations("refunds", []rulebook.Verdict{
		{Rule: "ok", Outcome: rulebook.OutcomePassed, Severity: "major"},
		{Rule: "bad", Outcome: rulebook.OutcomeViolated, Severity: "critical", Message: "Too much", Evidence: map[string]any{"paid": 50.0}},
		{Rule: "broken", Outcome: rulebook.OutcomeError, Severity: "minor", Message: "boom"},
	})
	require.Len(t, out, 2)
	require.Equal(t, ViolationRuleViolated, out[0].ViolationType)
	require.Equal(t, "critical", out[0].Severity)
	require.Equal(t, "Too much", out[0].Message)
	require.Equal(t, map[string]interface{}{"rule": "bad", "rulebook": "refunds", "outcome": "violated", "evidence": map[string]any{"paid": 50.0}}, out[0].Details)
	require.Equal(t, ViolationRuleError, out[1].ViolationType)
	require.Equal(t, `Rule "broken" couldn't run: boom`, out[1].Message)
}

func TestRulebookStepPassesVerdictsToStepState(t *testing.T) {
	ctrl := gomock.NewController(t)
	states := enginemocks.NewMockStepStateRepository(ctrl)
	var got domain.ValidateStepParams
	states.EXPECT().ValidateAndUpdateStepState(gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, p domain.ValidateStepParams) (*domain.StepStateResult, error) {
			got = p
			return &domain.StepStateResult{Status: "error", HasCriticalViolation: true,
				Violations: []domain.Violation{{Type: "thread_already_terminal", Severity: "critical", Message: "stop here"}}}, nil
		})
	svc := &NotificationService{stepStateRepo: states, activityRepo: enginemocks.NewMockActivityRepository(ctrl), cacheManager: enginemocks.NewMockCacheManager(ctrl), logger: zap.NewNop()}

	violations := ruleViolations("refunds", []rulebook.Verdict{{Rule: "bad", Outcome: rulebook.OutcomeViolated, Severity: "critical", Message: "Too much"}})
	req := &domain.RecordEventCmd{ThreadID: "t1", StepName: "issue_refund", Status: "success", IdempotencyKey: "k"}
	svc.processValidationNotifications(context.Background(), "t1", "s1", "issue_refund", "owner", "k", violations, openRulebookGraph(), codeThread(), "success", req)

	require.Empty(t, got.TransitionsMap)
	require.Empty(t, got.RequiredSteps)
	require.Empty(t, got.TerminalSteps)
	require.False(t, got.IsTerminalStep)
	require.Zero(t, got.MaxRetries)
	require.Len(t, got.ExistingViolations, 1)
	require.Equal(t, ViolationRuleViolated, got.ExistingViolations[0].Type)
	require.Equal(t, "Too much", got.ExistingViolations[0].Message)
}

func TestCodeRulebookUploads(t *testing.T) {
	ctrl := gomock.NewController(t)
	repo := enginemocks.NewMockRulebookRepository(ctrl)
	plan := enginemocks.NewMockPlanService(ctrl)
	plan.EXPECT().CheckCompany(gomock.Any(), gomock.Any()).Return(nil).AnyTimes()
	svc := NewRulebookService(repo, plan, zap.NewNop())

	status, resp := svc.CreateRulebook(context.Background(), "owner", "co", "me", "module.exports = {")
	require.Equal(t, 400, status, "%v", resp)

	var stored *domain.StoredRulebookVersion
	repo.EXPECT().CreateRulebookWithVersion(gomock.Any(), gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, c *domain.StoredRulebook, v *domain.StoredRulebookVersion) error {
			require.Equal(t, "refunds", c.Name)
			stored = v
			return nil
		})
	status, resp = svc.CreateRulebook(context.Background(), "owner", "co", "me", refundsRulebook)
	require.Equal(t, 200, status, "%v", resp)
	var metadata codeRulebookGraph
	require.NoError(t, json.Unmarshal(stored.Graph, &metadata))
	require.Equal(t, "refunds", metadata.Rulebook)
	require.Len(t, metadata.Rules, 3)
	require.Equal(t, refundsRulebook, stored.Content)
	require.Equal(t, "code", resp.(RulebookResponse).RulebookVersion.SourceFormat)
}

func TestCollectFailedOnlyRuleWarnings(t *testing.T) {
	rb := &rulebook.Rulebook{
		Name: "orders",
		Rules: []rulebook.Rule{
			{Name: "Wait on failed only", After: &rulebook.AfterSpec{Steps: []string{"ship_order"}, StepStatus: "failed", Wait: "5m"}},
			{Name: "Wait on any status", After: &rulebook.AfterSpec{Steps: []string{"ship_order"}, StepStatus: "*", Wait: "5m"}},
			{Name: "Wait on success", After: &rulebook.AfterSpec{Steps: []string{"ship_order"}, StepStatus: "success", Wait: "5m"}},
		},
	}
	warnings := collectFailedOnlyRuleWarnings(rb)
	require.Len(t, warnings, 1)
	require.Contains(t, warnings[0], `Rule "Wait on failed only"`)
	require.Contains(t, warnings[0], `"error"`)
}

