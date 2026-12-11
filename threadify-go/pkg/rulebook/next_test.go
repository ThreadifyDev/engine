package rulebook

import (
	"context"
	"strings"
	"testing"
)

func TestNextMethodAndThreadStartedEvent(t *testing.T) {
	code := `
const { rulebook, buildRule, threadify } = require("@threadify/rules");
module.exports = rulebook("refund_flow", [
  buildRule("Initial step", {
    on: "$thread.started",
    check({ thread, next }) {
      if (thread.refs.tier === "vip") {
        next("vip_lookup", { mode: threadify.STRICT, reason: "VIP orders must start with vip_lookup" });
      } else {
        next("lookup_order", { mode: threadify.STRICT, reason: "Start by looking up the order" });
      }
    }
  }),
  buildRule("Route after lookup", {
    on: ["lookup_order", "vip_lookup"],
    check({ step, next }) {
      if (Number(step.context.amount || 0) > 100) {
        next("human_approval", { mode: threadify.STRICT, reason: "Refund > 100 requires manager approval" });
      } else {
        next(["mcp:stripe:refund", "cancel_refund"], { reason: "Auto-approved: refund or cancel" });
      }
    }
  }),
  buildRule("Require approval before refund", {
    before: "mcp:stripe:refund",
    check({ thread, deny, next }) {
      if (!thread.succeeded("human_approval")) {
        deny("Approval required");
        next("human_approval", { reason: "Collect manager approval first" });
      }
    }
  }),
  buildRule("Terminal check must not run on start", {
    on: "$thread.*",
    check({ violate }) {
      violate("terminal rule fired");
    }
  })
]);
`
	rb, err := Compile(code, DefaultLimits)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	if !rb.HasThreadStartRules() {
		t.Fatal("expected HasThreadStartRules() to be true")
	}

	// 1) $thread.started fires ONLY the start rule (not $thread.* terminal rule).
	startRes, err := rb.Evaluate(context.Background(), Input{
		Trigger: TriggerThreadStart,
		Thread:  Thread{ID: "t1", Rulebook: "refund_flow", Status: "active", Refs: map[string]string{"tier": "vip"}},
	})
	if err != nil {
		t.Fatalf("eval thread_start: %v", err)
	}
	if len(startRes.Verdicts) != 1 || startRes.Verdicts[0].Rule != "Initial step" {
		t.Fatalf("expected only Initial step verdict on thread_start, got %+v", startRes.Verdicts)
	}
	if len(startRes.NextSteps) != 1 || startRes.NextSteps[0].Mode != NextStepModeStrict || startRes.NextSteps[0].Steps[0] != "vip_lookup" {
		t.Fatalf("unexpected start NextSteps: %+v", startRes.NextSteps)
	}

	activeNext := ApplyNextStepTransition(nil, nil, startRes.NextSteps, "2026-01-01T00:00:00Z")

	// 2) STRICT next step blocks any other step on TriggerBefore without running JS.
	blockedRes, err := rb.Evaluate(context.Background(), Input{
		Trigger: TriggerBefore,
		Step:    &Step{Name: "mcp:stripe:refund", Status: "pending"},
		Thread:  Thread{ID: "t1", Rulebook: "refund_flow", Status: "active", NextSteps: activeNext},
	})
	if err != nil {
		t.Fatalf("eval blocked before: %v", err)
	}
	if blockedRes.Decision != DecisionDeny || len(blockedRes.Verdicts) != 1 || blockedRes.Verdicts[0].Rule != NextStepStrictRuleName {
		t.Fatalf("expected $next.strict deny, got %+v", blockedRes)
	}
	if len(blockedRes.NextSteps) != 1 || blockedRes.NextSteps[0].Steps[0] != "vip_lookup" {
		t.Fatalf("expected active strict next step returned on deny, got %+v", blockedRes.NextSteps)
	}

	// 3) Matching step is allowed on TriggerBefore.
	allowedRes, err := rb.Evaluate(context.Background(), Input{
		Trigger: TriggerBefore,
		Step:    &Step{Name: "vip_lookup", Status: "pending"},
		Thread:  Thread{ID: "t1", Rulebook: "refund_flow", Status: "active", NextSteps: activeNext},
	})
	if err != nil {
		t.Fatalf("eval allowed before: %v", err)
	}
	if allowedRes.Decision != DecisionAllow {
		t.Fatalf("expected allow for vip_lookup, got %+v", allowedRes)
	}

	// 4) Failed vip_lookup keeps the expectation active for retry.
	failedStep := Step{Name: "vip_lookup", Status: "failed"}
	stillPending := ApplyNextStepTransition(activeNext, &failedStep, nil, "2026-01-01T00:00:05Z")
	if len(stillPending) != 1 || stillPending[0].Steps[0] != "vip_lookup" {
		t.Fatalf("expected failed step to keep expectation active, got %+v", stillPending)
	}

	// 5) Successful vip_lookup clears vip_lookup and transitions to next step (amount=250 -> STRICT human_approval).
	okStep := Step{Name: "vip_lookup", Status: "success", Context: map[string]any{"amount": 250}}
	stepRes, err := rb.Evaluate(context.Background(), Input{
		Trigger: TriggerStep,
		Step:    &okStep,
		Thread:  Thread{ID: "t1", Rulebook: "refund_flow", Status: "active", Steps: []Step{okStep}, NextSteps: stillPending},
	})
	if err != nil {
		t.Fatalf("eval step: %v", err)
	}
	nextAfterLookup := ApplyNextStepTransition(stillPending, &okStep, stepRes.NextSteps, "2026-01-01T00:00:10Z")
	if len(nextAfterLookup) != 1 || nextAfterLookup[0].Steps[0] != "human_approval" || nextAfterLookup[0].Mode != NextStepModeStrict {
		t.Fatalf("expected transition to STRICT human_approval, got %+v", nextAfterLookup)
	}

	// 6) Before rule calling deny() + next() returns guidance NextSteps even when no STRICT expectation is set.
	beforeGuideRes, err := rb.Evaluate(context.Background(), Input{
		Trigger: TriggerBefore,
		Step:    &Step{Name: "mcp:stripe:refund", Status: "pending"},
		Thread:  Thread{ID: "t1", Rulebook: "refund_flow", Status: "active"},
	})
	if err != nil {
		t.Fatalf("eval before guidance: %v", err)
	}
	if beforeGuideRes.Decision != DecisionDeny || len(beforeGuideRes.NextSteps) != 1 || beforeGuideRes.NextSteps[0].Steps[0] != "human_approval" {
		t.Fatalf("expected before denial with nextSteps guidance, got %+v", beforeGuideRes)
	}
	if beforeGuideRes.NextSteps[0].Mode != NextStepModeGuided {
		t.Fatalf("expected default mode to be GUIDED, got %q", beforeGuideRes.NextSteps[0].Mode)
	}
}

func TestNextValidationRejectsRawModeAndThreadEnd(t *testing.T) {
	code := `
const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("bad_next", [
  buildRule("Raw string mode", {
    on: "step_a",
    check({ next }) {
      next("step_b", { mode: "strict" });
    }
  }),
  buildRule("Next in thread end", {
    on: "$thread.completed",
    check({ next }) {
      next("step_b");
    }
  })
]);
`
	rb, err := Compile(code, DefaultLimits)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}

	res, err := rb.Evaluate(context.Background(), Input{
		Trigger: TriggerStep,
		Step:    &Step{Name: "step_a", Status: "success"},
		Thread:  Thread{ID: "t1", Rulebook: "bad_next", Status: "active"},
	})
	if err != nil {
		t.Fatalf("eval step_a: %v", err)
	}
	if len(res.Verdicts) != 1 || res.Verdicts[0].Outcome != OutcomeError || !strings.Contains(res.Verdicts[0].Message, "threadify.GUIDED or threadify.STRICT") {
		t.Fatalf("expected raw mode error verdict, got %+v", res.Verdicts)
	}

	endRes, err := rb.Evaluate(context.Background(), Input{
		Trigger: TriggerThreadEnd,
		Thread:  Thread{ID: "t1", Rulebook: "bad_next", Status: "completed"},
	})
	if err != nil {
		t.Fatalf("eval thread_end: %v", err)
	}
	if len(endRes.Verdicts) != 1 || endRes.Verdicts[0].Outcome != OutcomeError || !strings.Contains(endRes.Verdicts[0].Message, "terminal thread-end") {
		t.Fatalf("expected thread_end error verdict, got %+v", endRes.Verdicts)
	}
}

func TestExtractRuleNextTargets(t *testing.T) {
	code := `
const { rulebook, buildRule, threadify } = require("@threadify/rules");
module.exports = rulebook("next_static", [
  buildRule("Start", {
    on: "$thread.started",
    check(ctx) {
      // next("commented_out")
      /* ctx.next("block_comment") */
      const iter = { next() { return 1; } };
      iter.next();
      if (ctx.thread.refs.vip) {
        ctx.next("vip_check", { mode: threadify.STRICT, reason: "VIP first" });
      } else {
        ctx.next(["standard_check", "fast_track"]);
      }
    }
  }),
  buildRule("After check", {
    on: "standard_check",
    check({ next }) {
      next("ship_order", { mode: "$threadify.strict" });
    }
  })
]);
`
	rb, err := Compile(code, DefaultLimits)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	if len(rb.Rules) != 2 {
		t.Fatalf("expected 2 rules, got %d", len(rb.Rules))
	}
	r0 := rb.Rules[0]
	if len(r0.NextTargets) != 2 {
		t.Fatalf("expected 2 static next targets on Start, got %+v", r0.NextTargets)
	}
	if r0.NextTargets[0].Mode != NextStepModeStrict || len(r0.NextTargets[0].Steps) != 1 || r0.NextTargets[0].Steps[0] != "vip_check" {
		t.Fatalf("unexpected first next target: %+v", r0.NextTargets[0])
	}
	if r0.NextTargets[1].Mode != NextStepModeGuided || len(r0.NextTargets[1].Steps) != 2 || r0.NextTargets[1].Steps[0] != "standard_check" || r0.NextTargets[1].Steps[1] != "fast_track" {
		t.Fatalf("unexpected second next target: %+v", r0.NextTargets[1])
	}
	r1 := rb.Rules[1]
	if len(r1.NextTargets) != 1 || r1.NextTargets[0].Mode != NextStepModeStrict || r1.NextTargets[0].Steps[0] != "ship_order" {
		t.Fatalf("unexpected next target on After check: %+v", r1.NextTargets)
	}
}

func TestExtractRuleStepReferences(t *testing.T) {
	code := `
const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("payment", [
  buildRule("Confirm Payment has been checked", {
    on: "process_payment",
    check({ thread, violate }) {
      // thread.has("commented_step")
      /* thread.succeeded("block_comment_step") */
      if (!thread.has("check_wallet")) {
        violate("Didn't check users wallet");
      }
      if (!thread.succeeded('verify_kyc')) {
        violate("KYC missing");
      }
      const prev = thread.step("fraud_score");
      const all = thread.stepsNamed("risk_check");
      const matched = thread.stepsMatching("audit:*");
      if (!prev && !all.length && !matched.length) {
        violate("Missing checks");
      }
    }
  })
]);
`
	rb, err := Compile(code, DefaultLimits)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	if len(rb.Rules) != 1 {
		t.Fatalf("expected 1 rule, got %d", len(rb.Rules))
	}
	want := []string{"check_wallet", "verify_kyc", "fraud_score", "risk_check", "audit:*"}
	got := rb.Rules[0].StepReferences
	if len(got) != len(want) {
		t.Fatalf("expected stepReferences %v, got %v", want, got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("stepReferences[%d] = %q, want %q (full: %v)", i, got[i], want[i], got)
		}
	}
}
