// Package jsanalysis inspects compiled JavaScript without executing it.
// It follows the first parameter of SDK callbacks and simple aliases.
package jsanalysis

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/tdewolff/parse/v2"
	"github.com/tdewolff/parse/v2/js"
)

// Function keeps symbols scoped by declaration, so a shadowing declaration or
// an unrelated object with a familiar method name cannot match a context call.
type Function struct {
	Params    *js.Params
	Body      *js.BlockStmt
	paths     map[*js.Var]string
	constants map[*js.Var]js.IExpr
}

// ParseFunction accepts the forms returned by Function.prototype.toString,
// including object methods, normal functions and arrows.
func ParseFunction(source string) (*Function, error) {
	expr, err := parseExpression(source)
	if err != nil {
		obj, methodErr := parseExpression("{" + source + "}")
		if methodErr != nil {
			return nil, err
		}
		o, ok := obj.(*js.ObjectExpr)
		if !ok || len(o.List) != 1 {
			return nil, err
		}
		expr = o.List[0].Value
	}
	return Callback(expr)
}

// Callback binds the first parameter of a parsed callback to the SDK context.
func Callback(expr js.IExpr) (*Function, error) {
	f := &Function{paths: map[*js.Var]string{}, constants: map[*js.Var]js.IExpr{}}
	switch fn := expr.(type) {
	case *js.MethodDecl:
		f.Params, f.Body = &fn.Params, &fn.Body
	case *js.FuncDecl:
		f.Params, f.Body = &fn.Params, &fn.Body
	case *js.ArrowFunc:
		f.Params, f.Body = &fn.Params, &fn.Body
	default:
		return nil, errors.New("expected a JavaScript callback")
	}
	if len(f.Params.List) > 0 {
		f.bind(f.Params.List[0].Binding, "ctx")
	}
	Walk(f.Body, f.indexLocal)
	return f, nil
}

func (f *Function) indexLocal(node js.INode) {
	if local, ok := node.(*js.FuncDecl); ok && local.Name != nil {
		f.constants[Symbol(local.Name)] = local
	}
	decl, ok := node.(*js.VarDecl)
	if !ok {
		return
	}
	for _, item := range decl.List {
		if id, ok := item.Binding.(*js.Var); ok && decl.TokenType == js.ConstToken {
			f.constants[Symbol(id)] = item.Default
		}
		if path := f.Path(item.Default); path != "" {
			f.bind(item.Binding, path)
		}
	}
}

func parseExpression(s string) (js.IExpr, error) {
	ast, err := js.Parse(parse.NewInputString("("+s+"\n)"), js.Options{})
	if err != nil {
		return nil, err
	}
	if len(ast.List) == 1 {
		if stmt, ok := ast.List[0].(*js.ExprStmt); ok {
			return Ungroup(stmt.Value), nil
		}
	}
	return nil, errors.New("expected one JavaScript expression")
}

// Symbol follows references to the same lexical declaration.
func Symbol(v *js.Var) *js.Var {
	for v.Link != nil {
		v = v.Link
	}
	return v
}

// BindingKey returns the property selected by an object binding, including shorthand.
func BindingKey(item js.BindingObjectItem) string {
	if item.Key == nil {
		if v, ok := item.Value.Binding.(*js.Var); ok {
			return string(v.Name())
		}
	}
	return PropertyName(item.Key)
}

func (f *Function) bind(binding js.IBinding, path string) {
	switch b := binding.(type) {
	case *js.Var:
		f.paths[Symbol(b)] = path
	case *js.BindingObject:
		if b.Rest != nil {
			f.bind(b.Rest, path)
		}
		for _, item := range b.List {
			key := BindingKey(item)
			if key != "" && !strings.Contains(key, ".") {
				f.bind(item.Value.Binding, path+"."+key)
			}
		}
	}
}

// Path returns a statically resolved property of the first parameter,
// e.g. "ctx.thread.has", or "" for an unrecognised receiver.
func (f *Function) Path(expr js.IExpr) string {
	switch x := Ungroup(expr).(type) {
	case *js.Var:
		return f.paths[Symbol(x)]
	case *js.DotExpr:
		if parent := f.Path(x.X); parent != "" {
			return parent + "." + x.Y.String()
		}
	case *js.IndexExpr:
		if key, ok := String(x.Y); ok && !strings.Contains(key, ".") {
			if parent := f.Path(x.X); parent != "" {
				return parent + "." + key
			}
		}
	}
	return ""
}

// Resolve follows simple immutable bindings only. Bound expansion for cycles.
func (f *Function) Resolve(expr js.IExpr) js.IExpr {
	for range 16 {
		expr = Ungroup(expr)
		id, ok := expr.(*js.Var)
		if !ok {
			return expr
		}
		value, ok := f.constants[Symbol(id)]
		if !ok {
			return expr
		}
		expr = value
	}
	return nil
}

func Ungroup(expr js.IExpr) js.IExpr {
	for {
		group, ok := expr.(*js.GroupExpr)
		if !ok {
			return expr
		}
		expr = group.X
	}
}

func PropertyName(name *js.PropertyName) string {
	if name == nil {
		return ""
	}
	if name.Computed != nil {
		s, _ := String(name.Computed)
		return s
	}
	if name.Literal.TokenType == js.StringToken {
		s, _ := String(&name.Literal)
		return s
	}
	return string(name.Literal.Data)
}

// String reads literal arguments only. Never evaluate dynamic properties or
// interpolate templates while generating metadata.
func String(expr js.IExpr) (string, bool) {
	var data []byte
	switch x := Ungroup(expr).(type) {
	case *js.LiteralExpr:
		if x.TokenType != js.StringToken {
			return "", false
		}
		data = x.Data
	case *js.TemplateExpr:
		if x.Tag != nil || len(x.List) > 0 {
			return "", false
		}
		data = x.Tail
	default:
		return "", false
	}
	return decodeString(data)
}

func decodeString(data []byte) (string, bool) {
	if len(data) < 2 {
		return "", false
	}
	raw := string(data[1 : len(data)-1])
	if !strings.Contains(raw, "\\") {
		return raw, true
	}
	var decoded string
	if data[0] == '"' && json.Unmarshal(data, &decoded) == nil {
		return decoded, true
	}
	var b strings.Builder
	for len(raw) > 0 {
		ch, _, rest, err := strconv.UnquoteChar(raw, data[0])
		if err != nil {
			return "", false
		}
		b.WriteRune(ch)
		raw = rest
	}
	return b.String(), true
}

type visitor func(js.INode) bool

func (v visitor) Enter(n js.INode) js.IVisitor {
	if !v(n) {
		return nil
	}
	// js.Walk normally visits an if's body before its condition.
	if branch, ok := n.(*js.IfStmt); ok {
		js.Walk(v, branch.Cond)
		js.Walk(v, branch.Body)
		js.Walk(v, branch.Else)
		return nil
	}
	return v
}
func (visitor) Exit(js.INode) {}

// Inspect walks a subtree, skipping descendants when visit returns false.
func Inspect(root js.INode, visit func(js.INode) bool) { js.Walk(visitor(visit), root) }

func Walk(root js.INode, visit func(js.INode)) {
	Inspect(root, func(node js.INode) bool { visit(node); return true })
}

// ParseModule inspects JavaScript modules or compiled CommonJS without running code.
func ParseModule(source string) (*js.AST, error) {
	return js.Parse(parse.NewInputString(source), js.Options{})
}

// ContextHelper resolves a named or inline helper called with the
// callback context. The first argument must be the context itself.
func (f *Function) ContextHelper(call *js.CallExpr, external func(*js.Var) js.IExpr) js.IExpr {
	if len(call.Args.List) == 0 || call.Args.List[0].Rest || f.Path(call.Args.List[0].Value) != "ctx" {
		return nil
	}
	helper := f.Resolve(call.X)
	if id, ok := helper.(*js.Var); ok && external != nil {
		return external(Symbol(id))
	}
	return helper
}

// WalkCalls includes named helpers that directly receive the context as
// their first argument. Only unresolved outer symbols may refer to module
// declarations. A worklist avoids recursion through circular helper calls.
func (f *Function) WalkCalls(external func(*js.Var) js.IExpr, visit func(*Function, *js.CallExpr)) {
	pending := []*Function{f}
	seen := map[js.IExpr]bool{}
	for len(pending) > 0 {
		current := pending[0]
		pending = pending[1:]
		Walk(current.Body, func(n js.INode) {
			call, ok := n.(*js.CallExpr)
			if !ok {
				return
			}
			visit(current, call)
			helper := current.ContextHelper(call, external)
			if helper == nil || seen[helper] {
				return
			}
			seen[helper] = true
			next, err := Callback(helper)
			if err == nil {
				// The outer AST already indexed these declarations. Helper
				// bodies from a separate module have their own symbols.
				if external == nil {
					next.constants = f.constants
				}
				pending = append(pending, next)
			}
		})
	}
}
