package mcpskills

import (
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSDKGuidanceCapabilityParity(t *testing.T) {
	cat, err := Load()
	require.NoError(t, err)

	jsOnlyFiles := map[string]bool{
		"references/browser.md": true,
	}
	wantLangs := []struct {
		heading string
		fences  []string
	}{
		{heading: "## JavaScript / TypeScript", fences: []string{"```ts", "```js"}},
		{heading: "## Python", fences: []string{"```python"}},
		{heading: "## Go", fences: []string{"```go"}},
	}

	checked := 0
	for _, f := range cat.Files {
		if f.SkillName != "sdk-guidance" || !strings.HasPrefix(f.RelPath, "references/") || !strings.HasSuffix(f.RelPath, ".md") {
			continue
		}
		if jsOnlyFiles[f.RelPath] {
			require.Contains(t, string(f.Content), "```ts", "%s must contain a TypeScript example", f.RelPath)
			continue
		}
		checked++
		body := strings.ReplaceAll(string(f.Content), "\r\n", "\n")
		for _, lang := range wantLangs {
			idx := strings.Index(body, lang.heading+"\n")
			require.GreaterOrEqual(t, idx, 0, "%s missing required language heading %q", f.RelPath, lang.heading)
			rest := body[idx+len(lang.heading)+1:]
			if next := strings.Index(rest, "\n## "); next >= 0 {
				rest = rest[:next]
			}
			hasFence := false
			for _, fence := range lang.fences {
				if strings.Contains(rest, fence) {
					hasFence = true
					break
				}
			}
			require.True(t, hasFence, "%s section %q must contain a code block (%v)", f.RelPath, lang.heading, lang.fences)
		}
	}
	require.GreaterOrEqual(t, checked, 5, "expected at least 5 multi-language capability files under sdk-guidance/references")
}

func TestSDKGuidanceCodeBlockAPIsExistInStubs(t *testing.T) {
	cat, err := Load()
	require.NoError(t, err)

	tsStub := string(cat.FilesByURI["skill://sdk-guidance/references/types-typescript.d.ts"].Content)
	pyStub := string(cat.FilesByURI["skill://sdk-guidance/references/types-python.pyi"].Content)
	goStub := string(cat.FilesByURI["skill://sdk-guidance/references/types-go.txt"].Content)

	tsCallRe := regexp.MustCompile(`\b(?:conn|thread|ctx|child|grant|capture|Threadify|ThreadifyBrowser)\.([A-Za-z_][A-Za-z0-9_]*)\b`)
	tsImportRe := regexp.MustCompile(`import\s*\{([^}]+)\}\s*from\s*['"]@threadify/sdk(?:/browser)?['"]`)
	pyCallRe := regexp.MustCompile(`\b(?:conn|thread|ctx|child|grant|Threadify)\.([A-Za-z_][A-Za-z0-9_]*)\b`)
	pyImportRe := regexp.MustCompile(`from\s+threadify\s+import\s+([^\n]+)`)
	goCallRe := regexp.MustCompile(`\b(?:conn|thread|step|child|grant|ctx)\.([A-Z][A-Za-z0-9_]*)\b`)
	goPkgRe := regexp.MustCompile(`\bthreadify\.([A-Z][A-Za-z0-9_]*)\b`)

	// Context.Context stdlib methods or common non-SDK properties on ctx in Go/TS/Python.
	ignoreIdent := map[string]bool{
		"Context": true, // Go TriggeredStepContext.Context() or standard ctx.Context()
	}

	tsChecked, pyChecked, goChecked := 0, 0, 0
	for _, f := range cat.Files {
		if f.SkillName != "sdk-guidance" || !strings.HasSuffix(f.RelPath, ".md") {
			continue
		}
		for _, block := range extractFencedBlocks(string(f.Content)) {
			switch block.lang {
			case "ts", "js", "typescript", "javascript":
				for _, m := range tsCallRe.FindAllStringSubmatch(block.code, -1) {
					name := m[1]
					require.True(t, stubDefinesIdentifier(tsStub, name),
						"%s (TS block): SDK identifier %q not found in types-typescript.d.ts", f.RelPath, name)
					tsChecked++
				}
				for _, m := range tsImportRe.FindAllStringSubmatch(block.code, -1) {
					for _, sym := range splitImportList(m[1]) {
						require.True(t, stubDefinesIdentifier(tsStub, sym),
							"%s (TS import): SDK symbol %q not found in types-typescript.d.ts", f.RelPath, sym)
						tsChecked++
					}
				}
			case "python", "py":
				for _, m := range pyCallRe.FindAllStringSubmatch(block.code, -1) {
					name := m[1]
					require.True(t, stubDefinesIdentifier(pyStub, name),
						"%s (Python block): SDK identifier %q not found in types-python.pyi", f.RelPath, name)
					pyChecked++
				}
				for _, m := range pyImportRe.FindAllStringSubmatch(block.code, -1) {
					for _, sym := range splitImportList(m[1]) {
						require.True(t, stubDefinesIdentifier(pyStub, sym),
							"%s (Python import): SDK symbol %q not found in types-python.pyi", f.RelPath, sym)
						pyChecked++
					}
				}
			case "go":
				for _, re := range []*regexp.Regexp{goCallRe, goPkgRe} {
					for _, m := range re.FindAllStringSubmatch(block.code, -1) {
						name := m[1]
						if ignoreIdent[name] {
							continue
						}
						require.True(t, stubDefinesIdentifier(goStub, name),
							"%s (Go block): SDK identifier %q not found in types-go.txt", f.RelPath, name)
						goChecked++
					}
				}
			}
		}
	}
	require.Greater(t, tsChecked, 10, "expected TS SDK API checks")
	require.Greater(t, pyChecked, 10, "expected Python SDK API checks")
	require.Greater(t, goChecked, 10, "expected Go SDK API checks")
}

type fencedBlock struct {
	lang string
	code string
}

func extractFencedBlocks(md string) []fencedBlock {
	lines := strings.Split(strings.ReplaceAll(md, "\r\n", "\n"), "\n")
	var blocks []fencedBlock
	inFence := false
	lang := ""
	var buf []string
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !inFence && strings.HasPrefix(trimmed, "```") {
			inFence = true
			lang = strings.ToLower(strings.Fields(strings.TrimPrefix(trimmed, "```") + " ")[0])
			buf = nil
			continue
		}
		if inFence && strings.HasPrefix(trimmed, "```") {
			blocks = append(blocks, fencedBlock{lang: lang, code: strings.Join(buf, "\n")})
			inFence = false
			lang = ""
			buf = nil
			continue
		}
		if inFence {
			buf = append(buf, line)
		}
	}
	return blocks
}

func splitImportList(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if idx := strings.Index(part, " as "); idx >= 0 {
			part = strings.TrimSpace(part[:idx])
		}
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

func stubDefinesIdentifier(stub, name string) bool {
	re := regexp.MustCompile(`\b` + regexp.QuoteMeta(name) + `\b`)
	return re.MatchString(stub)
}
