package rulebook

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCompileProfileReads_ValidPatterns(t *testing.T) {
	t.Run("proposed syntax with simple profile alias", func(t *testing.T) {
		rb, err := Compile(`
			const { rulebook, buildRule } = require("@threadify/rules");
			module.exports = rulebook("refunds", [
				buildRule("Review frequent refunds", {
					before: "issue_refund",
					check({ profiles, thread, deny }) {
						const customer = profiles.customers;
						if (customer.refund_count.within("45d") >= 5 && !thread.succeeded("manual_review")) {
							deny("Manual review required");
						}
					}
				})
			]);
		`, DefaultLimits)
		require.NoError(t, err)
		require.Len(t, rb.Rules, 1)
		require.Equal(t, []ProfileRead{{
			Profile:  "customers",
			Metric:   "refund_count",
			Window:   "45d",
			WindowMs: 45 * 24 * 60 * 60 * 1000,
		}}, rb.Rules[0].ProfileReads)
	})

	t.Run("ctx parameter, destructuring, metric alias, bracket literals, rolling hours and allTime", func(t *testing.T) {
		rb, err := Compile(`
			const { rulebook, buildRule } = require("@threadify/rules");
			module.exports = rulebook("refunds", [
				buildRule("Multi-metric gate", {
					before: ["issue_refund", "issue_credit"],
					check(ctx) {
						// Comment mentioning profiles.fake.metric.within("1d") must be ignored
						const note = "profiles.fake.metric.within('1d')";
						const { profiles: p } = ctx;
						const { "vip-customers": vip } = p;
						const refunds = vip["refund-count"];
						const recent = refunds.within("24h");
						const lifetime = refunds.allTime();
						const dup = ctx.profiles["vip-customers"]["refund-count"].within("24h");
						const direct = p.merchants.dispute_count.within("90d");
						if (recent + lifetime + dup + direct > 10 && note.length > 0) {
							ctx.deny("Too many refunds: " + `+"`${vip[\"refund-count\"].within(\"7d\")}`"+`);
						}
					}
				})
			]);
		`, DefaultLimits)
		require.NoError(t, err)
		require.Len(t, rb.Rules, 1)
		require.Equal(t, []ProfileRead{
			{Profile: "merchants", Metric: "dispute_count", Window: "90d", WindowMs: 90 * dayMs},
			{Profile: "vip-customers", Metric: "refund-count", Window: "24h", WindowMs: 24 * hourMs},
			{Profile: "vip-customers", Metric: "refund-count", Window: "7d", WindowMs: 7 * dayMs},
			{Profile: "vip-customers", Metric: "refund-count", AllTime: true},
		}, rb.Rules[0].ProfileReads)
	})

	t.Run("arrow function check and nested callback reads", func(t *testing.T) {
		rb, err := Compile(`
			const { rulebook, buildRule } = require("@threadify/rules");
			module.exports = rulebook("refunds", [
				buildRule("Arrow check", {
					before: "issue_refund",
					check: ({ profiles, thread, deny }) => {
						const customer = profiles.customers;
						const hasHigh = thread.steps.some((s) => s.name === "flag" && customer.refund_count.within("30d") > 2);
						if (hasHigh) deny("flagged");
					}
				})
			]);
		`, DefaultLimits)
		require.NoError(t, err)
		require.Equal(t, []ProfileRead{
			{Profile: "customers", Metric: "refund_count", Window: "30d", WindowMs: 30 * dayMs},
		}, rb.Rules[0].ProfileReads)
	})

	t.Run("shadowed local variables named profiles or customer do not collide", func(t *testing.T) {
		rb, err := Compile(`
			const { rulebook, buildRule } = require("@threadify/rules");
			module.exports = rulebook("orders", [
				buildRule("Unrelated local vars", {
					on: "order_placed",
					check({ thread, violate }) {
						const profiles = { customers: "abc" };
						const customer = thread.refs.customer_id;
						const obj = { profiles: profiles };
						if (!customer && obj.profiles.customers) violate("missing customer");
					}
				})
			]);
		`, DefaultLimits)
		require.NoError(t, err)
		require.Empty(t, rb.Rules[0].ProfileReads)
	})

	t.Run("rule without profile reads compiles with empty ProfileReads", func(t *testing.T) {
		rb, err := Compile(`
			const { rulebook, buildRule } = require("@threadify/rules");
			module.exports = rulebook("refunds", [
				buildRule("Plain before rule", {
					before: "issue_refund",
					check({ thread, deny }) {
						if (!thread.succeeded("verify_order")) deny("verify first");
					}
				})
			]);
		`, DefaultLimits)
		require.NoError(t, err)
		require.Empty(t, rb.Rules[0].ProfileReads)
	})
}

func TestCompileProfileReads_RejectsDynamicAndUnsupported(t *testing.T) {
	cases := []struct {
		name       string
		code       string
		wantSubstr string
	}{
		{
			name: "dynamic profile slug",
			code: `
				const { rulebook, buildRule } = require("@threadify/rules");
				module.exports = rulebook("refunds", [
					buildRule("r", {
						before: "issue_refund",
						check({ profiles, thread, deny }) {
							const slug = thread.refs.kind;
							if (profiles[slug].refund_count.within("45d") >= 5) deny("no");
						}
					})
				]);`,
			wantSubstr: "dynamic profile access",
		},
		{
			name: "dynamic metric key",
			code: `
				const { rulebook, buildRule } = require("@threadify/rules");
				module.exports = rulebook("refunds", [
					buildRule("r", {
						before: "issue_refund",
						check({ profiles, deny }) {
							const customer = profiles.customers;
							const key = "refund_count";
							if (customer[key].within("45d") >= 5) deny("no");
						}
					})
				]);`,
			wantSubstr: "dynamic metric access",
		},
		{
			name: "dynamic window variable",
			code: `
				const { rulebook, buildRule } = require("@threadify/rules");
				module.exports = rulebook("refunds", [
					buildRule("r", {
						before: "issue_refund",
						check({ profiles, deny }) {
							const w = "45d";
							if (profiles.customers.refund_count.within(w) >= 5) deny("no");
						}
					})
				]);`,
			wantSubstr: "static string literal window",
		},
		{
			name: "invalid window unit minutes",
			code: `
				const { rulebook, buildRule } = require("@threadify/rules");
				module.exports = rulebook("refunds", [
					buildRule("r", {
						before: "issue_refund",
						check({ profiles, deny }) {
							if (profiles.customers.refund_count.within("30m") >= 5) deny("no");
						}
					})
				]);`,
			wantSubstr: "invalid profile window",
		},
		{
			name: "absolute date range rejected",
			code: `
				const { rulebook, buildRule } = require("@threadify/rules");
				module.exports = rulebook("refunds", [
					buildRule("r", {
						before: "issue_refund",
						check({ profiles, deny }) {
							if (profiles.customers.refund_count.within("2026-01-01") >= 5) deny("no");
						}
					})
				]);`,
			wantSubstr: "invalid profile window",
		},
		{
			name: "zero window rejected",
			code: `
				const { rulebook, buildRule } = require("@threadify/rules");
				module.exports = rulebook("refunds", [
					buildRule("r", {
						before: "issue_refund",
						check({ profiles, deny }) {
							if (profiles.customers.refund_count.within("0d") >= 5) deny("no");
						}
					})
				]);`,
			wantSubstr: "invalid profile window",
		},
		{
			name: "allTime with argument rejected",
			code: `
				const { rulebook, buildRule } = require("@threadify/rules");
				module.exports = rulebook("refunds", [
					buildRule("r", {
						before: "issue_refund",
						check({ profiles, deny }) {
							if (profiles.customers.refund_count.allTime("45d") >= 5) deny("no");
						}
					})
				]);`,
			wantSubstr: "allTime() does not accept arguments",
		},
		{
			name: "unsupported metric method",
			code: `
				const { rulebook, buildRule } = require("@threadify/rules");
				module.exports = rulebook("refunds", [
					buildRule("r", {
						before: "issue_refund",
						check({ profiles, deny }) {
							if (profiles.customers.refund_count.between("2026-01-01", "2026-02-01") >= 5) deny("no");
						}
					})
				]);`,
			wantSubstr: "unsupported method",
		},
		{
			name: "passing profiles to helper function rejected",
			code: `
				const { rulebook, buildRule } = require("@threadify/rules");
				function helper(p) { return p.customers.refund_count.within("45d"); }
				module.exports = rulebook("refunds", [
					buildRule("r", {
						before: "issue_refund",
						check({ profiles, deny }) {
							if (helper(profiles) >= 5) deny("no");
						}
					})
				]);`,
			wantSubstr: "cannot be used directly or passed to functions",
		},
		{
			name: "passing profile alias to Object.keys rejected",
			code: `
				const { rulebook, buildRule } = require("@threadify/rules");
				module.exports = rulebook("refunds", [
					buildRule("r", {
						before: "issue_refund",
						check({ profiles, deny }) {
							const customer = profiles.customers;
							if (Object.keys(customer).length > 0) deny("no");
						}
					})
				]);`,
			wantSubstr: "cannot be used directly or passed to functions",
		},
		{
			name: "spreading profiles rejected",
			code: `
				const { rulebook, buildRule } = require("@threadify/rules");
				module.exports = rulebook("refunds", [
					buildRule("r", {
						before: "issue_refund",
						check({ profiles, deny }) {
							const copy = { ...profiles };
							if (copy) deny("no");
						}
					})
				]);`,
			wantSubstr: "spreading profiles is not supported",
		},
		{
			name: "reassigning profile alias rejected",
			code: `
				const { rulebook, buildRule } = require("@threadify/rules");
				module.exports = rulebook("refunds", [
					buildRule("r", {
						before: "issue_refund",
						check({ profiles, deny }) {
							let customer = profiles.customers;
							customer = profiles.merchants;
							if (customer.refund_count.within("45d") >= 5) deny("no");
						}
					})
				]);`,
			wantSubstr: "cannot be reassigned",
		},
		{
			name: "optional chaining on profiles rejected",
			code: `
				const { rulebook, buildRule } = require("@threadify/rules");
				module.exports = rulebook("refunds", [
					buildRule("r", {
						before: "issue_refund",
						check({ profiles, deny }) {
							if (profiles?.customers?.refund_count.within("45d") >= 5) deny("no");
						}
					})
				]);`,
			wantSubstr: "optional chaining is not supported",
		},
		{
			name: "profile read in on rule rejected in v1",
			code: `
				const { rulebook, buildRule } = require("@threadify/rules");
				module.exports = rulebook("refunds", [
					buildRule("r", {
						on: "issue_refund",
						check({ profiles, violate }) {
							if (profiles.customers.refund_count.within("45d") >= 5) violate("too many");
						}
					})
				]);`,
			wantSubstr: "only supported in before rules",
		},
		{
			name: "profile read in after rule rejected in v1",
			code: `
				const { rulebook, buildRule } = require("@threadify/rules");
				module.exports = rulebook("refunds", [
					buildRule("r", {
						after: "10m",
						check({ profiles, violate }) {
							if (profiles.customers.refund_count.within("45d") >= 5) violate("too many");
						}
					})
				]);`,
			wantSubstr: "only supported in before rules",
		},
		{
			name: "passing ctx to helper that reads ctx.profiles rejected",
			code: `
				const { rulebook, buildRule } = require("@threadify/rules");
				function checkRefunds(c) { return c.profiles.customers.refund_count.within("45d") >= 5; }
				module.exports = rulebook("refunds", [
					buildRule("r", {
						before: "issue_refund",
						check(ctx) {
							if (checkRefunds(ctx)) ctx.deny("no");
						}
					})
				]);`,
			wantSubstr: "passing rule context to a helper function while using profiles is not supported",
		},
		{
			name: "profile read in combined before+on rule rejected in v1",
			code: `
				const { rulebook, buildRule } = require("@threadify/rules");
				module.exports = rulebook("refunds", [
					buildRule("r", {
						before: "issue_refund",
						on: "issue_refund",
						check({ profiles, deny }) {
							if (profiles.customers.refund_count.within("45d") >= 5) deny("too many");
						}
					})
				]);`,
			wantSubstr: "only supported in before rules",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Compile(tc.code, DefaultLimits)
			require.Error(t, err)
			require.True(t, errors.Is(err, ErrInvalidRulebook), "expected ErrInvalidRulebook, got %v", err)
			require.Contains(t, err.Error(), tc.wantSubstr)
		})
	}
}

func TestRulebookEvaluate_ProfileSnapshot(t *testing.T) {
	rb, err := Compile(`
		const { rulebook, buildRule } = require("@threadify/rules");
		module.exports = rulebook("refunds", [
			buildRule("refund-gate", {
				before: "issue_refund",
				check({ profiles, deny }) {
					const w = profiles.customers.refund_count.within("45d");
					const padded = profiles.customers.refund_count.within(" 45d ");
					const total = profiles.customers.refund_count.allTime();
					if (w !== padded) deny("mismatch");
					if (w >= 5 || total >= 20) {
						deny("blocked:" + w + "/" + padded + "/" + total);
					}
				}
			})
		]);
	`, DefaultLimits)
	require.NoError(t, err)

	baseInput := func(snap ProfileSnapshot) Input {
		return Input{
			Trigger:  TriggerBefore,
			Step:     &Step{Name: "issue_refund"},
			Thread:   Thread{ID: "t1", Rulebook: "refunds", Status: "active"},
			Profiles: snap,
		}
	}

	t.Run("explicit zero values allow and padded window matches", func(t *testing.T) {
		res, err := rb.Evaluate(context.Background(), baseInput(ProfileSnapshot{
			"customers": {"refund_count": {"45d": 0, ProfileAllTimeKey: 0}},
		}))
		require.NoError(t, err)
		require.Equal(t, DecisionAllow, res.Decision)
		require.Len(t, res.Verdicts, 1)
		require.Equal(t, OutcomePassed, res.Verdicts[0].Outcome)
	})

	t.Run("threshold exceeded denies with resolved values", func(t *testing.T) {
		res, err := rb.Evaluate(context.Background(), baseInput(ProfileSnapshot{
			"customers": {"refund_count": {"45d": 5, ProfileAllTimeKey: 12}},
		}))
		require.NoError(t, err)
		require.Equal(t, DecisionDeny, res.Decision)
		require.Len(t, res.Verdicts, 1)
		require.Equal(t, OutcomeDenied, res.Verdicts[0].Outcome)
		require.Equal(t, "blocked:5/5/12", res.Verdicts[0].Message)
	})

	missingCases := []struct {
		name       string
		snapshot   ProfileSnapshot
		wantSubstr string
	}{
		{
			name:       "missing profile snapshot",
			snapshot:   nil,
			wantSubstr: `Profile "customers"`,
		},
		{
			name:       "missing metric",
			snapshot:   ProfileSnapshot{"customers": {"other_metric": {"45d": 1}}},
			wantSubstr: `customers.refund_count`,
		},
		{
			name:       "missing rolling window",
			snapshot:   ProfileSnapshot{"customers": {"refund_count": {"7d": 1, ProfileAllTimeKey: 1}}},
			wantSubstr: `within("45d")`,
		},
		{
			name:       "missing allTime",
			snapshot:   ProfileSnapshot{"customers": {"refund_count": {"45d": 1}}},
			wantSubstr: `allTime()`,
		},
	}

	for _, tc := range missingCases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := rb.Evaluate(context.Background(), baseInput(tc.snapshot))
			require.NoError(t, err)
			require.Equal(t, DecisionError, res.Decision)
			require.Len(t, res.Verdicts, 1)
			require.Equal(t, OutcomeError, res.Verdicts[0].Outcome)
			require.Contains(t, res.Verdicts[0].Message, tc.wantSubstr)
		})
	}
}

func TestBundleEvaluate_MemberProfilesIsolation(t *testing.T) {
	root, err := Compile(`
		const { rulebook, buildRule } = require("@threadify/rules");
		module.exports = rulebook("root", [
			buildRule("root-limit", {
				before: "issue_refund",
				check({ profiles, deny }) {
					const n = profiles.customers.refund_count.within("45d");
					if (n >= 5) deny("root saw " + n);
				}
			})
		]);
	`, DefaultLimits)
	require.NoError(t, err)

	imp, err := Compile(`
		const { rulebook, buildRule } = require("@threadify/rules");
		module.exports = rulebook("imp", [
			buildRule("imp-limit", {
				before: "issue_refund",
				check({ profiles, deny }) {
					const n = profiles.customers.refund_count.within("45d");
					if (n >= 5) deny("imp saw " + n);
				}
			})
		]);
	`, DefaultLimits)
	require.NoError(t, err)

	b := &Bundle{
		Root: VersionedRulebook{Version: 1, Rulebook: root},
		Members: []VersionedRulebook{
			{Version: 1, Rulebook: root},
			{Version: 2, Rulebook: imp},
		},
	}
	require.Equal(t, "root@1", b.Members[0].Key())
	require.Equal(t, "imp@2", b.Members[1].Key())
	require.Equal(t, "@3", VersionedRulebook{Version: 3}.Key())

	res, err := b.Evaluate(context.Background(), Input{
		Trigger: TriggerBefore,
		Step:    &Step{Name: "issue_refund"},
		Thread:  Thread{ID: "t1", Rulebook: "root", Status: "active"},
		MemberProfiles: map[string]ProfileSnapshot{
			"root@1": {"customers": {"refund_count": {"45d": 2}}},
			"imp@2":  {"customers": {"refund_count": {"45d": 7}}},
		},
	})
	require.NoError(t, err)
	require.Equal(t, DecisionDeny, res.Decision)
	require.Len(t, res.Verdicts, 2)
	require.Equal(t, "root", res.Verdicts[0].SourceRulebook)
	require.Equal(t, 1, res.Verdicts[0].SourceVersion)
	require.Equal(t, OutcomePassed, res.Verdicts[0].Outcome)
	require.Equal(t, "imp", res.Verdicts[1].SourceRulebook)
	require.Equal(t, 2, res.Verdicts[1].SourceVersion)
	require.Equal(t, OutcomeDenied, res.Verdicts[1].Outcome)
	require.Equal(t, "imp saw 7", res.Verdicts[1].Message)

	// Direct Input.Profiles continues working when MemberProfiles is nil.
	sharedRes, err := b.Evaluate(context.Background(), Input{
		Trigger:  TriggerBefore,
		Step:     &Step{Name: "issue_refund"},
		Thread:   Thread{ID: "t1", Rulebook: "root", Status: "active"},
		Profiles: ProfileSnapshot{"customers": {"refund_count": {"45d": 1}}},
	})
	require.NoError(t, err)
	require.Equal(t, DecisionAllow, sharedRes.Decision)
	require.Len(t, sharedRes.Verdicts, 2)
	require.Equal(t, OutcomePassed, sharedRes.Verdicts[0].Outcome)
	require.Equal(t, OutcomePassed, sharedRes.Verdicts[1].Outcome)
}

func TestBundleMatchingBeforeProfileReads(t *testing.T) {
	root, err := Compile(`
		const { rulebook, buildRule } = require("@threadify/rules");
		module.exports = rulebook("root", [
			buildRule("exact-refund", {
				before: "issue_refund",
				check({ profiles, deny }) {
					if (profiles.customers.refund_count.within("45d") >= 5) deny("no");
				}
			}),
			buildRule("plain-before", {
				before: "issue_refund",
				check({ thread, deny }) {
					if (!thread.succeeded("verify")) deny("verify");
				}
			}),
			buildRule("other-step", {
				before: "close_ticket",
				check({ profiles, deny }) {
					if (profiles.customers.ticket_count.allTime() > 100) deny("too many");
				}
			})
		]);
	`, DefaultLimits)
	require.NoError(t, err)

	imp, err := Compile(`
		const { rulebook, buildRule } = require("@threadify/rules");
		module.exports = rulebook("imp", [
			buildRule("glob-issue", {
				before: "issue_*",
				check({ profiles, deny }) {
					if (profiles.customers.dispute_count.within("24h") > 0 || profiles.customers.refund_count.allTime() > 10) {
						deny("risk");
					}
				}
			})
		]);
	`, DefaultLimits)
	require.NoError(t, err)

	b := &Bundle{
		Root: VersionedRulebook{Version: 1, Rulebook: root},
		Members: []VersionedRulebook{
			{Version: 1, Rulebook: root},
			{Version: 2, Rulebook: imp},
		},
	}

	refundReads := b.MatchingBeforeProfileReads("issue_refund")
	require.Equal(t, []MatchedProfileRead{
		{
			MemberKey:       "root@1",
			Rulebook:        "root",
			RulebookVersion: 1,
			Rule:            "exact-refund",
			Read:            ProfileRead{Profile: "customers", Metric: "refund_count", Window: "45d", WindowMs: 45 * dayMs},
		},
		{
			MemberKey:       "imp@2",
			Rulebook:        "imp",
			RulebookVersion: 2,
			Rule:            "glob-issue",
			Read:            ProfileRead{Profile: "customers", Metric: "dispute_count", Window: "24h", WindowMs: 24 * hourMs},
		},
		{
			MemberKey:       "imp@2",
			Rulebook:        "imp",
			RulebookVersion: 2,
			Rule:            "glob-issue",
			Read:            ProfileRead{Profile: "customers", Metric: "refund_count", AllTime: true},
		},
	}, refundReads)

	creditReads := b.MatchingBeforeProfileReads("issue_credit")
	require.Len(t, creditReads, 2)
	require.Equal(t, "imp@2", creditReads[0].MemberKey)
	require.Equal(t, "glob-issue", creditReads[0].Rule)
	require.Equal(t, "imp@2", creditReads[1].MemberKey)

	require.Empty(t, b.MatchingBeforeProfileReads("verify_order"))
	require.Empty(t, (*Bundle)(nil).MatchingBeforeProfileReads("issue_refund"))
}

func TestProfileASTBindings(t *testing.T) {
	rule := Rule{Name: "gate", Before: []string{"refund"}}
	source := `check(ctx){
        const {profiles:{"customer.v2": {"refund-count": count}}}=ctx;
        const msg="example: ctx.profiles.fake.a.allTime()";
        const regex=/profiles.fake.test/;
        ctx.thread.steps.map(count=>count.value);
        function read(){return later.within("48h")}
        const alias=(ctx.profiles), later=alias.shops.refunds;
        if (count["allTime"]()+read()>2) ctx.deny(msg)
    }`
	reads, err := ExtractRuleProfileReads(rule, source)
	require.NoError(t, err)
	require.Equal(t, []ProfileRead{{Profile: "customer.v2", Metric: "refund-count", AllTime: true}, {Profile: "shops", Metric: "refunds", Window: "48h", WindowMs: 48 * hourMs}}, reads)
	_, err = ExtractRuleProfileReads(rule, `ctx=>helper(ctx)`, `const note="ctx.profiles.x";function helper(c){return c.thread}`)
	require.NoError(t, err)
}

func TestProfileASTRejectsEscapes(t *testing.T) {
	rule := Rule{Name: "gate", Before: []string{"refund"}}
	for _, bad := range []string{
		`({profiles:p})=>p["x"].y[method]()`,
		`ctx=>ctx?.["profiles"].x.y.allTime()`,
		`ctx=>ctx.profiles.x.y.within?.("1d")`,
		`({profiles:p})=>p.x.y.within(...["1d"])`,
		`({profiles:p})=>{let x=p.x;x ||= {};return x.y.allTime()}`,
		`({profiles:p})=>{const {x={}}=p}`,
		`({profiles:p})=>{const {...copy}=p}`,
		`({profiles:p})=>{const { [slug]: customer }=p}`,
		`({profiles:p})=>{const {x}=p; return () => helper(x)}`,
		`({profiles:p})=>{const f=(other=p)=>other.x.y.allTime()}`,
		`ctx=>{const {thread,...rest}=ctx;return rest.profiles[thread.id].x.allTime()}`,
	} {
		_, err := ExtractRuleProfileReads(rule, bad)
		require.Error(t, err, bad)
	}
}

func TestProfileReadDoesNotBlockIndependentJobHelper(t *testing.T) {
	source := `const {rulebook,buildRule}=require("@threadify/rules");
    function dispatch({triggerStep: send}){send("notify")}
    module.exports=rulebook("mixed",[
        buildRule("gate",{before:"refund",check({profiles}){profiles.customers.refunds.within("1d")}}),
        buildRule("notify",{on:"refund",check(ctx){dispatch(ctx)}})
    ])`
	rb := compile(t, source)
	require.Len(t, rb.Rules[0].ProfileReads, 1)
	require.Empty(t, rb.Rules[1].ProfileReads)
	require.Equal(t, []string{"notify"}, rb.Rules[1].Triggers)
}
