package jsanalysis

import "github.com/tdewolff/parse/v2/js"

// DefinitionCallback finds the run or handle method on an SDK definition.
func DefinitionCallback(code, sdk, factory, field string) *Function {
	ast, err := ParseModule(code)
	if err != nil {
		return nil
	}
	module := &Function{Body: &ast.BlockStmt, paths: map[*js.Var]string{}, constants: map[*js.Var]js.IExpr{}}
	var options []js.IExpr
	Walk(ast, func(n js.INode) {
		switch x := n.(type) {
		case *js.VarDecl:
			// esbuild can lower module-level const to var when bundling.
			if x.TokenType != js.ConstToken && (x.TokenType != js.VarToken || x.Scope.Parent != nil) {
				return
			}
			for _, item := range x.List {
				if id, ok := item.Binding.(*js.Var); ok {
					module.constants[Symbol(id)] = item.Default
				}
				if call, ok := item.Default.(*js.CallExpr); ok && isRequire(call, sdk) {
					module.bind(item.Binding, "sdk")
				} else if path := module.Path(item.Default); path != "" {
					module.bind(item.Binding, path)
				}
			}
		case *js.FuncDecl:
			if x.Name != nil {
				module.constants[Symbol(x.Name)] = x
			}
		case *js.CallExpr:
			if len(x.Args.List) < 2 {
				return
			}
			callee := Ungroup(x.X)
			if seq, ok := callee.(*js.CommaExpr); ok {
				callee = seq.List[len(seq.List)-1]
			}
			id, bare := callee.(*js.Var)
			if member, ok := callee.(*js.DotExpr); ok && member.Y.String() == factory {
				if req, ok := member.X.(*js.CallExpr); ok && isRequire(req, sdk) {
					options = append(options, x.Args.List[1].Value)
					return
				}
			}
			if module.Path(callee) == "sdk."+factory || (bare && string(id.Name()) == factory && Symbol(id).Decl == js.NoDecl) {
				options = append(options, x.Args.List[1].Value)
			}
		}
	})
	for _, opt := range options {
		obj, ok := module.Resolve(opt).(*js.ObjectExpr)
		if !ok {
			continue
		}
		for _, prop := range obj.List {
			key := PropertyName(prop.Name)
			if method, ok := prop.Value.(*js.MethodDecl); ok {
				key = PropertyName(&method.Name.PropertyName)
			}
			if key != field {
				continue
			}
			if fn, err := Callback(module.Resolve(prop.Value)); err == nil {
				fn.constants = module.constants
				return fn
			}
		}
	}
	return nil
}

func isRequire(call *js.CallExpr, sdk string) bool {
	id, ok := call.X.(*js.Var)
	if !ok || string(id.Name()) != "require" || len(call.Args.List) != 1 {
		return false
	}
	name, _ := String(call.Args.List[0].Value)
	return name == sdk
}
