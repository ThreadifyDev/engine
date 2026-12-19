package profiledef

import (
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

func compileOK(t *testing.T, code string) *Manifest {
	t.Helper()
	m, err := Compile(code, DefaultLimits)
	if err != nil {
		t.Fatalf("Compile failed: %v", err)
	}
	return m
}

func decodeQuery(t *testing.T, raw json.RawMessage) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal query AST %s: %v", string(raw), err)
	}
	return out
}

func TestTypeDefinitionsIsolation(t *testing.T) {
	dts := TypeDefinitions()
	if !strings.Contains(dts, `declare module "@threadify/profiles"`) {
		t.Fatalf("profiles.d.ts missing module declaration")
	}
	// Verify zero top-level declarations outside `declare module "@threadify/profiles"`.
	idx := strings.Index(dts, `declare module "@threadify/profiles"`)
	before := strings.TrimSpace(dts[:idx])
	for _, line := range strings.Split(before, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" && !strings.HasPrefix(trimmed, "//") {
			t.Fatalf("unexpected top-level code before declare module: %q", trimmed)
		}
	}
	trimmedAll := strings.TrimSpace(dts)
	if !strings.HasSuffix(trimmedAll, "}") {
		t.Fatalf("profiles.d.ts should end with closing brace of declare module")
	}
}

func TestCompileFullProfile(t *testing.T) {
	code := `
const {
  profile, query, col, agg, expr,
  and, or, not, hasTag, hasStep, hasViolation, view
} = require("@threadify/profiles");

const dailyRefundVolume = query
  .steps("issue_refund")
  .where(
    and(
      col.status.eq("success"),
      col.context("currency").eq("USD"),
      col.contextBool("autoApproved").eq(true),
      col.context("customer.tier").in(["gold", "platinum"]),
      col.context(["meta", "region"]).neq("blocked")
    )
  )
  .select({
    period: col.thread.createdAt.bucket("day"),
    value: expr.round(agg.sum(col.contextNumber("amount")), 2),
  })
  .groupBy("period")
  .having(agg.count().gte(1))
  .orderBy("period", "asc")
  .limit(90);

const threadHealth = query
  .threads()
  .where(
    and(
      or(hasTag("vip"), hasStep("authorize_payment", "success")),
      not(hasViolation("critical")),
      hasStep("create_order"),
      hasViolation()
    )
  )
  .select({
    rulebook: col.rulebook,
    total: agg.count(),
    unique_owners: agg.countDistinct(col.owner),
    success_pct: expr.mul(agg.rate(col.status.eq("completed")), 100),
    p95_ms: agg.percentile(0.95, col.durationMs),
    avg_sec: expr.div(agg.avg(col.durationMs), expr.lit(1000)),
    spread: expr.sub(agg.max(col.durationMs), agg.min(col.durationMs)),
    buffered: expr.add(agg.min(col.durationMs), 50),
  })
  .groupBy("rulebook")
  .orderBy("total", "desc")
  .limit(20);

const violationBreakdown = query
  .violations()
  .where(
    and(
      col.severity.in(["critical", "major"]),
      col.stepName.isNotNull(),
      col.stepId.isNull(),
      col.rule.contains("refund")
    )
  )
  .select({
    period: col.timestamp.bucket("week"),
    label: col.rulebook,
    value: agg.count(),
  })
  .groupBy("period", "label")
  .orderBy("value", "desc");

const substepFees = query
  .substeps("charge_card", "take_payment")
  .where(
    and(
      col.payload("gateway").contains("stripe"),
      col.payloadBool("captured").eq(true),
      col.step.retries.lt(3),
      col.thread.rulebook.neq("sandbox"),
      col.payloadNumber("feeCents").gt(0),
      col.payloadNumber("feeCents").lte(50000)
    )
  )
  .select({
    period: col.recordedAt.bucket("hour"),
    value: agg.sum(col.payloadNumber("feeCents")),
  })
  .groupBy("period")
  .having(col.field("value").gt(100))
  .orderBy("period");

module.exports = profile("customers", {
  name: "Customers",
  description: "Customer delivery and refund health",
  refs: ["customer_id", "crm_contact_id"],
  metrics: {
    daily_refund_volume: {
      label: "Daily refund volume (USD)",
      description: "Sum of successful USD refunds per day",
      unit: "USD",
      query: dailyRefundVolume,
    },
    thread_health: {
      label: "Thread health by rulebook",
      query: threadHealth,
    },
    violation_breakdown: {
      label: "Weekly rule violations",
      query: violationBreakdown,
    },
    substep_fees: {
      label: "Hourly payment fees",
      unit: "cents",
      query: substepFees,
    },
  },
  overview: view({
    title: "Customer Overview",
    description: "Primary health view",
    range: "30d",
    columns: 2,
    blocks: [
      { metric: "daily_refund_volume", display: "line" },
      { metric: "thread_health", display: "table", title: "Rulebooks", id: "rulebooks_tbl" },
      { metric: "violation_breakdown", display: "bar" },
      { metric: "substep_fees", display: "card" },
      { source: "details", title: "Profile details" },
    ],
  }),
});
`

	m := compileOK(t, code)
	if m.Slug != "customers" || m.Name != "Customers" {
		t.Fatalf("unexpected identity: slug=%q name=%q", m.Slug, m.Name)
	}
	if m.Description != "Customer delivery and refund health" {
		t.Fatalf("unexpected description: %q", m.Description)
	}
	if len(m.Refs) != 2 || m.Refs[0] != "customer_id" || m.Refs[1] != "crm_contact_id" {
		t.Fatalf("unexpected refs: %#v", m.Refs)
	}
	if len(m.Metrics) != 4 {
		t.Fatalf("want 4 metrics, got %d", len(m.Metrics))
	}

	// 1. Verify steps metric Query AST shape
	m0 := m.Metrics[0]
	if m0.Key != "daily_refund_volume" || m0.Label != "Daily refund volume (USD)" || m0.Unit != "USD" {
		t.Fatalf("metric 0 metadata = %+v", m0)
	}
	q0 := decodeQuery(t, m0.Query)
	if q0["version"] != float64(1) || q0["from"] != "steps" || q0["stepName"] != "issue_refund" {
		t.Fatalf("q0 root = %#v", q0)
	}
	if q0["limit"] != float64(90) {
		t.Fatalf("q0 limit = %#v", q0["limit"])
	}
	where0 := q0["where"].(map[string]any)
	if where0["op"] != "and" || len(where0["children"].([]any)) != 5 {
		t.Fatalf("q0 where = %#v", where0)
	}
	// Check nested JSONB context path ["customer", "tier"]
	child3 := where0["children"].([]any)[3].(map[string]any)
	expr3 := child3["expr"].(map[string]any)
	path3 := expr3["path"].([]any)
	if expr3["kind"] != "context" || expr3["cast"] != "text" || len(path3) != 2 || path3[0] != "customer" || path3[1] != "tier" {
		t.Fatalf("unexpected nested context AST: %#v", expr3)
	}
	// Check select[0] bucket on thread.createdAt
	sel0 := q0["select"].([]any)
	s0 := sel0[0].(map[string]any)
	s0Expr := s0["expr"].(map[string]any)
	if s0["alias"] != "period" || s0Expr["kind"] != "bucket" || s0Expr["granularity"] != "day" {
		t.Fatalf("select[0] = %#v", s0)
	}
	s0Arg := s0Expr["arg"].(map[string]any)
	if s0Arg["kind"] != "col" || s0Arg["name"] != "thread.createdAt" {
		t.Fatalf("bucket arg = %#v", s0Arg)
	}
	// Check select[1] round(sum(contextNumber("amount")), 2)
	s1 := sel0[1].(map[string]any)
	s1Expr := s1["expr"].(map[string]any)
	if s1Expr["kind"] != "arith" || s1Expr["op"] != "round" || s1Expr["precision"] != float64(2) {
		t.Fatalf("select[1] = %#v", s1Expr)
	}

	// 2. Verify threads metric Query AST (hasTag, hasStep, hasViolation, not, rate, percentile, arith)
	q1 := decodeQuery(t, m.Metrics[1].Query)
	if q1["from"] != "threads" {
		t.Fatalf("q1 from = %#v", q1["from"])
	}
	w1Children := q1["where"].(map[string]any)["children"].([]any)
	notNode := w1Children[1].(map[string]any)
	if notNode["op"] != "not" || len(notNode["children"].([]any)) != 1 {
		t.Fatalf("not node = %#v", notNode)
	}
	hvCrit := notNode["children"].([]any)[0].(map[string]any)
	if hvCrit["op"] != "hasViolation" || hvCrit["severity"] != "critical" {
		t.Fatalf("hasViolation(critical) = %#v", hvCrit)
	}
	hvAny := w1Children[3].(map[string]any)
	if _, hasSev := hvAny["severity"]; hvAny["op"] != "hasViolation" || hasSev {
		t.Fatalf("hasViolation() should omit severity: %#v", hvAny)
	}
	sel1 := q1["select"].([]any)
	p95Expr := sel1[4].(map[string]any)["expr"].(map[string]any)
	if p95Expr["kind"] != "agg" || p95Expr["fn"] != "percentile" || p95Expr["percentile"] != 0.95 {
		t.Fatalf("p95 expr = %#v", p95Expr)
	}

	// 3. Verify violations metric Query AST
	q2 := decodeQuery(t, m.Metrics[2].Query)
	if q2["from"] != "violations" {
		t.Fatalf("q2 from = %#v", q2["from"])
	}
	gb2 := q2["groupBy"].([]any)
	if len(gb2) != 2 || gb2[0] != "period" || gb2[1] != "label" {
		t.Fatalf("q2 groupBy = %#v", gb2)
	}

	// 4. Verify substeps metric Query AST
	q3 := decodeQuery(t, m.Metrics[3].Query)
	if q3["from"] != "substeps" || q3["substepName"] != "charge_card" || q3["stepName"] != "take_payment" {
		t.Fatalf("q3 root = %#v", q3)
	}
	having3 := q3["having"].(map[string]any)
	if having3["op"] != "gt" || having3["value"] != float64(100) {
		t.Fatalf("q3 having = %#v", having3)
	}
	order3 := q3["orderBy"].([]any)[0].(map[string]any)
	if order3["field"] != "period" || order3["dir"] != "asc" {
		t.Fatalf("q3 orderBy = %#v", order3)
	}

	// 5. Verify Overview manifest
	if m.Overview == nil {
		t.Fatalf("expected overview to be populated")
	}
	ov := m.Overview
	if ov.SchemaVersion != 1 || ov.Title != "Customer Overview" || ov.Description != "Primary health view" || ov.Range != "30d" || ov.Columns != 2 {
		t.Fatalf("overview metadata = %+v", ov)
	}
	if len(ov.Blocks) != 5 {
		t.Fatalf("want 5 overview blocks, got %d", len(ov.Blocks))
	}
	if ov.Blocks[0] != (OverviewBlockSpec{
		ID:        "metric_daily_refund_volume",
		Source:    "configuredMetric",
		MetricKey: "daily_refund_volume",
		Title:     "Daily refund volume (USD)",
		Display:   "line",
	}) {
		t.Fatalf("block 0 = %+v", ov.Blocks[0])
	}
	if ov.Blocks[1] != (OverviewBlockSpec{
		ID:        "rulebooks_tbl",
		Source:    "configuredMetric",
		MetricKey: "thread_health",
		Title:     "Rulebooks",
		Display:   "table",
	}) {
		t.Fatalf("block 1 = %+v", ov.Blocks[1])
	}
	if ov.Blocks[4] != (OverviewBlockSpec{ID: "details", Source: "details", Title: "Profile details"}) {
		t.Fatalf("block 4 = %+v", ov.Blocks[4])
	}
}

func TestCompileDefaultExportAndMinimalProfile(t *testing.T) {
	// esbuild CommonJS output for `export default profile(...)`.
	code := `"use strict";
Object.defineProperty(exports, "__esModule", { value: true });
var p = require("@threadify/profiles");
exports.default = (0, p.profile)("orders-v2", {
  name: "Orders",
  refs: ["order_id"],
});`

	m := compileOK(t, code)
	if m.Slug != "orders-v2" || m.Name != "Orders" || len(m.Refs) != 1 || m.Refs[0] != "order_id" {
		t.Fatalf("unexpected manifest: %+v", m)
	}
	if m.Metrics == nil || len(m.Metrics) != 0 {
		t.Fatalf("expected non-nil empty metrics slice, got %#v", m.Metrics)
	}
	if m.Overview != nil {
		t.Fatalf("expected nil overview, got %+v", m.Overview)
	}
}

func TestQueryBuilderImmutabilityAndChainedWhereHaving(t *testing.T) {
	code := `
const { profile, query, col, agg } = require("@threadify/profiles");
const base = query.steps("pay").where(col.status.eq("success"));
const qA = base
  .where(col.context("currency").eq("USD"))
  .select({ value: agg.count() })
  .having(agg.count().gt(1))
  .having(agg.count().lt(100));
const qB = base
  .select({ value: agg.sum(col.contextNumber("amount")) });

module.exports = profile("payments", {
  name: "Payments",
  refs: ["payment_id"],
  metrics: {
    usd_count: { label: "USD count", query: qA },
    all_sum: { label: "All sum", query: qB },
  },
});
`
	m := compileOK(t, code)
	qA := decodeQuery(t, m.Metrics[0].Query)
	qB := decodeQuery(t, m.Metrics[1].Query)

	// qA should have combined `and` of two where predicates and two having predicates.
	if qA["where"].(map[string]any)["op"] != "and" {
		t.Fatalf("expected chained where to combine with and: %#v", qA["where"])
	}
	if qA["having"].(map[string]any)["op"] != "and" {
		t.Fatalf("expected chained having to combine with and: %#v", qA["having"])
	}
	// qB must still have only the original single eq predicate from `base`.
	if qB["where"].(map[string]any)["op"] != "eq" {
		t.Fatalf("base query was mutated! qB where = %#v", qB["where"])
	}
	if _, hasHaving := qB["having"]; hasHaving {
		t.Fatalf("base query was mutated with having! qB = %#v", qB)
	}
}

func TestCompileRejectsInvalidProfile(t *testing.T) {
	cases := map[string]string{
		"empty":                   ``,
		"syntax error":            `module.exports = profile(`,
		"no export":               `const x = 1;`,
		"plain object export":     `module.exports = { slug: "a", name: "A", refs: ["r"] };`,
		"empty slug":              `const { profile } = require("@threadify/profiles"); module.exports = profile("", { name: "A", refs: ["r"] });`,
		"uppercase slug":          `const { profile } = require("@threadify/profiles"); module.exports = profile("Customers", { name: "A", refs: ["r"] });`,
		"slug with space":         `const { profile } = require("@threadify/profiles"); module.exports = profile("my customers", { name: "A", refs: ["r"] });`,
		"slug leading hyphen":     `const { profile } = require("@threadify/profiles"); module.exports = profile("-bad", { name: "A", refs: ["r"] });`,
		"slug trailing hyphen":    `const { profile } = require("@threadify/profiles"); module.exports = profile("bad-", { name: "A", refs: ["r"] });`,
		"slug slash":              `const { profile } = require("@threadify/profiles"); module.exports = profile("a/b", { name: "A", refs: ["r"] });`,
		"missing name":            `const { profile } = require("@threadify/profiles"); module.exports = profile("a", { name: "   ", refs: ["r"] });`,
		"name too long":           `const { profile } = require("@threadify/profiles"); module.exports = profile("a", { name: "x".repeat(256), refs: ["r"] });`,
		"description too long":    `const { profile } = require("@threadify/profiles"); module.exports = profile("a", { name: "A", description: "x".repeat(501), refs: ["r"] });`,
		"empty refs":              `const { profile } = require("@threadify/profiles"); module.exports = profile("a", { name: "A", refs: [] });`,
		"too many refs":           `const { profile } = require("@threadify/profiles"); module.exports = profile("a", { name: "A", refs: ["r1","r2","r3","r4","r5","r6"] });`,
		"blank ref":               `const { profile } = require("@threadify/profiles"); module.exports = profile("a", { name: "A", refs: [" "] });`,
		"duplicate refs":          `const { profile } = require("@threadify/profiles"); module.exports = profile("a", { name: "A", refs: ["cid", " cid "] });`,
		"bad metric key":          `const { profile, query, agg } = require("@threadify/profiles"); module.exports = profile("a", { name: "A", refs: ["r"], metrics: { "bad key": { label: "X", query: query.threads().select({ v: agg.count() }) } } });`,
		"metric missing query":    `const { profile } = require("@threadify/profiles"); module.exports = profile("a", { name: "A", refs: ["r"], metrics: { m1: { label: "X" } } });`,
		"metric unknown property": `const { profile, query, agg } = require("@threadify/profiles"); module.exports = profile("a", { name: "A", refs: ["r"], metrics: { m1: { label: "X", extra: "test", query: query.threads().select({ v: agg.count() }) } } });`,
		"metric parameters":       `const { profile, query, agg } = require("@threadify/profiles"); module.exports = profile("a", { name: "A", refs: ["r"], metrics: { m1: { label: "X", parameters: { a: 1 }, query: query.threads().select({ v: agg.count() }) } } });`,
		"query without select":    `const { profile, query } = require("@threadify/profiles"); module.exports = profile("a", { name: "A", refs: ["r"], metrics: { m1: { label: "X", query: query.threads() } } });`,
		"fake query object":       `const { profile } = require("@threadify/profiles"); module.exports = profile("a", { name: "A", refs: ["r"], metrics: { m1: { label: "X", query: { version: 1, from: "threads", select: [] } } } });`,
		"percentile 0":            `const { profile, query, agg, col } = require("@threadify/profiles"); module.exports = profile("a", { name: "A", refs: ["r"], metrics: { m1: { label: "X", query: query.threads().select({ v: agg.percentile(0, col.durationMs) }) } } });`,
		"percentile 1":            `const { profile, query, agg, col } = require("@threadify/profiles"); module.exports = profile("a", { name: "A", refs: ["r"], metrics: { m1: { label: "X", query: query.threads().select({ v: agg.percentile(1, col.durationMs) }) } } });`,
		"bad bucket granularity":  `const { profile, query, col } = require("@threadify/profiles"); module.exports = profile("a", { name: "A", refs: ["r"], metrics: { m1: { label: "X", query: query.threads().select({ p: col.createdAt.bucket("minute") }) } } });`,
		"limit 0":                 `const { profile, query, agg } = require("@threadify/profiles"); module.exports = profile("a", { name: "A", refs: ["r"], metrics: { m1: { label: "X", query: query.threads().select({ v: agg.count() }).limit(0) } } });`,
		"limit 1001":              `const { profile, query, agg } = require("@threadify/profiles"); module.exports = profile("a", { name: "A", refs: ["r"], metrics: { m1: { label: "X", query: query.threads().select({ v: agg.count() }).limit(1001) } } });`,
		"bad orderBy dir":         `const { profile, query, agg } = require("@threadify/profiles"); module.exports = profile("a", { name: "A", refs: ["r"], metrics: { m1: { label: "X", query: query.threads().select({ v: agg.count() }).orderBy("v", "up") } } });`,
		"bad select alias":        `const { profile, query, agg } = require("@threadify/profiles"); module.exports = profile("a", { name: "A", refs: ["r"], metrics: { m1: { label: "X", query: query.threads().select({ "1bad": agg.count() }) } } });`,
		"jsonb path too deep":     `const { profile, query, col } = require("@threadify/profiles"); module.exports = profile("a", { name: "A", refs: ["r"], metrics: { m1: { label: "X", query: query.steps().select({ v: col.context("a.b.c.d.e.f.g") }) } } });`,
		"empty in array":          `const { profile, query, col, agg } = require("@threadify/profiles"); module.exports = profile("a", { name: "A", refs: ["r"], metrics: { m1: { label: "X", query: query.threads().where(col.status.in([])).select({ v: agg.count() }) } } });`,
		"NaN scalar":              `const { profile, query, col, agg } = require("@threadify/profiles"); module.exports = profile("a", { name: "A", refs: ["r"], metrics: { m1: { label: "X", query: query.threads().where(col.durationMs.gt(NaN)).select({ v: agg.count() }) } } });`,
		"empty and":               `const { profile, query, agg, and } = require("@threadify/profiles"); module.exports = profile("a", { name: "A", refs: ["r"], metrics: { m1: { label: "X", query: query.threads().where(and()).select({ v: agg.count() }) } } });`,
		"round precision OOB":     `const { profile, query, agg, expr } = require("@threadify/profiles"); module.exports = profile("a", { name: "A", refs: ["r"], metrics: { m1: { label: "X", query: query.threads().select({ v: expr.round(agg.count(), 11) }) } } });`,
	}

	for name, code := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Compile(code, DefaultLimits)
			if !errors.Is(err, ErrInvalidProfile) {
				t.Fatalf("want ErrInvalidProfile, got %v", err)
			}
		})
	}
}

func TestCompileRejectsInvalidOverview(t *testing.T) {
	baseHeader := `const { profile, query, agg, view } = require("@threadify/profiles");
const q = query.threads().select({ value: agg.count() });
`
	cases := map[string]string{
		"non-view object":          baseHeader + `module.exports = profile("a", { name: "A", refs: ["r"], overview: { title: "T", range: "7d", blocks: [] } });`,
		"bad range":                baseHeader + `module.exports = profile("a", { name: "A", refs: ["r"], overview: view({ title: "T", range: "14d", blocks: [{ source: "details" }] }) });`,
		"bad columns":              baseHeader + `module.exports = profile("a", { name: "A", refs: ["r"], overview: view({ title: "T", range: "7d", columns: 3, blocks: [{ source: "details" }] }) });`,
		"empty blocks":             baseHeader + `module.exports = profile("a", { name: "A", refs: ["r"], overview: view({ title: "T", range: "7d", blocks: [] }) });`,
		"unknown source":           baseHeader + `module.exports = profile("a", { name: "A", refs: ["r"], overview: view({ title: "T", range: "7d", blocks: [{ source: "madeUp" }] }) });`,
		"raw configuredMetric":     baseHeader + `module.exports = profile("a", { name: "A", refs: ["r"], overview: view({ title: "T", range: "7d", blocks: [{ source: "configuredMetric" }] }) });`,
		"builtin with display":     baseHeader + `module.exports = profile("a", { name: "A", refs: ["r"], overview: view({ title: "T", range: "7d", blocks: [{ source: "details", display: "card" }] }) });`,
		"both source and metric":   baseHeader + `module.exports = profile("a", { name: "A", refs: ["r"], metrics: { m1: { label: "M1", query: q } }, overview: view({ title: "T", range: "7d", blocks: [{ source: "details", metric: "m1", display: "card" }] }) });`,
		"unknown metric key":       baseHeader + `module.exports = profile("a", { name: "A", refs: ["r"], metrics: { m1: { label: "M1", query: q } }, overview: view({ title: "T", range: "7d", blocks: [{ metric: "does_not_exist", display: "card" }] }) });`,
		"bad metric display":       baseHeader + `module.exports = profile("a", { name: "A", refs: ["r"], metrics: { m1: { label: "M1", query: q } }, overview: view({ title: "T", range: "7d", blocks: [{ metric: "m1", display: "pie" }] }) });`,
		"duplicate builtin source": baseHeader + `module.exports = profile("a", { name: "A", refs: ["r"], overview: view({ title: "T", range: "7d", blocks: [{ source: "details", id: "d1" }, { source: "details", id: "d2" }] }) });`,
		"duplicate metric binding": baseHeader + `module.exports = profile("a", { name: "A", refs: ["r"], metrics: { m1: { label: "M1", query: q } }, overview: view({ title: "T", range: "7d", blocks: [{ metric: "m1", display: "card", id: "b1" }, { metric: "m1", display: "line", id: "b2" }] }) });`,
		"duplicate block id":       baseHeader + `module.exports = profile("a", { name: "A", refs: ["r"], metrics: { m1: { label: "M1", query: q } }, overview: view({ title: "T", range: "7d", blocks: [{ source: "details", id: "same" }, { metric: "m1", display: "card", id: "same" }] }) });`,
		"invalid block id":         baseHeader + `module.exports = profile("a", { name: "A", refs: ["r"], overview: view({ title: "T", range: "7d", blocks: [{ source: "details", id: "bad id!" }] }) });`,
		"bad accent":               baseHeader + `module.exports = profile("a", { name: "A", refs: ["r"], overview: view({ title: "T", range: "7d", blocks: [{ source: "details", accent: "#f00" }] }) });`,
		"bad width":                baseHeader + `module.exports = profile("a", { name: "A", refs: ["r"], overview: view({ title: "T", range: "7d", blocks: [{ source: "details", width: "half" }] }) });`,
		"goal on builtin":          baseHeader + `module.exports = profile("a", { name: "A", refs: ["r"], overview: view({ title: "T", range: "7d", blocks: [{ source: "details", goal: 5 }] }) });`,
		"goal outside gauge":       baseHeader + `module.exports = profile("a", { name: "A", refs: ["r"], metrics: { m1: { label: "M1", query: q } }, overview: view({ title: "T", range: "7d", blocks: [{ metric: "m1", display: "stat", goal: 5 }] }) });`,
		"gauge without goal":       baseHeader + `module.exports = profile("a", { name: "A", refs: ["r"], metrics: { m1: { label: "M1", query: q } }, overview: view({ title: "T", range: "7d", blocks: [{ metric: "m1", display: "gauge" }] }) });`,
		"negative goal":            baseHeader + `module.exports = profile("a", { name: "A", refs: ["r"], metrics: { m1: { label: "M1", query: q } }, overview: view({ title: "T", range: "7d", blocks: [{ metric: "m1", display: "gauge", goal: -1 }] }) });`,
	}

	for name, code := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Compile(code, DefaultLimits)
			if !errors.Is(err, ErrInvalidProfile) {
				t.Fatalf("want ErrInvalidProfile, got %v", err)
			}
		})
	}
}

func TestCompileOverviewPresentationOptions(t *testing.T) {
	m := compileOK(t, `const { profile, query, agg, view } = require("@threadify/profiles");
const q = query.threads().select({ value: agg.count() });
module.exports = profile("a", { name: "A", refs: ["r"],
  metrics: { orders: { label: "Orders", query: q }, on_time: { label: "On time", unit: "%", query: q } },
  overview: view({ title: "T", range: "30d", blocks: [
    { source: "details", accent: "purple" },
    { metric: "orders", display: "gauge", goal: 500, width: "wide" },
    { metric: "on_time", display: "gauge" },
  ] }) });`)
	b := m.Overview.Blocks
	if b[0].Accent != "purple" || b[1].Width != "wide" || b[1].Goal == nil || *b[1].Goal != 500 || b[2].Goal != nil {
		t.Fatalf("presentation options not preserved: %+v", b)
	}
}

func TestSandboxLockdown(t *testing.T) {
	disallowed := map[string]string{
		"require @threadify/sdk":   `require("@threadify/sdk");`,
		"require @threadify/rules": `require("@threadify/rules");`,
		"require fs":               `require("fs");`,
		"Date.now":                 `Date.now();`,
		"new Date()":               `new Date();`,
		"Date()":                   `Date();`,
		"Math.random":              `Math.random();`,
		"mutate Math":              `Math.foo = 1;`,
	}
	for name, code := range disallowed {
		t.Run(name, func(t *testing.T) {
			_, err := Compile(code, DefaultLimits)
			if !errors.Is(err, ErrInvalidProfile) {
				t.Fatalf("want ErrInvalidProfile for %s, got %v", name, err)
			}
		})
	}

	// Verify removed globals are absent while deterministic Date(ms) still works.
	code := `
const { profile } = require("@threadify/profiles");
if (typeof Atomics !== "undefined") throw new Error("Atomics exposed");
if (typeof SharedArrayBuffer !== "undefined") throw new Error("SharedArrayBuffer exposed");
if (typeof WeakRef !== "undefined") throw new Error("WeakRef exposed");
if (typeof FinalizationRegistry !== "undefined") throw new Error("FinalizationRegistry exposed");
const d = new Date(0);
if (d.getUTCFullYear() !== 1970) throw new Error("deterministic Date broken");
module.exports = profile("sandbox-ok", { name: "Sandbox OK", refs: ["id"] });
`
	if m := compileOK(t, code); m.Slug != "sandbox-ok" {
		t.Fatalf("unexpected slug: %q", m.Slug)
	}

	t.Run("infinite loop timeout", func(t *testing.T) {
		limits := DefaultLimits
		limits.Load = 25 * time.Millisecond
		_, err := Compile(`while (true) {}`, limits)
		if !errors.Is(err, ErrInvalidProfile) {
			t.Fatalf("want ErrInvalidProfile on timeout, got %v", err)
		}
		if !strings.Contains(err.Error(), "longer than") {
			t.Fatalf("expected timeout message, got: %v", err)
		}
	})

	t.Run("memory limit", func(t *testing.T) {
		limits := DefaultLimits
		limits.Memory = 4 << 20
		_, err := Compile(`const a = []; while (true) { a.push("x".repeat(65536)); }`, limits)
		if !errors.Is(err, ErrInvalidProfile) {
			t.Fatalf("want ErrInvalidProfile on OOM, got %v", err)
		}
	})
}

func TestCompileConcurrent(t *testing.T) {
	code := `
const { profile, query, agg } = require("@threadify/profiles");
module.exports = profile("concurrent", {
  name: "Concurrent",
  refs: ["user_id"],
  metrics: {
    total: { label: "Total", query: query.threads().select({ value: agg.count() }) },
  },
});
`
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m, err := Compile(code, DefaultLimits)
			if err != nil {
				errs <- err
				return
			}
			if m.Slug != "concurrent" || len(m.Metrics) != 1 {
				errs <- errors.New("unexpected manifest in concurrent run")
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent Compile failed: %v", err)
	}
}

func TestCompileSectionsAndViewFieldRef(t *testing.T) {
	code := `
const { profile, section, query, agg, col, view } = require("@threadify/profiles");

module.exports = profile("customers", {
  name: "Customers",
  description: "Execution-backed customer profile",
  refs: ["customer_id"],
  sections: {
    billing: section({
      label: "Billing",
      description: "Payments and refund history",
      fields: {
        refund_count: {
          label: "Refunds",
          query: query.steps("issue_refund").select({ count: agg.countDistinct(col.threadId) }),
        },
        latest_plan: {
          label: "Current plan",
          query: query.steps("subscription_updated")
            .select({ plan: col.context("plan"), updatedAt: col.finishedAt })
            .orderBy("updatedAt", "desc")
            .limit(1),
        },
      },
    }),
    sla: {
      label: "SLA",
      fields: {
        late_checks: {
          label: "Late checks",
          query: query.violations().select({ label: col.rule, value: agg.count() }).groupBy("label"),
        },
      },
    },
  },
  overview: view({
    title: "Customer overview",
    range: "30d",
    columns: 2,
    blocks: [
      { field: "refund_count", display: "stat" },
      { metric: "late_checks", display: "bar" },
    ],
  }),
});
`
	m := compileOK(t, code)
	if len(m.Sections) != 2 {
		t.Fatalf("want 2 sections, got %d", len(m.Sections))
	}
	if m.Sections[0].Key != "billing" || m.Sections[0].Label != "Billing" || len(m.Sections[0].Fields) != 2 {
		t.Fatalf("unexpected billing section: %+v", m.Sections[0])
	}
	if m.Sections[1].Key != "sla" || len(m.Sections[1].Fields) != 1 {
		t.Fatalf("unexpected sla section: %+v", m.Sections[1])
	}
	if len(m.Metrics) != 3 {
		t.Fatalf("want 3 flattened metrics, got %d", len(m.Metrics))
	}
	if m.Metrics[0].Section != "billing" || m.Metrics[2].Section != "sla" {
		t.Fatalf("section tags missing on flattened metrics: %+v", m.Metrics)
	}
	if m.Overview == nil || len(m.Overview.Blocks) != 2 || m.Overview.Blocks[0].MetricKey != "refund_count" {
		t.Fatalf("overview block resolution failed: %+v", m.Overview)
	}
	if eff := m.EffectiveSections(); len(eff) != 2 {
		t.Fatalf("want 2 effective sections, got %d", len(eff))
	}

	// Duplicate field across sections must fail.
	dupCode := `
const { profile, section, query, agg } = require("@threadify/profiles");
module.exports = profile("dup", {
  name: "Dup",
  refs: ["id"],
  sections: {
    a: section({ label: "A", fields: { same: { label: "S", query: query.threads().select({ v: agg.count() }) } } }),
    b: section({ label: "B", fields: { same: { label: "S2", query: query.threads().select({ v: agg.count() }) } } }),
  },
});`
	if _, err := Compile(dupCode, DefaultLimits); err == nil || !strings.Contains(err.Error(), "duplicate field key") {
		t.Fatalf("expected duplicate field key error, got %v", err)
	}

	// Uppercase section key must fail.
	badKeyCode := `
const { profile, section, query, agg } = require("@threadify/profiles");
module.exports = profile("bad", {
  name: "Bad",
  refs: ["id"],
  sections: {
    Billing: section({ label: "B", fields: { c: { label: "C", query: query.threads().select({ v: agg.count() }) } } }),
  },
});`
	if _, err := Compile(badKeyCode, DefaultLimits); err == nil || !strings.Contains(err.Error(), "section key") {
		t.Fatalf("expected invalid section key error, got %v", err)
	}
}
