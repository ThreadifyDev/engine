package rulebook

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// ProfileAllTimeKey is the snapshot window key used for `.allTime()` reads.
const ProfileAllTimeKey = "allTime"

// ProfileSnapshot maps [profileSlug][metricKey][windowOrAllTime] to a resolved metric count.
type ProfileSnapshot map[string]map[string]map[string]int64

// MatchedProfileRead identifies one statically declared profile read on a
// bundle member rule that matches a `before` step check.
type MatchedProfileRead struct {
	MemberKey       string
	Rulebook        string
	RulebookVersion int
	Rule            string
	Read            ProfileRead
}

// MatchingBeforeProfileReads collects all statically declared profile reads
// from bundle member rules whose `before` patterns match stepName.
func (b *Bundle) MatchingBeforeProfileReads(stepName string) []MatchedProfileRead {
	if b == nil {
		return nil
	}
	var out []MatchedProfileRead
	for _, m := range b.Members {
		if m.Rulebook == nil {
			continue
		}
		memberKey := m.Key()
		for _, r := range m.Rulebook.Rules {
			if len(r.ProfileReads) == 0 || !r.MatchesBefore(stepName) {
				continue
			}
			for _, dep := range r.ProfileReads {
				out = append(out, MatchedProfileRead{
					MemberKey:       memberKey,
					Rulebook:        m.Rulebook.Name,
					RulebookVersion: m.Version,
					Rule:            r.Name,
					Read:            dep,
				})
			}
		}
	}
	return out
}

// ProfileRead describes one statically extracted profile metric read in a rule's check().
// ProfileVersion, Refs, and ProfileTeamID are pinned when the rulebook version is published.
type ProfileRead struct {
	Profile        string   `json:"profile"`
	ProfileVersion int      `json:"profileVersion,omitempty"`
	Metric         string   `json:"metric"`
	Window         string   `json:"window,omitempty"`
	WindowMs       int64    `json:"windowMs,omitempty"`
	AllTime        bool     `json:"allTime,omitempty"`
	Refs           []string `json:"refs,omitempty"`
	ProfileTeamID  string   `json:"profileTeamId,omitempty"`
}

const (
	maxProfileWindowHours = 3650 * 24
	maxProfileWindowDays  = 3650
	hourMs                = int64(60 * 60 * 1000)
	dayMs                 = int64(24) * hourMs
)

// ParseProfileWindow validates a rolling profile window literal (positive integer
// hours or days, e.g. "24h" or "45d") and returns its normalized string and duration in ms.
func ParseProfileWindow(raw string) (string, int64, error) {
	s := strings.TrimSpace(raw)
	if len(s) < 2 || (s[len(s)-1] != 'h' && s[len(s)-1] != 'd') || s[0] == '0' {
		return "", 0, fmt.Errorf("invalid profile window %q (use positive hours or days, e.g. \"24h\" or \"45d\")", raw)
	}
	unit := s[len(s)-1]
	digits := s[:len(s)-1]
	if strings.Trim(digits, "0123456789") != "" {
		return "", 0, fmt.Errorf("invalid profile window %q (use positive integer hours or days, e.g. \"24h\" or \"45d\")", raw)
	}
	n, err := strconv.ParseInt(digits, 10, 64)
	if err != nil {
		return "", 0, fmt.Errorf("invalid profile window %q", raw)
	}
	limit, unitMs := int64(maxProfileWindowDays), dayMs
	if unit == 'h' {
		limit, unitMs = maxProfileWindowHours, hourMs
	}
	if n > limit {
		return "", 0, fmt.Errorf("profile window %q exceeds maximum of %d%c", raw, limit, unit)
	}
	return s, n * unitMs, nil
}

// ExtractRuleProfileReads statically parses a compiled rule's check function to
// extract literal profile reads and simple aliases while rejecting dynamic,
// escaping, or unsupported profile reads.
func ExtractRuleProfileReads(rule Rule, checkSource string, moduleSource ...string) ([]ProfileRead, error) {
	if strings.TrimSpace(checkSource) == "" {
		return nil, nil
	}
	toks, err := lexJS(checkSource)
	if err != nil {
		return nil, fmt.Errorf("rule %q: parse check function: %w", rule.Name, err)
	}
	ex := &profileExtractor{toks: toks}
	if err := ex.run(); err != nil {
		return nil, fmt.Errorf("rule %q: %w", rule.Name, err)
	}
	if ex.ctxEscaped && len(moduleSource) > 0 && moduleReferencesProfiles(moduleSource[0]) {
		return nil, fmt.Errorf("rule %q: passing rule context to a helper function while using profiles is not supported; read profiles directly inside check()", rule.Name)
	}
	if len(ex.reads) == 0 {
		return nil, nil
	}
	if !rule.SupportsProfileReads() {
		return nil, fmt.Errorf("rule %q: profile reads are currently only supported in before rules", rule.Name)
	}
	return dedupeAndSortProfileReads(ex.reads), nil
}

// SupportsProfileReads reports whether a rule runs exclusively before a step.
func (r Rule) SupportsProfileReads() bool {
	return len(r.Before) > 0 && len(r.On) == 0 && r.After == nil
}

func moduleReferencesProfiles(src string) bool {
	if !strings.Contains(src, "profiles") {
		return false
	}
	toks, err := lexJS(src)
	if err != nil {
		return true
	}
	for _, t := range toks {
		if (t.kind == tokIdent || t.kind == tokString) && t.val == "profiles" {
			return true
		}
	}
	return false
}

func dedupeAndSortProfileReads(in []ProfileRead) []ProfileRead {
	type key struct {
		profile, metric, window string
		allTime                 bool
	}
	seen := make(map[key]bool, len(in))
	out := make([]ProfileRead, 0, len(in))
	for _, r := range in {
		k := key{r.Profile, r.Metric, r.Window, r.AllTime}
		if !seen[k] {
			seen[k] = true
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Profile != out[j].Profile {
			return out[i].Profile < out[j].Profile
		}
		if out[i].Metric != out[j].Metric {
			return out[i].Metric < out[j].Metric
		}
		if out[i].AllTime != out[j].AllTime {
			return !out[i].AllTime && out[j].AllTime
		}
		return out[i].Window < out[j].Window
	})
	return out
}

// --- Scope-aware Linear Profile Extractor ---

type bindKind uint8

const (
	bindNone bindKind = iota
	bindOther
	bindCtx
	bindRoot
	bindProfile
	bindMetric
)

type profBind struct {
	kind         bindKind
	slug, metric string
}

func (b profBind) isProfileObj() bool {
	return b.kind == bindRoot || b.kind == bindProfile || b.kind == bindMetric
}

func (b profBind) tracked() bool { return b.kind == bindCtx || b.isProfileObj() }

type profileExtractor struct {
	toks       []jsTok
	pos        int
	scopes     []map[string]profBind
	reads      []ProfileRead
	ctxEscaped bool
}

func (e *profileExtractor) peek(off int) jsTok {
	if i := e.pos + off; i >= 0 && i < len(e.toks) {
		return e.toks[i]
	}
	return jsTok{kind: tokEOF}
}

func (e *profileExtractor) next() jsTok {
	t := e.peek(0)
	if e.pos < len(e.toks)-1 {
		e.pos++
	}
	return t
}

func (e *profileExtractor) eatPunct(p string) bool {
	if e.peek(0).isPunct(p) {
		e.pos++
		return true
	}
	return false
}

func (e *profileExtractor) pushScope() { e.scopes = append(e.scopes, map[string]profBind{}) }
func (e *profileExtractor) popScope() {
	if len(e.scopes) > 1 {
		e.scopes = e.scopes[:len(e.scopes)-1]
	}
}
func (e *profileExtractor) def(name string, b profBind) { e.scopes[len(e.scopes)-1][name] = b }

func (e *profileExtractor) lookup(name string) profBind {
	for i := len(e.scopes) - 1; i >= 0; i-- {
		if b, ok := e.scopes[i][name]; ok {
			return b
		}
	}
	return profBind{kind: bindOther}
}

func (e *profileExtractor) run() error {
	e.pushScope()
	if err := e.parseHeader(); err != nil {
		return err
	}
	return e.scanBody()
}

func (e *profileExtractor) parseHeader() error {
	if e.peek(0).isIdent("async") {
		e.pos++
	}
	first, next := e.peek(0), e.peek(1)
	switch {
	case first.isIdent("function"):
		e.pos++
		if e.peek(0).kind == tokIdent {
			e.pos++
		}
		return e.parseFirstParam()
	case first.kind == tokIdent && next.isPunct("("):
		e.pos++
		return e.parseFirstParam()
	case first.kind == tokIdent && next.isPunct("=>"):
		e.def(first.val, profBind{kind: bindCtx})
		e.pos += 2
		return nil
	case first.isPunct("("):
		if err := e.parseFirstParam(); err != nil {
			return err
		}
		e.eatPunct("=>")
		return nil
	default:
		return fmt.Errorf("could not parse check function signature")
	}
}

func (e *profileExtractor) parseFirstParam() error {
	if !e.eatPunct("(") {
		return fmt.Errorf("expected '(' in check parameters")
	}
	ctx := profBind{kind: bindCtx}
	if e.peek(0).kind == tokIdent {
		e.def(e.next().val, ctx)
	} else if e.peek(0).isPunct("{") {
		if err := e.bindDestructuring(ctx); err != nil {
			return err
		}
	}
	e.skipToClose("(", ")")
	return nil
}

func (e *profileExtractor) bindDestructuring(src profBind) error {
	if !e.eatPunct("{") {
		return fmt.Errorf("expected '{' in destructuring")
	}
	for e.peek(0).kind != tokEOF && !e.eatPunct("}") {
		if err := e.bindProperty(src); err != nil {
			return err
		}
		e.eatPunct(",")
	}
	return nil
}

func (e *profileExtractor) bindProperty(src profBind) error {
	switch {
	case e.eatPunct("..."):
		if src.isProfileObj() {
			return fmt.Errorf("rest destructuring on profiles is not supported")
		}
		if e.peek(0).kind == tokIdent {
			kind := bindOther
			if src.kind == bindCtx {
				kind = bindCtx
			}
			e.def(e.next().val, profBind{kind: kind})
		}
	case e.peek(0).isPunct("["):
		if src.tracked() {
			return fmt.Errorf("dynamic computed destructuring on profiles is not supported")
		}
		e.skipBalanced("[", "]")
		if e.eatPunct(":") && e.peek(0).kind == tokIdent {
			e.def(e.next().val, profBind{kind: bindOther})
		}
	default:
		return e.bindNamedProperty(src)
	}
	return nil
}

func (e *profileExtractor) bindNamedProperty(src profBind) error {
	key := e.next()
	if key.kind != tokIdent && key.kind != tokString {
		return fmt.Errorf("unexpected token %q in destructuring", key.val)
	}
	child, err := derivePropBind(src, key.val)
	if err != nil {
		return err
	}
	if e.eatPunct(":") {
		if err := e.bindPropertyTarget(child); err != nil {
			return err
		}
	} else if key.kind == tokIdent {
		e.def(key.val, child)
	}
	if e.eatPunct("=") {
		if child.isProfileObj() {
			return fmt.Errorf("default values on destructured profile bindings are not supported")
		}
		e.skipUntilStop()
	}
	return nil
}

func (e *profileExtractor) bindPropertyTarget(child profBind) error {
	if e.peek(0).isPunct("{") {
		return e.bindDestructuring(child)
	}
	if e.peek(0).kind == tokIdent {
		e.def(e.next().val, child)
	}
	return nil
}

func derivePropBind(parent profBind, prop string) (profBind, error) {
	switch parent.kind {
	case bindCtx:
		if prop == "profiles" {
			return profBind{kind: bindRoot}, nil
		}
		return profBind{kind: bindOther}, nil
	case bindRoot:
		if strings.TrimSpace(prop) == "" {
			return profBind{}, fmt.Errorf("profile slug cannot be empty")
		}
		return profBind{kind: bindProfile, slug: prop}, nil
	case bindProfile:
		if strings.TrimSpace(prop) == "" {
			return profBind{}, fmt.Errorf("metric key on profile %q cannot be empty", parent.slug)
		}
		return profBind{kind: bindMetric, slug: parent.slug, metric: prop}, nil
	case bindMetric:
		return profBind{}, fmt.Errorf("cannot destructure %q from %s.%s; call .within(...) or .allTime() directly", prop, parent.slug, parent.metric)
	default:
		return profBind{kind: bindOther}, nil
	}
}

func (e *profileExtractor) scanBody() error {
	for e.peek(0).kind != tokEOF {
		t := e.peek(0)
		switch {
		case t.kind == tokIdent:
			if err := e.scanIdentifier(t); err != nil {
				return err
			}
			continue
		case t.isPunct("{"):
			e.pushScope()
		case t.isPunct("}"):
			e.popScope()
		}
		e.pos++
	}
	return nil
}

// Property names and object literal keys are not references to local bindings.
func (e *profileExtractor) isPropertyName() bool {
	prev := e.peek(-1)
	return prev.isPunct(".") || prev.isPunct("?.") ||
		(e.peek(1).isPunct(":") && (prev.isPunct("{") || prev.isPunct(",")))
}

func (e *profileExtractor) scanIdentifier(t jsTok) error {
	switch t.val {
	case "const", "let", "var":
		return e.parseVarDecl()
	}
	b := e.lookup(t.val)
	if !b.tracked() || e.isPropertyName() {
		e.pos++
		return nil
	}
	if e.peek(-1).isPunct("...") && b.isProfileObj() {
		return fmt.Errorf("spreading profiles is not supported")
	}
	if next := e.peek(1); next.kind == tokPunct && isAssignOp(next.val) {
		return fmt.Errorf("profile alias %q cannot be reassigned", t.val)
	}
	e.pos++
	endBind, err := e.consumeChain(b, false)
	if endBind.kind == bindCtx {
		e.ctxEscaped = true
	}
	return err
}

func (e *profileExtractor) parseVarDecl() error {
	e.pos++ // const/let/var
	if e.peek(0).isPunct("{") {
		return e.parseDestructuredDecl()
	}
	if e.peek(0).kind != tokIdent {
		return nil
	}
	name := e.next().val
	b, err := e.declarationBinding()
	if err != nil {
		return err
	}
	e.def(name, b)
	return nil
}

func (e *profileExtractor) parseDestructuredDecl() error {
	// Resolve the source before binding any of the names in the pattern.
	patStart := e.pos
	e.skipBalanced("{", "}")
	rhs, err := e.declarationBinding()
	if err != nil {
		return err
	}
	afterRHS := e.pos
	e.pos = patStart
	if err := e.bindDestructuring(rhs); err != nil {
		return err
	}
	e.pos = afterRHS
	return nil
}

// Only track aliases initialized directly from the context or a profile chain.
func (e *profileExtractor) declarationBinding() (profBind, error) {
	if !e.eatPunct("=") || e.peek(0).kind != tokIdent {
		return profBind{kind: bindOther}, nil
	}
	b := e.lookup(e.peek(0).val)
	if !b.tracked() {
		return profBind{kind: bindOther}, nil
	}
	e.pos++
	res, err := e.consumeChain(b, true)
	if err != nil {
		return profBind{}, err
	}
	if res.isProfileObj() && !e.atAliasBoundary() {
		return profBind{}, bareBindErr(res)
	}
	return res, nil
}

func (e *profileExtractor) atAliasBoundary() bool {
	t := e.peek(0)
	return t.kind == tokEOF || t.line > e.peek(-1).line || t.isPunct(";") || t.isPunct(",") || t.isPunct("}")
}

func (e *profileExtractor) consumeChain(cur profBind, allowBare bool) (profBind, error) {
	for {
		t := e.peek(0)
		if t.isPunct("?.") {
			return e.optionalChain(cur)
		}
		if !t.isPunct(".") && !t.isPunct("[") {
			return cur.finishChain(t, allowBare)
		}
		prop, err := e.chainProperty(cur)
		if err != nil {
			return profBind{}, err
		}
		if cur.kind == bindMetric {
			return profBind{kind: bindOther}, e.parseMetricCall(cur.slug, cur.metric, prop)
		}
		cur, err = derivePropBind(cur, prop)
		if err != nil || cur.kind == bindOther {
			return cur, err
		}
	}
}

func (b profBind) finishChain(next jsTok, allowBare bool) (profBind, error) {
	if b.isProfileObj() && (!allowBare || next.isPunct("(")) {
		return profBind{}, bareBindErr(b)
	}
	return b, nil
}

func (e *profileExtractor) optionalChain(cur profBind) (profBind, error) {
	if cur.isProfileObj() || (cur.kind == bindCtx && e.peek(1).isIdent("profiles")) {
		return profBind{}, fmt.Errorf("optional chaining is not supported on profiles")
	}
	return profBind{kind: bindOther}, nil
}

// Both dot and literal bracket properties advance the same binding chain.
func (e *profileExtractor) chainProperty(cur profBind) (string, error) {
	if e.eatPunct(".") {
		if e.peek(0).kind != tokIdent {
			return "", fmt.Errorf("expected property name after '.'")
		}
		return e.next().val, nil
	}
	e.pos++ // [
	if e.peek(0).kind == tokString && e.peek(1).isPunct("]") {
		key := e.next().val
		e.pos++ // ]
		return key, nil
	}
	switch cur.kind {
	case bindCtx:
		return "", fmt.Errorf("dynamic bracket access on rule context is not supported")
	case bindRoot:
		return "", fmt.Errorf("dynamic profile access is not supported; use a literal profile slug")
	case bindProfile:
		return "", fmt.Errorf("dynamic metric access on profile %q is not supported; use a literal metric key", cur.slug)
	default:
		return "", fmt.Errorf("dynamic method access on %s.%s is not supported", cur.slug, cur.metric)
	}
}

func (e *profileExtractor) parseMetricCall(slug, metric, method string) error {
	switch method {
	case "within":
		if !e.eatPunct("(") || e.peek(0).kind != tokString || !e.peek(1).isPunct(")") {
			return fmt.Errorf("profile metric %s.%s.within(...) requires a single static string literal window (e.g. \"24h\" or \"45d\")", slug, metric)
		}
		raw := e.next().val
		e.pos++ // )
		norm, ms, err := ParseProfileWindow(raw)
		if err != nil {
			return fmt.Errorf("profile metric %s.%s: %w", slug, metric, err)
		}
		e.reads = append(e.reads, ProfileRead{Profile: slug, Metric: metric, Window: norm, WindowMs: ms})
		return nil
	case "allTime":
		if !e.eatPunct("(") || !e.eatPunct(")") {
			return fmt.Errorf("profile metric %s.%s.allTime() does not accept arguments", slug, metric)
		}
		e.reads = append(e.reads, ProfileRead{Profile: slug, Metric: metric, AllTime: true})
		return nil
	default:
		return fmt.Errorf("unsupported method %q on profile metric %s.%s (expected within(\"...\") or allTime())", method, slug, metric)
	}
}

func (e *profileExtractor) skipBalanced(open, close string) {
	if e.eatPunct(open) {
		e.skipToClose(open, close)
	}
}

func (e *profileExtractor) skipToClose(open, close string) {
	for depth := 1; e.peek(0).kind != tokEOF && depth > 0; {
		t := e.next()
		if t.isPunct(open) {
			depth++
		} else if t.isPunct(close) {
			depth--
		}
	}
}

func (e *profileExtractor) skipUntilStop() {
	for depth := 0; e.peek(0).kind != tokEOF; e.pos++ {
		t := e.peek(0)
		if t.kind != tokPunct {
			continue
		}
		if depth == 0 && (t.val == "," || t.val == "}" || t.val == ")") {
			return
		}
		switch t.val {
		case "(", "[", "{":
			depth++
		case ")", "]", "}":
			depth--
		}
	}
}

func isAssignOp(op string) bool {
	return op == "=" || op == "+=" || op == "-=" || op == "*=" || op == "/=" || op == "%="
}

func bareBindErr(b profBind) error {
	switch b.kind {
	case bindRoot:
		return fmt.Errorf("profiles cannot be used directly or passed to functions; read profiles.<slug>.<metric>.within(...) or .allTime() explicitly")
	case bindProfile:
		return fmt.Errorf("profile %q cannot be used directly or passed to functions; read a metric via .<metric>.within(...) or .allTime()", b.slug)
	case bindMetric:
		return fmt.Errorf("profile metric %s.%s must be called with .within(\"...\") or .allTime()", b.slug, b.metric)
	default:
		return fmt.Errorf("unsupported profile binding usage")
	}
}
