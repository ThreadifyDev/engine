package rulebook

import (
	"slices"
	"strings"

	"github.com/tdewolff/parse/v2/js"
	"github.com/threadify/engine/pkg/jsanalysis"
)

// Reuse the syntax tree checked for profile access. Only QuickJS decides the verdict.
func extractMetadata(rule *Rule, fn *jsanalysis.Function, module func() ruleModule) {
	var lookups int
	fn.WalkCalls(func(id *js.Var) js.IExpr { return module().helper(id) }, func(fn *jsanalysis.Function, call *js.CallExpr) {
		path := fn.Path(call.X)
		args := call.Args.List
		if len(args) == 0 || args[0].Rest {
			if path == "ctx.triggerStep" {
				rule.HasNonliteralTrigger = true
			}
			return
		}
		first := fn.Resolve(args[0].Value)
		switch path {
		case "ctx.triggerStep":
			rule.recordTrigger(args[0].Value, first)
		case "ctx.thread.has", "ctx.thread.succeeded", "ctx.thread.step", "ctx.thread.stepsNamed", "ctx.thread.stepsMatching":
			rule.recordStepReference(first)
		case "ctx.next":
			rule.recordNextTarget(nextTarget(fn, first, args[1:]))
		case "ctx.require.has", "ctx.require.succeeded":
			lookups++
		}
	})
	if lookups >= 2 && lookups <= 64 {
		rule.DependencyExpression = dependencyGuard(fn, lookups)
	}
}

func (rule *Rule) recordTrigger(argument, resolved js.IExpr) {
	// The graph may resolve constants, but a reviewed process must use a
	// literal at every call site, including repeated calls.
	literal, _ := jsanalysis.String(argument)
	if strings.TrimSpace(literal) == "" {
		rule.HasNonliteralTrigger = true
	}
	name, _ := jsanalysis.String(resolved)
	name = strings.TrimSpace(name)
	if name != "" && !slices.Contains(rule.Triggers, name) {
		rule.Triggers = append(rule.Triggers, name)
	}
}

func (rule *Rule) recordStepReference(first js.IExpr) {
	name, _ := jsanalysis.String(first)
	name = strings.TrimSpace(name)
	if name != "" && name != "*" && !strings.HasPrefix(name, "$") && !slices.Contains(rule.StepReferences, name) {
		rule.StepReferences = append(rule.StepReferences, name)
	}
}

func (rule *Rule) recordNextTarget(target NextTargetSpec) {
	if len(target.Steps) == 0 {
		return
	}
	for _, prior := range rule.NextTargets {
		if prior.Mode == target.Mode && slices.Equal(prior.Steps, target.Steps) {
			return
		}
	}
	rule.NextTargets = append(rule.NextTargets, target)
}

func nextTarget(fn *jsanalysis.Function, first js.IExpr, options []js.Arg) NextTargetSpec {
	target := NextTargetSpec{Mode: nextMode(fn, options)}
	add := func(value js.IExpr) {
		name, _ := jsanalysis.String(fn.Resolve(value))
		name = strings.TrimSpace(name)
		if name != "" && !strings.HasPrefix(name, "$") && !slices.Contains(target.Steps, name) {
			target.Steps = append(target.Steps, name)
		}
	}
	if array, ok := first.(*js.ArrayExpr); ok {
		for _, element := range array.List {
			if !element.Spread {
				add(element.Value)
			}
		}
	} else {
		add(first)
	}
	return target
}

func nextMode(fn *jsanalysis.Function, options []js.Arg) NextStepMode {
	if len(options) == 0 {
		return NextStepModeGuided
	}
	obj, ok := fn.Resolve(options[0].Value).(*js.ObjectExpr)
	if !ok {
		return NextStepModeGuided
	}
	for _, prop := range obj.List {
		if jsanalysis.PropertyName(prop.Name) != "mode" {
			continue
		}
		value := fn.Resolve(prop.Value)
		literal, _ := jsanalysis.String(value)
		member, dot := value.(*js.DotExpr)
		if literal == string(NextStepModeStrict) || (dot && member.Y.String() == "STRICT") {
			return NextStepModeStrict
		}
	}
	return NextStepModeGuided
}

// Recognise a positive requirement only when its negation guards an explicit
// denial or violation. Unrelated booleans and dynamic control flow stay flat.
func dependencyGuard(fn *jsanalysis.Function, lookups int) *DependencyExpression {
	for _, stmt := range fn.Body.List {
		branch, ok := stmt.(*js.IfStmt)
		if !ok {
			continue
		}
		cond, ok := fn.Resolve(branch.Cond).(*js.UnaryExpr)
		if !ok || cond.Op != js.NotToken || !rejects(fn, branch.Body) {
			continue
		}
		parser := expressionParser{fn: fn, seen: map[dependencyKey]bool{}}
		root := parser.parse(cond.X, 0)
		if root != nil && len(parser.seen) == lookups {
			return root
		}
	}
	return nil
}

func rejects(fn *jsanalysis.Function, stmt js.IStmt) bool {
	switch s := stmt.(type) {
	case *js.BlockStmt:
		for _, child := range s.List {
			if _, decl := child.(*js.VarDecl); decl {
				continue
			}
			return rejects(fn, child)
		}
	case *js.IfStmt:
		return rejects(fn, s.Body) && rejects(fn, s.Else)
	case *js.ExprStmt:
		return rejectionCall(fn, s.Value)
	case *js.ReturnStmt:
		return rejectionCall(fn, s.Value)
	}
	return false
}

func rejectionCall(fn *jsanalysis.Function, value js.IExpr) bool {
	if call, ok := jsanalysis.Ungroup(value).(*js.CallExpr); ok {
		path := fn.Path(call.X)
		return path == "ctx.deny" || path == "ctx.violate"
	}
	return false
}

type expressionParser struct {
	fn   *jsanalysis.Function
	seen map[dependencyKey]bool
}

func (p *expressionParser) parse(expr js.IExpr, depth int) *DependencyExpression {
	if depth > 16 {
		return nil
	}
	switch x := p.fn.Resolve(expr).(type) {
	case *js.BinaryExpr:
		return p.parseGroup(x, depth)
	case *js.CallExpr:
		return p.parseRequirement(x)
	}
	return nil
}

func (p *expressionParser) parseGroup(x *js.BinaryExpr, depth int) *DependencyExpression {
	if x.Op != js.AndToken && x.Op != js.OrToken {
		return nil
	}
	op := "and"
	if x.Op == js.OrToken {
		op = "or"
	}
	node := &DependencyExpression{Op: op}
	for _, operand := range []js.IExpr{x.X, x.Y} {
		child := p.parse(operand, depth+1)
		if child == nil {
			return nil
		}
		if child.Op == op {
			node.Children = append(node.Children, child.Children...)
		} else {
			node.Children = append(node.Children, child)
		}
	}
	return node
}

func (p *expressionParser) parseRequirement(x *js.CallExpr) *DependencyExpression {
	path := p.fn.Path(x.X)
	if (path != "ctx.require.has" && path != "ctx.require.succeeded") || len(x.Args.List) != 1 || x.Args.List[0].Rest {
		return nil
	}
	name, ok := jsanalysis.String(p.fn.Resolve(x.Args.List[0].Value))
	condition := strings.TrimPrefix(path, "ctx.require.")
	key := dependencyKey{name, condition}
	if !ok || name == "" || p.seen[key] {
		return nil
	}
	p.seen[key] = true
	return &DependencyExpression{Op: condition, StepName: name}
}

// Inspect the enclosing module lazily and once per compilation. Callbacks
// extracted from QuickJS retain names, but not the module's symbol table.
type ruleModule struct {
	profiles bool
	names    map[string]*js.Var
	helpers  map[*js.Var]js.IExpr
}

func (m ruleModule) helper(id *js.Var) js.IExpr {
	// The stringified check refers to unresolved names. Further helper
	// calls use the exact declaration in the parsed module.
	if id.Decl == js.NoDecl {
		id = m.names[string(id.Name())]
	}
	return m.helpers[id]
}

func inspectRuleModule(code string) ruleModule {
	ast, err := jsanalysis.ParseModule(code)
	if err != nil {
		return ruleModule{profiles: true}
	}
	m := ruleModule{names: map[string]*js.Var{}, helpers: map[*js.Var]js.IExpr{}}
	m.indexHelpers(ast)
	jsanalysis.Inspect(ast, func(n js.INode) bool {
		if m.profiles {
			return false
		}
		switch x := n.(type) {
		case *js.DotExpr:
			m.profiles = x.Y.String() == "profiles"
		case *js.BindingObjectItem:
			m.profiles = jsanalysis.BindingKey(*x) == "profiles"
		case *js.Property:
			m.profiles = jsanalysis.PropertyName(x.Name) == "profiles"
		case *js.LiteralExpr, *js.TemplateExpr:
			name, _ := jsanalysis.String(n.(js.IExpr))
			m.profiles = name == "profiles"
		}
		return !m.profiles
	})
	return m
}

func (m ruleModule) indexHelpers(ast *js.AST) {
	add := func(id *js.Var, value js.IExpr) {
		id = jsanalysis.Symbol(id)
		m.names[string(id.Name())] = id
		m.helpers[id] = value
	}
	for _, stmt := range ast.List {
		switch x := stmt.(type) {
		case *js.FuncDecl:
			if x.Name != nil {
				add(x.Name, x)
			}
		case *js.VarDecl:
			for _, item := range x.List {
				if id, ok := item.Binding.(*js.Var); ok {
					add(id, item.Default)
				}
			}
		}
	}
}
