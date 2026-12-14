package rulebook

import (
	"context"
	"sort"
	"strings"
	"testing"
)

func TestJobEventsMatchRunOutcome(t *testing.T) {
	rb := compile(t, `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("payouts", [
  buildRule("hold failed", {
    on: "$job.failed",
    severity: "critical",
    check({ job, trigger, step, violate, triggerStep }) {
      if (trigger !== "job" || step !== null) throw new Error("bad ctx");
      if (job.name === "hold_seller_payouts") {
        violate("Payout hold failed: " + job.error, { evidence: { runId: job.runId, attempts: job.attempts } });
        triggerStep("page_finance", { seller: job.input.seller });
      }
    },
  }),
  buildRule("hold done", { on: "$job.completed", check() {} }),
  buildRule("any outcome", { on: "$job.*", check() {} }),
  buildRule("thread end only", { on: "$thread.*", check() {} }),
  buildRule("a step", { on: "issue_refund", check() {} }),
]);`)

	failed := &JobOutcome{
		Name: "hold_seller_payouts", RunID: "run-1", Version: 3, Status: "failed",
		Error: "billing 503", Attempts: 5, Rule: "refund_before_settlement", Rulebook: "payouts",
		Input: map[string]any{"seller": "sel_9"},
	}
	res := eval(t, rb, Input{Trigger: TriggerJob, Thread: thread(), Job: failed})
	var names []string
	for _, v := range res.Verdicts {
		names = append(names, v.Rule)
	}
	sort.Strings(names)
	if strings.Join(names, ",") != "any outcome,hold failed" {
		t.Fatalf("matched rules = %v", names)
	}
	for _, v := range res.Verdicts {
		if v.Rule == "hold failed" && (v.Outcome != OutcomeViolated || v.Severity != "critical" || !strings.Contains(v.Message, "billing 503")) {
			t.Fatalf("verdict = %+v", v)
		}
	}
	if len(res.Triggers) != 1 || res.Triggers[0].Job != "page_finance" || res.Triggers[0].Input["seller"] != "sel_9" {
		t.Fatalf("triggers = %+v", res.Triggers)
	}

	completed := *failed
	completed.Status, completed.Error = "completed", ""
	res = eval(t, rb, Input{Trigger: TriggerJob, Thread: thread(), Job: &completed})
	names = nil
	for _, v := range res.Verdicts {
		names = append(names, v.Rule)
	}
	sort.Strings(names)
	if strings.Join(names, ",") != "any outcome,hold done" {
		t.Fatalf("matched rules = %v", names)
	}

	// Steps and thread ends don't run job rules, and ctx.job is null there.
	res = eval(t, rb, Input{Trigger: TriggerStep, Step: step("issue_refund", "success", nil), Thread: thread()})
	if len(res.Verdicts) != 1 || res.Verdicts[0].Rule != "a step" {
		t.Fatalf("step verdicts = %+v", res.Verdicts)
	}

	if _, err := rb.Evaluate(context.Background(), Input{Trigger: TriggerJob, Thread: thread()}); err == nil {
		t.Fatal("a job evaluation without an outcome should fail")
	}
}

func TestJobEventNamesAreChecked(t *testing.T) {
	_, err := Compile(`const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("x", [ buildRule("typo", { on: "$job.fail", check() {} }) ]);`, DefaultLimits)
	if err == nil || !strings.Contains(err.Error(), `unknown event "$job.fail"`) {
		t.Fatalf("err = %v", err)
	}
}
