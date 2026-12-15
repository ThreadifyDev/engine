package rulebook

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/tdewolff/parse/v2/js"
	"github.com/threadify/engine/pkg/jsanalysis"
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
	fn, err := jsanalysis.ParseFunction(checkSource)
	if err != nil {
		return nil, fmt.Errorf("rule %q: parse check function: %w", rule.Name, err)
	}
	return profileReads(rule, fn, sync.OnceValue(func() ruleModule {
		if len(moduleSource) == 0 {
			return ruleModule{}
		}
		return inspectRuleModule(moduleSource[0])
	}))
}

func profileReads(rule Rule, fn *jsanalysis.Function, module func() ruleModule) ([]ProfileRead, error) {
	ex := newProfileExtractor()
	checked := make(map[js.IExpr]bool)
	ex.safeHelper = func(call *js.CallExpr) bool {
		helper := fn.ContextHelper(call, func(id *js.Var) js.IExpr { return module().helper(id) })
		if helper == nil {
			return false
		}
		if safe, ok := checked[helper]; ok {
			return safe
		}
		safe := profileFreeHelper(helper)
		checked[helper] = safe
		return safe
	}
	if err := ex.run(fn); err != nil {
		return nil, fmt.Errorf("rule %q: %w", rule.Name, err)
	}
	if ex.ctxEscaped && module().profiles {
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

func newProfileExtractor() *profileExtractor {
	return &profileExtractor{bindings: make(map[*js.Var]profBind), aliases: make(map[*js.BindingElement]bool)}
}

type profileExtractor struct {
	safeHelper func(*js.CallExpr) bool
	bindings   map[*js.Var]profBind
	aliases    map[*js.BindingElement]bool
	reads      []ProfileRead
	ctxEscaped bool
	err        error
}

// Index direct aliases before checking uses. A nested function can close over
// an alias declared later. The parser distinguishes shadowed declarations.
func (e *profileExtractor) run(fn *jsanalysis.Function) error {
	if len(fn.Params.List) > 0 {
		e.bind(fn.Params.List[0].Binding, profBind{kind: bindCtx})
	}
	jsanalysis.Walk(fn.Body, func(n js.INode) {
		if decl, ok := n.(*js.VarDecl); ok && e.err == nil {
			for i := range decl.List {
				item := &decl.List[i]
				if b := e.ref(item.Default); b.tracked() {
					e.bind(item.Binding, b)
					e.aliases[item] = true
				}
			}
		}
	})
	jsanalysis.Inspect(fn.Params, e.visit)
	jsanalysis.Inspect(fn.Body, e.visit)
	return e.err
}

func (e *profileExtractor) bind(target js.IBinding, source profBind) {
	if !source.tracked() || e.err != nil {
		return
	}
	switch b := target.(type) {
	case *js.Var:
		key := jsanalysis.Symbol(b)
		if e.bindings[key].tracked() {
			e.err = fmt.Errorf("profile alias %q cannot be reassigned", b.Name())
			return
		}
		e.bindings[key] = source
	case *js.BindingObject:
		e.bindObject(b, source)
	default:
		e.err = fmt.Errorf("array destructuring on profiles is not supported")
	}
}

func (e *profileExtractor) bindObject(b *js.BindingObject, source profBind) {
	for _, item := range b.List {
		e.bindProperty(item, source)
		if e.err != nil {
			return
		}
	}
	if b.Rest == nil {
		return
	}
	if source.isProfileObj() {
		e.err = fmt.Errorf("rest destructuring on profiles is not supported")
		return
	}
	e.bind(b.Rest, source)
}

func (e *profileExtractor) bindProperty(item js.BindingObjectItem, source profBind) {
	if item.Key != nil && item.Key.Computed != nil {
		e.err = fmt.Errorf("dynamic computed destructuring on profiles is not supported")
		return
	}
	child, err := derivePropBind(source, jsanalysis.BindingKey(item))
	if err != nil {
		e.err = err
		return
	}
	if child.isProfileObj() && item.Value.Default != nil {
		e.err = fmt.Errorf("default values on destructured profile bindings are not supported")
		return
	}
	e.bind(item.Value.Binding, child)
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

// ref resolves only literal accesses rooted at the rule context. Keep
// properties separate so a quoted slug or metric may itself contain dots.
func (e *profileExtractor) ref(expr js.IExpr) profBind {
	return e.chain(expr, 0)
}

func (e *profileExtractor) chain(expr js.IExpr, depth int) profBind {
	// A valid receiver is at most ctx.profiles.slug.metric. Inspect longer
	// expressions through their children rather than rescanning the full path.
	if depth > 4 {
		return profBind{}
	}
	switch x := jsanalysis.Ungroup(expr).(type) {
	case *js.Var:
		return e.bindings[jsanalysis.Symbol(x)]
	case *js.DotExpr:
		return e.property(e.chain(x.X, depth+1), x.Y.String(), x.Optional)
	case *js.IndexExpr:
		parent := e.chain(x.X, depth+1)
		if !parent.tracked() {
			return profBind{}
		}
		key, ok := jsanalysis.String(x.Y)
		if !ok {
			e.err = dynamicAccessError(parent)
			return profBind{}
		}
		return e.property(parent, key, x.Optional)
	}
	return profBind{}
}

func dynamicAccessError(parent profBind) error {
	switch parent.kind {
	case bindCtx:
		return fmt.Errorf("dynamic bracket access on rule context is not supported")
	case bindRoot:
		return fmt.Errorf("dynamic profile access is not supported; use a literal profile slug")
	case bindProfile:
		return fmt.Errorf("dynamic metric access on profile %q is not supported; use a literal metric key", parent.slug)
	case bindMetric:
		return fmt.Errorf("dynamic method access on %s.%s is not supported", parent.slug, parent.metric)
	}
	return nil
}

func (e *profileExtractor) property(parent profBind, key string, optional bool) profBind {
	if !parent.tracked() || e.err != nil {
		return profBind{}
	}
	if optional && (parent.isProfileObj() || key == "profiles") {
		e.err = fmt.Errorf("optional chaining is not supported on profiles")
		return profBind{}
	}
	b, err := derivePropBind(parent, key)
	if err != nil {
		e.err = err
	}
	return b
}

// Consume complete reads and alias declarations. All other uses of a
// profile object must be rejected, even inside a template or callback.
func (e *profileExtractor) visit(n js.INode) bool {
	if e.err != nil {
		return false
	}
	switch x := n.(type) {
	case *js.BindingElement:
		e.visitBinding(x)
		return false
	case *js.BindingObject:
		for i := range x.List {
			jsanalysis.Inspect(&x.List[i], e.visit)
		}
		return false
	case *js.CallExpr:
		return e.visitCall(x)
	case *js.BinaryExpr:
		e.checkAssignment(x)
	case *js.Property:
		e.checkSpread(x)
	case *js.Var, *js.DotExpr, *js.IndexExpr:
		return e.visitReference(n.(js.IExpr))
	}
	return e.err == nil
}

func (e *profileExtractor) visitBinding(x *js.BindingElement) {
	if _, ok := x.Binding.(*js.Var); !ok {
		jsanalysis.Inspect(x.Binding, e.visit)
	}
	if !e.aliases[x] {
		jsanalysis.Inspect(x.Default, e.visit)
	}
}

func (e *profileExtractor) visitCall(x *js.CallExpr) bool {
	if e.metricCall(x) {
		return false
	}
	if e.safeHelper == nil || !e.safeHelper(x) {
		return e.err == nil
	}
	// The first argument is known to be used only for other SDK
	// operations. Still validate the callee and all other arguments.
	jsanalysis.Inspect(x.X, e.visit)
	for _, arg := range x.Args.List[1:] {
		jsanalysis.Inspect(arg.Value, e.visit)
	}
	return false
}

func (e *profileExtractor) checkAssignment(x *js.BinaryExpr) {
	if assignment(x.Op) && e.ref(x.X).tracked() {
		e.err = fmt.Errorf("profile alias %q cannot be reassigned", x.X.String())
	}
}

func (e *profileExtractor) checkSpread(x *js.Property) {
	if x.Spread && e.ref(x.Value).isProfileObj() {
		e.err = fmt.Errorf("spreading profiles is not supported")
	}
}

func (e *profileExtractor) visitReference(expr js.IExpr) bool {
	if id, ok := expr.(*js.Var); ok && string(id.Name()) == "arguments" {
		e.ctxEscaped = true
	}
	b := e.ref(expr)
	if b.kind == bindCtx {
		e.ctxEscaped = true
	}
	if b.isProfileObj() {
		e.err = bareBindErr(b)
	}
	// An unrelated context property is the end of the tracked path.
	return b.kind == bindNone && e.err == nil
}

// An unrelated profile rule in the same module must not prevent a
// simple helper from dispatching a job. If the helper forwards the context
// or cannot be resolved, keep the conservative module-wide check.
func profileFreeHelper(expr js.IExpr) bool {
	fn, err := jsanalysis.Callback(expr)
	if err != nil || len(fn.Params.List) == 0 {
		return false
	}
	probe := newProfileExtractor()
	if probe.run(fn) != nil || probe.ctxEscaped || len(probe.reads) != 0 {
		return false
	}
	for _, b := range probe.bindings {
		if b.isProfileObj() {
			return false
		}
	}
	return true
}

func assignment(op js.TokenType) bool {
	switch op {
	case js.EqToken, js.AddEqToken, js.SubEqToken, js.MulEqToken, js.ExpEqToken, js.DivEqToken, js.ModEqToken,
		js.BitAndEqToken, js.BitOrEqToken, js.BitXorEqToken, js.LtLtEqToken, js.GtGtEqToken, js.GtGtGtEqToken,
		js.AndEqToken, js.OrEqToken, js.NullishEqToken:
		return true
	}
	return false
}

func (e *profileExtractor) metricCall(call *js.CallExpr) bool {
	var receiver js.IExpr
	var method string
	var optional bool
	switch access := jsanalysis.Ungroup(call.X).(type) {
	case *js.DotExpr:
		receiver, method, optional = access.X, access.Y.String(), access.Optional
	case *js.IndexExpr:
		receiver, optional = access.X, access.Optional
		var literal bool
		if method, literal = jsanalysis.String(access.Y); !literal {
			return false // ref reports dynamic method access
		}
	default:
		return false
	}
	metric := e.ref(receiver)
	if metric.kind != bindMetric {
		return false
	}
	if optional || call.Optional {
		e.err = fmt.Errorf("optional chaining is not supported on profiles")
		return true
	}
	e.err = e.read(metric.slug, metric.metric, method, call.Args.List)
	return true
}

func (e *profileExtractor) read(slug, metric, method string, args []js.Arg) error {
	switch method {
	case "within":
		var raw string
		var literal bool
		if len(args) == 1 && !args[0].Rest {
			raw, literal = jsanalysis.String(args[0].Value)
		}
		if !literal {
			return fmt.Errorf("profile metric %s.%s.within(...) requires a single static string literal window (e.g. \"24h\" or \"45d\")", slug, metric)
		}
		norm, ms, err := ParseProfileWindow(raw)
		if err != nil {
			return fmt.Errorf("profile metric %s.%s: %w", slug, metric, err)
		}
		e.reads = append(e.reads, ProfileRead{Profile: slug, Metric: metric, Window: norm, WindowMs: ms})
		return nil
	case "allTime":
		if len(args) != 0 {
			return fmt.Errorf("profile metric %s.%s.allTime() does not accept arguments", slug, metric)
		}
		e.reads = append(e.reads, ProfileRead{Profile: slug, Metric: metric, AllTime: true})
		return nil
	default:
		return fmt.Errorf("unsupported method %q on profile metric %s.%s (expected within(\"...\") or allTime())", method, slug, metric)
	}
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
