package rulebook

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
)

func TestRuleMetadataUnderstandsContext(t *testing.T) {
	rb := compile(t, fmt.Sprintf(dependencyRule, `on:"A",check(ctx){
      const {next:advance, triggerStep:fire, thread:t} = ctx;
      const labels=new Set(["VIP"]);
      const note='Example: triggerStep("not-a-job"), next("no"), thread.has("wrong")';
      labels.has("VIP");
      {const t=new Set();t.has("wrong");}
      if(t.has("stock")){fire("notify");advance(["confirm", "review"],{reason:"go",mode:"$threadify.strict"});}
      ctx.thread.succeeded("payment");
      t.has("stock");
      fire("notify");
      ctx.require.has("separate");
      ctx.next("finish");
    }`))
	r := rb.Rules[0]
	if !slices.Equal(r.Triggers, []string{"notify"}) || !slices.Equal(r.StepReferences, []string{"stock", "payment"}) {
		t.Fatalf("references: %+v", r)
	}
	if len(r.NextTargets) != 2 || !slices.Equal(r.NextTargets[0].Steps, []string{"confirm", "review"}) ||
		r.NextTargets[0].Mode != NextStepModeStrict || r.NextTargets[1].Mode != NextStepModeGuided {
		t.Fatalf("next: %+v", r.NextTargets)
	}
}

func TestGroupSnapshot(t *testing.T) {
	rb := compile(t, fmt.Sprintf(dependencyRule, `on:"approve", check(ctx) {
        const ready=ctx.require.succeeded("stock") && (ctx.require.succeeded("card") || ctx.require.has("cash"));
        if (!ready) {
            const msg="no";
            if (ctx.trigger==="before") ctx.deny(msg);
            else ctx.violate(msg);
            return;
        }
    }`))
	stock, card, cash := step("stock", "success", nil), step("card", "success", nil), step("cash", "failed", nil)
	for _, tt := range []struct {
		history  Thread
		want     string
		observed int
	}{
		{thread(stock, card, cash), "true true true true skipped", 2},
		{thread(stock, step("card", "failed", nil), cash), "true true true false true", 3},
		{thread(stock), "false true false false false", 3},
		{thread(card, cash), "false false skipped skipped skipped", 1},
	} {
		res := eval(t, rb, Input{Trigger: TriggerStep, Step: step("approve", "success", nil), Thread: tt.history})
		if len(res.RequiredSteps) != tt.observed {
			t.Fatalf("observed %+v", res.RequiredSteps)
		}
		raw, err := json.Marshal(res.RequiredSteps)
		if err != nil {
			t.Fatal(err)
		}
		var saved []RequiredStep
		if err = json.Unmarshal(raw, &saved); err != nil {
			t.Fatal(err)
		}
		g := saved[0].Group
		if g == nil || g.Op != "and" || len(g.Children) != 2 || g.Children[1].Op != "or" || g.Children[1].Children[1].Op != "has" {
			t.Fatalf("missing AND/OR group: %s", raw)
		}
		show := func(node *DependencyExpression) string {
			if node.Result == nil {
				return "skipped"
			}
			return fmt.Sprint(*node.Result)
		}
		or := g.Children[1]
		got := fmt.Sprint(show(g), " ", show(g.Children[0]), " ", show(or), " ", show(or.Children[0]), " ", show(or.Children[1]))
		if got != tt.want {
			t.Fatalf("got %s, want %s", got, tt.want)
		}
		if rb.Rules[0].DependencyExpression.Result != nil {
			t.Fatal("mutated shared AST metadata")
		}
	}
}

func TestGroupWithDestructuredAliases(t *testing.T) {
	rb := compile(t, fmt.Sprintf(dependencyRule, `before:"approve", check: ({require: dep,deny})=>{
        if (!(dep.has("A") || dep.succeeded("B") || dep.succeeded("C"))) return deny("no");
    }`))
	res := eval(t, rb, Input{Trigger: TriggerBefore, Step: step("approve", "pending", nil), Thread: thread(step("B", "success", nil))})
	group := res.RequiredSteps[0].Group
	if group == nil || group.Op != "or" || len(group.Children) != 3 || group.Children[2].Result != nil {
		t.Fatalf("group: %+v", group)
	}
}

func TestOverlappingRulesKeepOnlyCompleteGroups(t *testing.T) {
	rb := compile(t, fmt.Sprintf(dependencyRule, `before:"approve", check({require,deny}) {
		if (!(require.has("stock") && require.has("card"))) deny("no");
	}`))
	res := eval(t, rb, Input{Trigger: TriggerBefore, Step: step("approve", "pending", nil),
		Thread: thread(step("stock", "success", nil), step("card", "success", nil))})
	var merged Result
	merged.AddRequirements(res.RequiredSteps[1:])
	merged.AddRequirements(res.RequiredSteps)
	if len(merged.RequiredSteps) != 2 || merged.RequiredSteps[1].Group != nil {
		t.Fatalf("partial group after deduplication: %+v", merged.RequiredSteps)
	}
	if res.RequiredSteps[0].Group == nil {
		t.Fatal("merge lost the original rule's group")
	}
}

func TestAmbiguousDependenciesStayFlat(t *testing.T) {
	for _, body := range []string{
		`const name=thread.has("x")?"A":"B";if(!(require.has(name)||require.has("C")))deny("no")`,
		`if (require.has("A") || require.has("B")) deny("not allowed")`,
		`if (!(require.has("A") || !require.has("B"))) deny("no")`,
		`if (!(require.has("A") || require.has("A"))) deny("no")`,
		`for(const name of ["A","B"]) require.has(name)`,
		`const b=require.has("B");if(!(require.has("A") || b)) deny("no")`,
		`require.has("A") || require.has("B")`,
	} {
		rb := compile(t, fmt.Sprintf(dependencyRule, `before:"approve", check({thread,require,deny}){`+body+`}`))
		res := eval(t, rb, Input{Trigger: TriggerBefore, Step: step("approve", "pending", nil), Thread: thread(step("A", "success", nil))})
		if len(res.RequiredSteps) == 0 || res.RequiredSteps[0].Group != nil {
			t.Errorf("unexpected group for %s: %+v", body, res)
		}
	}
}

func TestTriggerHelpersFollowOnlyThePassedContext(t *testing.T) {
	code := `function dispatch(c){c.triggerStep("mail");again(c)}
    function again(c){dispatch(c);c.triggerStep(c.thread.refs.job)}
    function ignored(c){c.triggerStep("other")}
    ` + fmt.Sprintf(dependencyRule, `on:"paid",check(ctx){dispatch(ctx); ignored({});}`)
	rule := compile(t, code).Rules[0]
	if !rule.HasNonliteralTrigger || !slices.Equal(rule.Triggers, []string{"mail"}) {
		t.Fatalf("helper triggers: %+v", rule)
	}
}

func TestTriggerReviewChecksEveryCallSite(t *testing.T) {
	for _, arg := range []string{"", "...ctx.args", "job", `" "`} {
		body := `on:"paid",check(ctx){const job="mail";ctx.triggerStep("mail");ctx.triggerStep(` + arg + `)}`
		rule := compile(t, fmt.Sprintf(dependencyRule, body)).Rules[0]
		if !rule.HasNonliteralTrigger || !slices.Equal(rule.Triggers, []string{"mail"}) {
			t.Errorf("second trigger argument %q: %+v", arg, rule)
		}
	}
}
