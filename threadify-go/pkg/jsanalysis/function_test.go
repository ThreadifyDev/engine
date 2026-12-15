package jsanalysis

import (
	"slices"
	"testing"

	"github.com/tdewolff/parse/v2/js"
)

func TestCallbackPaths(t *testing.T) {
	for _, source := range []string{
		`check(ctx){ctx.thread.has("A");ctx.next("B")}`,
		`function check({thread:t, next:send}){t.has("A");send("B")}`,
		`({thread,next})=>{if(thread.has("A"))next("B")}`,
		`function(ctx){const {thread:{has}, next}=ctx;has("A");next("B")}`,
		`ctx=>{const t=ctx.thread;t["has"]("A");ctx.next("B");{const ctx={};ctx.next("C")}}`,
	} {
		fn, err := ParseFunction(source)
		if err != nil {
			t.Fatal(source, err)
		}
		var got []string
		Walk(fn.Body, func(n js.INode) {
			if call, ok := n.(*js.CallExpr); ok {
				if path := fn.Path(call.X); path != "" {
					got = append(got, path)
				}
			}
		})
		if !slices.Equal(got, []string{"ctx.thread.has", "ctx.next"}) {
			t.Errorf("%s: %v", source, got)
		}
	}
}

func TestLiteralNames(t *testing.T) {
	for in, want := range map[string]string{`"order"`: "order", `'can\'t'`: "can't", `"a\u0020b"`: "a b", "\u0060fixed\u0060": "fixed", "\u0060dynamic ${key}\u0060": "", "x": ""} {
		expr, err := parseExpression(in)
		if err != nil {
			t.Fatal(err)
		}
		if got, ok := String(expr); got != want || ok != (want != "") {
			t.Errorf("String(%s): %q, %v", in, got, ok)
		}
	}
}
