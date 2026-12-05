package metricbuilder

import (
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"

	"threadify-go/shared/domain"
)

func intPtr(v int) *int { return &v }

func mustCompileAST(t *testing.T, ast *QueryAST, opts ...CompileOptions) *CompiledQuery {
	t.Helper()
	if err := ValidateQueryAST(ast, opts...); err != nil {
		t.Fatalf("ValidateQueryAST() unexpected error = %v", err)
	}
	compiled, err := CompileQueryAST(ast, opts...)
	if err != nil {
		t.Fatalf("CompileQueryAST() unexpected error = %v", err)
	}
	if err := ValidateSQLTeamScope(compiled.SQL); err != nil {
		t.Fatalf("ValidateSQLTeamScope() failed on compiled SQL: %v\nSQL: %s", err, compiled.SQL)
	}
	assertContains(t, compiled.SQL,
		astRefScopeClause,
		astTeamScopeClause,
		astTimeScopeClause,
	)
	if compiled.Params == nil {
		t.Fatalf("CompiledQuery.Params must be non-nil")
	}
	return compiled
}

func TestCompileQueryAST_CanonicalJSONDailyRefundVolume(t *testing.T) {
	raw := `{
		"version": 1,
		"from": "steps",
		"stepName": "issue_refund",
		"where": {
			"op": "and",
			"children": [
				{"op": "eq", "expr": {"kind": "col", "name": "status"}, "value": "success"},
				{"op": "eq", "expr": {"kind": "context", "path": ["currency"], "cast": "text"}, "value": "USD"}
			]
		},
		"select": [
			{"alias": "period", "expr": {"kind": "bucket", "granularity": "day", "arg": {"kind": "col", "name": "thread.createdAt"}}},
			{"alias": "value", "expr": {"kind": "agg", "fn": "sum", "arg": {"kind": "context", "path": ["amount"], "cast": "number"}}}
		],
		"groupBy": ["period"],
		"orderBy": [{"field": "period", "dir": "asc"}]
	}`

	var ast QueryAST
	if err := json.Unmarshal([]byte(raw), &ast); err != nil {
		t.Fatalf("json.Unmarshal failed: %v", err)
	}

	compiled := mustCompileAST(t, &ast)
	assertContains(t, compiled.SQL,
		"SELECT DATE_TRUNC('day', t.created_at) AS period",
		`SUM(CASE WHEN (s.latest_context #>> @p1) ~ '^-?[0-9]+(\.[0-9]+)?$' THEN (s.latest_context #>> @p1)::numeric END) AS value`,
		"FROM thread_step_states s JOIN threads t ON s.thread_id = t.id",
		"s.step_name = @p2",
		"((s.status = @p3) AND ((s.latest_context #>> @p4) = @p5))",
		"GROUP BY DATE_TRUNC('day', t.created_at)",
		"ORDER BY period ASC",
	)
	assertNotContains(t, compiled.SQL, "issue_refund", "USD", "amount", "currency", "LIMIT")

	if !reflect.DeepEqual(compiled.Params["p1"], []string{"amount"}) {
		t.Fatalf("p1 = %#v, want []string{\"amount\"}", compiled.Params["p1"])
	}
	if compiled.Params["p2"] != "issue_refund" {
		t.Fatalf("p2 = %#v, want \"issue_refund\"", compiled.Params["p2"])
	}
	if compiled.Params["p3"] != "success" {
		t.Fatalf("p3 = %#v, want \"success\"", compiled.Params["p3"])
	}
	if !reflect.DeepEqual(compiled.Params["p4"], []string{"currency"}) {
		t.Fatalf("p4 = %#v, want []string{\"currency\"}", compiled.Params["p4"])
	}
	if compiled.Params["p5"] != "USD" {
		t.Fatalf("p5 = %#v, want \"USD\"", compiled.Params["p5"])
	}
}

func TestCompileQueryAST_AllFourRootsAndColumns(t *testing.T) {
	t.Run("threads root", func(t *testing.T) {
		ast := &QueryAST{
			Version: 1,
			From:    "threads",
			Select: []QuerySelect{
				{Alias: "id", Expr: &QueryExpr{Kind: "col", Name: "id"}},
				{Alias: "contract", Expr: &QueryExpr{Kind: "col", Name: "contract"}},
				{Alias: "ver", Expr: &QueryExpr{Kind: "col", Name: "contractVersion"}},
				{Alias: "status", Expr: &QueryExpr{Kind: "col", Name: "status"}},
				{Alias: "owner", Expr: &QueryExpr{Kind: "col", Name: "owner"}},
				{Alias: "created", Expr: &QueryExpr{Kind: "col", Name: "createdAt"}},
				{Alias: "completed", Expr: &QueryExpr{Kind: "col", Name: "completedAt"}},
				{Alias: "dur", Expr: &QueryExpr{Kind: "col", Name: "durationMs"}},
			},
		}
		compiled := mustCompileAST(t, ast)
		assertContains(t, compiled.SQL,
			"FROM threads t WHERE",
			"t.id AS id",
			"t.contract_name AS contract",
			"t.contract_version AS ver",
			"t.status AS status",
			"t.owner_id AS owner",
			"t.created_at AS created",
			"t.completed_at AS completed",
			"(EXTRACT(EPOCH FROM (t.completed_at - t.created_at)) * 1000) AS dur",
		)
	})

	t.Run("steps root", func(t *testing.T) {
		ast := &QueryAST{
			Version:  1,
			From:     "steps",
			StepName: "charge_card",
			Select: []QuerySelect{
				{Alias: "id", Expr: &QueryExpr{Kind: "col", Name: "id"}},
				{Alias: "tid", Expr: &QueryExpr{Kind: "col", Name: "threadId"}},
				{Alias: "sname", Expr: &QueryExpr{Kind: "col", Name: "stepName"}},
				{Alias: "status", Expr: &QueryExpr{Kind: "col", Name: "status"}},
				{Alias: "retries", Expr: &QueryExpr{Kind: "col", Name: "retries"}},
				{Alias: "actor", Expr: &QueryExpr{Kind: "col", Name: "actor"}},
				{Alias: "svc", Expr: &QueryExpr{Kind: "col", Name: "service"}},
				{Alias: "dur", Expr: &QueryExpr{Kind: "col", Name: "durationMs"}},
				{Alias: "t_contract", Expr: &QueryExpr{Kind: "col", Name: "thread.contract"}},
				{Alias: "t_dur", Expr: &QueryExpr{Kind: "col", Name: "thread.durationMs"}},
			},
			Where: &QueryPredicate{
				Op: "and",
				Children: []*QueryPredicate{
					{Op: "isNotNull", Expr: &QueryExpr{Kind: "col", Name: "startedAt"}},
					{Op: "isNotNull", Expr: &QueryExpr{Kind: "col", Name: "finishedAt"}},
					{Op: "isNotNull", Expr: &QueryExpr{Kind: "col", Name: "firstSeenAt"}},
					{Op: "isNotNull", Expr: &QueryExpr{Kind: "col", Name: "lastUpdatedAt"}},
				},
			},
		}
		compiled := mustCompileAST(t, ast)
		assertContains(t, compiled.SQL,
			"FROM thread_step_states s JOIN threads t ON s.thread_id = t.id",
			"s.step_name = @p1",
			"s.id AS id",
			"s.thread_id AS tid",
			"s.step_name AS sname",
			"s.retry_count AS retries",
			"s.actor AS actor",
			"s.actor_service AS svc",
			"(EXTRACT(EPOCH FROM (s.finished_at - s.started_at)) * 1000) AS dur",
			"t.contract_name AS t_contract",
			"s.started_at IS NOT NULL",
			"s.finished_at IS NOT NULL",
			"s.first_seen_at IS NOT NULL",
			"s.last_updated_at IS NOT NULL",
		)
		if compiled.Params["p1"] != "charge_card" {
			t.Fatalf("p1 = %#v, want charge_card", compiled.Params["p1"])
		}
	})

	t.Run("violations root", func(t *testing.T) {
		ast := &QueryAST{
			Version: 1,
			From:    "violations",
			Select: []QuerySelect{
				{Alias: "id", Expr: &QueryExpr{Kind: "col", Name: "id"}},
				{Alias: "tid", Expr: &QueryExpr{Kind: "col", Name: "threadId"}},
				{Alias: "sid", Expr: &QueryExpr{Kind: "col", Name: "stepId"}},
				{Alias: "sname", Expr: &QueryExpr{Kind: "col", Name: "stepName"}},
				{Alias: "sev", Expr: &QueryExpr{Kind: "col", Name: "severity"}},
				{Alias: "vtype", Expr: &QueryExpr{Kind: "col", Name: "violationType"}},
				{Alias: "rule", Expr: &QueryExpr{Kind: "col", Name: "rule"}},
				{Alias: "rb", Expr: &QueryExpr{Kind: "col", Name: "rulebook"}},
				{Alias: "ts", Expr: &QueryExpr{Kind: "col", Name: "timestamp"}},
				{Alias: "t_owner", Expr: &QueryExpr{Kind: "col", Name: "thread.owner"}},
			},
		}
		compiled := mustCompileAST(t, ast)
		assertContains(t, compiled.SQL,
			"FROM thread_notifications v JOIN threads t ON v.thread_id = t.id",
			"v.notification_type = 'rule.violated'",
			"v.notification_id AS id",
			"v.thread_id AS tid",
			"v.step_id AS sid",
			"v.step_name AS sname",
			"v.severity AS sev",
			"v.violation_type AS vtype",
			"(v.details->>'rule') AS rule",
			"(v.details->>'rulebook') AS rb",
			"v.timestamp AS ts",
			"t.owner_id AS t_owner",
		)
	})

	t.Run("substeps root", func(t *testing.T) {
		ast := &QueryAST{
			Version:     1,
			From:        "substeps",
			StepName:    "checkout",
			SubstepName: "calculate_tax",
			Select: []QuerySelect{
				{Alias: "id", Expr: &QueryExpr{Kind: "col", Name: "id"}},
				{Alias: "tid", Expr: &QueryExpr{Kind: "col", Name: "threadId"}},
				{Alias: "sid", Expr: &QueryExpr{Kind: "col", Name: "stepId"}},
				{Alias: "name", Expr: &QueryExpr{Kind: "col", Name: "name"}},
				{Alias: "status", Expr: &QueryExpr{Kind: "col", Name: "status"}},
				{Alias: "rec", Expr: &QueryExpr{Kind: "col", Name: "recordedAt"}},
				{Alias: "s_actor", Expr: &QueryExpr{Kind: "col", Name: "step.actor"}},
				{Alias: "t_status", Expr: &QueryExpr{Kind: "col", Name: "thread.status"}},
				{Alias: "tax", Expr: &QueryExpr{Kind: "payload", Path: []string{"tax", "amount"}, Cast: "number"}},
				{Alias: "exempt", Expr: &QueryExpr{Kind: "payload", Path: []string{"tax", "exempt"}, Cast: "bool"}},
			},
		}
		compiled := mustCompileAST(t, ast)
		assertContains(t, compiled.SQL,
			"FROM step_substeps ss JOIN thread_step_states s ON ss.step_id = s.id JOIN threads t ON ss.thread_id = t.id",
			"s.step_name = @p3",
			"ss.name = @p4",
			"ss.id AS id",
			"ss.recorded_at AS rec",
			"s.actor AS s_actor",
			"t.status AS t_status",
			`CASE WHEN (ss.payload #>> @p1) ~ '^-?[0-9]+(\.[0-9]+)?$' THEN (ss.payload #>> @p1)::numeric END AS tax`,
			`CASE WHEN LOWER(ss.payload #>> @p2) IN ('true','false') THEN (ss.payload #>> @p2)::boolean END AS exempt`,
		)
		if !reflect.DeepEqual(compiled.Params["p1"], []string{"tax", "amount"}) {
			t.Fatalf("p1 = %#v", compiled.Params["p1"])
		}
		if !reflect.DeepEqual(compiled.Params["p2"], []string{"tax", "exempt"}) {
			t.Fatalf("p2 = %#v", compiled.Params["p2"])
		}
		if compiled.Params["p3"] != "checkout" || compiled.Params["p4"] != "calculate_tax" {
			t.Fatalf("step/substep params = %#v, %#v", compiled.Params["p3"], compiled.Params["p4"])
		}
	})
}

func TestCompileQueryAST_AllPredicatesAndBooleanLogic(t *testing.T) {
	ast := &QueryAST{
		Version: 1,
		From:    "steps",
		Where: &QueryPredicate{
			Op: "and",
			Children: []*QueryPredicate{
				{
					Op: "or",
					Children: []*QueryPredicate{
						{Op: "eq", Expr: &QueryExpr{Kind: "col", Name: "status"}, Value: "success"},
						{Op: "neq", Expr: &QueryExpr{Kind: "col", Name: "status"}, Value: "error"},
					},
				},
				{
					Op: "not",
					Children: []*QueryPredicate{
						{Op: "in", Expr: &QueryExpr{Kind: "col", Name: "service"}, Value: []string{"legacy", "deprecated"}},
					},
				},
				{Op: "gt", Expr: &QueryExpr{Kind: "col", Name: "retries"}, Value: 0},
				{Op: "gte", Expr: &QueryExpr{Kind: "col", Name: "retries"}, Value: 1},
				{Op: "lt", Expr: &QueryExpr{Kind: "col", Name: "durationMs"}, Value: 5000.5},
				{Op: "lte", Expr: &QueryExpr{Kind: "col", Name: "durationMs"}, Value: 10000},
				{Op: "isNull", Expr: &QueryExpr{Kind: "col", Name: "actor"}},
				{Op: "isNotNull", Expr: &QueryExpr{Kind: "col", Name: "finishedAt"}},
				{Op: "contains", Expr: &QueryExpr{Kind: "context", Path: []string{"note"}}, Value: `100%_off\now`},
				{Op: "hasTag", Tag: "vip"},
				{Op: "hasStep", Step: "verify_identity"},
				{Op: "hasStep", Step: "charge_card", Status: "failed"},
				{Op: "hasViolation"},
				{Op: "hasViolation", Severity: "critical"},
			},
		},
		Select: []QuerySelect{
			{Alias: "value", Expr: &QueryExpr{Kind: "agg", Fn: "count"}},
		},
	}

	compiled := mustCompileAST(t, ast)
	assertContains(t, compiled.SQL,
		"((s.status = @p1) OR (s.status <> @p2))",
		"(NOT ((s.actor_service IN (@p3, @p4))))",
		"(s.retry_count > @p5)",
		"(s.retry_count >= @p6)",
		"((EXTRACT(EPOCH FROM (s.finished_at - s.started_at)) * 1000) < @p7)",
		"((EXTRACT(EPOCH FROM (s.finished_at - s.started_at)) * 1000) <= @p8)",
		"(s.actor IS NULL)",
		"(s.finished_at IS NOT NULL)",
		`((s.latest_context #>> @p9) ILIKE @p10 ESCAPE '\')`,
		"EXISTS (SELECT 1 FROM thread_tags _tag WHERE _tag.thread_id = t.id AND _tag.tag = @p11)",
		"EXISTS (SELECT 1 FROM thread_step_states _st WHERE _st.thread_id = t.id AND _st.step_name = @p12)",
		"EXISTS (SELECT 1 FROM thread_step_states _st WHERE _st.thread_id = t.id AND _st.step_name = @p13 AND _st.status = @p14)",
		"EXISTS (SELECT 1 FROM thread_notifications _vn WHERE _vn.thread_id = t.id AND _vn.notification_type = 'rule.violated')",
		"EXISTS (SELECT 1 FROM thread_notifications _vn WHERE _vn.thread_id = t.id AND _vn.notification_type = 'rule.violated' AND _vn.severity = @p15)",
	)

	// Verify LIKE wildcards are escaped in bound parameter.
	if got := compiled.Params["p10"]; got != `%100\%\_off\\now%` {
		t.Fatalf("p10 (contains pattern) = %q, want %q", got, `%100\%\_off\\now%`)
	}
	if compiled.Params["p11"] != "vip" {
		t.Fatalf("p11 = %#v", compiled.Params["p11"])
	}
	if compiled.Params["p15"] != "critical" {
		t.Fatalf("p15 = %#v", compiled.Params["p15"])
	}
}

func TestCompileQueryAST_TopLevelOrCannotEscapeScoping(t *testing.T) {
	ast := &QueryAST{
		Version: 1,
		From:    "threads",
		Where: &QueryPredicate{
			Op: "or",
			Children: []*QueryPredicate{
				{Op: "eq", Expr: &QueryExpr{Kind: "col", Name: "status"}, Value: "completed"},
				{Op: "eq", Expr: &QueryExpr{Kind: "col", Name: "status"}, Value: "failed"},
			},
		},
		Select: []QuerySelect{
			{Alias: "value", Expr: &QueryExpr{Kind: "agg", Fn: "count"}},
		},
	}

	compiled := mustCompileAST(t, ast)
	assertContains(t, compiled.SQL,
		astTimeScopeClause+" AND (((t.status = @p1) OR (t.status = @p2)))",
	)
}

func TestCompileQueryAST_AggregatesArithBucketsHavingOrderLimit(t *testing.T) {
	ast := &QueryAST{
		Version: 1,
		From:    "steps",
		Select: []QuerySelect{
			{Alias: "period", Expr: &QueryExpr{Kind: "bucket", Granularity: "week", Arg: &QueryExpr{Kind: "col", Name: "thread.createdAt"}}},
			{Alias: "cnt", Expr: &QueryExpr{Kind: "agg", Fn: "count"}},
			{Alias: "uniq_threads", Expr: &QueryExpr{Kind: "agg", Fn: "countDistinct", Arg: &QueryExpr{Kind: "col", Name: "threadId"}}},
			{Alias: "fail_rate", Expr: &QueryExpr{Kind: "agg", Fn: "rate", Predicate: &QueryPredicate{Op: "eq", Expr: &QueryExpr{Kind: "col", Name: "status"}, Value: "failed"}}},
			{Alias: "distinct_fail_rate", Expr: &QueryExpr{Kind: "agg", Fn: "rate", Arg: &QueryExpr{Kind: "col", Name: "threadId"}, Predicate: &QueryPredicate{Op: "eq", Expr: &QueryExpr{Kind: "col", Name: "status"}, Value: "failed"}}},
			{Alias: "p95Duration", Expr: &QueryExpr{Kind: "agg", Fn: "percentile", Percentile: 0.95, Arg: &QueryExpr{Kind: "col", Name: "durationMs"}}},
			{Alias: "avg_min_max", Expr: &QueryExpr{
				Kind: "arith",
				Op:   "round",
				Left: &QueryExpr{
					Kind: "arith",
					Op:   "div",
					Left: &QueryExpr{
						Kind:  "arith",
						Op:    "add",
						Left:  &QueryExpr{Kind: "agg", Fn: "avg", Arg: &QueryExpr{Kind: "col", Name: "retries"}},
						Right: &QueryExpr{Kind: "agg", Fn: "max", Arg: &QueryExpr{Kind: "col", Name: "retries"}},
					},
					Right: &QueryExpr{
						Kind:  "arith",
						Op:    "sub",
						Left:  &QueryExpr{Kind: "arith", Op: "mul", Left: &QueryExpr{Kind: "agg", Fn: "min", Arg: &QueryExpr{Kind: "col", Name: "retries"}}, Right: &QueryExpr{Kind: "lit", Value: 2}},
						Right: &QueryExpr{Kind: "lit", Value: 1},
					},
				},
				Precision: intPtr(2),
			}},
		},
		GroupBy: []string{"period", "stepName"},
		Having: &QueryPredicate{
			Op: "and",
			Children: []*QueryPredicate{
				{Op: "gte", Expr: &QueryExpr{Kind: "col", Name: "cnt"}, Value: 5},
				{Op: "gt", Expr: &QueryExpr{Kind: "agg", Fn: "sum", Arg: &QueryExpr{Kind: "col", Name: "retries"}}, Value: 0},
			},
		},
		OrderBy: []QueryOrderBy{
			{Field: "p95Duration", Dir: "desc"},
			{Field: "period"},
			{Field: "stepName", Dir: "ASC"},
		},
		Limit: 25,
	}

	compiled := mustCompileAST(t, ast)
	assertContains(t, compiled.SQL,
		"DATE_TRUNC('week', t.created_at) AS period",
		"COUNT(*) AS cnt",
		"COUNT(DISTINCT s.thread_id) AS uniq_threads",
		"ROUND((COUNT(*) FILTER (WHERE (s.status = @p1))::numeric / NULLIF(COUNT(*), 0)) * 100, 2) AS fail_rate",
		"ROUND((COUNT(DISTINCT s.thread_id) FILTER (WHERE (s.status = @p2))::numeric / NULLIF(COUNT(DISTINCT s.thread_id), 0)) * 100, 2) AS distinct_fail_rate",
		`PERCENTILE_CONT(@p3) WITHIN GROUP (ORDER BY (EXTRACT(EPOCH FROM (s.finished_at - s.started_at)) * 1000)) AS "p95Duration"`,
		"NULLIF(",
		"ROUND((",
		"::numeric, @p6::integer) AS avg_min_max",
		"GROUP BY DATE_TRUNC('week', t.created_at), s.step_name",
		"HAVING ((COUNT(*) >= @p7) AND (SUM(s.retry_count) > @p8))",
		`ORDER BY "p95Duration" DESC, period ASC, s.step_name ASC`,
		"LIMIT 25",
	)
	if compiled.Params["p3"] != 0.95 {
		t.Fatalf("p3 = %#v, want 0.95", compiled.Params["p3"])
	}
	if compiled.Params["p6"] != int32(2) {
		t.Fatalf("p6 = %#v, want int32(2)", compiled.Params["p6"])
	}
}

func TestCompileQueryAST_BucketGranularitiesAndRoundArgFallback(t *testing.T) {
	for _, g := range []string{"hour", "day", "week", "month"} {
		ast := &QueryAST{
			Version: 1,
			From:    "threads",
			Select: []QuerySelect{
				{Alias: "period", Expr: &QueryExpr{Kind: "bucket", Granularity: g, Arg: &QueryExpr{Kind: "col", Name: "createdAt"}}},
				{Alias: "value", Expr: &QueryExpr{Kind: "arith", Op: "round", Arg: &QueryExpr{Kind: "agg", Fn: "avg", Arg: &QueryExpr{Kind: "col", Name: "durationMs"}}}},
			},
			GroupBy: []string{"period"},
		}
		compiled := mustCompileAST(t, ast)
		assertContains(t, compiled.SQL,
			"DATE_TRUNC('"+g+"', t.created_at) AS period",
			"ROUND((AVG((EXTRACT(EPOCH FROM (t.completed_at - t.created_at)) * 1000)))::numeric) AS value",
		)
	}
}

func TestCompileQueryAST_LimitClamping(t *testing.T) {
	cases := []struct {
		name     string
		limit    int
		wantFrag string
		wantNone bool
	}{
		{name: "omitted zero", limit: 0, wantNone: true},
		{name: "negative clamped to 1", limit: -50, wantFrag: "LIMIT 1"},
		{name: "normal", limit: 42, wantFrag: "LIMIT 42"},
		{name: "max", limit: 1000, wantFrag: "LIMIT 1000"},
		{name: "above max clamped to 1000", limit: 999999, wantFrag: "LIMIT 1000"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ast := &QueryAST{
				Version: 1,
				From:    "threads",
				Select:  []QuerySelect{{Alias: "value", Expr: &QueryExpr{Kind: "agg", Fn: "count"}}},
				Limit:   tc.limit,
			}
			compiled := mustCompileAST(t, ast)
			if tc.wantNone {
				assertNotContains(t, compiled.SQL, "LIMIT")
			} else if !strings.HasSuffix(compiled.SQL, " "+tc.wantFrag) {
				t.Fatalf("SQL = %q, want suffix %q", compiled.SQL, " "+tc.wantFrag)
			}
		})
	}
}

func TestCompileQueryAST_SQLInjectionResistance(t *testing.T) {
	t.Run("user literals and paths are always bound as params", func(t *testing.T) {
		payload := "'; DROP TABLE threads; --"
		ast := &QueryAST{
			Version:     1,
			From:        "substeps",
			StepName:    payload,
			SubstepName: payload,
			Where: &QueryPredicate{
				Op: "and",
				Children: []*QueryPredicate{
					{Op: "eq", Expr: &QueryExpr{Kind: "payload", Path: []string{payload, "x' OR '1'='1"}}, Value: payload},
					{Op: "hasTag", Tag: payload},
					{Op: "hasStep", Step: payload, Status: payload},
					{Op: "hasViolation", Severity: payload},
					{Op: "contains", Expr: &QueryExpr{Kind: "col", Name: "name"}, Value: payload},
				},
			},
			Select: []QuerySelect{
				{Alias: "value", Expr: &QueryExpr{Kind: "lit", Value: payload}},
			},
		}
		compiled := mustCompileAST(t, ast)
		assertNotContains(t, compiled.SQL, "DROP TABLE", "OR '1'='1", "--")
		if len(compiled.Params) == 0 {
			t.Fatalf("expected parameters to be bound")
		}
	})

	t.Run("injection in structural fields is rejected", func(t *testing.T) {
		cases := []struct {
			name string
			ast  *QueryAST
		}{
			{
				name: "bad root",
				ast: &QueryAST{
					Version: 1,
					From:    "threads; DROP TABLE threads",
					Select:  []QuerySelect{{Alias: "value", Expr: &QueryExpr{Kind: "agg", Fn: "count"}}},
				},
			},
			{
				name: "bad alias",
				ast: &QueryAST{
					Version: 1,
					From:    "threads",
					Select:  []QuerySelect{{Alias: "val; DROP TABLE threads", Expr: &QueryExpr{Kind: "agg", Fn: "count"}}},
				},
			},
			{
				name: "reserved keyword alias",
				ast: &QueryAST{
					Version: 1,
					From:    "threads",
					Select:  []QuerySelect{{Alias: "select", Expr: &QueryExpr{Kind: "agg", Fn: "count"}}},
				},
			},
			{
				name: "bad col name",
				ast: &QueryAST{
					Version: 1,
					From:    "threads",
					Select:  []QuerySelect{{Alias: "value", Expr: &QueryExpr{Kind: "col", Name: "id; DROP TABLE threads"}}},
				},
			},
			{
				name: "bad granularity",
				ast: &QueryAST{
					Version: 1,
					From:    "threads",
					Select:  []QuerySelect{{Alias: "period", Expr: &QueryExpr{Kind: "bucket", Granularity: "day'); DROP TABLE threads;--", Arg: &QueryExpr{Kind: "col", Name: "createdAt"}}}},
				},
			},
			{
				name: "bad cast",
				ast: &QueryAST{
					Version: 1,
					From:    "steps",
					Select:  []QuerySelect{{Alias: "v", Expr: &QueryExpr{Kind: "context", Path: []string{"a"}, Cast: "text)::text; DROP TABLE threads"}}},
				},
			},
			{
				name: "bad groupBy",
				ast: &QueryAST{
					Version: 1,
					From:    "threads",
					Select:  []QuerySelect{{Alias: "value", Expr: &QueryExpr{Kind: "agg", Fn: "count"}}},
					GroupBy: []string{"1; DROP TABLE threads"},
				},
			},
			{
				name: "bad orderBy field",
				ast: &QueryAST{
					Version: 1,
					From:    "threads",
					Select:  []QuerySelect{{Alias: "value", Expr: &QueryExpr{Kind: "agg", Fn: "count"}}},
					OrderBy: []QueryOrderBy{{Field: "1; DROP TABLE threads", Dir: "asc"}},
				},
			},
			{
				name: "bad orderBy dir",
				ast: &QueryAST{
					Version: 1,
					From:    "threads",
					Select:  []QuerySelect{{Alias: "value", Expr: &QueryExpr{Kind: "agg", Fn: "count"}}},
					OrderBy: []QueryOrderBy{{Field: "value", Dir: "asc; DROP TABLE threads"}},
				},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if _, err := CompileQueryAST(tc.ast); err == nil {
					t.Fatalf("expected error for %s, got nil", tc.name)
				}
			})
		}
	})
}

func TestCompileQueryAST_ComplexityLimits(t *testing.T) {
	t.Run("max select fields 10", func(t *testing.T) {
		okSelect := make([]QuerySelect, MaxASTSelectFields)
		for i := range okSelect {
			okSelect[i] = QuerySelect{Alias: "f_" + string(rune('a'+i)), Expr: &QueryExpr{Kind: "col", Name: "id"}}
		}
		mustCompileAST(t, &QueryAST{Version: 1, From: "threads", Select: okSelect})

		tooMany := append(okSelect, QuerySelect{Alias: "f_extra", Expr: &QueryExpr{Kind: "col", Name: "id"}})
		if _, err := CompileQueryAST(&QueryAST{Version: 1, From: "threads", Select: tooMany}); err == nil {
			t.Fatalf("expected error when select exceeds %d fields", MaxASTSelectFields)
		}
	})

	t.Run("max predicates 32", func(t *testing.T) {
		buildPreds := func(total int) *QueryPredicate {
			// 1 parent "and" + (total - 1) leaves = total predicates.
			children := make([]*QueryPredicate, total-1)
			for i := range children {
				children[i] = &QueryPredicate{Op: "eq", Expr: &QueryExpr{Kind: "col", Name: "status"}, Value: "ok"}
			}
			return &QueryPredicate{Op: "and", Children: children}
		}

		mustCompileAST(t, &QueryAST{
			Version: 1,
			From:    "threads",
			Where:   buildPreds(MaxASTPredicates),
			Select:  []QuerySelect{{Alias: "value", Expr: &QueryExpr{Kind: "agg", Fn: "count"}}},
		})

		if _, err := CompileQueryAST(&QueryAST{
			Version: 1,
			From:    "threads",
			Where:   buildPreds(MaxASTPredicates + 1),
			Select:  []QuerySelect{{Alias: "value", Expr: &QueryExpr{Kind: "agg", Fn: "count"}}},
		}); err == nil {
			t.Fatalf("expected error when predicate count exceeds %d", MaxASTPredicates)
		}
	})

	t.Run("max AST depth 8", func(t *testing.T) {
		// Depth 1: "not" -> ... -> Depth 7: "eq" -> Depth 8: col expr (passes)
		buildNestedNot := func(notLayers int) *QueryPredicate {
			leaf := &QueryPredicate{Op: "eq", Expr: &QueryExpr{Kind: "col", Name: "status"}, Value: "ok"}
			cur := leaf
			for i := 0; i < notLayers; i++ {
				cur = &QueryPredicate{Op: "not", Children: []*QueryPredicate{cur}}
			}
			return cur
		}

		// 6 not layers: not(1)->not(2)->not(3)->not(4)->not(5)->not(6)->eq(7)->col(8): valid!
		mustCompileAST(t, &QueryAST{
			Version: 1,
			From:    "threads",
			Where:   buildNestedNot(6),
			Select:  []QuerySelect{{Alias: "value", Expr: &QueryExpr{Kind: "agg", Fn: "count"}}},
		})

		// 7 not layers: col reaches depth 9 -> rejected!
		if _, err := CompileQueryAST(&QueryAST{
			Version: 1,
			From:    "threads",
			Where:   buildNestedNot(7),
			Select:  []QuerySelect{{Alias: "value", Expr: &QueryExpr{Kind: "agg", Fn: "count"}}},
		}); err == nil {
			t.Fatalf("expected error when AST depth exceeds %d", MaxASTDepth)
		}
	})

	t.Run("max JSONB path depth 6", func(t *testing.T) {
		mustCompileAST(t, &QueryAST{
			Version: 1,
			From:    "steps",
			Select:  []QuerySelect{{Alias: "v", Expr: &QueryExpr{Kind: "context", Path: []string{"a", "b", "c", "d", "e", "f"}}}},
		})

		if _, err := CompileQueryAST(&QueryAST{
			Version: 1,
			From:    "steps",
			Select:  []QuerySelect{{Alias: "v", Expr: &QueryExpr{Kind: "context", Path: []string{"a", "b", "c", "d", "e", "f", "g"}}}},
		}); err == nil {
			t.Fatalf("expected error when JSONB path depth exceeds %d", MaxASTJSONPathDepth)
		}
	})
}

func TestCompileQueryAST_PrivateKeysRejection(t *testing.T) {
	opts := CompileOptions{PrivateKeys: []string{"ssn", "billing.card"}}

	// Allowed non-private context path
	mustCompileAST(t, &QueryAST{
		Version: 1,
		From:    "steps",
		Select:  []QuerySelect{{Alias: "currency", Expr: &QueryExpr{Kind: "context", Path: []string{"billing", "currency"}}}},
	}, opts)

	rejectCases := []struct {
		name string
		ast  *QueryAST
	}{
		{
			name: "top-level private key in context",
			ast: &QueryAST{
				Version: 1,
				From:    "steps",
				Select:  []QuerySelect{{Alias: "v", Expr: &QueryExpr{Kind: "context", Path: []string{"ssn"}}}},
			},
		},
		{
			name: "nested segment matching private key (case-insensitive)",
			ast: &QueryAST{
				Version: 1,
				From:    "steps",
				Where:   &QueryPredicate{Op: "isNotNull", Expr: &QueryExpr{Kind: "context", Path: []string{"customer", "SSN"}}},
				Select:  []QuerySelect{{Alias: "value", Expr: &QueryExpr{Kind: "agg", Fn: "count"}}},
			},
		},
		{
			name: "dot-prefix private key in payload",
			ast: &QueryAST{
				Version: 1,
				From:    "substeps",
				Select:  []QuerySelect{{Alias: "v", Expr: &QueryExpr{Kind: "payload", Path: []string{"billing", "card", "last4"}}}},
			},
		},
	}

	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateQueryAST(tc.ast, opts); err == nil {
				t.Fatalf("expected private key error for %s, got nil", tc.name)
			}
			if _, err := CompileQueryAST(tc.ast, opts); err == nil {
				t.Fatalf("expected private key error for %s, got nil", tc.name)
			}
		})
	}
}

func TestCompileQueryAST_ValidationRejectsInvalidInputs(t *testing.T) {
	cases := []struct {
		name string
		ast  *QueryAST
	}{
		{name: "nil AST", ast: nil},
		{name: "bad version", ast: &QueryAST{Version: 2, From: "threads", Select: []QuerySelect{{Alias: "v", Expr: &QueryExpr{Kind: "agg", Fn: "count"}}}}},
		{name: "empty select", ast: &QueryAST{Version: 1, From: "threads"}},
		{name: "duplicate select alias", ast: &QueryAST{Version: 1, From: "threads", Select: []QuerySelect{
			{Alias: "v", Expr: &QueryExpr{Kind: "col", Name: "id"}},
			{Alias: "v", Expr: &QueryExpr{Kind: "col", Name: "status"}},
		}}},
		{name: "nil select expr", ast: &QueryAST{Version: 1, From: "threads", Select: []QuerySelect{{Alias: "v"}}}},
		{name: "stepName on threads", ast: &QueryAST{Version: 1, From: "threads", StepName: "pay", Select: []QuerySelect{{Alias: "v", Expr: &QueryExpr{Kind: "agg", Fn: "count"}}}}},
		{name: "stepName on violations", ast: &QueryAST{Version: 1, From: "violations", StepName: "pay", Select: []QuerySelect{{Alias: "v", Expr: &QueryExpr{Kind: "agg", Fn: "count"}}}}},
		{name: "substepName on steps", ast: &QueryAST{Version: 1, From: "steps", SubstepName: "tax", Select: []QuerySelect{{Alias: "v", Expr: &QueryExpr{Kind: "agg", Fn: "count"}}}}},
		{name: "context on threads", ast: &QueryAST{Version: 1, From: "threads", Select: []QuerySelect{{Alias: "v", Expr: &QueryExpr{Kind: "context", Path: []string{"a"}}}}}},
		{name: "context on violations", ast: &QueryAST{Version: 1, From: "violations", Select: []QuerySelect{{Alias: "v", Expr: &QueryExpr{Kind: "context", Path: []string{"a"}}}}}},
		{name: "payload on steps", ast: &QueryAST{Version: 1, From: "steps", Select: []QuerySelect{{Alias: "v", Expr: &QueryExpr{Kind: "payload", Path: []string{"a"}}}}}},
		{name: "empty JSONB path", ast: &QueryAST{Version: 1, From: "steps", Select: []QuerySelect{{Alias: "v", Expr: &QueryExpr{Kind: "context", Path: []string{}}}}}},
		{name: "empty JSONB path segment", ast: &QueryAST{Version: 1, From: "steps", Select: []QuerySelect{{Alias: "v", Expr: &QueryExpr{Kind: "context", Path: []string{"a", ""}}}}}},
		{name: "step col on threads", ast: &QueryAST{Version: 1, From: "threads", Select: []QuerySelect{{Alias: "v", Expr: &QueryExpr{Kind: "col", Name: "retries"}}}}},
		{name: "unknown predicate op", ast: &QueryAST{Version: 1, From: "threads", Where: &QueryPredicate{Op: "regex", Expr: &QueryExpr{Kind: "col", Name: "status"}, Value: ".*"}, Select: []QuerySelect{{Alias: "v", Expr: &QueryExpr{Kind: "agg", Fn: "count"}}}}},
		{name: "empty and children", ast: &QueryAST{Version: 1, From: "threads", Where: &QueryPredicate{Op: "and"}, Select: []QuerySelect{{Alias: "v", Expr: &QueryExpr{Kind: "agg", Fn: "count"}}}}},
		{name: "not with two children", ast: &QueryAST{Version: 1, From: "threads", Where: &QueryPredicate{Op: "not", Children: []*QueryPredicate{{Op: "hasViolation"}, {Op: "hasViolation"}}}, Select: []QuerySelect{{Alias: "v", Expr: &QueryExpr{Kind: "agg", Fn: "count"}}}}},
		{name: "in with empty slice", ast: &QueryAST{Version: 1, From: "threads", Where: &QueryPredicate{Op: "in", Expr: &QueryExpr{Kind: "col", Name: "status"}, Value: []string{}}, Select: []QuerySelect{{Alias: "v", Expr: &QueryExpr{Kind: "agg", Fn: "count"}}}}},
		{name: "contains with non-string", ast: &QueryAST{Version: 1, From: "threads", Where: &QueryPredicate{Op: "contains", Expr: &QueryExpr{Kind: "col", Name: "status"}, Value: 123}, Select: []QuerySelect{{Alias: "v", Expr: &QueryExpr{Kind: "agg", Fn: "count"}}}}},
		{name: "hasTag empty tag", ast: &QueryAST{Version: 1, From: "threads", Where: &QueryPredicate{Op: "hasTag"}, Select: []QuerySelect{{Alias: "v", Expr: &QueryExpr{Kind: "agg", Fn: "count"}}}}},
		{name: "hasStep empty step", ast: &QueryAST{Version: 1, From: "threads", Where: &QueryPredicate{Op: "hasStep"}, Select: []QuerySelect{{Alias: "v", Expr: &QueryExpr{Kind: "agg", Fn: "count"}}}}},
		{name: "agg in where", ast: &QueryAST{Version: 1, From: "threads", Where: &QueryPredicate{Op: "gt", Expr: &QueryExpr{Kind: "agg", Fn: "count"}, Value: 1}, Select: []QuerySelect{{Alias: "v", Expr: &QueryExpr{Kind: "agg", Fn: "count"}}}}},
		{name: "nested agg", ast: &QueryAST{Version: 1, From: "steps", Select: []QuerySelect{{Alias: "v", Expr: &QueryExpr{Kind: "agg", Fn: "sum", Arg: &QueryExpr{Kind: "agg", Fn: "avg", Arg: &QueryExpr{Kind: "col", Name: "retries"}}}}}}},
		{name: "rate missing predicate", ast: &QueryAST{Version: 1, From: "threads", Select: []QuerySelect{{Alias: "v", Expr: &QueryExpr{Kind: "agg", Fn: "rate"}}}}},
		{name: "percentile 0", ast: &QueryAST{Version: 1, From: "threads", Select: []QuerySelect{{Alias: "v", Expr: &QueryExpr{Kind: "agg", Fn: "percentile", Percentile: 0, Arg: &QueryExpr{Kind: "col", Name: "durationMs"}}}}}},
		{name: "percentile 1", ast: &QueryAST{Version: 1, From: "threads", Select: []QuerySelect{{Alias: "v", Expr: &QueryExpr{Kind: "agg", Fn: "percentile", Percentile: 1, Arg: &QueryExpr{Kind: "col", Name: "durationMs"}}}}}},
		{name: "percentile NaN", ast: &QueryAST{Version: 1, From: "threads", Select: []QuerySelect{{Alias: "v", Expr: &QueryExpr{Kind: "agg", Fn: "percentile", Percentile: math.NaN(), Arg: &QueryExpr{Kind: "col", Name: "durationMs"}}}}}},
		{name: "sum missing arg", ast: &QueryAST{Version: 1, From: "steps", Select: []QuerySelect{{Alias: "v", Expr: &QueryExpr{Kind: "agg", Fn: "sum"}}}}},
		{name: "unknown agg fn", ast: &QueryAST{Version: 1, From: "steps", Select: []QuerySelect{{Alias: "v", Expr: &QueryExpr{Kind: "agg", Fn: "stddev", Arg: &QueryExpr{Kind: "col", Name: "retries"}}}}}},
		{name: "unknown arith op", ast: &QueryAST{Version: 1, From: "steps", Select: []QuerySelect{{Alias: "v", Expr: &QueryExpr{Kind: "arith", Op: "pow", Left: &QueryExpr{Kind: "lit", Value: 2}, Right: &QueryExpr{Kind: "lit", Value: 3}}}}}},
		{name: "round negative precision", ast: &QueryAST{Version: 1, From: "steps", Select: []QuerySelect{{Alias: "v", Expr: &QueryExpr{Kind: "arith", Op: "round", Left: &QueryExpr{Kind: "col", Name: "retries"}, Precision: intPtr(-1)}}}}},
		{name: "groupBy aggregate alias", ast: &QueryAST{Version: 1, From: "threads", Select: []QuerySelect{{Alias: "v", Expr: &QueryExpr{Kind: "agg", Fn: "count"}}}, GroupBy: []string{"v"}}},
		{name: "lit NaN", ast: &QueryAST{Version: 1, From: "threads", Select: []QuerySelect{{Alias: "v", Expr: &QueryExpr{Kind: "lit", Value: math.NaN()}}}}},
		{name: "lit non-scalar map", ast: &QueryAST{Version: 1, From: "threads", Select: []QuerySelect{{Alias: "v", Expr: &QueryExpr{Kind: "lit", Value: map[string]any{"a": 1}}}}}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateQueryAST(tc.ast); err == nil {
				t.Fatalf("ValidateQueryAST(%s) expected error, got nil", tc.name)
			}
			if _, err := CompileQueryAST(tc.ast); err == nil {
				t.Fatalf("CompileQueryAST(%s) expected error, got nil", tc.name)
			}
		})
	}
}

func TestEntityTypeMetric_AdditiveFields(t *testing.T) {
	m := domain.EntityTypeMetric{
		ID:         "m-1",
		TemplateID: "tpl-1",
		Key:        "daily_refund_volume",
		Name:       "Daily refund volume (USD)",
		Unit:       "USD",
		QueryAST:   json.RawMessage(`{"version":1,"from":"threads","select":[{"alias":"value","expr":{"kind":"agg","fn":"count"}}]}`),
	}
	var ast QueryAST
	if err := json.Unmarshal(m.QueryAST, &ast); err != nil {
		t.Fatalf("unmarshal EntityTypeMetric.QueryAST failed: %v", err)
	}
	if m.Key != "daily_refund_volume" || m.Unit != "USD" {
		t.Fatalf("unexpected key/unit: %q / %q", m.Key, m.Unit)
	}
	mustCompileAST(t, &ast)
}

func assertContains(t *testing.T, value string, fragments ...string) {
	t.Helper()
	for _, fragment := range fragments {
		if !strings.Contains(value, fragment) {
			t.Errorf("SQL did not contain %q:\n%s", fragment, value)
		}
	}
}

func assertNotContains(t *testing.T, value string, fragments ...string) {
	t.Helper()
	for _, fragment := range fragments {
		if strings.Contains(value, fragment) {
			t.Errorf("SQL unexpectedly contained %q:\n%s", fragment, value)
		}
	}
}
