package rulebook

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

func TestWildcardTriggersOnBeforeAndAfter(t *testing.T) {
	code := `
const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("agent_wildcards", [
  buildRule("Block stripe refunds over 100", {
    before: "mcp:stripe:*",
    check({ step, deny }) {
      if (step.name === "mcp:stripe:refund" && Number(step.context.amount || 0) > 100) {
        deny("Refund over 100 requires approval");
      }
    }
  }),
  buildRule("Flag any mcp error", {
    on: "mcp:*",
    check({ step, violate }) {
      if (step.status === "failed") {
        violate("MCP tool failed: " + step.name);
      }
    }
  }),
  buildRule("SLA on any stripe tool", {
    after: { step: "mcp:stripe:*", wait: "5m" },
    check({ thread, violate }) {
      if (thread.stepsMatching("mcp:stripe:*").length === 0) {
        violate("no stripe steps");
      }
    }
  })
]);
`
	rb, err := Compile(code, DefaultLimits)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}

	// Wildcard `before` matches mcp:stripe:refund and denies > 100.
	res, err := rb.Evaluate(context.Background(), Input{
		Trigger: TriggerBefore,
		Step:    &Step{Name: "mcp:stripe:refund", Status: "pending", Context: map[string]any{"amount": 250}},
		Thread:  Thread{ID: "t1", Contract: "agent_wildcards", Status: "active"},
	})
	if err != nil {
		t.Fatalf("eval before deny: %v", err)
	}
	if res.Decision != DecisionDeny {
		t.Fatalf("expected deny, got %s", res.Decision)
	}

	// Non-matching prefix does not trigger mcp:stripe:* rule.
	res, err = rb.Evaluate(context.Background(), Input{
		Trigger: TriggerBefore,
		Step:    &Step{Name: "mcp:github:merge_pr", Status: "pending", Context: map[string]any{"amount": 999}},
		Thread:  Thread{ID: "t1", Contract: "agent_wildcards", Status: "active"},
	})
	if err != nil {
		t.Fatalf("eval before allow: %v", err)
	}
	if res.Decision != DecisionAllow || len(res.Verdicts) != 0 {
		t.Fatalf("expected allow with 0 verdicts, got %s (%d verdicts)", res.Decision, len(res.Verdicts))
	}

	// Wildcard `on` matches mcp:github:merge_pr.
	res, err = rb.Evaluate(context.Background(), Input{
		Trigger: TriggerStep,
		Step:    &Step{Name: "mcp:github:merge_pr", Status: "failed"},
		Thread:  Thread{ID: "t1", Contract: "agent_wildcards", Status: "active"},
	})
	if err != nil {
		t.Fatalf("eval step: %v", err)
	}
	if len(res.Verdicts) != 1 || res.Verdicts[0].Outcome != OutcomeViolated {
		t.Fatalf("expected 1 violated verdict, got %+v", res.Verdicts)
	}

	// Wildcard `after.step` matches via MatchesStep.
	if !rb.Rules[2].After.MatchesStep("mcp:stripe:charge", "success") {
		t.Fatal("expected after.step wildcard to match mcp:stripe:charge")
	}
	if rb.Rules[2].After.MatchesStep("mcp:github:push", "success") {
		t.Fatal("did not expect after.step wildcard to match mcp:github:push")
	}
}

func TestStepScopeEnumValidationRejectsRawStrings(t *testing.T) {
	cases := []struct {
		name string
		code string
		want string
	}{
		{
			name: "raw string declared rejected",
			code: `
const { rulebook } = require("@threadify/rules");
module.exports = rulebook("bad", [], { steps: { allow: "declared" } });
`,
			want: "threadify.ALL, threadify.DECLARED",
		},
		{
			name: "raw string deny rejected",
			code: `
const { rulebook, threadify } = require("@threadify/rules");
module.exports = rulebook("bad", [], { steps: { allow: threadify.DECLARED, onUnknown: "deny" } });
`,
			want: "threadify.DENY or threadify.IGNORE",
		},
		{
			name: "raw string ignore rejected",
			code: `
const { rulebook, threadify } = require("@threadify/rules");
module.exports = rulebook("bad", [], { steps: { allow: threadify.ALL, onUnknown: "ignore" } });
`,
			want: "threadify.DENY or threadify.IGNORE",
		},
		{
			name: "dollar event rejected in allow list",
			code: `
const { rulebook, threadify } = require("@threadify/rules");
module.exports = rulebook("bad", [], { steps: { allow: ["$thread.completed"], onUnknown: threadify.DENY } });
`,
			want: "cannot contain event or internal names",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Compile(tc.code, DefaultLimits)
			if err == nil {
				t.Fatalf("expected compile error containing %q, got nil", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected error containing %q, got %v", tc.want, err)
			}
		})
	}
}

func TestStepScopeDeclaredAllIgnoreAndBundle(t *testing.T) {
	rootCode := `
const { rulebook, buildRule, threadify } = require("@threadify/rules");
module.exports = rulebook("agent", [
  buildRule("Stripe gate", {
    before: "mcp:stripe:*",
    check() {}
  }),
  buildRule("Global circuit breaker", {
    before: "*",
    check({ thread, deny }) {
      if (thread.denialCount() >= 3) {
        deny("Circuit breaker tripped");
      }
    }
  })
], {
  imports: ["payments"],
  steps: {
    allow: threadify.DECLARED,
    ignore: ["llm.token", "mcp:fs:read_*"],
    onUnknown: threadify.DENY
  }
});
`
	impCode := `
const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("payments", [
  buildRule("Record payment", {
    on: "take_payment",
    check() {}
  })
]);
`
	rootRB, err := Compile(rootCode, DefaultLimits)
	if err != nil {
		t.Fatalf("compile root: %v", err)
	}
	impRB, err := Compile(impCode, DefaultLimits)
	if err != nil {
		t.Fatalf("compile import: %v", err)
	}
	if rootRB.Steps == nil || rootRB.Steps.AllowMode != StepAllowDeclared || rootRB.Steps.OnUnknown != UnknownStepDeny {
		t.Fatalf("unexpected parsed step scope: %+v", rootRB.Steps)
	}

	bundle := &Bundle{
		Root: VersionedRulebook{Version: 1, Rulebook: rootRB},
		Members: []VersionedRulebook{
			{Version: 1, Rulebook: rootRB},
			{Version: 2, Rulebook: impRB},
		},
	}

	// Explicit ignore wins.
	if got := bundle.CheckStepScope("llm.token"); got.Action != StepScopeIgnore {
		t.Fatalf("expected ignore for llm.token, got %+v", got)
	}
	if got := bundle.CheckStepScope("mcp:fs:read_file"); got.Action != StepScopeIgnore {
		t.Fatalf("expected ignore for mcp:fs:read_file, got %+v", got)
	}

	// Declared in root (glob).
	if got := bundle.CheckStepScope("mcp:stripe:refund"); got.Action != StepScopeAllow {
		t.Fatalf("expected allow for mcp:stripe:refund, got %+v", got)
	}

	// Declared in imported rulebook.
	if got := bundle.CheckStepScope("take_payment"); got.Action != StepScopeAllow {
		t.Fatalf("expected allow for imported take_payment, got %+v", got)
	}

	// Unlisted step is DENIED despite `before: "*"` catch-all rule!
	if got := bundle.CheckStepScope("mcp:github:delete_repo"); got.Action != StepScopeDeny || got.Rule != StepScopeRuleName {
		t.Fatalf("expected deny ($steps.allow) for unlisted step, got %+v", got)
	}

	// Bundle.Evaluate(TriggerBefore) enforces scope without running JS rules.
	res, err := bundle.Evaluate(context.Background(), Input{
		Trigger: TriggerBefore,
		Step:    &Step{Name: "mcp:github:delete_repo", Status: "pending"},
		Thread:  Thread{ID: "t1", Contract: "agent", Status: "active"},
	})
	if err != nil {
		t.Fatalf("eval unlisted before: %v", err)
	}
	if res.Decision != DecisionDeny || len(res.Verdicts) != 1 || res.Verdicts[0].Rule != StepScopeRuleName {
		t.Fatalf("expected $steps.allow deny, got %+v", res)
	}

	// Circuit breaker reads coalesced thread.denials via thread.denialCount().
	res, err = bundle.Evaluate(context.Background(), Input{
		Trigger: TriggerBefore,
		Step:    &Step{Name: "mcp:stripe:refund", Status: "pending"},
		Thread: Thread{
			ID:       "t1",
			Contract: "agent",
			Status:   "active",
			Denials: []StepDenial{
				{Step: "mcp:github:delete_repo", Rule: StepScopeRuleName, Count: 3},
			},
		},
	})
	if err != nil {
		t.Fatalf("eval circuit breaker: %v", err)
	}
	if res.Decision != DecisionDeny {
		t.Fatalf("expected circuit breaker deny, got %+v", res)
	}
	foundCircuit := false
	for _, v := range res.Verdicts {
		if v.Outcome == OutcomeDenied && v.Message == "Circuit breaker tripped" {
			foundCircuit = true
		}
	}
	if !foundCircuit {
		t.Fatalf("expected circuit breaker verdict, got %+v", res.Verdicts)
	}
}

func TestStepScopeAllAndUnknownIgnore(t *testing.T) {
	code := `
const { rulebook, buildRule, threadify } = require("@threadify/rules");
module.exports = rulebook("noise_filter", [
  buildRule("Check omitted map readable", {
    on: "finish",
    check({ thread, violate }) {
      if ((thread.omittedSteps["llm.token"] || 0) < 2) {
        violate("expected omittedSteps to be visible");
      }
      if (thread.denialCount("mcp:stripe:*") !== 2) {
        violate("expected denialCount glob to equal 2");
      }
    }
  })
], {
  steps: {
    allow: threadify.ALL,
    ignore: ["llm.token"],
    onUnknown: threadify.IGNORE
  }
});
`
	rb, err := Compile(code, DefaultLimits)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	if got := rb.CheckStepScope("llm.token"); got.Action != StepScopeIgnore {
		t.Fatalf("expected ignore for llm.token, got %+v", got)
	}
	if got := rb.CheckStepScope("anything_at_all"); got.Action != StepScopeAllow {
		t.Fatalf("expected allow for anything_at_all, got %+v", got)
	}

	res, err := rb.Evaluate(context.Background(), Input{
		Trigger: TriggerStep,
		Step:    &Step{Name: "finish", Status: "success"},
		Thread: Thread{
			ID:           "t1",
			Contract:     "noise_filter",
			Status:       "active",
			OmittedSteps: map[string]int64{"llm.token": 5},
			Denials: []StepDenial{
				{Step: "mcp:stripe:refund", Rule: "cap", Count: 2},
				{Step: "mcp:github:push", Rule: "cap", Count: 1},
			},
		},
	})
	if err != nil {
		t.Fatalf("eval: %v", err)
	}
	if len(res.Verdicts) != 1 || res.Verdicts[0].Outcome != OutcomePassed {
		t.Fatalf("expected passed verdict, got %+v", res.Verdicts)
	}
}

func TestIncrementOmittedStepCapsAt32Keys(t *testing.T) {
	m := map[string]int64{}
	for i := 0; i < MaxOmittedStepKeys; i++ {
		m = IncrementOmittedStep(m, fmt.Sprintf("step_%02d", i))
	}
	if len(m) != MaxOmittedStepKeys {
		t.Fatalf("expected %d keys, got %d", MaxOmittedStepKeys, len(m))
	}
	// Existing key still increments its own counter even at cap.
	m = IncrementOmittedStep(m, "step_00")
	if m["step_00"] != 2 {
		t.Fatalf("expected step_00=2, got %d", m["step_00"])
	}
	// Additional distinct keys roll into _other.
	m = IncrementOmittedStep(m, "overflow_a")
	m = IncrementOmittedStep(m, "overflow_b")
	if m[OmittedStepsOverflowKey] != 2 {
		t.Fatalf("expected _other=2, got %d", m[OmittedStepsOverflowKey])
	}
	if len(m) != MaxOmittedStepKeys+1 {
		t.Fatalf("expected %d total keys including _other, got %d", MaxOmittedStepKeys+1, len(m))
	}
}
