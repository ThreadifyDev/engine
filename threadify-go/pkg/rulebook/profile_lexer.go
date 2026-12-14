package rulebook

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

type tokKind uint8

const (
	tokEOF tokKind = iota
	tokIdent
	tokString // string literal or plain template literal without ${...}
	tokPunct
	tokOther // number, regex, or interpolated template segment
)

type jsTok struct {
	kind tokKind
	val  string
	line int
}

func (t jsTok) isPunct(value string) bool { return t.kind == tokPunct && t.val == value }
func (t jsTok) isIdent(value string) bool { return t.kind == tokIdent && t.val == value }

type jsLexer struct {
	src            string
	pos, line      int
	tokens         []jsTok
	braces         int
	templateDepths []int
}

func lexJS(src string) ([]jsTok, error) {
	l := jsLexer{src: src, line: 1}
	for l.pos < len(src) {
		if err := l.scanToken(); err != nil {
			return nil, err
		}
	}
	return append(l.tokens, jsTok{kind: tokEOF, line: l.line}), nil
}

func (l *jsLexer) emit(kind tokKind, val string, line int) {
	l.tokens = append(l.tokens, jsTok{kind: kind, val: val, line: line})
}

func (l *jsLexer) scanToken() error {
	switch c := l.src[l.pos]; c {
	case ' ', '\t', '\r', '\f', '\v':
		l.pos++
	case '\n':
		l.pos++
		l.line++
	case '/':
		l.scanSlash()
	case '"', '\'':
		return l.scanString(c)
	case '`':
		l.pos++
		return l.scanTemplate(false)
	case '}':
		if l.endsInterpolation() {
			l.templateDepths = l.templateDepths[:len(l.templateDepths)-1]
			l.braces--
			l.pos++
			return l.scanTemplate(true)
		}
		l.scanPunct()
	default:
		l.scanWordOrPunct()
	}
	return nil
}

func (l *jsLexer) scanWordOrPunct() {
	start := l.pos
	if c := l.src[start]; c >= '0' && c <= '9' {
		for l.pos < len(l.src) && (isIdentPart(rune(l.src[l.pos])) || l.src[l.pos] == '.') {
			l.pos++
		}
		l.emit(tokOther, "", l.line)
		return
	}
	if r, size := utf8.DecodeRuneInString(l.src[start:]); isIdentStart(r) {
		l.pos += size
		for l.pos < len(l.src) {
			r, size = utf8.DecodeRuneInString(l.src[l.pos:])
			if !isIdentPart(r) {
				break
			}
			l.pos += size
		}
		l.emit(tokIdent, l.src[start:l.pos], l.line)
		return
	}
	l.scanPunct()
}

func (l *jsLexer) scanPunct() {
	p := matchPunct(l.src[l.pos:])
	if p == "{" {
		l.braces++
	} else if p == "}" && l.braces > 0 {
		l.braces--
	}
	l.emit(tokPunct, p, l.line)
	l.pos += len(p)
}

func (l *jsLexer) scanSlash() {
	rest := l.src[l.pos:]
	switch {
	case strings.HasPrefix(rest, "//"):
		for l.pos < len(l.src) && l.src[l.pos] != '\n' {
			l.pos++
		}
	case strings.HasPrefix(rest, "/*"):
		l.pos += 2
		for l.pos+1 < len(l.src) && !strings.HasPrefix(l.src[l.pos:], "*/") {
			if l.src[l.pos] == '\n' {
				l.line++
			}
			l.pos++
		}
		l.pos += 2
	case canStartRegex(l.tokens):
		l.scanRegex()
	default:
		l.scanPunct()
	}
}

func canStartRegex(toks []jsTok) bool {
	if len(toks) == 0 {
		return true
	}
	prev := toks[len(toks)-1]
	switch prev.kind {
	case tokOther, tokString:
		return false
	case tokIdent:
		switch prev.val {
		case "return", "throw", "case", "typeof", "void", "delete", "in", "instanceof", "of", "new", "else", "do":
			return true
		}
		return false
	}
	return prev.val != ")" && prev.val != "]" && prev.val != "++" && prev.val != "--"
}

func (l *jsLexer) scanRegex() {
	l.pos++
	inClass := false
	for l.pos < len(l.src) {
		c := l.src[l.pos]
		l.pos++
		switch c {
		case '\\':
			l.pos++
		case '[':
			inClass = true
		case ']':
			inClass = false
		case '/':
			if inClass {
				continue
			}
			for l.pos < len(l.src) && isIdentPart(rune(l.src[l.pos])) {
				l.pos++
			}
			l.emit(tokOther, "", l.line)
			return
		}
	}
	l.emit(tokOther, "", l.line)
}

func (l *jsLexer) copyLiteralByte(buf *strings.Builder) {
	c := l.src[l.pos]
	l.pos++
	if c == '\\' && l.pos < len(l.src) {
		c = unescapeByte(l.src[l.pos])
		l.pos++
	}
	buf.WriteByte(c)
}

func (l *jsLexer) scanString(quote byte) error {
	l.pos++
	var buf strings.Builder
	for l.pos < len(l.src) && l.src[l.pos] != quote {
		l.copyLiteralByte(&buf)
	}
	if l.pos >= len(l.src) {
		return fmt.Errorf("unterminated string literal")
	}
	l.pos++
	l.emit(tokString, buf.String(), l.line)
	return nil
}

func (l *jsLexer) endsInterpolation() bool {
	n := len(l.templateDepths)
	return n > 0 && l.braces == l.templateDepths[n-1]
}

// Only a template with no substitutions can be used as a literal profile key.
func (l *jsLexer) scanTemplate(continuation bool) error {
	var buf strings.Builder
	startLine := l.line
	for l.pos < len(l.src) {
		switch l.src[l.pos] {
		case '\n':
			l.line++
		case '`':
			l.pos++
			kind := tokString
			if continuation {
				kind = tokOther
			}
			l.emit(kind, buf.String(), startLine)
			return nil
		case '$':
			if strings.HasPrefix(l.src[l.pos:], "${") {
				l.pos += 2
				l.braces++
				l.templateDepths = append(l.templateDepths, l.braces)
				l.emit(tokOther, "`${", startLine)
				return nil
			}
		}
		l.copyLiteralByte(&buf)
	}
	return fmt.Errorf("unterminated template literal")
}

func matchPunct(s string) string {
	for _, p := range []string{"===", "!==", "...", "?.", "=>", "==", "!=", "<=", ">=", "&&", "||", "??", "++", "--", "+=", "-=", "*=", "/=", "%="} {
		if strings.HasPrefix(s, p) {
			return p
		}
	}
	return s[:1]
}

func unescapeByte(c byte) byte {
	switch c {
	case 'n':
		return '\n'
	case 'r':
		return '\r'
	case 't':
		return '\t'
	default:
		return c
	}
}

func isIdentStart(r rune) bool { return r == '_' || r == '$' || unicode.IsLetter(r) }
func isIdentPart(r rune) bool  { return isIdentStart(r) || unicode.IsDigit(r) }
