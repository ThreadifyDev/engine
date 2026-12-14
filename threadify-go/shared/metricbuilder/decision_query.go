package metricbuilder

import (
	"fmt"
	"strings"
)

// DecisionTimeMode controls how a live profile decision query filters step history.
type DecisionTimeMode string

const (
	DecisionTimeRolling DecisionTimeMode = "rolling"  // s.last_updated_at within [@start_time, @end_time]
	DecisionTimeAllTime DecisionTimeMode = "all_time" // retained history up to @end_time (asOf)
)

// DecisionSourceMode selects which step-state table backs a decision query.
type DecisionSourceMode string

const (
	DecisionSourceLive     DecisionSourceMode = "live"     // thread_live_step_states
	DecisionSourceArchived DecisionSourceMode = "archived" // thread_step_states (archival parity)
)

// DecisionCompileOptions configures live decision query validation and compilation.
type DecisionCompileOptions struct {
	TimeMode    DecisionTimeMode
	SourceMode  DecisionSourceMode
	PrivateKeys []string
}

var liveStepCols = map[string]string{
	"id":            "s.latest_step_id",
	"threadId":      "s.thread_id",
	"stepName":      "s.step_name",
	"status":        "s.status",
	"retries":       "s.retry_count",
	"actor":         "s.actor",
	"firstSeenAt":   "s.first_seen_at",
	"lastUpdatedAt": "s.last_updated_at",
}

// ValidateDecisionQueryAST validates that ast is supported for synchronous profile decisions.
func ValidateDecisionQueryAST(ast *QueryAST, opts DecisionCompileOptions) error {
	_, err := CompileDecisionQueryAST(ast, opts)
	return err
}

// CompileDecisionQueryAST compiles a scalar step-count / distinct-thread-count QueryAST
// against live (or archived) step state using explicit s.last_updated_at time semantics.
func CompileDecisionQueryAST(ast *QueryAST, opts DecisionCompileOptions) (*CompiledQuery, error) {
	if err := opts.normalize(); err != nil {
		return nil, err
	}
	if err := validateDecisionASTShape(ast); err != nil {
		return nil, err
	}

	c, fromClause := newDecisionCompiler(ast, opts)
	selectParts, err := c.compileSelectList()
	if err != nil {
		return nil, err
	}

	whereParts, err := c.decisionFilters(opts)
	if err != nil {
		return nil, err
	}
	sqlOut := fmt.Sprintf("SELECT %s FROM %s WHERE %s", strings.Join(selectParts, ", "), fromClause, strings.Join(whereParts, " AND "))
	if err := ValidateSQLTeamScope(sqlOut); err != nil {
		return nil, fmt.Errorf("internal decision compiler invariant violated: %w", err)
	}
	return &CompiledQuery{SQL: sqlOut, Params: c.params}, nil
}

func (opts *DecisionCompileOptions) normalize() error {
	if opts.TimeMode == "" {
		opts.TimeMode = DecisionTimeRolling
	}
	if opts.TimeMode != DecisionTimeRolling && opts.TimeMode != DecisionTimeAllTime {
		return fmt.Errorf("unsupported decision time mode %q", opts.TimeMode)
	}
	if opts.SourceMode == "" {
		opts.SourceMode = DecisionSourceLive
	}
	if opts.SourceMode != DecisionSourceLive && opts.SourceMode != DecisionSourceArchived {
		return fmt.Errorf("unsupported decision source mode %q", opts.SourceMode)
	}
	return nil
}

func newDecisionCompiler(ast *QueryAST, opts DecisionCompileOptions) (*astCompiler, string) {
	stepTable := "thread_live_step_states"
	allowed := make(map[string]string, len(liveStepCols)+len(threadCols))
	for k, v := range liveStepCols {
		allowed[k] = v
	}
	if opts.SourceMode == DecisionSourceArchived {
		stepTable = "thread_step_states"
		allowed["id"] = "s.id"
	}
	for k, v := range threadCols {
		allowed["thread."+k] = v
	}

	usesThread := decisionASTUsesThreadTable(ast)
	threadRef := "s.thread_id"
	fromClause := stepTable + " s"
	if usesThread {
		threadRef = "t.id"
		fromClause = stepTable + " s JOIN threads t ON s.thread_id = t.id"
	}

	c := &astCompiler{
		ast:          ast,
		allowedCols:  allowed,
		privateKeys:  collectPrivateKeys([]CompileOptions{{PrivateKeys: opts.PrivateKeys}}),
		params:       make(map[string]any),
		selectByName: make(map[string]compiledSelectItem, 1),
		decisionMode: true,
		stepTable:    stepTable,
		threadIDRef:  threadRef,
	}
	return c, fromClause
}

func (c *astCompiler) decisionFilters(opts DecisionCompileOptions) ([]string, error) {
	timeClause := "s.last_updated_at >= @start_time AND s.last_updated_at <= @end_time"
	if opts.TimeMode == DecisionTimeAllTime {
		timeClause = "s.last_updated_at <= @end_time"
	}
	whereParts := []string{
		fmt.Sprintf("EXISTS (SELECT 1 FROM thread_refs tr WHERE tr.thread_id = %s AND tr.ref_value = @ref_value AND tr.ref_key = ANY(@ref_keys))", c.threadIDRef),
		fmt.Sprintf("EXISTS (SELECT 1 FROM thread_teams _tt WHERE _tt.thread_id = %s AND _tt.team_id = ANY(@team_ids))", c.threadIDRef),
		timeClause,
	}
	if opts.SourceMode == DecisionSourceLive {
		whereParts = append(whereParts, "NOT s.validation_pending")
	}
	if c.ast.StepName != "" {
		whereParts = append(whereParts, fmt.Sprintf("s.step_name = %s", c.bindParam(c.ast.StepName)))
	}
	if c.ast.Where != nil {
		whereSQL, err := c.compilePredicate(c.ast.Where, 1, exprCtx{allowAgg: false})
		if err != nil {
			return nil, fmt.Errorf("where: %w", err)
		}
		whereParts = append(whereParts, fmt.Sprintf("(%s)", whereSQL))
	}
	return whereParts, nil
}

func validateDecisionASTShape(ast *QueryAST) error {
	if ast == nil {
		return fmt.Errorf("query AST is nil")
	}
	if ast.Version != QueryASTVersion {
		return fmt.Errorf("unsupported query AST version: %d (expected %d)", ast.Version, QueryASTVersion)
	}
	if ast.From != "steps" || ast.SubstepName != "" {
		return fmt.Errorf("decision metrics only support query.steps(...) (got %q)", ast.From)
	}
	if len(ast.GroupBy) > 0 || ast.Having != nil || len(ast.OrderBy) > 0 || ast.Limit != 0 {
		return fmt.Errorf("decision metrics must return a scalar value and cannot use groupBy, having, orderBy, or limit")
	}
	return validateDecisionSelect(ast)
}

func validateDecisionSelect(ast *QueryAST) error {
	if len(ast.Select) != 1 || ast.Select[0].Expr == nil {
		return fmt.Errorf("decision metrics must select exactly 1 scalar field")
	}
	if e := ast.Select[0].Expr; e.Kind != "agg" || (e.Fn != "count" && e.Fn != "countDistinct") {
		return fmt.Errorf("decision metrics currently support only count and countDistinct aggregates (got kind=%q fn=%q)", e.Kind, e.Fn)
	}
	return nil
}

func decisionASTUsesThreadTable(ast *QueryAST) bool {
	for _, item := range ast.Select {
		if exprUsesThreadTable(item.Expr) {
			return true
		}
	}
	return predicateUsesThreadTable(ast.Where)
}

func exprUsesThreadTable(e *QueryExpr) bool {
	if e == nil {
		return false
	}
	return (e.Kind == "col" && strings.HasPrefix(e.Name, "thread.")) ||
		exprUsesThreadTable(e.Arg) || exprUsesThreadTable(e.Left) || exprUsesThreadTable(e.Right) ||
		predicateUsesThreadTable(e.Predicate)
}

func predicateUsesThreadTable(p *QueryPredicate) bool {
	if p == nil {
		return false
	}
	if exprUsesThreadTable(p.Expr) {
		return true
	}
	for _, child := range p.Children {
		if predicateUsesThreadTable(child) {
			return true
		}
	}
	return false
}
