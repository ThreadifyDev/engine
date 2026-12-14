package metricbuilder

import (
	"testing"
)

func TestCompileDecisionQueryAST_DistinctRefundThreadsRollingAndAllTime(t *testing.T) {
	ast := &QueryAST{
		Version:  1,
		From:     "steps",
		StepName: "issue_refund",
		Where: &QueryPredicate{
			Op:    "eq",
			Expr:  &QueryExpr{Kind: "col", Name: "status"},
			Value: "success",
		},
		Select: []QuerySelect{
			{
				Alias: "count",
				Expr: &QueryExpr{
					Kind: "agg",
					Fn:   "countDistinct",
					Arg:  &QueryExpr{Kind: "col", Name: "threadId"},
				},
			},
		},
	}

	t.Run("live rolling omits threads join and filters by last_updated_at", func(t *testing.T) {
		compiled, err := CompileDecisionQueryAST(ast, DecisionCompileOptions{
			TimeMode:   DecisionTimeRolling,
			SourceMode: DecisionSourceLive,
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		assertContains(t, compiled.SQL,
			"SELECT COUNT(DISTINCT s.thread_id) AS count FROM thread_live_step_states s WHERE",
			"tr.thread_id = s.thread_id AND tr.ref_value = @ref_value AND tr.ref_key = ANY(@ref_keys)",
			"_tt.thread_id = s.thread_id AND _tt.team_id = ANY(@team_ids)",
			"s.last_updated_at >= @start_time AND s.last_updated_at <= @end_time",
			"s.step_name = @p1",
			"(s.status = @p2)",
		)
		assertNotContains(t, compiled.SQL, "JOIN threads", "thread_step_states", "t.created_at")
		if compiled.Params["p1"] != "issue_refund" || compiled.Params["p2"] != "success" {
			t.Fatalf("unexpected params: %#v", compiled.Params)
		}
	})

	t.Run("live allTime uses upper bound only", func(t *testing.T) {
		compiled, err := CompileDecisionQueryAST(ast, DecisionCompileOptions{
			TimeMode:   DecisionTimeAllTime,
			SourceMode: DecisionSourceLive,
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		assertContains(t, compiled.SQL, "s.last_updated_at <= @end_time")
		assertNotContains(t, compiled.SQL, "@start_time", "t.created_at")
	})

	t.Run("archived parity mode reads thread_step_states with last_updated_at", func(t *testing.T) {
		compiled, err := CompileDecisionQueryAST(ast, DecisionCompileOptions{
			TimeMode:   DecisionTimeRolling,
			SourceMode: DecisionSourceArchived,
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		assertContains(t, compiled.SQL,
			"FROM thread_step_states s WHERE",
			"s.last_updated_at >= @start_time AND s.last_updated_at <= @end_time",
		)
	})
}

func TestCompileDecisionQueryAST_JoinsThreadsOnlyWhenNeeded(t *testing.T) {
	ast := &QueryAST{
		Version:  1,
		From:     "steps",
		StepName: "issue_refund",
		Where: &QueryPredicate{
			Op: "and",
			Children: []*QueryPredicate{
				{Op: "eq", Expr: &QueryExpr{Kind: "col", Name: "status"}, Value: "success"},
				{Op: "eq", Expr: &QueryExpr{Kind: "col", Name: "thread.rulebook"}, Value: "refunds"},
			},
		},
		Select: []QuerySelect{
			{Alias: "value", Expr: &QueryExpr{Kind: "agg", Fn: "count"}},
		},
	}

	compiled, err := CompileDecisionQueryAST(ast, DecisionCompileOptions{
		TimeMode:   DecisionTimeRolling,
		SourceMode: DecisionSourceLive,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	assertContains(t, compiled.SQL,
		"FROM thread_live_step_states s JOIN threads t ON s.thread_id = t.id",
		"t.rulebook_name = @p3",
	)
}

func TestCompileDecisionQueryAST_RejectsUnsupportedShapes(t *testing.T) {
	cases := []struct {
		name string
		ast  *QueryAST
		opts DecisionCompileOptions
	}{
		{
			name: "non-steps root",
			ast: &QueryAST{
				Version: 1,
				From:    "threads",
				Select:  []QuerySelect{{Alias: "c", Expr: &QueryExpr{Kind: "agg", Fn: "count"}}},
			},
		},
		{
			name: "grouped metric",
			ast: &QueryAST{
				Version: 1,
				From:    "steps",
				Select:  []QuerySelect{{Alias: "c", Expr: &QueryExpr{Kind: "agg", Fn: "count"}}},
				GroupBy: []string{"status"},
			},
		},
		{
			name: "multiple select fields",
			ast: &QueryAST{
				Version: 1,
				From:    "steps",
				Select: []QuerySelect{
					{Alias: "a", Expr: &QueryExpr{Kind: "agg", Fn: "count"}},
					{Alias: "b", Expr: &QueryExpr{Kind: "agg", Fn: "countDistinct", Arg: &QueryExpr{Kind: "col", Name: "threadId"}}},
				},
			},
		},
		{
			name: "non-count aggregate",
			ast: &QueryAST{
				Version: 1,
				From:    "steps",
				Select:  []QuerySelect{{Alias: "s", Expr: &QueryExpr{Kind: "agg", Fn: "sum", Arg: &QueryExpr{Kind: "col", Name: "retries"}}}},
			},
		},
		{
			name: "jsonb context read",
			ast: &QueryAST{
				Version: 1,
				From:    "steps",
				Where:   &QueryPredicate{Op: "eq", Expr: &QueryExpr{Kind: "context", Path: []string{"currency"}}, Value: "USD"},
				Select:  []QuerySelect{{Alias: "c", Expr: &QueryExpr{Kind: "agg", Fn: "count"}}},
			},
		},
		{
			name: "private key jsonb read reports private error",
			ast: &QueryAST{
				Version: 1,
				From:    "steps",
				Where:   &QueryPredicate{Op: "eq", Expr: &QueryExpr{Kind: "context", Path: []string{"ssn"}}, Value: "123"},
				Select:  []QuerySelect{{Alias: "c", Expr: &QueryExpr{Kind: "agg", Fn: "count"}}},
			},
			opts: DecisionCompileOptions{PrivateKeys: []string{"ssn"}},
		},
		{
			name: "column missing from live step state",
			ast: &QueryAST{
				Version: 1,
				From:    "steps",
				Where:   &QueryPredicate{Op: "eq", Expr: &QueryExpr{Kind: "col", Name: "service"}, Value: "billing"},
				Select:  []QuerySelect{{Alias: "c", Expr: &QueryExpr{Kind: "agg", Fn: "count"}}},
			},
		},
		{
			name: "hasViolation not in live state",
			ast: &QueryAST{
				Version: 1,
				From:    "steps",
				Where:   &QueryPredicate{Op: "hasViolation", Severity: "critical"},
				Select:  []QuerySelect{{Alias: "c", Expr: &QueryExpr{Kind: "agg", Fn: "count"}}},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := CompileDecisionQueryAST(tc.ast, tc.opts); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
}

func TestValidateSQLTeamScope_IncludesLiveStepStates(t *testing.T) {
	err := ValidateSQLTeamScope("SELECT COUNT(*) FROM thread_live_step_states s WHERE s.status = 'success'")
	if err != ErrMissingTeamScope {
		t.Fatalf("expected ErrMissingTeamScope, got %v", err)
	}
}

func TestDecisionHasStepExcludesPendingValidations(t *testing.T) {
	ast := &QueryAST{Version: 1, From: "steps", Where: &QueryPredicate{Op: "hasStep", Step: "review", Status: "success"}, Select: []QuerySelect{{Alias: "n", Expr: &QueryExpr{Kind: "agg", Fn: "count"}}}}
	live, err := CompileDecisionQueryAST(ast, DecisionCompileOptions{})
	if err != nil {
		t.Fatal(err)
	}
	assertContains(t, live.SQL, "NOT s.validation_pending", "NOT _st.validation_pending", "thread_live_step_states _st")
	archived, err := CompileDecisionQueryAST(ast, DecisionCompileOptions{SourceMode: DecisionSourceArchived})
	if err != nil {
		t.Fatal(err)
	}
	assertNotContains(t, archived.SQL, "validation_pending", "thread_live_step_states")
}
