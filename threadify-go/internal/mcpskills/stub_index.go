package mcpskills

import (
	"path"
	"regexp"
	"strings"
)

var (
	stubVersionRe = regexp.MustCompile(`(?m)^(?://|#)\s*Generated from \S+\s+(v[0-9][^\s(]*)`)
	tsDeclRe      = regexp.MustCompile(`^export\s+(?:declare\s+)?(?:class|interface|type|function|const)\s+([A-Za-z_][A-Za-z0-9_]*)\b`)
	pyDeclRe      = regexp.MustCompile(`^(?:class|async\s+def|def)\s+([A-Za-z_][A-Za-z0-9_]*)\b`)
	pyTypeRe      = regexp.MustCompile(`^([A-Z][A-Za-z0-9_]*)\s*=`)
	goVarRe       = regexp.MustCompile(`^var\s+([A-Z][A-Za-z0-9_]*)\b`)
	goFuncRe      = regexp.MustCompile(`^func\s+([A-Z][A-Za-z0-9_]*)\b`)
	goTypeRe      = regexp.MustCompile(`^type\s+([A-Z][A-Za-z0-9_]*)\b`)
)

func isTypeStubFile(relPath string) bool {
	base := strings.ToLower(path.Base(relPath))
	if !strings.HasPrefix(base, "types-") {
		return false
	}
	return strings.HasSuffix(base, ".d.ts") ||
		strings.HasSuffix(base, ".pyi") ||
		strings.HasSuffix(base, ".txt")
}

func splitTypeStubSections(topic, relPath string, content []byte) []*Section {
	norm := strings.ReplaceAll(string(content), "\r\n", "\n")
	base := strings.ToLower(path.Base(relPath))
	prefix := topic + "/" + stubSlugPrefix(base)
	langTags := stubLanguageTags(base)
	version := extractStubVersion(norm)

	var decls []stubDecl
	switch {
	case strings.HasSuffix(base, ".d.ts"):
		decls = parseTypeScriptDecls(norm)
	case strings.HasSuffix(base, ".pyi"):
		decls = parsePythonDecls(norm)
	case strings.HasSuffix(base, ".txt"):
		decls = parseGoDocDecls(norm)
	}
	return buildStubSections(topic, prefix, relPath, langTags, version, decls)
}

func extractStubVersion(text string) string {
	m := stubVersionRe.FindStringSubmatch(text)
	if len(m) < 2 {
		return ""
	}
	return m[1]
}

type stubDecl struct {
	name string
	body string
}

func stubSlugPrefix(base string) string {
	for _, ext := range []string{".d.ts", ".pyi", ".txt"} {
		if strings.HasSuffix(base, ext) {
			return slugify(strings.TrimSuffix(base, ext))
		}
	}
	return slugify(base)
}

func stubLanguageTags(base string) string {
	switch {
	case strings.HasSuffix(base, ".d.ts"):
		return "typescript javascript js ts browser sdk types"
	case strings.HasSuffix(base, ".pyi"):
		return "python py sdk types"
	case strings.HasSuffix(base, ".txt"):
		return "go golang sdk types"
	default:
		return "sdk types"
	}
}

func buildStubSections(topic, prefix, filePath, langTags, version string, decls []stubDecl) []*Section {
	out := make([]*Section, 0, len(decls))
	for _, d := range decls {
		body := strings.TrimSpace(d.body)
		if body == "" || d.name == "" {
			continue
		}
		secID := prefix + "/" + slugify(d.name)
		out = append(out, &Section{
			ID:          secID,
			Topic:       topic,
			FilePath:    filePath,
			Heading:     d.name,
			HeadingPath: path.Base(filePath) + " > " + d.name,
			Level:       2,
			Content:     body,
			Size:        len(body),
			IsTypeStub:  true,
			StubVersion: version,
			headingLow:  strings.ToLower(topic + " " + secID + " " + d.name + " " + langTags),
			contentLow:  strings.ToLower(body),
			codeAPIRaw:  body,
			codeAPILow:  strings.ToLower(body),
		})
	}
	return out
}

func parseTypeScriptDecls(text string) []stubDecl {
	lines := strings.Split(text, "\n")
	var decls []stubDecl
	curName := ""
	var curLines []string

	flush := func() []string {
		if curName == "" {
			return nil
		}
		bodyLines, trailingDoc := peelTrailingComment(curLines)
		decls = append(decls, stubDecl{name: curName, body: strings.Join(bodyLines, "\n")})
		curName = ""
		curLines = nil
		return trailingDoc
	}

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if isTSBannerLine(trimmed) {
			flush()
			continue
		}
		if m := tsDeclRe.FindStringSubmatch(line); len(m) == 2 {
			leadingDoc := flush()
			curName = m[1]
			curLines = append(leadingDoc, line)
			continue
		}
		if curName != "" {
			curLines = append(curLines, line)
		}
	}
	flush()
	return decls
}

func isTSBannerLine(trimmed string) bool {
	return strings.HasPrefix(trimmed, "// ===") ||
		strings.HasPrefix(trimmed, "// Generated from") ||
		strings.HasPrefix(trimmed, "// Public surface") ||
		strings.HasPrefix(trimmed, "export default ")
}

func peelTrailingComment(lines []string) ([]string, []string) {
	end := len(lines)
	for end > 0 && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	start := end
	for start > 0 {
		t := strings.TrimSpace(lines[start-1])
		if strings.HasPrefix(t, "/**") || strings.HasPrefix(t, "*") || strings.HasPrefix(t, "//") {
			start--
			continue
		}
		break
	}
	if start == end || start == 0 {
		return lines[:end], nil
	}
	return lines[:start], append([]string(nil), lines[start:end]...)
}

func parsePythonDecls(text string) []stubDecl {
	lines := strings.Split(text, "\n")
	var decls []stubDecl
	var decorators []string
	curName := ""
	var curLines []string

	flush := func() {
		if curName != "" {
			decls = append(decls, stubDecl{name: curName, body: strings.Join(curLines, "\n")})
			curName = ""
			curLines = nil
		}
	}

	for _, line := range lines {
		if strings.HasPrefix(line, "@") {
			flush()
			decorators = append(decorators, line)
			continue
		}
		if name, ok := matchPythonTopLevel(line); ok {
			flush()
			curName = name
			curLines = append(decorators, line)
			decorators = nil
			continue
		}
		if curName != "" && (line == "" || strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")) {
			curLines = append(curLines, line)
			continue
		}
		flush()
		decorators = nil
	}
	flush()
	return decls
}

func matchPythonTopLevel(line string) (string, bool) {
	if m := pyDeclRe.FindStringSubmatch(line); len(m) == 2 {
		return m[1], true
	}
	if m := pyTypeRe.FindStringSubmatch(line); len(m) == 2 {
		return m[1], true
	}
	return "", false
}

func parseGoDocDecls(text string) []stubDecl {
	lines := strings.Split(text, "\n")
	var decls []stubDecl
	docSection := ""
	curName := ""
	var curLines []string

	flush := func() {
		if curName != "" {
			decls = append(decls, stubDecl{name: curName, body: strings.Join(curLines, "\n")})
			curName = ""
			curLines = nil
		}
	}

	for _, line := range lines {
		if line == "VARIABLES" || line == "FUNCTIONS" || line == "TYPES" {
			flush()
			docSection = line
			continue
		}
		if name, ok := matchGoDocTopLevel(docSection, line); ok {
			flush()
			curName = name
			curLines = []string{line}
			continue
		}
		if curName != "" {
			curLines = append(curLines, line)
		}
	}
	flush()
	return decls
}

func matchGoDocTopLevel(docSection, line string) (string, bool) {
	switch docSection {
	case "VARIABLES":
		if m := goVarRe.FindStringSubmatch(line); len(m) == 2 {
			return m[1], true
		}
	case "FUNCTIONS":
		if m := goFuncRe.FindStringSubmatch(line); len(m) == 2 {
			return m[1], true
		}
	case "TYPES":
		if m := goTypeRe.FindStringSubmatch(line); len(m) == 2 {
			return m[1], true
		}
	}
	return "", false
}
