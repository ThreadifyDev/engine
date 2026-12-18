package service

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/pkg/rulebook"
)

func TestBuildThreadComparisonFlowFullOverlay(t *testing.T) {
	base := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	ver := 2

	rootCode := `
const { rulebook, buildRule, threadify } = require("@threadify/rules");
module.exports = rulebook("order_fulfillment", [
  buildRule("Kickoff", {
    on: "$thread.started",
    check({ next }) {
      next("authorize_payment", { mode: threadify.STRICT, reason: "Authorize first" });
    }
  }),
  buildRule("Payment triggers fulfillment", {
    on: "authorize_payment",
    severity: "critical",
    check({ step, violate, next, triggerStep }) {
      if (Number(step.context.amount) <= 0) violate("Amount must be positive");
      next("ship_order", { mode: threadify.STRICT, reason: "Ship after payment" });
      triggerStep("notify_warehouse", { order: step.context.orderId });
    }
  }),
  buildRule("Ship gate", {
    before: "ship_order",
    check({ thread, deny }) {
      if (!thread.succeeded("authorize_payment")) deny("Payment missing");
    }
  }),
  buildRule("Ship SLA", {
    after: { step: "authorize_payment", wait: "30m" },
    severity: "major",
    check({ thread, violate }) {
      if (!thread.succeeded("ship_order")) violate("Order not shipped within 30m");
    }
  }),
  buildRule("Unused cancel handler", {
    on: "$thread.cancelled",
    check({ triggerStep }) {
      triggerStep("send_cancel_email");
    }
  })
], {
  imports: ["fraud_checks"],
  maxDuration: "24h",
  steps: {
    allow: threadify.DECLARED,
    ignore: ["debug:*"],
    onUnknown: threadify.IGNORE
  }
});
`
	importedCode := `
const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("fraud_checks", [
  buildRule("High value check", {
    on: "authorize_payment",
    severity: "warning",
    check({ step, violate }) {
      if (Number(step.context.amount) > 500) violate("High value payment flagged");
    }
  })
]);
`
	rootRB, err := rulebook.Compile(rootCode, rulebook.DefaultLimits)
	if err != nil {
		t.Fatalf("compile root: %v", err)
	}
	impRB, err := rulebook.Compile(importedCode, rulebook.DefaultLimits)
	if err != nil {
		t.Fatalf("compile imported: %v", err)
	}
	bundle := &rulebook.Bundle{
		Root: rulebook.VersionedRulebook{Version: ver, Rulebook: rootRB},
		Members: []rulebook.VersionedRulebook{
			{Version: ver, Rulebook: rootRB},
			{Version: 1, Rulebook: impRB},
		},
	}

	payStart := base.Add(2 * time.Second).Format(time.RFC3339Nano)
	payEnd := base.Add(4 * time.Second).Format(time.RFC3339Nano)
	extraStart := base.Add(6 * time.Second).Format(time.RFC3339Nano)
	extraEnd := base.Add(7 * time.Second).Format(time.RFC3339Nano)

	trigCtx, _ := json.Marshal(map[string]any{
		"rulebook": "order_fulfillment",
		"rule":     "Payment triggers fulfillment",
	})
	wfStart := base.Add(5 * time.Second)
	wfDone := base.Add(9 * time.Second)

	flow := BuildThreadComparisonFlow(ThreadComparisonInput{
		Thread: &domain.Thread{
			ID:              "th-1",
			Status:          domain.ThreadStatusActive,
			RulebookName:    "order_fulfillment",
			RulebookVersion: &ver,
			StartedAt:       base,
		},
		Bundle: bundle,
		Steps: []*domain.StepStateInfo{
			{
				ThreadID:       "th-1",
				StepName:       "authorize_payment",
				IdempotencyKey: "pay-1",
				Status:         "success",
				RetryCount:     1,
				FirstSeenAt:    base.Add(2 * time.Second),
				LastUpdatedAt:  base.Add(4 * time.Second),
				StartedAt:      &payStart,
				FinishedAt:     &payEnd,
				ActorService:   "payments-svc",
			},
			{
				ThreadID:       "th-1",
				StepName:       "adhoc_audit_note",
				IdempotencyKey: "note-1",
				Status:         "success",
				RetryCount:     1,
				FirstSeenAt:    base.Add(6 * time.Second),
				LastUpdatedAt:  base.Add(7 * time.Second),
				StartedAt:      &extraStart,
				FinishedAt:     &extraEnd,
				ActorService:   "ops-svc",
			},
		},
		Notifications: []domain.ThreadNotification{
			{
				NotificationID:   "n-1",
				ThreadID:         "th-1",
				StepName:         "authorize_payment",
				NotificationType: "rule.violated",
				ValidationStatus: "violated",
				ViolationType:    ViolationRuleViolated,
				Severity:         "warning",
				Message:          "High value payment flagged",
				Timestamp:        base.Add(4 * time.Second),
				Details: map[string]any{
					"rule":           "High value check",
					"sourceRulebook": "fraud_checks",
				},
			},
		},
		Denials: []rulebook.StepDenial{
			{
				Step:    "ship_order",
				Rule:    "Ship gate",
				Message: "Payment missing",
				Actor:   "worker-1",
				Count:   2,
				FirstAt: base.Add(1 * time.Second).Format(time.RFC3339Nano),
				LastAt:  base.Add(1500 * time.Millisecond).Format(time.RFC3339Nano),
			},
		},
		OmittedSteps: map[string]int64{"debug:ping": 3},
		NextSteps: []rulebook.NextStepExpectation{
			{
				Steps:    []string{"ship_order"},
				Mode:     rulebook.NextStepModeStrict,
				Reason:   "Ship after payment",
				Rule:     "Payment triggers fulfillment",
				Rulebook: "order_fulfillment",
			},
		},
		JobRuns: []domain.JobRun{
			{
				ID:                 "run-1",
				JobName:            "notify_warehouse",
				JobVersion:         1,
				TriggerThreadID:    "th-1",
				TriggerType:        "step",
				TriggerContextJSON: trigCtx,
				Status:             domain.JobRunStatusCompleted,
				AttemptCount:       1,
				StartedAt:          &wfStart,
				CompletedAt:        &wfDone,
				CreatedAt:          wfStart,
				Steps: []domain.JobRunStep{
					{RunID: "run-1", Seq: 1, StepName: "warehouse_notified", Status: domain.JobStepStatusCompleted},
				},
			},
		},
		JobSpecs: map[string]ComparisonJobSpec{
			"notify_warehouse": {
				Name:          "notify_warehouse",
				Version:       1,
				Status:        "live",
				DeclaredSteps: []string{"warehouse_notified"},
			},
			"send_cancel_email": {
				Name:   "send_cancel_email",
				Status: "missing",
			},
		},
		Now: base.Add(10 * time.Minute),
	})

	if !flow.HasRulebook || len(flow.Rulebooks) != 2 {
		t.Fatalf("expected 2 rulebooks (root + import), got hasRulebook=%v len=%d", flow.HasRulebook, len(flow.Rulebooks))
	}

	nodesByID := map[string]ComparisonFlowNode{}
	for _, n := range flow.Nodes {
		if n.Kind == "rule" {
			t.Fatalf("expected no standalone rule nodes in step-first comparison flow, got %+v", n)
		}
		nodesByID[n.ID] = n
	}

	rulesOn := func(nodeID string) map[string]attachedRuleCheck {
		n := nodesByID[nodeID]
		list, _ := n.Metadata["rules"].([]attachedRuleCheck)
		out := make(map[string]attachedRuleCheck, len(list))
		for _, r := range list {
			out[r.Rulebook+":"+r.Name] = r
		}
		return out
	}

	// authorize_payment ran and had a warning violation from imported fraud_checks
	if n := nodesByID["step:authorize_payment"]; n.Status != "violated" || !n.Expected || !n.Actual || n.Metadata["violationCount"] != 1 {
		t.Fatalf("unexpected authorize_payment node: %+v", n)
	}
	// Attached rules on authorize_payment include imported "High value check" (violated) and "Ship SLA" (timer_pending)
	authRules := rulesOn("step:authorize_payment")
	if r, ok := authRules["fraud_checks:High value check"]; !ok || r.Status != "violated" || r.ViolationCount != 1 || r.Message != "High value payment flagged" {
		t.Fatalf("unexpected attached High value check rule: %+v", authRules)
	}
	if r, ok := authRules["order_fulfillment:Ship SLA"]; !ok || r.Status != "timer_pending" || r.TimerWait != "30m" || r.TimerDeadlineAt == "" {
		t.Fatalf("unexpected attached Ship SLA rule: %+v", authRules)
	}
	// adhoc_audit_note ran without being declared
	if n := nodesByID["step:adhoc_audit_note"]; n.Status != "unexpected" || n.Expected || !n.Actual {
		t.Fatalf("unexpected adhoc_audit_note node: %+v", n)
	}
	// ship_order is pending strict next AND had 2 denied attempts, with Ship gate attached inline
	if n := nodesByID["step:ship_order"]; n.Status != "pending_next" || n.Metadata["nextMode"] != string(rulebook.NextStepModeStrict) || n.Metadata["denialCount"] != 2 {
		t.Fatalf("unexpected ship_order node: %+v", n)
	}
	shipRules := rulesOn("step:ship_order")
	if r, ok := shipRules["order_fulfillment:Ship gate"]; !ok || r.Status != "denied" || r.DenialCount != 2 {
		t.Fatalf("unexpected attached Ship gate rule: %+v", shipRules)
	}
	// Direct edges connect authorize_payment -> ship_order and authorize_payment -> job:notify_warehouse
	hasEdge := func(from, to, kind string) bool {
		for _, e := range flow.Edges {
			if e.From == from && e.To == to && e.Kind == kind {
				return true
			}
		}
		return false
	}
	if !hasEdge("step:authorize_payment", "step:ship_order", "expects_next") {
		t.Fatalf("expected direct expects_next edge authorize_payment -> ship_order, got %+v", flow.Edges)
	}
	if !hasEdge("step:authorize_payment", "step:ship_order", "references_step") {
		t.Fatalf("expected direct references_step edge authorize_payment -> ship_order, got %+v", flow.Edges)
	}
	if !hasEdge("step:authorize_payment", "job:notify_warehouse", "triggers_job") {
		t.Fatalf("expected direct triggers_job edge authorize_payment -> job:notify_warehouse, got %+v", flow.Edges)
	}
	// notify_warehouse job completed
	if n := nodesByID["job:notify_warehouse"]; n.Status != "completed" || n.Metadata["runCount"] != 1 || !n.Expected || !n.Actual {
		t.Fatalf("unexpected notify_warehouse node: %+v", n)
	}
	// send_cancel_email job is missing and not triggered
	if n := nodesByID["job:send_cancel_email"]; n.Status != "missing" || !n.Expected || n.Actual {
		t.Fatalf("unexpected send_cancel_email node: %+v", n)
	}
	if len(flow.Timers) != 1 || flow.Timers[0].Status != "pending" {
		t.Fatalf("expected 1 pending timer, got %+v", flow.Timers)
	}
	if flow.OmittedSteps["debug:ping"] != 3 {
		t.Fatalf("expected omitted debug:ping=3, got %+v", flow.OmittedSteps)
	}
}

func TestBuildThreadComparisonFlowKeepsViolationOnCheck(t *testing.T) {
	base := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	ver := 1
	completed := base.Add(3 * time.Second)
	code := `
const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("payment", [
  buildRule("Confirm Payment has been checked", {
    on: "process_payment",
    check({ thread, violate }) {
      if (!thread.has("check_wallet"))
        violate("Didn't check users wallet")
    }
  })
]);
`
	rb, err := rulebook.Compile(code, rulebook.DefaultLimits)
	if err != nil {
		t.Fatalf("compile payment rulebook: %v", err)
	}
	bundle := &rulebook.Bundle{
		Root:    rulebook.VersionedRulebook{Version: ver, Rulebook: rb},
		Members: []rulebook.VersionedRulebook{{Version: ver, Rulebook: rb}},
	}

	flow := BuildThreadComparisonFlow(ThreadComparisonInput{
		Thread: &domain.Thread{
			ID:              "order:1",
			Status:          domain.ThreadStatusCompleted,
			RulebookName:    "payment",
			RulebookVersion: &ver,
			StartedAt:       base,
			CompletedAt:     &completed,
		},
		Bundle: bundle,
		Steps: []*domain.StepStateInfo{
			{
				ThreadID:       "order:1",
				StepName:       "process_payment",
				IdempotencyKey: "k1",
				Status:         "success",
				FirstSeenAt:    base.Add(time.Second),
				LastUpdatedAt:  base.Add(2 * time.Second),
				ActorService:   "my-service",
			},
		},
		Notifications: []domain.ThreadNotification{
			{
				NotificationID:   "n-1",
				ThreadID:         "order:1",
				StepName:         "process_payment",
				NotificationType: "rule.violated",
				ValidationStatus: "violated",
				ViolationType:    ViolationRuleViolated,
				Severity:         "major",
				Message:          "Didn't check users wallet",
				Timestamp:        base.Add(2 * time.Second),
				Details: map[string]any{
					"rule":           "Confirm Payment has been checked",
					"sourceRulebook": "payment",
				},
			},
		},
		Now: completed,
	})

	nodesByID := map[string]ComparisonFlowNode{}
	for _, n := range flow.Nodes {
		if n.Kind == "rule" {
			t.Fatalf("expected no standalone rule node, got %+v", n)
		}
		nodesByID[n.ID] = n
	}

	// Static reads identify referenced steps, not the cause of a failed check.
	cw, ok := nodesByID["step:check_wallet"]
	if !ok || cw.Status != "unreached" || cw.Expected || cw.Actual {
		t.Fatalf("expected step:check_wallet to remain an unobserved reference, got %+v", cw)
	}

	// process_payment should be violated with inline rule attached
	pp, ok := nodesByID["step:process_payment"]
	if !ok || pp.Status != "violated" || !pp.Expected || !pp.Actual {
		t.Fatalf("expected step:process_payment violated, got %+v", pp)
	}
	rules, _ := pp.Metadata["rules"].([]attachedRuleCheck)
	if len(rules) != 1 || rules[0].Name != "Confirm Payment has been checked" || rules[0].Status != "violated" || rules[0].Message != "Didn't check users wallet" {
		t.Fatalf("expected inline violated rule on process_payment, got %+v", rules)
	}

	// Keep the reference separate from the actual execution and its violation.
	var foundReference, foundActualEdge bool
	for _, e := range flow.Edges {
		switch {
		case e.Kind == "expected_start" && e.To == "step:check_wallet":
			t.Fatalf("a reference invented an expected entry step: %+v", e)
		case e.From == "step:process_payment" && e.To == "step:check_wallet" && e.Kind == "references_step" && e.Status == "reference":
			foundReference = true
		case e.From == "event:$thread.started" && e.To == "step:process_payment" && e.Kind == "actual_sequence":
			foundActualEdge = true
		}
	}
	if !foundReference || !foundActualEdge {
		t.Fatalf("missing edges: reference=%v actualEdge=%v; edges=%+v", foundReference, foundActualEdge, flow.Edges)
	}
}

func TestBuildThreadComparisonFlowOptionalReferences(t *testing.T) {
	for _, tc := range []struct {
		name, trigger, check string
		evalTrigger          rulebook.Trigger
	}{
		{"optional lookup", `on: "checkout"`, `if (thread.has("coupon") && !thread.succeeded("coupon")) violate("Coupon failed");`, rulebook.TriggerStep},
		{"alternative step", `on: "checkout"`, `if (!thread.succeeded("cash") && !thread.succeeded("coupon")) violate("Payment missing");`, rulebook.TriggerStep},
		{"optional before", `before: "checkout"`, `if (thread.has("coupon") && !thread.succeeded("coupon")) deny("Coupon failed");`, rulebook.TriggerBefore},
		{"optional timer", `after: { wait: "1s" }`, `if (thread.has("coupon") && !thread.succeeded("coupon")) violate("Coupon failed");`, rulebook.TriggerAfter},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code := fmt.Sprintf(`const {rulebook, buildRule} = require("@threadify/rules");
module.exports = rulebook("orders", [buildRule("Coupon", {%s, check({thread, violate, deny}) {%s}})]);`, tc.trigger, tc.check)
			rb, err := rulebook.Compile(code, rulebook.DefaultLimits)
			if err != nil {
				t.Fatal(err)
			}
			result, err := rb.Evaluate(context.Background(), rulebook.Input{
				Trigger:  tc.evalTrigger,
				RuleName: "Coupon",
				Step:     &rulebook.Step{Name: "checkout", Status: "success"},
				Thread: rulebook.Thread{ID: "t", Rulebook: "orders", Status: "active",
					Steps: []rulebook.Step{{Name: "cash", Status: "success"}}},
			})
			if err != nil {
				t.Fatal(err)
			}
			if len(result.Verdicts) != 1 {
				t.Fatalf("expected the optional lookup check to run: %+v", result)
			}
			for _, v := range result.Verdicts {
				if v.Outcome != rulebook.OutcomePassed {
					t.Fatalf("expected passing rule, got %+v", v)
				}
			}
			flow := BuildThreadComparisonFlow(ThreadComparisonInput{
				Thread: &domain.Thread{ID: "t", Status: domain.ThreadStatusActive},
				Bundle: &rulebook.Bundle{Members: []rulebook.VersionedRulebook{{Version: 1, Rulebook: rb}}},
				Steps: []*domain.StepStateInfo{
					{StepName: "cash", Status: "success"},
					{StepName: "checkout", Status: "success"},
				},
			})
			foundReference := false
			for _, n := range flow.Nodes {
				if n.ID == "step:coupon" && (n.Expected || n.Actual || n.Status != "unreached") {
					t.Errorf("optional coupon became a requirement or failure: %+v", n)
				}
			}
			for _, e := range flow.Edges {
				if e.To == "step:coupon" {
					foundReference = true
					if e.Kind != "references_step" || e.Status != "reference" {
						t.Errorf("optional coupon has an asserted dependency: %+v", e)
					}
				}
			}
			if !foundReference {
				t.Fatal("optional step reference disappeared")
			}
		})
	}
}

func TestBuildThreadComparisonFlowWildcardRuleConnections(t *testing.T) {
	for _, trigger := range []string{"on", "before"} {
		t.Run(trigger, func(t *testing.T) {
			code := fmt.Sprintf(`const {rulebook, buildRule} = require("@threadify/rules");
module.exports = rulebook("orders", [buildRule("Audit", {%s: "*", check({triggerStep, next}) {
 triggerStep("audit"); next("receipt");
}})]);`, trigger)
			rb, err := rulebook.Compile(code, rulebook.DefaultLimits)
			if err != nil {
				t.Fatal(err)
			}
			flow := BuildThreadComparisonFlow(ThreadComparisonInput{
				Thread: &domain.Thread{ID: "t", Status: domain.ThreadStatusActive},
				Bundle: &rulebook.Bundle{Members: []rulebook.VersionedRulebook{{Version: 1, Rulebook: rb}}},
				Steps: []*domain.StepStateInfo{
					{StepName: "checkout", Status: "success"},
					{StepName: "checkout", Status: "success", IdempotencyKey: "retry"},
				},
			})
			for _, n := range flow.Nodes {
				if n.ID == "step:*" {
					t.Error("wildcard created a fictitious step")
				}
				if n.ID == "step:checkout" {
					checks, _ := n.Metadata["rules"].([]attachedRuleCheck)
					if !n.Expected || len(checks) != 1 || checks[0].Status != "passed" {
						t.Errorf("wildcard check missing or duplicated: %+v", n)
					}
				}
			}
			for target, kind := range map[string]string{"job:audit": "triggers_job", "step:receipt": "expects_next"} {
				count := 0
				for _, e := range flow.Edges {
					if e.From == "step:checkout" && e.To == target && e.Kind == kind {
						count++
					}
				}
				if count != 1 {
					t.Errorf("expected one wildcard %s edge to %s, got %d: %+v", kind, target, count, flow.Edges)
				}
			}
		})
	}
}

func TestBuildThreadComparisonFlowWildcardEvidenceStaysOnItsStep(t *testing.T) {
	rb, err := rulebook.Compile(`const {rulebook, buildRule} = require("@threadify/rules");
module.exports = rulebook("orders", [buildRule("Guard", {on: "*", before: "*", check() {}})]);`, rulebook.DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	flow := BuildThreadComparisonFlow(ThreadComparisonInput{
		Thread: &domain.Thread{ID: "t", Status: domain.ThreadStatusActive},
		Bundle: &rulebook.Bundle{Members: []rulebook.VersionedRulebook{{Version: 1, Rulebook: rb}}},
		Steps: []*domain.StepStateInfo{
			{StepName: "passed", Status: "success"},
			{StepName: "failed", Status: "success"},
		},
		Notifications: []domain.ThreadNotification{{
			StepName: "failed", ValidationStatus: "violated", Message: "Only this step failed",
			Details: map[string]any{"rule": "Guard", "sourceRulebook": "orders"},
		}},
		Denials: []rulebook.StepDenial{{Step: "blocked", Rule: "Guard", Message: "Only this step was blocked", Count: 2}},
	})
	wanted := map[string]string{"step:passed": "passed", "step:failed": "violated", "step:blocked": "denied"}
	for _, n := range flow.Nodes {
		want, ok := wanted[n.ID]
		if !ok {
			continue
		}
		checks, _ := n.Metadata["rules"].([]attachedRuleCheck)
		if len(checks) != 1 || checks[0].Status != want {
			t.Errorf("%s checks = %+v, want one %s check", n.ID, checks, want)
		}
		delete(wanted, n.ID)
	}
	if len(wanted) != 0 {
		t.Fatalf("missing wildcard hosts: %v", wanted)
	}
}

func TestBuildThreadComparisonFlowWithoutRulebook(t *testing.T) {
	base := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	completed := base.Add(5 * time.Second)
	flow := BuildThreadComparisonFlow(ThreadComparisonInput{
		Thread: &domain.Thread{
			ID:          "th-plain",
			Status:      domain.ThreadStatusCompleted,
			StartedAt:   base,
			CompletedAt: &completed,
		},
		Steps: []*domain.StepStateInfo{
			{ThreadID: "th-plain", StepName: "step_a", IdempotencyKey: "k1", Status: "success", FirstSeenAt: base.Add(time.Second)},
			{ThreadID: "th-plain", StepName: "step_b", IdempotencyKey: "k2", Status: "failed", FirstSeenAt: base.Add(2 * time.Second)},
		},
		Now: completed,
	})

	if flow.HasRulebook {
		t.Fatal("expected HasRulebook=false")
	}
	for _, n := range flow.Nodes {
		if n.Kind == "step" && n.Status == "unexpected" {
			t.Fatalf("steps without a rulebook should not be flagged unexpected: %+v", n)
		}
		if n.ID == "step:step_b" && n.Status != "failed" {
			t.Fatalf("expected step_b failed, got %+v", n)
		}
	}
}

func TestComparisonExplicitDependencies(t *testing.T) {
	rb := &rulebook.Rulebook{Name: "checkout", Rules: []rulebook.Rule{{Name: "gate", Before: []string{"approve"}}}}
	flow := BuildThreadComparisonFlow(ThreadComparisonInput{
		Thread: &domain.Thread{ID: "t", Status: domain.ThreadStatusActive},
		Bundle: &rulebook.Bundle{Members: []rulebook.VersionedRulebook{{Version: 1, Rulebook: rb}}},
		Steps: []*domain.StepStateInfo{
			{StepName: "card", Status: "success"},
			{StepName: "approve", Status: "success", RequiredSteps: []rulebook.RequiredStep{{StepName: "stock", Status: "missing"}, {StepName: "card", Status: "success"}}},
		},
	})
	incoming := map[string]string{}
	for _, edge := range flow.Edges {
		if edge.To != "step:approve" {
			continue
		}
		if edge.Kind == "expected_start" {
			t.Fatal("approval cannot be a starting step")
		}
		if edge.Kind == "requires_step" {
			incoming[edge.From] = edge.Status
		}
	}
	if incoming["step:card"] != "matched" || incoming["step:stock"] != "reference" {
		t.Fatalf("dependencies: %+v", flow.Edges)
	}
}

func TestComparisonTriggeredRuleStatusDistinctFromPassed(t *testing.T) {
	rb := &rulebook.Rulebook{
		Name: "payments",
		Rules: []rulebook.Rule{
			{Name: "guard_charge", Before: []string{"charge_payment"}, Severity: "critical"},
			{Name: "send_receipt", On: []string{"charge_payment"}, Triggers: []string{"receipt_job"}, Severity: "major"},
			{Name: "freeze_on_fail", On: []string{"refund_order"}, Triggers: []string{"freeze_job"}, Severity: "critical"},
		},
	}
	flow := BuildThreadComparisonFlow(ThreadComparisonInput{
		Thread: &domain.Thread{ID: "t1", Status: domain.ThreadStatusCompleted},
		Bundle: &rulebook.Bundle{Members: []rulebook.VersionedRulebook{{Version: 1, Rulebook: rb}}},
		Steps: []*domain.StepStateInfo{
			{StepName: "charge_payment", Status: "success"},
			{StepName: "refund_order", Status: "failed"},
		},
		JobRuns: []domain.JobRun{
			{ID: "r1", JobName: "receipt_job", Status: domain.JobRunStatusCompleted, TriggerContextJSON: []byte(`{"rule":"send_receipt","rulebook":"payments"}`)},
			{ID: "r2", JobName: "freeze_job", Status: domain.JobRunStatusCompleted, TriggerContextJSON: []byte(`{"rule":"freeze_on_fail","rulebook":"payments"}`)},
		},
	})
	statuses := map[string]string{}
	for _, n := range flow.Nodes {
		if n.Kind != "step" {
			continue
		}
		if raw, ok := n.Metadata["rules"].([]attachedRuleCheck); ok {
			for _, c := range raw {
				statuses[c.Name] = c.Status
			}
		}
	}
	if statuses["guard_charge"] != "passed" {
		t.Fatalf("expected guard_charge=passed, got %q (%v)", statuses["guard_charge"], statuses)
	}
	if statuses["send_receipt"] != "triggered" {
		t.Fatalf("expected send_receipt=triggered, got %q (%v)", statuses["send_receipt"], statuses)
	}
	if statuses["freeze_on_fail"] != "triggered" {
		t.Fatalf("expected freeze_on_fail=triggered, got %q (%v)", statuses["freeze_on_fail"], statuses)
	}
}
