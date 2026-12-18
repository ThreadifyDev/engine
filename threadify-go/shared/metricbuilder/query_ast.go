package metricbuilder

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"strings"
)

const (
	// QueryASTVersion is the only supported QueryAST schema version.
	QueryASTVersion = 1

	// Complexity bounds enforced by ValidateQueryAST and CompileQueryAST.
	MaxASTDepth         = 8
	MaxASTPredicates    = 32
	MaxASTSelectFields  = 10
	MaxASTJSONPathDepth = 6
	MaxASTInListSize    = 100
	MaxASTGroupByFields = 10
	MaxASTOrderByFields = 10
	MaxASTPathSegLen    = 128
	MaxASTRoundPrec     = 10
	MinASTLimit         = 1
	MaxASTLimit         = 1000
)

const (
	astRefScopeClause  = "EXISTS (SELECT 1 FROM thread_refs tr WHERE tr.thread_id = t.id AND tr.ref_value = @ref_value AND tr.ref_key = ANY(@ref_keys))"
	astTeamScopeClause = "EXISTS (SELECT 1 FROM thread_teams _tt WHERE _tt.thread_id = t.id AND _tt.team_id = ANY(@team_ids))"
	astTimeScopeClause = "t.created_at >= @start_time AND t.created_at <= @end_time"
)

// QueryAST is the canonical JSON-serializable query specification emitted by
// @threadify/profiles and compiled into parameterized PostgreSQL SQL.
type QueryAST struct {
	Version     int             `json:"version"`
	From        string          `json:"from"`
	StepName    string          `json:"stepName,omitempty"`
	SubstepName string          `json:"substepName,omitempty"`
	Where       *QueryPredicate `json:"where,omitempty"`
	Select      []QuerySelect   `json:"select"`
	GroupBy     []string        `json:"groupBy,omitempty"`
	Having      *QueryPredicate `json:"having,omitempty"`
	OrderBy     []QueryOrderBy  `json:"orderBy,omitempty"`
	Limit       int             `json:"limit,omitempty"`
}

// QueryPredicate represents a boolean condition in WHERE, HAVING, or agg.predicate.
type QueryPredicate struct {
	Op       string            `json:"op"`
	Children []*QueryPredicate `json:"children,omitempty"`
	Expr     *QueryExpr        `json:"expr,omitempty"`
	Value    any               `json:"value,omitempty"`
	Tag      string            `json:"tag,omitempty"`
	Step     string            `json:"step,omitempty"`
	Status   string            `json:"status,omitempty"`
	Severity string            `json:"severity,omitempty"`
}

// QuerySelect pairs a safe output alias with a compiled expression.
type QuerySelect struct {
	Alias string     `json:"alias"`
	Expr  *QueryExpr `json:"expr"`
}

// QueryExpr represents a scalar, column, JSONB path, bucket, aggregate, literal, or arithmetic expression.
type QueryExpr struct {
	Kind        string          `json:"kind"`
	Name        string          `json:"name,omitempty"`
	Path        []string        `json:"path,omitempty"`
	Cast        string          `json:"cast,omitempty"`
	Granularity string          `json:"granularity,omitempty"`
	Arg         *QueryExpr      `json:"arg,omitempty"`
	Fn          string          `json:"fn,omitempty"`
	Predicate   *QueryPredicate `json:"predicate,omitempty"`
	Percentile  float64         `json:"percentile,omitempty"`
	Op          string          `json:"op,omitempty"`
	Left        *QueryExpr      `json:"left,omitempty"`
	Right       *QueryExpr      `json:"right,omitempty"`
	Precision   *int            `json:"precision,omitempty"`
	Value       any             `json:"value,omitempty"`
}

// QueryOrderBy specifies a result ordering field (select alias or column) and direction.
type QueryOrderBy struct {
	Field string `json:"field"`
	Dir   string `json:"dir,omitempty"`
}

// CompileOptions configures optional validation guards for CompileQueryAST and ValidateQueryAST.
type CompileOptions struct {
	// PrivateKeys rejects any JSONB context or payload path that references a private key.
	PrivateKeys []string
}

// CompiledQuery holds the parameterized PostgreSQL SQL query and bound named parameters.
type CompiledQuery struct {
	SQL    string         `json:"sql"`
	Params map[string]any `json:"params"`
}

var (
	safeAliasRe          = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]{0,62}$`)
	lowercaseSafeAliasRe = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)

	reservedSQLKeywords = map[string]bool{
		"all": true, "alter": true, "and": true, "as": true, "asc": true,
		"between": true, "by": true, "case": true, "check": true, "constraint": true,
		"create": true, "default": true, "delete": true, "desc": true, "distinct": true,
		"drop": true, "else": true, "end": true, "except": true, "exists": true,
		"false": true, "filter": true, "for": true, "foreign": true, "from": true,
		"grant": true, "group": true, "having": true, "ilike": true, "in": true,
		"index": true, "insert": true, "intersect": true, "into": true, "is": true,
		"join": true, "like": true, "limit": true, "not": true, "null": true,
		"offset": true, "on": true, "or": true, "order": true, "over": true,
		"primary": true, "references": true, "revoke": true, "select": true, "set": true,
		"table": true, "then": true, "to": true, "true": true, "union": true,
		"unique": true, "update": true, "values": true, "view": true, "when": true,
		"where": true, "window": true, "with": true, "within": true,
	}

	validBucketGranularities = map[string]bool{
		"hour":  true,
		"day":   true,
		"week":  true,
		"month": true,
	}

	threadCols = map[string]string{
		"id":              "t.id",
		"rulebook":        "t.rulebook_name",
		"rulebookVersion": "t.rulebook_version",
		"status":          "t.status",
		"owner":           "t.owner_id",
		"createdAt":       "t.created_at",
		"completedAt":     "t.completed_at",
		"durationMs":      "(EXTRACT(EPOCH FROM (t.completed_at - t.created_at)) * 1000)",
	}

	stepCols = map[string]string{
		"id":            "s.id",
		"threadId":      "s.thread_id",
		"stepName":      "s.step_name",
		"status":        "s.status",
		"retries":       "s.retry_count",
		"actor":         "s.actor",
		"service":       "s.actor_service",
		"startedAt":     "s.started_at",
		"finishedAt":    "s.finished_at",
		"durationMs":    "(EXTRACT(EPOCH FROM (s.finished_at - s.started_at)) * 1000)",
		"firstSeenAt":   "s.first_seen_at",
		"lastUpdatedAt": "s.last_updated_at",
	}

	violationCols = map[string]string{
		"id":            "v.notification_id",
		"threadId":      "v.thread_id",
		"stepId":        "v.step_id",
		"stepName":      "v.step_name",
		"severity":      "v.severity",
		"violationType": "v.violation_type",
		"rule":          "(v.details->>'rule')",
		"rulebook":      "(v.details->>'rulebook')",
		"timestamp":     "v.timestamp",
	}

	substepCols = map[string]string{
		"id":         "ss.id",
		"threadId":   "ss.thread_id",
		"stepId":     "ss.step_id",
		"name":       "ss.name",
		"status":     "ss.status",
		"recordedAt": "ss.recorded_at",
	}

	rootAllowedCols   map[string]map[string]string
	predicateHandlers map[string]func(*astCompiler, *QueryPredicate, int, exprCtx) (string, error)
)

func init() {
	stepsMap := make(map[string]string, len(stepCols)+len(threadCols))
	for k, v := range stepCols {
		stepsMap[k] = v
	}
	for k, v := range threadCols {
		stepsMap["thread."+k] = v
	}

	violationsMap := make(map[string]string, len(violationCols)+len(threadCols))
	for k, v := range violationCols {
		violationsMap[k] = v
	}
	for k, v := range threadCols {
		violationsMap["thread."+k] = v
	}

	substepsMap := make(map[string]string, len(substepCols)+len(stepCols)+len(threadCols))
	for k, v := range substepCols {
		substepsMap[k] = v
	}
	for k, v := range stepCols {
		substepsMap["step."+k] = v
	}
	for k, v := range threadCols {
		substepsMap["thread."+k] = v
	}

	rootAllowedCols = map[string]map[string]string{
		"threads":    threadCols,
		"steps":      stepsMap,
		"violations": violationsMap,
		"substeps":   substepsMap,
	}

	predicateHandlers = map[string]func(*astCompiler, *QueryPredicate, int, exprCtx) (string, error){
		"and":          (*astCompiler).compileLogicalPredicate,
		"or":           (*astCompiler).compileLogicalPredicate,
		"not":          (*astCompiler).compileNotPredicate,
		"eq":           (*astCompiler).compileComparisonPredicate,
		"neq":          (*astCompiler).compileComparisonPredicate,
		"gt":           (*astCompiler).compileComparisonPredicate,
		"gte":          (*astCompiler).compileComparisonPredicate,
		"lt":           (*astCompiler).compileComparisonPredicate,
		"lte":          (*astCompiler).compileComparisonPredicate,
		"in":           (*astCompiler).compileInPredicate,
		"isNull":       (*astCompiler).compileNullPredicate,
		"isNotNull":    (*astCompiler).compileNullPredicate,
		"contains":     (*astCompiler).compileContainsPredicate,
		"hasTag":       (*astCompiler).compileHasTagPredicate,
		"hasStep":      (*astCompiler).compileHasStepPredicate,
		"hasViolation": (*astCompiler).compileHasViolationPredicate,
	}
}

type compiledSelectItem struct {
	alias  string
	sql    string
	hasAgg bool
}

type astCompiler struct {
	ast          *QueryAST
	allowedCols  map[string]string
	privateKeys  map[string]bool
	params       map[string]any
	paramSeq     int
	predCount    int
	selectByName map[string]compiledSelectItem
	decisionMode bool
	stepTable    string
	threadIDRef  string
}

// ValidateQueryAST validates a QueryAST against all schema, column, bound, and
// optional private-key constraints without returning compiled SQL.
func ValidateQueryAST(ast *QueryAST, opts ...CompileOptions) error {
	_, err := CompileQueryAST(ast, opts...)
	return err
}

// CompileQueryAST validates and compiles a QueryAST into a parameterized
// PostgreSQL SELECT query with mandatory entity, team, and time-window scoping.
func CompileQueryAST(ast *QueryAST, opts ...CompileOptions) (*CompiledQuery, error) {
	cols, err := validateQueryASTHeader(ast)
	if err != nil {
		return nil, err
	}
	if err := validateQueryASTBounds(ast); err != nil {
		return nil, err
	}

	c := &astCompiler{
		ast:          ast,
		allowedCols:  cols,
		privateKeys:  collectPrivateKeys(opts),
		params:       make(map[string]any),
		selectByName: make(map[string]compiledSelectItem, len(ast.Select)),
	}

	selectParts, err := c.compileSelectList()
	if err != nil {
		return nil, err
	}

	fromClause, whereParts := c.buildFromAndBaseWhere()
	if ast.Where != nil {
		whereSQL, err := c.compilePredicate(ast.Where, 1, exprCtx{allowAgg: false})
		if err != nil {
			return nil, fmt.Errorf("where: %w", err)
		}
		whereParts = append(whereParts, fmt.Sprintf("(%s)", whereSQL))
	}

	groupByParts, err := c.compileGroupBy()
	if err != nil {
		return nil, err
	}

	havingSQL, err := c.compileHaving()
	if err != nil {
		return nil, err
	}

	orderByParts, err := c.compileOrderBy()
	if err != nil {
		return nil, err
	}

	sqlOut := assembleQuerySQL(selectParts, fromClause, whereParts, groupByParts, havingSQL, orderByParts, ast.Limit)
	if err := ValidateSQLTeamScope(sqlOut); err != nil {
		return nil, fmt.Errorf("internal compiler invariant violated: %w", err)
	}

	return &CompiledQuery{
		SQL:    sqlOut,
		Params: c.params,
	}, nil
}

func validateQueryASTHeader(ast *QueryAST) (map[string]string, error) {
	if ast == nil {
		return nil, fmt.Errorf("query AST is nil")
	}
	if ast.Version != QueryASTVersion {
		return nil, fmt.Errorf("unsupported query AST version: %d (expected %d)", ast.Version, QueryASTVersion)
	}
	cols, ok := rootAllowedCols[ast.From]
	if !ok {
		return nil, fmt.Errorf("unsupported query root %q (expected threads, steps, violations, or substeps)", ast.From)
	}
	if ast.StepName != "" && ast.From != "steps" && ast.From != "substeps" {
		return nil, fmt.Errorf("stepName is only allowed when from is steps or substeps")
	}
	if ast.SubstepName != "" && ast.From != "substeps" {
		return nil, fmt.Errorf("substepName is only allowed when from is substeps")
	}
	return cols, nil
}

func validateQueryASTBounds(ast *QueryAST) error {
	if len(ast.Select) == 0 {
		return fmt.Errorf("select must contain at least one field")
	}
	if len(ast.Select) > MaxASTSelectFields {
		return fmt.Errorf("select has %d fields, exceeding maximum of %d", len(ast.Select), MaxASTSelectFields)
	}
	if len(ast.GroupBy) > MaxASTGroupByFields {
		return fmt.Errorf("groupBy has %d fields, exceeding maximum of %d", len(ast.GroupBy), MaxASTGroupByFields)
	}
	if len(ast.OrderBy) > MaxASTOrderByFields {
		return fmt.Errorf("orderBy has %d fields, exceeding maximum of %d", len(ast.OrderBy), MaxASTOrderByFields)
	}
	return nil
}

func collectPrivateKeys(opts []CompileOptions) map[string]bool {
	privateKeys := make(map[string]bool)
	for _, opt := range opts {
		for _, k := range opt.PrivateKeys {
			if norm := strings.ToLower(strings.TrimSpace(k)); norm != "" {
				privateKeys[norm] = true
			}
		}
	}
	return privateKeys
}

func (c *astCompiler) compileSelectList() ([]string, error) {
	selectParts := make([]string, 0, len(c.ast.Select))
	for i, sel := range c.ast.Select {
		if err := validateAlias(sel.Alias); err != nil {
			return nil, fmt.Errorf("select[%d]: %w", i, err)
		}
		if _, dup := c.selectByName[sel.Alias]; dup {
			return nil, fmt.Errorf("select[%d]: duplicate alias %q", i, sel.Alias)
		}
		if sel.Expr == nil {
			return nil, fmt.Errorf("select[%d] (%s): expression is required", i, sel.Alias)
		}
		exprSQL, hasAgg, err := c.compileExpr(sel.Expr, 1, exprCtx{allowAgg: true})
		if err != nil {
			return nil, fmt.Errorf("select[%d] (%s): %w", i, sel.Alias, err)
		}
		c.selectByName[sel.Alias] = compiledSelectItem{
			alias:  sel.Alias,
			sql:    exprSQL,
			hasAgg: hasAgg,
		}
		selectParts = append(selectParts, fmt.Sprintf("%s AS %s", exprSQL, formatAlias(sel.Alias)))
	}
	return selectParts, nil
}

func (c *astCompiler) buildFromAndBaseWhere() (string, []string) {
	var fromClause string
	whereParts := []string{
		astRefScopeClause,
		astTeamScopeClause,
		astTimeScopeClause,
	}
	switch c.ast.From {
	case "threads":
		fromClause = "threads t"
	case "steps":
		fromClause = "thread_step_states s JOIN threads t ON s.thread_id = t.id"
		if c.ast.StepName != "" {
			whereParts = append(whereParts, fmt.Sprintf("s.step_name = %s", c.bindParam(c.ast.StepName)))
		}
	case "violations":
		fromClause = "thread_notifications v JOIN threads t ON v.thread_id = t.id"
		whereParts = append(whereParts, "v.notification_type = 'rule.violated'")
	case "substeps":
		fromClause = "step_substeps ss JOIN thread_step_states s ON ss.step_id = s.id JOIN threads t ON ss.thread_id = t.id"
		if c.ast.StepName != "" {
			whereParts = append(whereParts, fmt.Sprintf("s.step_name = %s", c.bindParam(c.ast.StepName)))
		}
		if c.ast.SubstepName != "" {
			whereParts = append(whereParts, fmt.Sprintf("ss.name = %s", c.bindParam(c.ast.SubstepName)))
		}
	}
	return fromClause, whereParts
}

func (c *astCompiler) compileGroupBy() ([]string, error) {
	var groupByParts []string
	for i, field := range c.ast.GroupBy {
		if sel, ok := c.selectByName[field]; ok {
			if sel.hasAgg {
				return nil, fmt.Errorf("groupBy[%d]: cannot group by aggregate alias %q", i, field)
			}
			groupByParts = append(groupByParts, sel.sql)
			continue
		}
		colSQL, ok := c.allowedCols[field]
		if !ok {
			return nil, fmt.Errorf("groupBy[%d]: unknown field or alias %q for root %q", i, field, c.ast.From)
		}
		groupByParts = append(groupByParts, colSQL)
	}
	return groupByParts, nil
}

func (c *astCompiler) compileHaving() (string, error) {
	if c.ast.Having == nil {
		return "", nil
	}
	havingSQL, err := c.compilePredicate(c.ast.Having, 1, exprCtx{allowAgg: true, allowSelectAlias: true})
	if err != nil {
		return "", fmt.Errorf("having: %w", err)
	}
	return havingSQL, nil
}

func (c *astCompiler) compileOrderBy() ([]string, error) {
	var orderByParts []string
	for i, ob := range c.ast.OrderBy {
		target, err := c.resolveOrderByTarget(i, ob.Field)
		if err != nil {
			return nil, err
		}
		sqlDir, err := parseOrderByDir(i, ob.Dir)
		if err != nil {
			return nil, err
		}
		orderByParts = append(orderByParts, target+" "+sqlDir)
	}
	return orderByParts, nil
}

func (c *astCompiler) resolveOrderByTarget(i int, field string) (string, error) {
	if _, ok := c.selectByName[field]; ok {
		return formatAlias(field), nil
	}
	if colSQL, ok := c.allowedCols[field]; ok {
		return colSQL, nil
	}
	return "", fmt.Errorf("orderBy[%d]: unknown field or alias %q for root %q", i, field, c.ast.From)
}

func parseOrderByDir(i int, dir string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(dir)) {
	case "", "asc":
		return "ASC", nil
	case "desc":
		return "DESC", nil
	default:
		return "", fmt.Errorf("orderBy[%d]: invalid sort direction %q (expected asc or desc)", i, dir)
	}
}

func assembleQuerySQL(
	selectParts []string,
	fromClause string,
	whereParts, groupByParts []string,
	havingSQL string,
	orderByParts []string,
	limit int,
) string {
	var b strings.Builder
	b.WriteString("SELECT ")
	b.WriteString(strings.Join(selectParts, ", "))
	b.WriteString(" FROM ")
	b.WriteString(fromClause)
	b.WriteString(" WHERE ")
	b.WriteString(strings.Join(whereParts, " AND "))

	if len(groupByParts) > 0 {
		b.WriteString(" GROUP BY ")
		b.WriteString(strings.Join(groupByParts, ", "))
	}
	if havingSQL != "" {
		b.WriteString(" HAVING ")
		b.WriteString(havingSQL)
	}
	if len(orderByParts) > 0 {
		b.WriteString(" ORDER BY ")
		b.WriteString(strings.Join(orderByParts, ", "))
	}
	if limit != 0 {
		b.WriteString(fmt.Sprintf(" LIMIT %d", clampASTLimit(limit)))
	}
	return b.String()
}

func clampASTLimit(limit int) int {
	if limit < MinASTLimit {
		return MinASTLimit
	}
	if limit > MaxASTLimit {
		return MaxASTLimit
	}
	return limit
}

type exprCtx struct {
	allowAgg         bool
	inAgg            bool
	allowSelectAlias bool
}

func (c *astCompiler) bindParam(v any) string {
	c.paramSeq++
	name := fmt.Sprintf("p%d", c.paramSeq)
	c.params[name] = v
	return "@" + name
}

var comparisonOpSQL = map[string]string{
	"eq":  "=",
	"neq": "<>",
	"gt":  ">",
	"gte": ">=",
	"lt":  "<",
	"lte": "<=",
}

func (c *astCompiler) compilePredicate(p *QueryPredicate, depth int, ctx exprCtx) (string, error) {
	if p == nil {
		return "", fmt.Errorf("predicate is nil")
	}
	if depth > MaxASTDepth {
		return "", fmt.Errorf("query AST depth exceeds maximum of %d", MaxASTDepth)
	}
	c.predCount++
	if c.predCount > MaxASTPredicates {
		return "", fmt.Errorf("predicate count exceeds maximum of %d", MaxASTPredicates)
	}
	handler, ok := predicateHandlers[p.Op]
	if !ok {
		return "", fmt.Errorf("unsupported predicate op %q", p.Op)
	}
	return handler(c, p, depth, ctx)
}

func (c *astCompiler) compileLogicalPredicate(p *QueryPredicate, depth int, ctx exprCtx) (string, error) {
	if len(p.Children) == 0 {
		return "", fmt.Errorf("predicate %q requires at least one child", p.Op)
	}
	joiner := " AND "
	if p.Op == "or" {
		joiner = " OR "
	}
	parts := make([]string, 0, len(p.Children))
	for i, child := range p.Children {
		if child == nil {
			return "", fmt.Errorf("predicate %q child[%d] is nil", p.Op, i)
		}
		childSQL, err := c.compilePredicate(child, depth+1, ctx)
		if err != nil {
			return "", err
		}
		parts = append(parts, childSQL)
	}
	return "(" + strings.Join(parts, joiner) + ")", nil
}

func (c *astCompiler) compileNotPredicate(p *QueryPredicate, depth int, ctx exprCtx) (string, error) {
	if len(p.Children) != 1 || p.Children[0] == nil {
		return "", fmt.Errorf("predicate \"not\" requires exactly one non-nil child")
	}
	childSQL, err := c.compilePredicate(p.Children[0], depth+1, ctx)
	if err != nil {
		return "", err
	}
	return "(NOT (" + childSQL + "))", nil
}

func (c *astCompiler) compileComparisonPredicate(p *QueryPredicate, depth int, ctx exprCtx) (string, error) {
	if p.Expr == nil {
		return "", fmt.Errorf("predicate %q requires expr", p.Op)
	}
	exprSQL, _, err := c.compileExpr(p.Expr, depth+1, ctx)
	if err != nil {
		return "", err
	}
	val, err := normalizeScalar(p.Value)
	if err != nil {
		return "", fmt.Errorf("predicate %q value: %w", p.Op, err)
	}
	param := c.bindParam(val)
	return fmt.Sprintf("(%s %s %s)", exprSQL, comparisonOpSQL[p.Op], param), nil
}

func (c *astCompiler) compileInPredicate(p *QueryPredicate, depth int, ctx exprCtx) (string, error) {
	if p.Expr == nil {
		return "", fmt.Errorf("predicate \"in\" requires expr")
	}
	exprSQL, _, err := c.compileExpr(p.Expr, depth+1, ctx)
	if err != nil {
		return "", err
	}
	vals, err := normalizeScalarSlice(p.Value)
	if err != nil {
		return "", fmt.Errorf("predicate \"in\" value: %w", err)
	}
	placeholders := make([]string, 0, len(vals))
	for _, v := range vals {
		placeholders = append(placeholders, c.bindParam(v))
	}
	return fmt.Sprintf("(%s IN (%s))", exprSQL, strings.Join(placeholders, ", ")), nil
}

func (c *astCompiler) compileNullPredicate(p *QueryPredicate, depth int, ctx exprCtx) (string, error) {
	if p.Expr == nil {
		return "", fmt.Errorf("predicate %q requires expr", p.Op)
	}
	exprSQL, _, err := c.compileExpr(p.Expr, depth+1, ctx)
	if err != nil {
		return "", err
	}
	if p.Op == "isNull" {
		return fmt.Sprintf("(%s IS NULL)", exprSQL), nil
	}
	return fmt.Sprintf("(%s IS NOT NULL)", exprSQL), nil
}

func (c *astCompiler) compileContainsPredicate(p *QueryPredicate, depth int, ctx exprCtx) (string, error) {
	if p.Expr == nil {
		return "", fmt.Errorf("predicate \"contains\" requires expr")
	}
	strVal, ok := p.Value.(string)
	if !ok {
		return "", fmt.Errorf("predicate \"contains\" requires a string value")
	}
	exprSQL, _, err := c.compileExpr(p.Expr, depth+1, ctx)
	if err != nil {
		return "", err
	}
	pattern := "%" + escapeLikePattern(strVal) + "%"
	param := c.bindParam(pattern)
	return fmt.Sprintf(`(%s ILIKE %s ESCAPE '\')`, exprSQL, param), nil
}

func (c *astCompiler) compileHasTagPredicate(p *QueryPredicate, _ int, _ exprCtx) (string, error) {
	if p.Tag == "" {
		return "", fmt.Errorf("predicate \"hasTag\" requires non-empty tag")
	}
	param := c.bindParam(p.Tag)
	return fmt.Sprintf("EXISTS (SELECT 1 FROM thread_tags _tag WHERE _tag.thread_id = %s AND _tag.tag = %s)", c.threadRef(), param), nil
}

func (c *astCompiler) compileHasStepPredicate(p *QueryPredicate, _ int, _ exprCtx) (string, error) {
	if p.Step == "" {
		return "", fmt.Errorf("predicate \"hasStep\" requires non-empty step")
	}
	table := c.stepTable
	if table == "" {
		table = "thread_step_states"
	}
	conds := []string{"_st.thread_id = " + c.threadRef(), "_st.step_name = " + c.bindParam(p.Step)}
	if c.decisionMode && c.stepTable == "thread_step_states" {
		conds = append(conds, "NOT _st.validation_pending")
	}
	if p.Status != "" {
		conds = append(conds, "_st.status = "+c.bindParam(p.Status))
	}
	return fmt.Sprintf("EXISTS (SELECT 1 FROM %s _st WHERE %s)", table, strings.Join(conds, " AND ")), nil
}

func (c *astCompiler) compileHasViolationPredicate(p *QueryPredicate, _ int, _ exprCtx) (string, error) {
	if c.decisionMode {
		return "", fmt.Errorf("decision metrics do not support hasViolation predicate")
	}
	conds := []string{
		"_vn.thread_id = " + c.threadRef(),
		"_vn.notification_type = 'rule.violated'",
	}
	if p.Severity != "" {
		conds = append(conds, fmt.Sprintf("_vn.severity = %s", c.bindParam(p.Severity)))
	}
	if p.Step != "" {
		conds = append(conds, fmt.Sprintf("_vn.step_name = %s", c.bindParam(p.Step)))
	}
	return fmt.Sprintf("EXISTS (SELECT 1 FROM thread_notifications _vn WHERE %s)", strings.Join(conds, " AND ")), nil
}

func (c *astCompiler) threadRef() string {
	if c.threadIDRef != "" {
		return c.threadIDRef
	}
	return "t.id"
}

func (c *astCompiler) compileExpr(e *QueryExpr, depth int, ctx exprCtx) (string, bool, error) {
	if e == nil {
		return "", false, fmt.Errorf("expression is nil")
	}
	if depth > MaxASTDepth {
		return "", false, fmt.Errorf("query AST depth exceeds maximum of %d", MaxASTDepth)
	}

	switch e.Kind {
	case "col":
		return c.compileColExpr(e, ctx)
	case "context", "payload":
		return c.compileJSONBExpr(e)
	case "bucket":
		return c.compileBucketExpr(e, depth, ctx)
	case "agg":
		return c.compileAggKindExpr(e, depth, ctx)
	case "lit":
		return c.compileLitExpr(e)
	case "arith":
		return c.compileArithExpr(e, depth, ctx)
	default:
		return "", false, fmt.Errorf("unsupported expression kind %q", e.Kind)
	}
}

func (c *astCompiler) compileColExpr(e *QueryExpr, ctx exprCtx) (string, bool, error) {
	if e.Name == "" {
		return "", false, fmt.Errorf("column expression requires name")
	}
	if ctx.allowSelectAlias {
		if sel, ok := c.selectByName[e.Name]; ok {
			return sel.sql, sel.hasAgg, nil
		}
	}
	colSQL, ok := c.allowedCols[e.Name]
	if !ok {
		return "", false, fmt.Errorf("column %q is not allowed for root %q", e.Name, c.ast.From)
	}
	return colSQL, false, nil
}

func (c *astCompiler) compileBucketExpr(e *QueryExpr, depth int, ctx exprCtx) (string, bool, error) {
	if c.decisionMode {
		return "", false, fmt.Errorf("decision metrics do not support bucket expressions")
	}
	if !validBucketGranularities[e.Granularity] {
		return "", false, fmt.Errorf("unsupported bucket granularity %q (expected hour, day, week, or month)", e.Granularity)
	}
	if e.Arg == nil {
		return "", false, fmt.Errorf("bucket expression requires arg")
	}
	argSQL, _, err := c.compileExpr(e.Arg, depth+1, exprCtx{allowAgg: false, inAgg: ctx.inAgg})
	if err != nil {
		return "", false, fmt.Errorf("bucket arg: %w", err)
	}
	return fmt.Sprintf("DATE_TRUNC('%s', %s)", e.Granularity, argSQL), false, nil
}

func (c *astCompiler) compileAggKindExpr(e *QueryExpr, depth int, ctx exprCtx) (string, bool, error) {
	if !ctx.allowAgg {
		return "", false, fmt.Errorf("aggregate expressions are not allowed in this clause")
	}
	if ctx.inAgg {
		return "", false, fmt.Errorf("nested aggregate expressions are not allowed")
	}
	sqlStr, err := c.compileAggExpr(e, depth)
	if err != nil {
		return "", false, err
	}
	return sqlStr, true, nil
}

func (c *astCompiler) compileLitExpr(e *QueryExpr) (string, bool, error) {
	val, err := normalizeScalar(e.Value)
	if err != nil {
		return "", false, fmt.Errorf("literal value: %w", err)
	}
	return c.bindParam(val), false, nil
}

func (c *astCompiler) decisionJSONBError(e *QueryExpr) error {
	// Surface private-key violations before the general decision-mode restriction.
	if path, err := validateJSONBPath(e.Kind, e.Path); err == nil {
		if err := c.checkPrivatePath(path); err != nil {
			return err
		}
	}
	return fmt.Errorf("decision metrics do not support %s JSONB reads", e.Kind)
}

func (c *astCompiler) compileJSONBExpr(e *QueryExpr) (string, bool, error) {
	if c.decisionMode {
		return "", false, c.decisionJSONBError(e)
	}
	targetCol, err := c.resolveJSONBTargetCol(e.Kind)
	if err != nil {
		return "", false, err
	}
	pathCopy, err := validateJSONBPath(e.Kind, e.Path)
	if err != nil {
		return "", false, err
	}
	if err := c.checkPrivatePath(pathCopy); err != nil {
		return "", false, err
	}

	cast := e.Cast
	if cast == "" {
		cast = "text"
	}
	if cast != "text" && cast != "number" && cast != "bool" {
		return "", false, fmt.Errorf("unsupported %s cast %q (expected text, number, or bool)", e.Kind, e.Cast)
	}

	param := c.bindParam(pathCopy)
	sqlExpr, err := formatJSONBCast(e.Kind, targetCol, param, cast)
	if err != nil {
		return "", false, err
	}
	return sqlExpr, false, nil
}

func (c *astCompiler) resolveJSONBTargetCol(kind string) (string, error) {
	switch kind {
	case "context":
		if c.ast.From != "steps" && c.ast.From != "substeps" {
			return "", fmt.Errorf("context expression is only allowed for root steps or substeps (got %q)", c.ast.From)
		}
		return "s.latest_context", nil
	case "payload":
		if c.ast.From != "substeps" {
			return "", fmt.Errorf("payload expression is only allowed for root substeps (got %q)", c.ast.From)
		}
		return "ss.payload", nil
	default:
		return "", fmt.Errorf("unsupported JSONB expression kind %q", kind)
	}
}

func validateJSONBPath(kind string, path []string) ([]string, error) {
	if len(path) == 0 {
		return nil, fmt.Errorf("%s expression requires a non-empty path", kind)
	}
	if len(path) > MaxASTJSONPathDepth {
		return nil, fmt.Errorf("%s path depth %d exceeds maximum of %d", kind, len(path), MaxASTJSONPathDepth)
	}
	pathCopy := make([]string, len(path))
	for i, seg := range path {
		if seg == "" {
			return nil, fmt.Errorf("%s path segment[%d] cannot be empty", kind, i)
		}
		if len(seg) > MaxASTPathSegLen {
			return nil, fmt.Errorf("%s path segment[%d] exceeds maximum length of %d", kind, i, MaxASTPathSegLen)
		}
		if strings.ContainsRune(seg, '\x00') {
			return nil, fmt.Errorf("%s path segment[%d] contains invalid NUL byte", kind, i)
		}
		pathCopy[i] = seg
	}
	return pathCopy, nil
}

func formatJSONBCast(kind, targetCol, param, cast string) (string, error) {
	switch cast {
	case "text":
		return fmt.Sprintf("(%s #>> %s)", targetCol, param), nil
	case "number":
		return fmt.Sprintf(`CASE WHEN (%s #>> %s) ~ '^-?[0-9]+(\.[0-9]+)?$' THEN (%s #>> %s)::numeric END`, targetCol, param, targetCol, param), nil
	case "bool":
		return fmt.Sprintf(`CASE WHEN LOWER(%s #>> %s) IN ('true','false') THEN (%s #>> %s)::boolean END`, targetCol, param, targetCol, param), nil
	default:
		return "", fmt.Errorf("unsupported %s cast %q", kind, cast)
	}
}

func (c *astCompiler) checkPrivatePath(path []string) error {
	if len(c.privateKeys) == 0 {
		return nil
	}
	lowerSegs := make([]string, len(path))
	for i, seg := range path {
		lower := strings.ToLower(strings.TrimSpace(seg))
		lowerSegs[i] = lower
		if c.privateKeys[lower] {
			return fmt.Errorf("JSONB path %q references private key %q", strings.Join(path, "."), seg)
		}
	}
	for i := 1; i <= len(lowerSegs); i++ {
		prefix := strings.Join(lowerSegs[:i], ".")
		if c.privateKeys[prefix] {
			return fmt.Errorf("JSONB path %q references private key %q", strings.Join(path, "."), strings.Join(path[:i], "."))
		}
	}
	return nil
}

func (c *astCompiler) compileAggExpr(e *QueryExpr, depth int) (string, error) {
	if c.decisionMode && e.Fn != "count" && e.Fn != "countDistinct" {
		return "", fmt.Errorf("decision metrics do not support aggregate function %q", e.Fn)
	}
	innerCtx := exprCtx{allowAgg: false, inAgg: true}
	switch e.Fn {
	case "count":
		return c.compileCountAgg(e, depth, innerCtx)
	case "countDistinct":
		return c.compileCountDistinctAgg(e, depth, innerCtx)
	case "sum", "avg", "min", "max":
		return c.compileStandardAgg(e, depth, innerCtx)
	case "rate":
		return c.compileRateAgg(e, depth, innerCtx)
	case "percentile":
		return c.compilePercentileAgg(e, depth, innerCtx)
	default:
		return "", fmt.Errorf("unsupported aggregate function %q", e.Fn)
	}
}

func (c *astCompiler) compileOptionalAggFilter(e *QueryExpr, depth int, innerCtx exprCtx) (string, error) {
	if e.Predicate == nil {
		return "", nil
	}
	predSQL, err := c.compilePredicate(e.Predicate, depth+1, innerCtx)
	if err != nil {
		return "", fmt.Errorf("agg %q predicate: %w", e.Fn, err)
	}
	return fmt.Sprintf(" FILTER (WHERE %s)", predSQL), nil
}

func (c *astCompiler) compileCountAgg(e *QueryExpr, depth int, innerCtx exprCtx) (string, error) {
	base := "COUNT(*)"
	if e.Arg != nil {
		argSQL, _, err := c.compileExpr(e.Arg, depth+1, innerCtx)
		if err != nil {
			return "", fmt.Errorf("agg count arg: %w", err)
		}
		base = fmt.Sprintf("COUNT(%s)", argSQL)
	}
	filterSQL, err := c.compileOptionalAggFilter(e, depth, innerCtx)
	if err != nil {
		return "", err
	}
	return base + filterSQL, nil
}

func (c *astCompiler) compileCountDistinctAgg(e *QueryExpr, depth int, innerCtx exprCtx) (string, error) {
	if e.Arg == nil {
		return "", fmt.Errorf("agg \"countDistinct\" requires arg")
	}
	argSQL, _, err := c.compileExpr(e.Arg, depth+1, innerCtx)
	if err != nil {
		return "", fmt.Errorf("agg countDistinct arg: %w", err)
	}
	filterSQL, err := c.compileOptionalAggFilter(e, depth, innerCtx)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("COUNT(DISTINCT %s)%s", argSQL, filterSQL), nil
}

func (c *astCompiler) compileStandardAgg(e *QueryExpr, depth int, innerCtx exprCtx) (string, error) {
	if e.Arg == nil {
		return "", fmt.Errorf("agg %q requires arg", e.Fn)
	}
	argSQL, _, err := c.compileExpr(e.Arg, depth+1, innerCtx)
	if err != nil {
		return "", fmt.Errorf("agg %s arg: %w", e.Fn, err)
	}
	filterSQL, err := c.compileOptionalAggFilter(e, depth, innerCtx)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s(%s)%s", strings.ToUpper(e.Fn), argSQL, filterSQL), nil
}

func (c *astCompiler) compileRateAgg(e *QueryExpr, depth int, innerCtx exprCtx) (string, error) {
	if e.Predicate == nil {
		return "", fmt.Errorf("agg \"rate\" requires predicate")
	}
	predSQL, err := c.compilePredicate(e.Predicate, depth+1, innerCtx)
	if err != nil {
		return "", fmt.Errorf("agg rate predicate: %w", err)
	}
	if e.Arg != nil {
		argSQL, _, err := c.compileExpr(e.Arg, depth+1, innerCtx)
		if err != nil {
			return "", fmt.Errorf("agg rate arg: %w", err)
		}
		return fmt.Sprintf("ROUND((COUNT(DISTINCT %s) FILTER (WHERE %s)::numeric / NULLIF(COUNT(DISTINCT %s), 0)) * 100, 2)", argSQL, predSQL, argSQL), nil
	}
	return fmt.Sprintf("ROUND((COUNT(*) FILTER (WHERE %s)::numeric / NULLIF(COUNT(*), 0)) * 100, 2)", predSQL), nil
}

func (c *astCompiler) compilePercentileAgg(e *QueryExpr, depth int, innerCtx exprCtx) (string, error) {
	if e.Arg == nil {
		return "", fmt.Errorf("agg \"percentile\" requires arg")
	}
	if math.IsNaN(e.Percentile) || math.IsInf(e.Percentile, 0) || e.Percentile <= 0 || e.Percentile >= 1 {
		return "", fmt.Errorf("agg \"percentile\" requires percentile strictly in (0, 1), got %v", e.Percentile)
	}
	argSQL, _, err := c.compileExpr(e.Arg, depth+1, innerCtx)
	if err != nil {
		return "", fmt.Errorf("agg percentile arg: %w", err)
	}
	param := c.bindParam(e.Percentile)
	filterSQL, err := c.compileOptionalAggFilter(e, depth, innerCtx)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("PERCENTILE_CONT(%s) WITHIN GROUP (ORDER BY %s)%s", param, argSQL, filterSQL), nil
}

func (c *astCompiler) compileArithExpr(e *QueryExpr, depth int, ctx exprCtx) (string, bool, error) {
	if c.decisionMode {
		return "", false, fmt.Errorf("decision metrics do not support arithmetic expressions")
	}
	switch e.Op {
	case "add", "sub", "mul", "div":
		return c.compileBinaryArithExpr(e, depth, ctx)
	case "round":
		return c.compileRoundArithExpr(e, depth, ctx)
	default:
		return "", false, fmt.Errorf("unsupported arithmetic op %q", e.Op)
	}
}

func (c *astCompiler) compileBinaryArithExpr(e *QueryExpr, depth int, ctx exprCtx) (string, bool, error) {
	if e.Left == nil || e.Right == nil {
		return "", false, fmt.Errorf("arith %q requires both left and right operands", e.Op)
	}
	leftSQL, leftAgg, err := c.compileExpr(e.Left, depth+1, ctx)
	if err != nil {
		return "", false, fmt.Errorf("arith %s left: %w", e.Op, err)
	}
	rightSQL, rightAgg, err := c.compileExpr(e.Right, depth+1, ctx)
	if err != nil {
		return "", false, fmt.Errorf("arith %s right: %w", e.Op, err)
	}
	hasAgg := leftAgg || rightAgg
	return formatBinaryArithSQL(e.Op, leftSQL, rightSQL), hasAgg, nil
}

func formatBinaryArithSQL(op, leftSQL, rightSQL string) string {
	switch op {
	case "add":
		return fmt.Sprintf("((%s) + (%s))", leftSQL, rightSQL)
	case "sub":
		return fmt.Sprintf("((%s) - (%s))", leftSQL, rightSQL)
	case "mul":
		return fmt.Sprintf("((%s) * (%s))", leftSQL, rightSQL)
	default:
		return fmt.Sprintf("((%s)::numeric / NULLIF((%s)::numeric, 0))", leftSQL, rightSQL)
	}
}

func (c *astCompiler) compileRoundArithExpr(e *QueryExpr, depth int, ctx exprCtx) (string, bool, error) {
	operand, err := resolveRoundOperand(e)
	if err != nil {
		return "", false, err
	}
	opSQL, hasAgg, err := c.compileExpr(operand, depth+1, ctx)
	if err != nil {
		return "", false, fmt.Errorf("arith round operand: %w", err)
	}
	if e.Precision == nil {
		return fmt.Sprintf("ROUND((%s)::numeric)", opSQL), hasAgg, nil
	}
	prec := *e.Precision
	if prec < 0 || prec > MaxASTRoundPrec {
		return "", false, fmt.Errorf("arith \"round\" precision must be between 0 and %d, got %d", MaxASTRoundPrec, prec)
	}
	precParam := c.bindParam(int32(prec))
	return fmt.Sprintf("ROUND((%s)::numeric, %s::integer)", opSQL, precParam), hasAgg, nil
}

func resolveRoundOperand(e *QueryExpr) (*QueryExpr, error) {
	if e.Right != nil {
		return nil, fmt.Errorf("arith \"round\" does not accept right operand")
	}
	if e.Left != nil && e.Arg != nil {
		return nil, fmt.Errorf("arith \"round\" must specify either left or arg, not both")
	}
	operand := e.Left
	if operand == nil {
		operand = e.Arg
	}
	if operand == nil {
		return nil, fmt.Errorf("arith \"round\" requires left or arg operand")
	}
	return operand, nil
}

func validateAlias(alias string) error {
	if !safeAliasRe.MatchString(alias) {
		return fmt.Errorf("invalid alias %q (must match ^[a-zA-Z_][a-zA-Z0-9_]{0,62}$)", alias)
	}
	if reservedSQLKeywords[strings.ToLower(alias)] {
		return fmt.Errorf("alias %q is a reserved SQL keyword", alias)
	}
	return nil
}

func formatAlias(alias string) string {
	if lowercaseSafeAliasRe.MatchString(alias) {
		return alias
	}
	return `"` + alias + `"`
}

func escapeLikePattern(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `%`, `\%`)
	s = strings.ReplaceAll(s, `_`, `\_`)
	return s
}

func normalizeScalar(v any) (any, error) {
	if v == nil {
		return nil, fmt.Errorf("scalar value cannot be nil")
	}
	switch val := v.(type) {
	case string:
		return val, nil
	case bool:
		return val, nil
	case json.Number:
		return normalizeJSONNumber(val)
	}
	if i, ok := normalizeSignedInt(v); ok {
		return i, nil
	}
	if i, ok, err := normalizeUnsignedInt(v); ok {
		return i, err
	}
	if f, ok, err := normalizeFloat(v); ok {
		return f, err
	}
	return nil, fmt.Errorf("unsupported scalar type %T", v)
}

func normalizeSignedInt(v any) (int64, bool) {
	switch val := v.(type) {
	case int:
		return int64(val), true
	case int8:
		return int64(val), true
	case int16:
		return int64(val), true
	case int32:
		return int64(val), true
	case int64:
		return val, true
	default:
		return 0, false
	}
}

func normalizeUnsignedInt(v any) (int64, bool, error) {
	switch val := v.(type) {
	case uint:
		if uint64(val) > math.MaxInt64 {
			return 0, true, fmt.Errorf("uint value %d overflows int64", val)
		}
		return int64(val), true, nil
	case uint8:
		return int64(val), true, nil
	case uint16:
		return int64(val), true, nil
	case uint32:
		return int64(val), true, nil
	case uint64:
		if val > math.MaxInt64 {
			return 0, true, fmt.Errorf("uint64 value %d overflows int64", val)
		}
		return int64(val), true, nil
	default:
		return 0, false, nil
	}
}

func normalizeFloat(v any) (float64, bool, error) {
	var f float64
	switch val := v.(type) {
	case float32:
		f = float64(val)
	case float64:
		f = val
	default:
		return 0, false, nil
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, true, fmt.Errorf("non-finite float value")
	}
	return f, true, nil
}

func normalizeJSONNumber(val json.Number) (any, error) {
	if i, err := val.Int64(); err == nil {
		return i, nil
	}
	f, err := val.Float64()
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return nil, fmt.Errorf("invalid numeric value %q", val.String())
	}
	return f, nil
}

func normalizeScalarSlice(v any) ([]any, error) {
	if v == nil {
		return nil, fmt.Errorf("array value cannot be nil")
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array {
		return nil, fmt.Errorf("expected array of scalars, got %T", v)
	}
	n := rv.Len()
	if n == 0 {
		return nil, fmt.Errorf("array must not be empty")
	}
	if n > MaxASTInListSize {
		return nil, fmt.Errorf("array length %d exceeds maximum of %d", n, MaxASTInListSize)
	}
	out := make([]any, 0, n)
	for i := 0; i < n; i++ {
		elem, err := normalizeScalar(rv.Index(i).Interface())
		if err != nil {
			return nil, fmt.Errorf("element[%d]: %w", i, err)
		}
		out = append(out, elem)
	}
	return out, nil
}
