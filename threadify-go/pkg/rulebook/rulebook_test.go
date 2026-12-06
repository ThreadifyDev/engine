package rulebook

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// refunds is what the CLI would produce from a TypeScript rulebook.
const refunds = `
const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("refunds", [
  buildRule("Refund no more than paid", {
    description: "A refund can't be bigger than the payment",
    on: "issue_refund",
    severity: "critical",
    check({ thread, step, violate }) {
      const pay = thread.step("take_payment");
      const paid = pay ? Number(pay.context.amount) : 0;
      if (Number(step.context.amount) > paid) {
        violate("Refund of " + step.context.amount + " is more than the " + paid + " paid", {
          evidence: { refund: step.context.amount, paid },
        });
      }
    },
  }),
  buildRule("Ship only after payment", {
    before: ["ship_order"],
    check({ thread, deny }) {
      if (!thread.succeeded("authorize_payment")) deny("Payment not authorised yet");
    },
  }),
  buildRule("Thread ends with a receipt", {
    on: "$thread.completed",
    severity: "minor",
    check({ thread, violate }) {
      if (!thread.has("send_receipt")) violate("No receipt was sent");
    },
  }),
]);
`

func compile(t *testing.T, code string) *Rulebook {
	t.Helper()
	rb, err := Compile(code, DefaultLimits)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	return rb
}

func eval(t *testing.T, rb *Rulebook, in Input) *Result {
	t.Helper()
	res, err := rb.Evaluate(context.Background(), in)
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	return res
}

func step(name, status string, ctx map[string]any) *Step {
	return &Step{Name: name, Status: status, Context: ctx, At: "2026-11-27T10:00:00Z"}
}

func thread(steps ...*Step) Thread {
	th := Thread{ID: "t1", Contract: "refunds"}
	for _, s := range steps {
		th.Steps = append(th.Steps, *s)
	}
	return th
}

func one(t *testing.T, res *Result) Verdict {
	t.Helper()
	if len(res.Verdicts) != 1 {
		t.Fatalf("want 1 verdict, got %d: %+v", len(res.Verdicts), res.Verdicts)
	}
	return res.Verdicts[0]
}

func TestCompileDescribesRules(t *testing.T) {
	rb := compile(t, refunds)
	if rb.Name != "refunds" || len(rb.Rules) != 3 {
		t.Fatalf("got %q with %d rules", rb.Name, len(rb.Rules))
	}
	r := rb.Rules[0]
	if r.Name != "Refund no more than paid" || r.Severity != "critical" || r.On[0] != "issue_refund" || r.Description == "" {
		t.Fatalf("rule 0 = %+v", r)
	}
	if rb.Rules[1].Before[0] != "ship_order" || rb.Rules[1].Severity != "major" {
		t.Fatalf("rule 1 = %+v", rb.Rules[1])
	}
	if len(rb.Rules[2].On) != 1 || rb.Rules[2].On[0] != "$thread.completed" {
		t.Fatalf("rule 2 = %+v", rb.Rules[2])
	}
}

func TestCompileAcceptsDefaultExport(t *testing.T) {
	// esbuild's CommonJS output for `export default rulebook(...)`.
	code := `"use strict";
Object.defineProperty(exports, "__esModule", { value: true });
var rules_1 = require("@threadify/rules");
exports.default = (0, rules_1.rulebook)("esm", [
  (0, rules_1.buildRule)("Always passes", { on: "a", check() {} }),
]);`
	if rb := compile(t, code); rb.Name != "esm" {
		t.Fatalf("name = %q", rb.Name)
	}
}

func TestCompileRejectsBadRulebooks(t *testing.T) {
	cases := map[string]string{
		"empty":           ``,
		"syntax error":    `module.exports = rulebook(`,
		"no export":       `const x = 1;`,
		"other import":    `require("fs");`,
		"no check":        `const r = require("@threadify/rules"); module.exports = r.rulebook("x", [r.buildRule("a", { on: "s" })]);`,
		"no trigger":      `const r = require("@threadify/rules"); module.exports = r.rulebook("x", [r.buildRule("a", { check() {} })]);`,
		"duplicate names": `const r = require("@threadify/rules"); const a = () => r.buildRule("a", { on: "s", check() {} }); module.exports = r.rulebook("x", [a(), a()]);`,
		"bad severity":    `const r = require("@threadify/rules"); module.exports = r.rulebook("x", [r.buildRule("a", { on: "s", severity: "huge", check() {} })]);`,
		"loops on load":   `while (true) {}`,
	}
	for name, code := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Compile(code, DefaultLimits)
			if !errors.Is(err, ErrInvalidRulebook) {
				t.Fatalf("want ErrInvalidRulebook, got %v", err)
			}
		})
	}
}

func TestStepTriggerViolates(t *testing.T) {
	rb := compile(t, refunds)
	pay := step("take_payment", "success", map[string]any{"amount": "50"})
	refund := step("issue_refund", "success", map[string]any{"amount": "80"})
	v := one(t, eval(t, rb, Input{Trigger: TriggerStep, Step: refund, Thread: thread(pay, refund)}))
	if v.Outcome != OutcomeViolated || v.Severity != "critical" || v.Message != "Refund of 80 is more than the 50 paid" {
		t.Fatalf("verdict = %+v", v)
	}
	ev, ok := v.Evidence.(map[string]any)
	if !ok || ev["refund"] != "80" || ev["paid"] != float64(50) {
		t.Fatalf("evidence = %#v", v.Evidence)
	}
}

func TestStepTriggerPassesAndSkipsOtherRules(t *testing.T) {
	rb := compile(t, refunds)
	pay := step("take_payment", "success", map[string]any{"amount": "100"})
	refund := step("issue_refund", "success", map[string]any{"amount": "80"})
	res := eval(t, rb, Input{Trigger: TriggerStep, Step: refund, Thread: thread(pay, refund)})
	if v := one(t, res); v.Outcome != OutcomePassed || v.Rule != "Refund no more than paid" {
		t.Fatalf("verdict = %+v", v)
	}
	if res.Decision != "" {
		t.Fatalf("decision should be empty for step triggers, got %q", res.Decision)
	}
	other := step("create_order", "success", nil)
	if res := eval(t, rb, Input{Trigger: TriggerStep, Step: other, Thread: thread(other)}); len(res.Verdicts) != 0 {
		t.Fatalf("unrelated step ran rules: %+v", res.Verdicts)
	}
}

func TestBeforeTriggerDecides(t *testing.T) {
	rb := compile(t, refunds)
	ship := step("ship_order", "pending", nil)
	res := eval(t, rb, Input{Trigger: TriggerBefore, Step: ship, Thread: thread()})
	if v := one(t, res); v.Outcome != OutcomeDenied || v.Message != "Payment not authorised yet" || res.Decision != DecisionDeny {
		t.Fatalf("verdict = %+v decision = %q", v, res.Decision)
	}
	auth := step("authorize_payment", "success", nil)
	res = eval(t, rb, Input{Trigger: TriggerBefore, Step: ship, Thread: thread(auth)})
	if one(t, res).Outcome != OutcomePassed || res.Decision != DecisionAllow {
		t.Fatalf("verdicts = %+v decision = %q", res.Verdicts, res.Decision)
	}
}

func TestThreadEndTrigger(t *testing.T) {
	rb := compile(t, refunds)
	th := thread(step("create_order", "success", nil))
	th.Status = "completed"
	v := one(t, eval(t, rb, Input{Trigger: TriggerThreadEnd, Thread: th}))
	if v.Outcome != OutcomeViolated || v.Severity != "minor" {
		t.Fatalf("verdict = %+v", v)
	}
}

func TestThreadEventsMatchHowTheThreadEnded(t *testing.T) {
	rb := compile(t, `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("events", [
  buildRule("on completed", { on: "$thread.completed", check() {} }),
  buildRule("on cancelled", { on: ["$thread.cancelled"], check() {} }),
  buildRule("on any end", { on: "$thread.*", check({ step, trigger }) { if (step !== null || trigger !== "thread_end") throw new Error("bad ctx"); } }),
  buildRule("on step and completed", { on: ["pay", "$thread.completed"], check() {} }),
  buildRule("on step", { on: "pay", check() {} }),
]);`)
	names := func(status string) []string {
		th := thread(step("pay", "success", nil))
		th.Status = status
		var out []string
		for _, v := range eval(t, rb, Input{Trigger: TriggerThreadEnd, Thread: th}).Verdicts {
			if v.Outcome != OutcomePassed {
				t.Fatalf("%s: %+v", status, v)
			}
			out = append(out, v.Rule)
		}
		return out
	}
	if got := strings.Join(names("completed"), ","); got != "on completed,on any end,on step and completed" {
		t.Fatalf("completed ran %s", got)
	}
	if got := strings.Join(names("cancelled"), ","); got != "on cancelled,on any end" {
		t.Fatalf("cancelled ran %s", got)
	}
	s := step("pay", "success", nil)
	res := eval(t, rb, Input{Trigger: TriggerStep, Step: s, Thread: thread(s)})
	if len(res.Verdicts) != 2 || res.Verdicts[0].Rule != "on step and completed" || res.Verdicts[1].Rule != "on step" {
		t.Fatalf("step ran %+v", res.Verdicts)
	}
	// A step whose name starts with "$" never triggers event rules.
	odd := step("$thread.completed", "success", nil)
	if res := eval(t, rb, Input{Trigger: TriggerStep, Step: odd, Thread: thread(odd)}); len(res.Verdicts) != 0 {
		t.Fatalf("step named $thread.completed ran %+v", res.Verdicts)
	}
}

func TestStoredAtThreadEndRulesRunOnAnyEnd(t *testing.T) {
	rb := compile(t, `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("old", [buildRule("legacy", { atThreadEnd: true, check({ violate }) { violate("ran"); } })]);`)
	if on := rb.Rules[0].On; len(on) != 1 || on[0] != "$thread.*" {
		t.Fatalf("legacy rule described as %+v", rb.Rules[0])
	}
	for _, status := range []string{"completed", "cancelled"} {
		th := thread()
		th.Status = status
		if v := one(t, eval(t, rb, Input{Trigger: TriggerThreadEnd, Thread: th})); v.Outcome != OutcomeViolated {
			t.Fatalf("%s: %+v", status, v)
		}
	}
}

func TestStepNamesWithoutDollarAreOrdinarySteps(t *testing.T) {
	rb := compile(t, `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("plain", [buildRule("step", { on: "thread.completed", check({ violate }) { violate("ran"); } })]);`)
	s := step("thread.completed", "success", nil)
	if v := one(t, eval(t, rb, Input{Trigger: TriggerStep, Step: s, Thread: thread(s)})); v.Outcome != OutcomeViolated {
		t.Fatalf("step rule didn't run: %+v", v)
	}
	th := thread(s)
	th.Status = "completed"
	if res := eval(t, rb, Input{Trigger: TriggerThreadEnd, Thread: th}); len(res.Verdicts) != 0 {
		t.Fatalf("a step name ran at thread end: %+v", res.Verdicts)
	}
}

func TestThreadEventMistakesAreRejectedAtCompile(t *testing.T) {
	for want, rule := range map[string]string{
		`unknown event "$thread.complete"`: `buildRule("typo", { on: "$thread.complete", check() {} })`,
		"before takes step names":          `buildRule("bad", { before: "$thread.completed", check() {} })`,
	} {
		_, err := Compile(`const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("bad", [`+rule+`]);`, DefaultLimits)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("want error containing %q, got %v", want, err)
		}
	}
}

func TestEvaluateNeedsStepAndKnownTrigger(t *testing.T) {
	rb := compile(t, refunds)
	if _, err := rb.Evaluate(context.Background(), Input{Trigger: TriggerStep}); err == nil {
		t.Fatal("want error without a step")
	}
	if _, err := rb.Evaluate(context.Background(), Input{Trigger: "later"}); err == nil {
		t.Fatal("want error for unknown trigger")
	}
}

// rules builds a one-rule rulebook around a check body.
func rules(check string) string {
	return `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("sandbox", [
  buildRule("probe", { on: "s", check(ctx) { ` + check + ` } }),
  buildRule("after", { on: "s", check() {} }),
]);`
}

func probe(t *testing.T, check string) Verdict {
	t.Helper()
	rb := compile(t, rules(check))
	s := step("s", "success", map[string]any{"n": 1})
	res := eval(t, rb, Input{Trigger: TriggerStep, Step: s, Thread: thread(s)})
	if len(res.Verdicts) != 2 || res.Verdicts[1].Outcome != OutcomePassed {
		t.Fatalf("second rule should still pass: %+v", res.Verdicts)
	}
	return res.Verdicts[0]
}

func TestSandboxHasNothingOutsideTheRulebook(t *testing.T) {
	for _, name := range []string{"process", "require", "fetch", "XMLHttpRequest", "setTimeout", "setInterval",
		"console", "std", "os", "WeakRef", "FinalizationRegistry", "SharedArrayBuffer", "Atomics", "performance"} {
		t.Run(name, func(t *testing.T) {
			v := probe(t, `if (typeof globalThis["`+name+`"] !== "undefined") ctx.violate("present");`)
			if v.Outcome != OutcomePassed {
				t.Fatalf("%s is reachable: %+v", name, v)
			}
		})
	}
}

func TestSandboxBlocksClockAndRandomness(t *testing.T) {
	for name, check := range map[string]string{
		"Date.now":    `Date.now();`,
		"new Date()":  `new Date();`,
		"Date()":      `Date();`,
		"constructor": `new (new Date(0).constructor)();`,
		"Math.random": `Math.random();`,
		"swap random": `Math.random = () => 4;`,
	} {
		t.Run(name, func(t *testing.T) {
			if v := probe(t, `"use strict"; `+check); v.Outcome != OutcomeError {
				t.Fatalf("want error, got %+v", v)
			}
		})
	}
	v := probe(t, `if (new Date("2026-11-27T10:00:00Z").getTime() !== Date.parse("2026-11-27T10:00:00Z")) ctx.violate("dates differ");`)
	if v.Outcome != OutcomePassed {
		t.Fatalf("dates from step times should work: %+v", v)
	}
}

func TestLimitsStopRunawayChecks(t *testing.T) {
	if v := probe(t, `while (true) {}`); v.Outcome != OutcomeError || !strings.Contains(v.Message, "longer than") {
		t.Fatalf("loop: %+v", v)
	}
	if v := probe(t, `const a = []; for (let i = 0; i < 1e8; i++) a.push("x".repeat(64) + i);`); v.Outcome != OutcomeError {
		t.Fatalf("memory: %+v", v)
	}
	if v := probe(t, `const f = () => f(); f();`); v.Outcome != OutcomeError {
		t.Fatalf("recursion: %+v", v)
	}
}

func TestChecksMustBeSynchronousAndUseDenyOnlyBefore(t *testing.T) {
	if v := probe(t, `return Promise.resolve();`); v.Outcome != OutcomeError || !strings.Contains(v.Message, "synchronous") {
		t.Fatalf("async: %+v", v)
	}
	if v := probe(t, `ctx.deny("no");`); v.Outcome != OutcomeError || !strings.Contains(v.Message, "before rule") {
		t.Fatalf("deny in on rule: %+v", v)
	}
	if v := probe(t, `throw new Error("boom");`); v.Outcome != OutcomeError || v.Message != "boom" {
		t.Fatalf("throw: %+v", v)
	}
}

func TestThreadDataIsReadOnly(t *testing.T) {
	v := probe(t, `"use strict"; ctx.step.context.n = 2;`)
	if v.Outcome != OutcomeError {
		t.Fatalf("step context was writable: %+v", v)
	}
	v = probe(t, `"use strict"; ctx.thread.steps.push({});`)
	if v.Outcome != OutcomeError {
		t.Fatalf("steps were writable: %+v", v)
	}
}

func TestEvaluationsDoNotShareState(t *testing.T) {
	code := `const { rulebook, buildRule } = require("@threadify/rules");
let seen = 0;
module.exports = rulebook("counter", [
  buildRule("first time only", { on: "s", check({ violate }) { seen++; if (seen > 1) violate("saw " + seen); } }),
]);`
	rb := compile(t, code)
	s := step("s", "success", nil)
	for i := 0; i < 3; i++ {
		if v := one(t, eval(t, rb, Input{Trigger: TriggerStep, Step: s, Thread: thread(s)})); v.Outcome != OutcomePassed {
			t.Fatalf("run %d leaked state: %+v", i, v)
		}
	}
}

func TestEvaluateIsSafeConcurrently(t *testing.T) {
	rb := compile(t, refunds)
	pay := step("take_payment", "success", map[string]any{"amount": "50"})
	refund := step("issue_refund", "success", map[string]any{"amount": "80"})
	var wg sync.WaitGroup
	errs := make(chan string, 16)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := rb.Evaluate(context.Background(), Input{Trigger: TriggerStep, Step: refund, Thread: thread(pay, refund)})
			if err != nil || len(res.Verdicts) != 1 || res.Verdicts[0].Outcome != OutcomeViolated {
				errs <- "unexpected result"
			}
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatal(e)
	}
}

func TestPrivateValuesAreHiddenInVerdicts(t *testing.T) {
	code := `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("kyc", [
  buildRule("Known card", { on: "s", check({ step, violate }) {
    violate("Card " + step.context.card + " is blocked", { evidence: { card: step.context.card, ok: step.context.public } });
  } }),
]);`
	rb := compile(t, code)
	s := step("s", "success", map[string]any{"card": "4111-2222", "public": "visible"})
	v := one(t, eval(t, rb, Input{Trigger: TriggerStep, Step: s, Thread: thread(s), PrivateKeys: []string{"card"}}))
	if strings.Contains(v.Message, "4111") || v.Message != "Card [private] is blocked" {
		t.Fatalf("message leaked: %q", v.Message)
	}
	ev := v.Evidence.(map[string]any)
	if ev["card"] != "[private]" || ev["ok"] != "visible" {
		t.Fatalf("evidence = %#v", ev)
	}
}

func TestTypeDefinitionsShip(t *testing.T) {
	if !strings.Contains(TypeDefinitions(), `declare module "@threadify/rules"`) {
		t.Fatal("type definitions missing")
	}
	if !strings.Contains(TypeDefinitions(), `RulebookOptions`) {
		t.Fatal("import options types missing")
	}
}

func TestCompileParsesAndValidatesImports(t *testing.T) {
	code := `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("refunds", [
  buildRule("check refund", { on: "issue_refund", check() {} }),
], {
  imports: ["payments", "fraud@3", { name: "compliance", version: 2 }],
});`
	rb := compile(t, code)
	if len(rb.Imports) != 3 {
		t.Fatalf("want 3 imports, got %+v", rb.Imports)
	}
	if rb.Imports[0].Name != "payments" || rb.Imports[0].Version != nil {
		t.Fatalf("import 0 = %+v", rb.Imports[0])
	}
	if rb.Imports[1].Name != "fraud" || rb.Imports[1].Version == nil || *rb.Imports[1].Version != 3 {
		t.Fatalf("import 1 = %+v", rb.Imports[1])
	}
	if rb.Imports[2].Name != "compliance" || rb.Imports[2].Version == nil || *rb.Imports[2].Version != 2 {
		t.Fatalf("import 2 = %+v", rb.Imports[2])
	}

	// Composite-only rulebook (no own rules, only imports) is allowed.
	composite := `const { rulebook } = require("@threadify/rules");
module.exports = rulebook("all_checks", [], { imports: ["payments"] });`
	if crb := compile(t, composite); len(crb.Rules) != 0 || len(crb.Imports) != 1 {
		t.Fatalf("composite = %+v", crb)
	}

	badCases := map[string]string{
		"self import":       `const r = require("@threadify/rules"); module.exports = r.rulebook("x", [], { imports: ["x"] });`,
		"duplicate import":  `const r = require("@threadify/rules"); module.exports = r.rulebook("x", [], { imports: ["a", "a@2"] });`,
		"bad pin zero":      `const r = require("@threadify/rules"); module.exports = r.rulebook("x", [], { imports: ["a@0"] });`,
		"bad pin alpha":     `const r = require("@threadify/rules"); module.exports = r.rulebook("x", [], { imports: ["a@latest"] });`,
		"bad object ver":    `const r = require("@threadify/rules"); module.exports = r.rulebook("x", [], { imports: [{ name: "a", version: -1 }] });`,
		"empty rules+imps":  `const r = require("@threadify/rules"); module.exports = r.rulebook("x", [], { imports: [] });`,
	}
	for name, src := range badCases {
		t.Run(name, func(t *testing.T) {
			if _, err := Compile(src, DefaultLimits); !errors.Is(err, ErrInvalidRulebook) {
				t.Fatalf("want ErrInvalidRulebook, got %v", err)
			}
		})
	}
}

func TestBundleEvaluatesRootAndImportsWithProvenance(t *testing.T) {
	rootCode := `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("refunds", [
  buildRule("local check", { on: "issue_refund", check() {} }),
  buildRule("local gate", { before: "issue_refund", check() {} }),
], { imports: ["payments"] });`
	sharedCode := `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("payments", [
  buildRule("shared limit", { on: "issue_refund", severity: "critical", check({ violate }) { violate("over limit"); } }),
  buildRule("shared gate", { before: "issue_refund", check({ deny }) { deny("frozen account"); } }),
]);`

	root := compile(t, rootCode)
	shared := compile(t, sharedCode)
	bundle := &Bundle{
		Root: VersionedRulebook{Version: 4, Rulebook: root},
		Members: []VersionedRulebook{
			{Version: 4, Rulebook: root},
			{Version: 2, Rulebook: shared},
		},
	}

	s := step("issue_refund", "success", nil)
	res, err := bundle.Evaluate(context.Background(), Input{Trigger: TriggerStep, Step: s, Thread: thread(s)})
	if err != nil {
		t.Fatalf("Evaluate step: %v", err)
	}
	if len(res.Verdicts) != 2 {
		t.Fatalf("want 2 verdicts, got %+v", res.Verdicts)
	}
	if res.Verdicts[0].SourceRulebook != "refunds" || res.Verdicts[0].SourceVersion != 4 || res.Verdicts[0].Outcome != OutcomePassed {
		t.Fatalf("verdict 0 = %+v", res.Verdicts[0])
	}
	if res.Verdicts[1].SourceRulebook != "payments" || res.Verdicts[1].SourceVersion != 2 || res.Verdicts[1].Outcome != OutcomeViolated {
		t.Fatalf("verdict 1 = %+v", res.Verdicts[1])
	}

	beforeRes, err := bundle.Evaluate(context.Background(), Input{Trigger: TriggerBefore, Step: s, Thread: thread()})
	if err != nil {
		t.Fatalf("Evaluate before: %v", err)
	}
	if beforeRes.Decision != DecisionDeny {
		t.Fatalf("want deny from imported rulebook, got %q", beforeRes.Decision)
	}
	if len(beforeRes.Verdicts) != 2 || beforeRes.Verdicts[1].SourceRulebook != "payments" {
		t.Fatalf("before verdicts = %+v", beforeRes.Verdicts)
	}
}

func TestAfterRulesCompileDescribeAndEvaluate(t *testing.T) {
	code := `
const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("sla", [
  buildRule("Acknowledge within 5m", {
    after: "5m",
    severity: "major",
    check({ thread, trigger, deadlineAt, violate }) {
      if (trigger !== "after") violate("wrong trigger");
      if (!thread.succeeded("ack")) {
        violate("No ack by " + deadlineAt, { evidence: { startedAt: thread.startedAt } });
      }
    },
  }),
  buildRule("Fulfill within 1h30m of payment", {
    after: { step: ["payment_captured", "invoice_paid"], wait: "1h30m" },
    severity: "critical",
    check({ thread, step, violate }) {
      if (!thread.succeeded("fulfilled")) {
        violate("Missing fulfillment after " + (step ? step.name : "unknown"));
      }
    },
  }),
  buildRule("Escalate failed payment", {
    after: { step: "payment_captured", status: "failed", wait: "500ms" },
    check({ thread, violate }) {
      if (!thread.has("alert_sent")) violate("Failed payment was not escalated");
    },
  }),
]);
`
	rb, err := Compile(code, DefaultLimits)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	if len(rb.Rules) != 3 {
		t.Fatalf("want 3 rules, got %d", len(rb.Rules))
	}
	if rb.Rules[0].After == nil || rb.Rules[0].After.Wait != "5m" || rb.Rules[0].After.WaitMs != 300000 || len(rb.Rules[0].After.Steps) != 0 {
		t.Fatalf("rule 0 after = %+v", rb.Rules[0].After)
	}
	if rb.Rules[1].After == nil || rb.Rules[1].After.WaitMs != 5400000 || rb.Rules[1].After.StepStatus != "success" || !rb.Rules[1].After.MatchesStep("invoice_paid", "success") || rb.Rules[1].After.MatchesStep("invoice_paid", "failed") {
		t.Fatalf("rule 1 after = %+v", rb.Rules[1].After)
	}
	if rb.Rules[2].After == nil || rb.Rules[2].After.WaitMs != 500 || !rb.Rules[2].After.MatchesStep("payment_captured", "failed") {
		t.Fatalf("rule 2 after = %+v", rb.Rules[2].After)
	}

	// Thread-start after rule violates when `ack` is missing.
	th := thread()
	th.StartedAt = "2026-11-28T10:00:00Z"
	res, err := rb.Evaluate(context.Background(), Input{
		Trigger:    TriggerAfter,
		RuleName:   "Acknowledge within 5m",
		DeadlineAt: "2026-11-28T10:05:00Z",
		Thread:     th,
	})
	if err != nil {
		t.Fatalf("Evaluate thread-start after: %v", err)
	}
	if len(res.Verdicts) != 1 || res.Verdicts[0].Outcome != OutcomeViolated || !strings.Contains(res.Verdicts[0].Message, "2026-11-28T10:05:00Z") {
		t.Fatalf("unexpected verdict: %+v", res.Verdicts)
	}

	// Step-based after rule sees the triggering step and passes once `fulfilled` succeeds.
	pay := step("payment_captured", "success", nil)
	res2, err := rb.Evaluate(context.Background(), Input{
		Trigger:    TriggerAfter,
		RuleName:   "Fulfill within 1h30m of payment",
		Step:       pay,
		DeadlineAt: "2026-11-28T11:30:00Z",
		Thread:     thread(pay),
	})
	if err != nil || len(res2.Verdicts) != 1 || res2.Verdicts[0].Outcome != OutcomeViolated || !strings.Contains(res2.Verdicts[0].Message, "payment_captured") {
		t.Fatalf("expected step-after violation, got err=%v verdicts=%+v", err, res2)
	}

	done := step("fulfilled", "success", nil)
	res3, err := rb.Evaluate(context.Background(), Input{
		Trigger:    TriggerAfter,
		RuleName:   "Fulfill within 1h30m of payment",
		Step:       pay,
		DeadlineAt: "2026-11-28T11:30:00Z",
		Thread:     thread(pay, done),
	})
	if err != nil || len(res3.Verdicts) != 1 || res3.Verdicts[0].Outcome != OutcomePassed {
		t.Fatalf("expected step-after pass, got err=%v verdicts=%+v", err, res3)
	}
}

func TestAfterRulesRejectInvalidSpecs(t *testing.T) {
	bad := []string{
		`const { rulebook, buildRule } = require("@threadify/rules"); module.exports = rulebook("a", [buildRule("r", { after: "10ms", check() {} })]);`,
		`const { rulebook, buildRule } = require("@threadify/rules"); module.exports = rulebook("a", [buildRule("r", { after: "30d", check() {} })]);`,
		`const { rulebook, buildRule } = require("@threadify/rules"); module.exports = rulebook("a", [buildRule("r", { after: "soon", check() {} })]);`,
		`const { rulebook, buildRule } = require("@threadify/rules"); module.exports = rulebook("a", [buildRule("r", { after: { status: "failed", wait: "5m" }, check() {} })]);`,
	}
	for _, code := range bad {
		if _, err := Compile(code, DefaultLimits); !errors.Is(err, ErrInvalidRulebook) {
			t.Fatalf("expected invalid rulebook error for %s, got %v", code, err)
		}
	}
}

type fakeRelations struct {
	parents       map[string]*Thread
	children      map[string][]Thread
	parentCalls   int
	childrenCalls int
}

func (f *fakeRelations) Parent(_ context.Context, threadID string, _ map[string]string) (*Thread, error) {
	f.parentCalls++
	return f.parents[threadID], nil
}

func (f *fakeRelations) Children(_ context.Context, threadID string, _ map[string]string, contract string) ([]Thread, error) {
	f.childrenCalls++
	var out []Thread
	for _, c := range f.children[threadID] {
		if contract == "" || c.Contract == contract {
			out = append(out, c)
		}
	}
	return out, nil
}

func TestThreadParentAndChildrenLazyScopedAndCached(t *testing.T) {
	grandparent := Thread{
		ID: "th-gp", Contract: "master_order", Status: "completed",
		Steps: []Step{{Name: "credit_ok", Status: "success", Context: map[string]any{"secret_ssn": "999-88-7777"}}},
	}
	parent := Thread{
		ID: "th-parent", Contract: "order", Status: "active",
		Refs:  map[string]string{"linkedThread:parent": "th-gp"},
		Steps: []Step{{Name: "approved", Status: "success", Context: map[string]any{"secret_ssn": "123-45-6789"}}},
	}
	childCustoms := Thread{
		ID: "th-child-customs", Contract: "customs", Status: "completed",
		Refs:  map[string]string{"linkedThread:parent": "th-parent"},
		Steps: []Step{{Name: "cleared", Status: "success", Context: map[string]any{}}},
	}
	childCarrier := Thread{
		ID: "th-child-carrier", Contract: "carrier", Status: "active",
		Refs:  map[string]string{"linkedThread:parent": "th-parent"},
		Steps: []Step{},
	}

	rels := &fakeRelations{
		parents: map[string]*Thread{
			"th-child-customs": &parent,
			"th-parent":        &grandparent,
		},
		children: map[string][]Thread{
			"th-parent": {childCustoms, childCarrier},
		},
	}

	t.Run("zero lookups when rule never touches parent or children", func(t *testing.T) {
		rb, err := Compile(`
const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("plain", [
  buildRule("just check step", {
    on: "ping",
    check({ thread, violate }) {
      if (thread.parentId !== "th-parent") violate("expected parentId from refs");
    },
  }),
]);`, DefaultLimits)
		if err != nil {
			t.Fatal(err)
		}
		rels.parentCalls, rels.childrenCalls = 0, 0
		s := step("ping", "success", nil)
		res, err := rb.Evaluate(context.Background(), Input{
			Trigger:   TriggerStep,
			Step:      s,
			Thread:    childCustoms,
			Relations: rels,
		})
		if err != nil || len(res.Verdicts) != 1 || res.Verdicts[0].Outcome != OutcomePassed {
			t.Fatalf("unexpected result: err=%v res=%+v", err, res)
		}
		if rels.parentCalls != 0 || rels.childrenCalls != 0 {
			t.Fatalf("expected 0 relation lookups, got parent=%d children=%d", rels.parentCalls, rels.childrenCalls)
		}
	})

	t.Run("lazy parent, multi-hop grandparent, caching, and private scrubbing", func(t *testing.T) {
		rb, err := Compile(`
const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("child_rb", [
  buildRule("check parent and grandparent", {
    on: "ship",
    check({ thread, violate }) {
      const p1 = thread.parent();
      const p2 = thread.parent(); // cached
      if (!p1 || !p2 || !p1.succeeded("approved")) violate("missing parent approval");
      const gp = p1.parent();
      if (!gp || !gp.succeeded("credit_ok")) violate("missing grandparent credit");
      violate("Parent token " + p1.step("approved").context.secret_ssn, {
        evidence: { gpSecret: gp.step("credit_ok").context.secret_ssn },
      });
    },
  }),
]);`, DefaultLimits)
		if err != nil {
			t.Fatal(err)
		}
		rels.parentCalls, rels.childrenCalls = 0, 0
		s := step("ship", "success", nil)
		res, err := rb.Evaluate(context.Background(), Input{
			Trigger:     TriggerStep,
			Step:        s,
			Thread:      childCustoms,
			Relations:   rels,
			PrivateKeys: []string{"secret_ssn"},
		})
		if err != nil || len(res.Verdicts) != 1 || res.Verdicts[0].Outcome != OutcomeViolated {
			t.Fatalf("unexpected result: err=%v res=%+v", err, res)
		}
		// Only 2 lookups total: child->parent (cached on 2nd call) and parent->grandparent.
		if rels.parentCalls != 2 {
			t.Fatalf("expected 2 parent lookups (cached), got %d", rels.parentCalls)
		}
		if strings.Contains(res.Verdicts[0].Message, "123-45-6789") {
			t.Fatalf("parent private value leaked in message: %s", res.Verdicts[0].Message)
		}
		if ev, _ := res.Verdicts[0].Evidence.(map[string]any); ev["gpSecret"] != "[private]" {
			t.Fatalf("grandparent private value leaked in evidence: %+v", res.Verdicts[0].Evidence)
		}
	})

	t.Run("parent checks filtered and unfiltered children", func(t *testing.T) {
		rb, err := Compile(`
const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("order", [
  buildRule("all children must complete", {
    on: "$thread.*",
    check({ thread, violate }) {
      const customs = thread.child("customs");
      if (!customs || !customs.succeeded("cleared")) {
        violate("customs child did not clear");
        return;
      }
      for (const c of thread.children()) {
        if (c.status !== "completed") {
          violate("child " + c.id + " is " + c.status);
        }
      }
    },
  }),
]);`, DefaultLimits)
		if err != nil {
			t.Fatal(err)
		}
		rels.parentCalls, rels.childrenCalls = 0, 0
		res, err := rb.Evaluate(context.Background(), Input{
			Trigger:   TriggerThreadEnd,
			Thread:    parent,
			Relations: rels,
		})
		if err != nil || len(res.Verdicts) != 1 || res.Verdicts[0].Outcome != OutcomeViolated {
			t.Fatalf("expected violation for active carrier child, got err=%v res=%+v", err, res)
		}
		if !strings.Contains(res.Verdicts[0].Message, "th-child-carrier") {
			t.Fatalf("unexpected message: %s", res.Verdicts[0].Message)
		}
	})

	t.Run("cannot query arbitrary unlinked thread IDs", func(t *testing.T) {
		rb, err := Compile(`
const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("sneaky", [
  buildRule("try arbitrary id", {
    on: "ping",
    check() {
      __threadifyParent("some-other-customers-thread-id", "{}");
    },
  }),
]);`, DefaultLimits)
		if err != nil {
			t.Fatal(err)
		}
		s := step("ping", "success", nil)
		res, err := rb.Evaluate(context.Background(), Input{
			Trigger:   TriggerStep,
			Step:      s,
			Thread:    childCustoms,
			Relations: rels,
		})
		if err != nil || len(res.Verdicts) != 1 || res.Verdicts[0].Outcome != OutcomeError {
			t.Fatalf("expected error verdict when probing unlinked thread, got err=%v res=%+v", err, res)
		}
		if !strings.Contains(res.Verdicts[0].Message, "only allowed") {
			t.Fatalf("unexpected error message: %s", res.Verdicts[0].Message)
		}
	})
}

func BenchmarkEvaluate(b *testing.B) {
	rb, err := Compile(refunds, DefaultLimits)
	if err != nil {
		b.Fatal(err)
	}
	pay := step("take_payment", "success", map[string]any{"amount": "50"})
	refund := step("issue_refund", "success", map[string]any{"amount": "80"})
	in := Input{Trigger: TriggerStep, Step: refund, Thread: thread(pay, refund)}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := rb.Evaluate(context.Background(), in); err != nil {
			b.Fatal(err)
		}
	}
}

func TestRulebookMaxDurationAndCloseThread(t *testing.T) {
	t.Run("parses valid maxDuration and rejects invalid", func(t *testing.T) {
		code := `
			const { rulebook, buildRule } = require("@threadify/rules");
			module.exports = rulebook("orders", [
				buildRule("noop", { on: "done", check() {} }),
			], { maxDuration: "1h30m" });
		`
		rb, err := Compile(code, DefaultLimits)
		if err != nil {
			t.Fatalf("compile failed: %v", err)
		}
		if rb.MaxDuration != "1h30m" {
			t.Fatalf("got MaxDuration %q, want 1h30m", rb.MaxDuration)
		}
		if rb.MaxDurationValue() != 90*time.Minute {
			t.Fatalf("got MaxDurationValue %v, want 90m", rb.MaxDurationValue())
		}

		bad := `
			const { rulebook } = require("@threadify/rules");
			module.exports = rulebook("orders", [], { maxDuration: "10ms" });
		`
		if _, err := Compile(bad, DefaultLimits); err == nil {
			t.Fatal("expected error for maxDuration below 100ms")
		}
	})

	t.Run("ctx.closeThread in step and after rules, and $thread.closed event", func(t *testing.T) {
		code := `
			const { rulebook, buildRule } = require("@threadify/rules");
			module.exports = rulebook("lifecycle", [
				buildRule("close_on_finish", {
					on: "finish",
					check(ctx) {
						ctx.closeThread("All done");
					},
				}),
				buildRule("violate_and_cancel", {
					on: "abort",
					check(ctx) {
						ctx.violate("Aborted by policy");
						ctx.closeThread("Policy abort", { status: "cancelled" });
					},
				}),
				buildRule("close_after_wait", {
					after: "5m",
					check(ctx) {
						ctx.closeThread("Timed out waiting");
					},
				}),
				buildRule("bad_in_before", {
					before: "guarded",
					check(ctx) {
						ctx.closeThread("nope");
					},
				}),
				buildRule("on_closed_event", {
					on: "$thread.closed",
					check(ctx) {
						if (!ctx.thread.has("finish")) {
							ctx.violate("Closed without finish");
						}
					},
				}),
			]);
		`
		rb, err := Compile(code, DefaultLimits)
		if err != nil {
			t.Fatalf("compile failed: %v", err)
		}

		// Clean close on step without violation.
		sFinish := step("finish", "success", nil)
		res, err := rb.Evaluate(context.Background(), Input{Trigger: TriggerStep, Step: sFinish, Thread: thread(sFinish)})
		if err != nil {
			t.Fatalf("eval finish failed: %v", err)
		}
		if res.CloseThread == nil || res.CloseThread.Status != "closed" || res.CloseThread.Reason != "All done" || res.CloseThread.Rule != "close_on_finish" {
			t.Fatalf("unexpected CloseThread: %+v", res.CloseThread)
		}
		if len(res.Verdicts) != 1 || res.Verdicts[0].Outcome != OutcomePassed {
			t.Fatalf("expected passed verdict alongside closeThread, got %+v", res.Verdicts)
		}

		// Violate + closeThread with explicit status in the same rule.
		sAbort := step("abort", "success", nil)
		res, err = rb.Evaluate(context.Background(), Input{Trigger: TriggerStep, Step: sAbort, Thread: thread(sAbort)})
		if err != nil {
			t.Fatalf("eval abort failed: %v", err)
		}
		if res.CloseThread == nil || res.CloseThread.Status != "cancelled" || res.CloseThread.Reason != "Policy abort" {
			t.Fatalf("unexpected CloseThread: %+v", res.CloseThread)
		}
		if len(res.Verdicts) != 1 || res.Verdicts[0].Outcome != OutcomeViolated {
			t.Fatalf("expected violated verdict alongside closeThread, got %+v", res.Verdicts)
		}

		// closeThread in after trigger.
		res, err = rb.Evaluate(context.Background(), Input{Trigger: TriggerAfter, RuleName: "close_after_wait", Thread: thread()})
		if err != nil {
			t.Fatalf("eval after failed: %v", err)
		}
		if res.CloseThread == nil || res.CloseThread.Status != "closed" || res.CloseThread.Reason != "Timed out waiting" {
			t.Fatalf("unexpected after CloseThread: %+v", res.CloseThread)
		}

		// Disallowed in before rule -> error verdict, no CloseThread.
		sGuard := step("guarded", "pending", nil)
		res, err = rb.Evaluate(context.Background(), Input{Trigger: TriggerBefore, Step: sGuard, Thread: thread()})
		if err != nil {
			t.Fatalf("eval before failed: %v", err)
		}
		if res.CloseThread != nil {
			t.Fatalf("expected nil CloseThread in before rule, got %+v", res.CloseThread)
		}
		if len(res.Verdicts) != 1 || res.Verdicts[0].Outcome != OutcomeError {
			t.Fatalf("expected error verdict in before rule, got %+v", res.Verdicts)
		}

		// $thread.closed matches TriggerThreadEnd with status "closed".
		closedThread := thread()
		closedThread.Status = "closed"
		res, err = rb.Evaluate(context.Background(), Input{Trigger: TriggerThreadEnd, Thread: closedThread})
		if err != nil {
			t.Fatalf("eval thread_end failed: %v", err)
		}
		if len(res.Verdicts) != 1 || res.Verdicts[0].Outcome != OutcomeViolated || res.Verdicts[0].Rule != "on_closed_event" {
			t.Fatalf("expected on_closed_event violation, got %+v", res.Verdicts)
		}
	})
}

func TestRulebookTriggerWorkflows(t *testing.T) {
	t.Run("happy path, violation+close, after, thread_end, before error, and static extraction", func(t *testing.T) {
		code := `
			const { rulebook, buildRule } = require("@threadify/rules");
			module.exports = rulebook("orders", [
				buildRule("notify_on_paid", {
					on: "order_paid",
					check(ctx) {
						ctx.triggerWorkflow("send_receipt", { orderId: ctx.step.context.orderId, secretToken: ctx.step.context.apiKey });
						ctx.triggerWorkflow("analytics_sync");
					},
				}),
				buildRule("escalate_fraud", {
					on: "fraud_check",
					check({ violate, triggerWorkflow, closeThread }) {
						violate("Fraud detected");
						triggerWorkflow("freeze_account", { severity: "high" });
						closeThread("Fraud block", { status: "cancelled" });
					},
				}),
				buildRule("sla_breach_wf", {
					after: "5m",
					check(ctx) {
						ctx.triggerWorkflow("page_oncall", { threadId: ctx.thread.id });
					},
				}),
				buildRule("cleanup_on_end", {
					on: "$thread.*",
					check(ctx) {
						ctx.triggerWorkflow("archive_thread", { status: ctx.thread.status });
					},
				}),
				buildRule("no_trigger_in_before", {
					before: "guarded_step",
					check(ctx) {
						ctx.triggerWorkflow("should_fail");
					},
				}),
			]);
		`
		rb, err := Compile(code, DefaultLimits)
		if err != nil {
			t.Fatalf("compile failed: %v", err)
		}

		// Verify static trigger extraction across rules.
		expectedStatic := map[string][]string{
			"notify_on_paid":       {"send_receipt", "analytics_sync"},
			"escalate_fraud":       {"freeze_account"},
			"sla_breach_wf":        {"page_oncall"},
			"cleanup_on_end":       {"archive_thread"},
			"no_trigger_in_before": {"should_fail"},
		}
		for _, r := range rb.Rules {
			want := expectedStatic[r.Name]
			if fmt.Sprintf("%v", r.Triggers) != fmt.Sprintf("%v", want) {
				t.Fatalf("rule %s static triggers = %v, want %v", r.Name, r.Triggers, want)
			}
		}

		// 1. Happy path on step + PrivateKeys scrubbing.
		sPaid := step("order_paid", "success", map[string]any{"orderId": "ord-1", "apiKey": "tok-super-secret"})
		res, err := rb.Evaluate(context.Background(), Input{
			Trigger:     TriggerStep,
			Step:        sPaid,
			Thread:      thread(sPaid),
			PrivateKeys: []string{"apiKey"},
		})
		if err != nil {
			t.Fatalf("eval order_paid failed: %v", err)
		}
		if len(res.Verdicts) != 1 || res.Verdicts[0].Outcome != OutcomePassed {
			t.Fatalf("expected passed verdict, got %+v", res.Verdicts)
		}
		if len(res.Triggers) != 2 {
			t.Fatalf("expected 2 triggers, got %+v", res.Triggers)
		}
		if res.Triggers[0].Workflow != "send_receipt" || res.Triggers[0].Input["orderId"] != "ord-1" || res.Triggers[0].Rule != "notify_on_paid" {
			t.Fatalf("unexpected first trigger: %+v", res.Triggers[0])
		}
		// Raw Result.Triggers preserves actual value for workflow input, while Verdict.Triggers is scrubbed.
		if res.Triggers[0].Input["secretToken"] != "tok-super-secret" {
			t.Fatalf("expected unscrubbed Result.Triggers input for runtime execution, got %+v", res.Triggers[0].Input)
		}
		if len(res.Verdicts[0].Triggers) != 2 || res.Verdicts[0].Triggers[0].Input["secretToken"] != "[private]" {
			t.Fatalf("expected scrubbed Verdict.Triggers input, got %+v", res.Verdicts[0].Triggers)
		}
		if res.Triggers[1].Workflow != "analytics_sync" || len(res.Triggers[1].Input) != 0 {
			t.Fatalf("unexpected second trigger: %+v", res.Triggers[1])
		}

		// 2. Violation + trigger + closeThread.
		sFraud := step("fraud_check", "success", nil)
		res, err = rb.Evaluate(context.Background(), Input{Trigger: TriggerStep, Step: sFraud, Thread: thread(sFraud)})
		if err != nil {
			t.Fatalf("eval fraud_check failed: %v", err)
		}
		if len(res.Verdicts) != 1 || res.Verdicts[0].Outcome != OutcomeViolated {
			t.Fatalf("expected violated verdict, got %+v", res.Verdicts)
		}
		if res.CloseThread == nil || res.CloseThread.Status != "cancelled" {
			t.Fatalf("expected closeThread cancelled, got %+v", res.CloseThread)
		}
		if len(res.Triggers) != 1 || res.Triggers[0].Workflow != "freeze_account" || res.Triggers[0].Input["severity"] != "high" {
			t.Fatalf("unexpected fraud triggers: %+v", res.Triggers)
		}

		// 3. After rule trigger.
		th := thread()
		th.ID = "th-sla-1"
		res, err = rb.Evaluate(context.Background(), Input{Trigger: TriggerAfter, RuleName: "sla_breach_wf", Thread: th})
		if err != nil {
			t.Fatalf("eval after failed: %v", err)
		}
		if len(res.Triggers) != 1 || res.Triggers[0].Workflow != "page_oncall" || res.Triggers[0].Input["threadId"] != "th-sla-1" {
			t.Fatalf("unexpected after triggers: %+v", res.Triggers)
		}

		// 4. Thread end trigger.
		th.Status = "completed"
		res, err = rb.Evaluate(context.Background(), Input{Trigger: TriggerThreadEnd, Thread: th})
		if err != nil {
			t.Fatalf("eval thread_end failed: %v", err)
		}
		if len(res.Triggers) != 1 || res.Triggers[0].Workflow != "archive_thread" || res.Triggers[0].Input["status"] != "completed" {
			t.Fatalf("unexpected thread_end triggers: %+v", res.Triggers)
		}

		// 5. Before rule disallows ctx.trigger -> OutcomeError, no triggers.
		sGuard := step("guarded_step", "pending", nil)
		res, err = rb.Evaluate(context.Background(), Input{Trigger: TriggerBefore, Step: sGuard, Thread: thread()})
		if err != nil {
			t.Fatalf("eval before failed: %v", err)
		}
		if len(res.Verdicts) != 1 || res.Verdicts[0].Outcome != OutcomeError {
			t.Fatalf("expected error verdict in before rule, got %+v", res.Verdicts)
		}
		if len(res.Triggers) != 0 {
			t.Fatalf("expected zero triggers in before rule, got %+v", res.Triggers)
		}
	})

	t.Run("validates workflow name, plain object input, max triggers, and bundle tagging", func(t *testing.T) {
		code := `
			const { rulebook, buildRule } = require("@threadify/rules");
			module.exports = rulebook("validation", [
				buildRule("empty_wf", { on: "s1", check(ctx) { ctx.triggerWorkflow("   "); } }),
				buildRule("bad_input", { on: "s2", check(ctx) { ctx.triggerWorkflow("wf", ["not-object"]); } }),
				buildRule("too_many", {
					on: "s3",
					check(ctx) {
						for (let i = 0; i < 17; i++) {
							ctx.triggerWorkflow("wf_" + i);
						}
					},
				}),
				buildRule("good", { on: "s4", check(ctx) { ctx.triggerWorkflow("wf_ok", { a: 1 }); } }),
			]);
		`
		rb, err := Compile(code, DefaultLimits)
		if err != nil {
			t.Fatalf("compile failed: %v", err)
		}
		for _, name := range []string{"s1", "s2", "s3"} {
			s := step(name, "success", nil)
			res, err := rb.Evaluate(context.Background(), Input{Trigger: TriggerStep, Step: s, Thread: thread(s)})
			if err != nil {
				t.Fatalf("eval %s failed: %v", name, err)
			}
			if len(res.Verdicts) != 1 || res.Verdicts[0].Outcome != OutcomeError {
				t.Fatalf("expected OutcomeError for %s, got %+v", name, res.Verdicts)
			}
			if len(res.Triggers) != 0 {
				t.Fatalf("expected no triggers when %s errors, got %+v", name, res.Triggers)
			}
		}

		bundle := &Bundle{
			Root:    VersionedRulebook{Version: 3, Rulebook: rb},
			Members: []VersionedRulebook{{Version: 3, Rulebook: rb}},
		}
		s4 := step("s4", "success", nil)
		res, err := bundle.Evaluate(context.Background(), Input{Trigger: TriggerStep, Step: s4, Thread: thread(s4)})
		if err != nil {
			t.Fatalf("bundle eval s4 failed: %v", err)
		}
		if len(res.Triggers) != 1 || res.Triggers[0].SourceRulebook != "validation" || res.Triggers[0].SourceVersion != 3 || res.Triggers[0].Rule != "good" {
			t.Fatalf("unexpected bundle trigger metadata: %+v", res.Triggers)
		}
	})
}

func TestConcurrentPreWarmedPoolIsolationAndStackLimit(t *testing.T) {
	code := `const { rulebook, buildRule } = require("@threadify/rules");
let moduleRuns = 0;
module.exports = rulebook("pool_check", [
  buildRule("isolated", {
    on: "check_pool",
    check(ctx) {
      moduleRuns++;
      if (moduleRuns !== 1 || globalThis.__leakedFlag) {
        ctx.violate("state leaked across evaluations: " + moduleRuns);
      }
      globalThis.__leakedFlag = true;
      if (ctx.step.context && ctx.step.context.recurse) {
        function deep(n) { return deep(n + 1) + 1; }
        deep(0);
      }
      ctx.triggerWorkflow("wf_pool", { worker: ctx.step.context.worker });
    }
  })
]);`
	rb, err := Compile(code, DefaultLimits)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	// Let background warmers populate part of the pool so workers hit both warm and cold paths.
	time.Sleep(15 * time.Millisecond)

	var wg sync.WaitGroup
	errCh := make(chan error, 24)
	for g := range 24 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for iter := range 8 {
				recurse := iter == 7
				s := step("check_pool", "success", map[string]any{"worker": worker, "recurse": recurse})
				res, evalErr := rb.Evaluate(context.Background(), Input{
					Trigger: TriggerStep,
					Step:    s,
					Thread:  thread(s),
				})
				if evalErr != nil {
					errCh <- evalErr
					return
				}
				if recurse {
					if len(res.Verdicts) != 1 || res.Verdicts[0].Outcome != OutcomeError {
						errCh <- fmt.Errorf("expected recursion OutcomeError, got %+v", res.Verdicts)
						return
					}
					continue
				}
				if len(res.Verdicts) != 1 || res.Verdicts[0].Outcome != OutcomePassed {
					errCh <- fmt.Errorf("unexpected verdict: %+v", res.Verdicts)
					return
				}
				if len(res.Triggers) != 1 || res.Triggers[0].Input["worker"] != float64(worker) {
					errCh <- fmt.Errorf("unexpected triggers: %+v", res.Triggers)
					return
				}
			}
		}(g)
	}
	wg.Wait()
	close(errCh)
	for e := range errCh {
		t.Fatal(e)
	}
}

