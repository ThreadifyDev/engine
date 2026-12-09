package service

import (
	"encoding/json"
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
    check({ step, violate, next, triggerJob }) {
      if (Number(step.context.amount) <= 0) violate("Amount must be positive");
      next("ship_order", { mode: threadify.STRICT, reason: "Ship after payment" });
      triggerJob("notify_warehouse", { order: step.context.orderId });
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
    check({ triggerJob }) {
      triggerJob("send_cancel_email");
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
			ContractName:    "order_fulfillment",
			ContractVersion: &ver,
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
		nodesByID[n.ID] = n
	}

	// authorize_payment ran and had a warning violation from imported fraud_checks
	if n := nodesByID["step:authorize_payment"]; n.Status != "violated" || !n.Expected || !n.Actual || n.Metadata["violationCount"] != 1 {
		t.Fatalf("unexpected authorize_payment node: %+v", n)
	}
	// adhoc_audit_note ran without being declared
	if n := nodesByID["step:adhoc_audit_note"]; n.Status != "unexpected" || n.Expected || !n.Actual {
		t.Fatalf("unexpected adhoc_audit_note node: %+v", n)
	}
	// ship_order is pending strict next AND had 2 denied attempts
	if n := nodesByID["step:ship_order"]; n.Status != "pending_next" || n.Metadata["nextMode"] != string(rulebook.NextStepModeStrict) || n.Metadata["denialCount"] != 2 {
		t.Fatalf("unexpected ship_order node: %+v", n)
	}
	// Imported rule "High value check" is violated
	if n := nodesByID["rule:fraud_checks:High value check"]; n.Status != "violated" || n.Metadata["violationCount"] != 1 {
		t.Fatalf("unexpected imported rule node: %+v", n)
	}
	// Ship gate rule recorded denials
	if n := nodesByID["rule:order_fulfillment:Ship gate"]; n.Status != "denied" || n.Metadata["denialCount"] != 2 {
		t.Fatalf("unexpected Ship gate node: %+v", n)
	}
	// Ship SLA timer is pending (now = +10m < +30m)
	if n := nodesByID["rule:order_fulfillment:Ship SLA"]; n.Status != "timer_pending" || n.Metadata["timerWait"] != "30m" || n.Metadata["timerDeadlineAt"] == "" {
		t.Fatalf("unexpected Ship SLA node: %+v", n)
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
