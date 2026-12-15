package rulebook

import (
	"context"
	"fmt"
	"slices"
	"testing"
)

const dependencyRule = `const {rulebook, buildRule, threadify} = require("@threadify/rules");
module.exports = rulebook("checkout", [buildRule("gate", {%s})]);`

func TestRequiredSteps(t *testing.T) {
	stock := &Step{Name: "stock", Status: "success", IdempotencyKey: "s2"}
	card := &Step{Name: "card", Status: "success", IdempotencyKey: "c1"}
	failed := &Step{Name: "stock", Status: "failed", IdempotencyKey: "s1"}
	rb := compile(t, fmt.Sprintf(dependencyRule, `before:"approve", on:"approve", check({require, trigger, deny, violate}) {
        const stock = require.succeeded("stock");
        const card = require.succeeded("card");
        if (!stock || !card) (trigger === "before" ? deny : violate)("Both must succeed");
    }`))
	bundle := Bundle{Members: []VersionedRulebook{{Rulebook: rb}}}
	for _, tc := range []struct {
		name     string
		history  Thread
		want     string
		stockKey string
	}{
		{"empty", thread(), DecisionDeny, ""},
		{"one", thread(stock), DecisionDeny, "s2"},
		{"both", thread(stock, card), DecisionAllow, "s2"},
		{"reverse", thread(card, stock), DecisionAllow, "s2"},
		{"recovered", thread(failed, card, stock), DecisionAllow, "s2"},
		{"latest failed", thread(stock, card, failed), DecisionDeny, "s1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := Input{Trigger: TriggerBefore, Step: step("approve", "pending", nil), Thread: tc.history}
			res, err := bundle.Evaluate(context.Background(), in)
			if err != nil || res.Decision != tc.want {
				t.Fatalf("before: %+v %v", res, err)
			}
			in.Trigger = TriggerStep
			in.Step.Status = "success"
			res = eval(t, rb, in)
			want := OutcomePassed
			if tc.want == DecisionDeny {
				want = OutcomeViolated
			}
			if one(t, res).Outcome != want || len(res.RequiredSteps) != 2 || res.RequiredSteps[0].IdempotencyKey != tc.stockKey || res.RequiredSteps[1].StepName != "card" {
				t.Fatalf("report: %+v", res)
			}
		})
	}
}

func TestDependencyShortCircuit(t *testing.T) {
	rb := compile(t, fmt.Sprintf(dependencyRule, `before:"approve", on:"approve", check({require, trigger, deny, violate}) {
        const ready = require.succeeded("stock") &&
          (require.succeeded("card") || require.succeeded("cash"));
        if (!ready) {
          if (trigger === "before") deny("Not ready");
          else violate("Not ready");
        }
    }`))
	stock := &Step{Name: "stock", Status: "success", IdempotencyKey: "s"}
	card := &Step{Name: "card", Status: "success", IdempotencyKey: "c"}
	decline := &Step{Name: "card", Status: "failed", IdempotencyKey: "d"}
	cash := &Step{Name: "cash", Status: "success", IdempotencyKey: "p"}
	for _, tc := range []struct {
		name     string
		history  Thread
		allowed  bool
		expected []string
	}{
		{"no stock", thread(card, cash), false, []string{"stock:missing:"}},
		{"card skips cash even when present", thread(stock, card, cash), true, []string{"stock:success:s", "card:success:c"}},
		{"cash fallback", thread(stock, card, decline, cash), true, []string{"stock:success:s", "card:failed:d", "cash:success:p"}},
		{"missing card", thread(stock, cash), true, []string{"stock:success:s", "card:missing:", "cash:success:p"}},
		{"no payment", thread(stock, decline), false, []string{"stock:success:s", "card:failed:d", "cash:missing:"}},
		{"both failed", thread(stock, decline, step("cash", "failed", nil)), false, []string{"stock:success:s", "card:failed:d", "cash:failed:"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, trigger := range []Trigger{TriggerBefore, TriggerStep} {
				res := eval(t, rb, Input{Trigger: trigger, Step: step("approve", "success", nil), Thread: tc.history})
				var got []string
				for _, d := range res.RequiredSteps {
					got = append(got, d.StepName+":"+d.Status+":"+d.IdempotencyKey)
				}
				if !slices.Equal(got, tc.expected) {
					t.Fatalf("%s: got %v, want %v", trigger, got, tc.expected)
				}
				want := OutcomePassed
				if !tc.allowed {
					want = OutcomeViolated
					if trigger == TriggerBefore {
						want = OutcomeDenied
					}
				}
				v := one(t, res)
				if v.Outcome != want || (!tc.allowed && v.Message != "Not ready") || (trigger == TriggerBefore && (res.Decision == DecisionAllow) != tc.allowed) {
					t.Fatalf("%s: %+v", trigger, res)
				}
			}
		})
	}
}

func TestDependencyBooleansAndOrdinaryReads(t *testing.T) {
	rb := compile(t, fmt.Sprintf(dependencyRule, `before:"approve",check({thread,require,deny}){
      thread.succeeded("optional");
      if (thread.has("physical")) require.succeeded("ship");
      if (require.has("absent") !== false || require.succeeded("risk") !== false ||
          require.has("risk") !== true || require.has("risk") !== true ||
          require.succeeded("risk") !== false || require.succeeded("card") !== true) deny("bad result");
    }`))
	in := Input{Trigger: TriggerBefore, Step: step("approve", "pending", nil), Thread: thread(step("risk", "failed", nil), step("card", "success", nil))}
	res := eval(t, rb, in)
	var got []string
	for _, d := range res.RequiredSteps {
		got = append(got, d.Condition+":"+d.StepName)
	}
	if res.Decision != DecisionAllow || !slices.Equal(got, []string{"has:absent", "succeeded:risk", "has:risk", "succeeded:card"}) {
		t.Fatalf("lookups: %+v", res)
	}
	in.Trigger = TriggerStep
	if res := eval(t, rb, in); len(res.RequiredSteps) > 0 {
		t.Fatal("before ran on report")
	}
}

func TestUnconsumedDependencyDoesNotEnforceOrSuppressActions(t *testing.T) {
	rb := compile(t, fmt.Sprintf(dependencyRule, `before:"approve",on:"approve",check({require,trigger,next,triggerStep,closeThread}){
      require.succeeded("stock");
      if (trigger==="step") {next("ship");triggerStep("ship");closeThread("done");}
    }`))
	in := Input{Trigger: TriggerBefore, Step: step("approve", "success", nil), Thread: thread()}
	if res := eval(t, rb, in); res.Decision != DecisionAllow || len(res.RequiredSteps) != 1 {
		t.Fatalf("before: %+v", res)
	}
	in.Trigger = TriggerStep
	res := eval(t, rb, in)
	if one(t, res).Outcome != OutcomePassed || len(res.NextSteps) != 1 || len(res.Triggers) != 1 || res.CloseThread == nil {
		t.Fatalf("actions: %+v", res)
	}
}

func TestGrantKeepsApprovedOccurrenceAcrossRetry(t *testing.T) {
	rb := compile(t, fmt.Sprintf(dependencyRule, `before:"approve", on:"approve", check({require}){ require.succeeded("card") }`))
	if len(rb.Rules[0].StepReferences) != 0 {
		t.Fatal("explicit dependency also shown as an optional reference")
	}
	in := Input{Trigger: TriggerBefore, Step: step("approve", "pending", nil), Thread: thread(&Step{Name: "card", Status: "success", IdempotencyKey: "original"})}
	grant := eval(t, rb, in)
	in.Trigger = TriggerStep
	in.Thread.Steps = append(in.Thread.Steps, Step{Name: "card", Status: "success", IdempotencyKey: "new"})
	report := eval(t, rb, in)
	var combined Result
	combined.AddRequirements(grant.RequiredSteps)
	combined.AddRequirements(report.RequiredSteps)
	if len(combined.RequiredSteps) != 1 || combined.RequiredSteps[0].IdempotencyKey != "original" {
		t.Fatalf("changed grant: %+v", combined.RequiredSteps)
	}
}
