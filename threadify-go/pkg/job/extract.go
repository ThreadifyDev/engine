package job

import (
	"strings"

	"github.com/evanw/esbuild/pkg/api"
	"github.com/tdewolff/parse/v2/js"
	"github.com/threadify/engine/pkg/jsanalysis"
)

// ExtractDeclaredSteps returns literal job step names in source order.
func ExtractDeclaredSteps(code string) []string {
	steps, _ := declarations(jobSource(code))
	return steps
}

// ExtractDeclaredFusedOps also accepts TypeScript for source-only graph previews.
func ExtractDeclaredFusedOps(code string) []string {
	_, ops := declarations(jobSource(code))
	return ops
}

// GraphFusedOps uses existing compiled code whenever available. Do not
// transpile every job on every graph or thread comparison request.
func GraphFusedOps(compiled, source string) []string {
	fn := jobCallback(compiled)
	if fn == nil && source != "" {
		fn = jobSource(source)
	}
	_, ops := declarations(fn)
	return ops
}

func jobCallback(code string) *jsanalysis.Function {
	return jsanalysis.DefinitionCallback(code, "@threadify/jobs", "job", "run")
}

func jobSource(code string) *jsanalysis.Function {
	res := api.Transform(code, api.TransformOptions{Loader: api.LoaderTS, Format: api.FormatCommonJS, Target: api.ES2020, LogLevel: api.LogLevelSilent})
	if len(res.Errors) > 0 {
		return nil
	}
	code = string(res.Code)
	if fn := jobCallback(code); fn != nil {
		return fn
	}
	// The standalone extractors also accept a snippet of a run body.
	fn, _ := jsanalysis.ParseFunction("async function(ctx){" + code + "\n}")
	return fn
}

func declarations(fn *jsanalysis.Function) ([]string, []string) {
	steps, ops := []string{}, []string{}
	if fn == nil {
		return steps, ops
	}
	seen := map[[2]string]bool{}
	fn.WalkCalls(nil, func(fn *jsanalysis.Function, call *js.CallExpr) {
		if len(call.Args.List) == 0 || call.Args.List[0].Rest {
			return
		}
		path := fn.Path(call.X)
		if path != "ctx.step" && path != "ctx.fused" {
			return
		}
		value, _ := jsanalysis.String(fn.Resolve(call.Args.List[0].Value))
		name := strings.TrimSpace(value)
		key := [2]string{path, name}
		if name == "" || seen[key] {
			return
		}
		seen[key] = true
		if path == "ctx.step" {
			steps = append(steps, name)
		} else {
			ops = append(ops, name)
		}
	})
	return steps, ops
}
