package job

import (
	"regexp"
	"strings"
)

var (
	reStepCall  = regexp.MustCompile(`\.step\s*(?:<[^>{}()]*>)?\s*\(\s*["']([^"']+)["']`)
	reFusedCall = regexp.MustCompile(`\.fused\s*(?:<[^>{}()]*>)?\s*\(\s*["']([^"']+)["']`)
)

// ExtractDeclaredSteps statically scans compiled JS (or TS source) for literal
// `ctx.step("...", ...)` calls and returns unique step names in order of appearance.
func ExtractDeclaredSteps(code string) []string {
	return extractUniqueLiteralArg(code, reStepCall)
}

// ExtractDeclaredFusedOps statically scans compiled JS (or TS source) for literal
// `ctx.fused("...", ...)` calls and returns unique operation names in order of appearance.
func ExtractDeclaredFusedOps(code string) []string {
	return extractUniqueLiteralArg(code, reFusedCall)
}

func extractUniqueLiteralArg(code string, re *regexp.Regexp) []string {
	stripped := stripJSComments(code)
	matches := re.FindAllStringSubmatch(stripped, -1)
	seen := make(map[string]bool, len(matches))
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		if len(m) < 2 {
			continue
		}
		name := strings.TrimSpace(m[1])
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

// stripJSComments removes // line and /* ... */ block comments while preserving string literals.
func stripJSComments(src string) string {
	var b strings.Builder
	b.Grow(len(src))
	n := len(src)
	for i := 0; i < n; {
		c := src[i]
		if c == '"' || c == '\'' || c == '`' {
			i = copyJSStringLiteral(src, i, &b)
			continue
		}
		if c == '/' && i+1 < n {
			if src[i+1] == '/' {
				i = skipJSLineComment(src, i+2)
				continue
			}
			if src[i+1] == '*' {
				i = skipJSBlockComment(src, i+2)
				b.WriteByte(' ')
				continue
			}
		}
		b.WriteByte(c)
		i++
	}
	return b.String()
}

func copyJSStringLiteral(src string, start int, b *strings.Builder) int {
	quote := src[start]
	b.WriteByte(quote)
	i := start + 1
	for i < len(src) {
		ch := src[i]
		b.WriteByte(ch)
		i++
		if ch == '\\' && i < len(src) {
			b.WriteByte(src[i])
			i++
			continue
		}
		if ch == quote {
			break
		}
	}
	return i
}

func skipJSLineComment(src string, i int) int {
	for i < len(src) && src[i] != '\n' {
		i++
	}
	return i
}

func skipJSBlockComment(src string, i int) int {
	for i+1 < len(src) && !(src[i] == '*' && src[i+1] == '/') {
		i++
	}
	if i+1 < len(src) {
		i += 2
	}
	return i
}
