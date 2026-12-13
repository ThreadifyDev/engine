package rulebook

import (
	"fmt"
	"strings"
)

// Built-in enum values for rulebook step-scope configuration.
// They mirror the frozen `threadify` namespace exported by "@threadify/rules".
type StepAllowMode string

const (
	StepAllowAll      StepAllowMode = "$threadify.all"
	StepAllowDeclared StepAllowMode = "$threadify.declared"
	StepAllowList     StepAllowMode = "$threadify.list"
)

type UnknownStepPolicy string

const (
	UnknownStepDeny   UnknownStepPolicy = "$threadify.deny"
	UnknownStepIgnore UnknownStepPolicy = "$threadify.ignore"
)

// StepScopeRuleName is the synthetic rule identifier recorded when a step is
// denied by a rulebook's `steps` scope policy rather than an individual rule.
const StepScopeRuleName = "$steps.allow"

// Capped counter-map constants for omitted (ignored) steps on a thread.
const (
	MaxOmittedStepKeys      = 32
	OmittedStepsOverflowKey = "_other"
)

// StepScope describes which step names may enter a thread following a rulebook.
type StepScope struct {
	AllowMode StepAllowMode     `json:"allowMode"`
	Allow     []string          `json:"allow,omitempty"`
	Ignore    []string          `json:"ignore,omitempty"`
	OnUnknown UnknownStepPolicy `json:"onUnknown,omitempty"`
}

// StepDenial is a coalesced record of denied `can` (or disallowed step) attempts
// on a thread, exposed to rules as `thread.denials`.
type StepDenial struct {
	Step    string `json:"step"`
	Rule    string `json:"rule"`
	Message string `json:"message"`
	Actor   string `json:"actor"`
	Count   int    `json:"count"`
	FirstAt string `json:"firstAt"`
	LastAt  string `json:"lastAt"`
}

// StepScopeAction is the outcome of checking a step name against a rulebook's step scope.
type StepScopeAction string

const (
	StepScopeAllow  StepScopeAction = "allow"
	StepScopeIgnore StepScopeAction = "ignore"
	StepScopeDeny   StepScopeAction = "deny"
)

// StepScopeCheck is the structured decision returned by CheckStepScope.
type StepScopeCheck struct {
	Action         StepScopeAction
	Rule           string
	Message        string
	SourceRulebook string
	SourceVersion  int
}

// MatchStepPattern performs non-backtracking glob matching supporting '*' (zero
// or more characters) and '?' (any single character). Matches sdk.js matchGlob.
func MatchStepPattern(pattern, value string) bool {
	if pattern == value || pattern == "*" {
		return true
	}
	pi, vi := 0, 0
	starIdx, matchIdx := -1, 0
	for vi < len(value) {
		switch {
		case matchesPatternChar(pattern, pi, value[vi]):
			pi++
			vi++
		case pi < len(pattern) && pattern[pi] == '*':
			starIdx = pi
			matchIdx = vi
			pi++
		case starIdx != -1:
			pi = starIdx + 1
			matchIdx++
			vi = matchIdx
		default:
			return false
		}
	}
	return skipPatternStars(pattern, pi) == len(pattern)
}

func matchesPatternChar(pattern string, pi int, ch byte) bool {
	return pi < len(pattern) && (pattern[pi] == '?' || pattern[pi] == ch)
}

func skipPatternStars(pattern string, pi int) int {
	for pi < len(pattern) && pattern[pi] == '*' {
		pi++
	}
	return pi
}

func matchAnyStepPattern(patterns []string, stepName string) bool {
	for _, p := range patterns {
		if MatchStepPattern(p, stepName) {
			return true
		}
	}
	return false
}

// IncrementOmittedStep returns an updated copy of current with stepName bumped
// by 1 while keeping at most MaxOmittedStepKeys distinct step keys (rolling any
// additional distinct step names into OmittedStepsOverflowKey).
func IncrementOmittedStep(current map[string]int64, stepName string) map[string]int64 {
	out := make(map[string]int64, len(current)+1)
	nonOverflow := 0
	for k, v := range current {
		out[k] = v
		if k != OmittedStepsOverflowKey {
			nonOverflow++
		}
	}
	key := strings.TrimSpace(stepName)
	if key == "" {
		key = OmittedStepsOverflowKey
	}
	if _, exists := out[key]; exists {
		out[key]++
		return out
	}
	if key != OmittedStepsOverflowKey && nonOverflow >= MaxOmittedStepKeys {
		out[OmittedStepsOverflowKey]++
		return out
	}
	out[key] = 1
	return out
}

// declaredStepPatterns collects all non-event, non-catch-all step patterns
// declared in the given rulebooks' `on`, `before`, and `after.step` triggers.
// Bare "*" catch-all triggers are excluded so a global guard rule (e.g.
// `before: "*"`) does not defeat `allow: threadify.DECLARED`.
func declaredStepPatterns(rulebooks []*Rulebook) []string {
	seen := make(map[string]struct{})
	var out []string
	for _, rb := range rulebooks {
		if rb == nil {
			continue
		}
		for _, r := range rb.Rules {
			collectRuleDeclaredPatterns(seen, &out, r)
		}
	}
	return out
}

func collectRuleDeclaredPatterns(seen map[string]struct{}, out *[]string, r Rule) {
	for _, p := range r.On {
		addDeclaredPattern(seen, out, p)
	}
	for _, p := range r.Before {
		addDeclaredPattern(seen, out, p)
	}
	if r.After != nil {
		for _, p := range r.After.Steps {
			addDeclaredPattern(seen, out, p)
		}
	}
}

func addDeclaredPattern(seen map[string]struct{}, out *[]string, pat string) {
	p := strings.TrimSpace(pat)
	if p == "" || p == "*" || strings.HasPrefix(p, "$") {
		return
	}
	if _, ok := seen[p]; ok {
		return
	}
	seen[p] = struct{}{}
	*out = append(*out, p)
}

func checkMemberScope(member VersionedRulebook, stepName string, allDeclared []string) StepScopeCheck {
	rb := member.Rulebook
	if rb == nil || rb.Steps == nil {
		return StepScopeCheck{Action: StepScopeAllow}
	}
	scope := rb.Steps
	if matchAnyStepPattern(scope.Ignore, stepName) {
		return StepScopeCheck{
			Action:         StepScopeIgnore,
			SourceRulebook: rb.Name,
			SourceVersion:  member.Version,
		}
	}
	switch scope.AllowMode {
	case "", StepAllowAll:
		return StepScopeCheck{Action: StepScopeAllow}
	case StepAllowDeclared:
		if matchAnyStepPattern(allDeclared, stepName) {
			return StepScopeCheck{Action: StepScopeAllow}
		}
	case StepAllowList:
		if matchAnyStepPattern(scope.Allow, stepName) {
			return StepScopeCheck{Action: StepScopeAllow}
		}
	}
	if scope.OnUnknown == UnknownStepIgnore {
		return StepScopeCheck{
			Action:         StepScopeIgnore,
			SourceRulebook: rb.Name,
			SourceVersion:  member.Version,
		}
	}
	return StepScopeCheck{
		Action:         StepScopeDeny,
		Rule:           StepScopeRuleName,
		Message:        fmt.Sprintf("Step %q is not allowed by rulebook %q step scope", stepName, rb.Name),
		SourceRulebook: rb.Name,
		SourceVersion:  member.Version,
	}
}

// CheckStepScope checks whether stepName is allowed, ignored, or denied by this
// single rulebook's `steps` scope.
func (rb *Rulebook) CheckStepScope(stepName string) StepScopeCheck {
	if rb == nil || rb.Steps == nil {
		return StepScopeCheck{Action: StepScopeAllow}
	}
	var declared []string
	if rb.Steps.AllowMode == StepAllowDeclared {
		declared = declaredStepPatterns([]*Rulebook{rb})
	}
	return checkMemberScope(VersionedRulebook{Rulebook: rb}, stepName, declared)
}

// CheckStepScope checks whether stepName is allowed, ignored, or denied across
// the bundle. Explicit `ignore` rules take precedence over unknown-step checks;
// across members, Deny takes precedence over Ignore, which takes precedence over Allow.
func (b *Bundle) CheckStepScope(stepName string) StepScopeCheck {
	if b == nil || len(b.Members) == 0 {
		return StepScopeCheck{Action: StepScopeAllow}
	}
	if ignored, ok := checkBundleExplicitIgnore(b.Members, stepName); ok {
		return ignored
	}

	var allDeclared []string
	if bundleNeedsDeclaredSteps(b.Members) {
		allDeclared = bundleDeclaredStepPatterns(b.Members)
	}
	var ignoreResult *StepScopeCheck
	for _, m := range b.Members {
		res := checkMemberScope(m, stepName, allDeclared)
		if res.Action == StepScopeDeny {
			return res
		}
		ignoreResult = keepFirstIgnore(ignoreResult, res)
	}
	if ignoreResult != nil {
		return *ignoreResult
	}
	return StepScopeCheck{Action: StepScopeAllow}
}

func bundleNeedsDeclaredSteps(members []VersionedRulebook) bool {
	for _, m := range members {
		if m.Rulebook != nil && m.Rulebook.Steps != nil && m.Rulebook.Steps.AllowMode == StepAllowDeclared {
			return true
		}
	}
	return false
}

func keepFirstIgnore(existing *StepScopeCheck, candidate StepScopeCheck) *StepScopeCheck {
	if existing != nil || candidate.Action != StepScopeIgnore {
		return existing
	}
	cp := candidate
	return &cp
}

func checkBundleExplicitIgnore(members []VersionedRulebook, stepName string) (StepScopeCheck, bool) {
	// Check explicit ignore lists on any member so configured noise is
	// always dropped cleanly before allow-list checks.
	for _, m := range members {
		if m.Rulebook != nil && m.Rulebook.Steps != nil && matchAnyStepPattern(m.Rulebook.Steps.Ignore, stepName) {
			return StepScopeCheck{
				Action:         StepScopeIgnore,
				SourceRulebook: m.Rulebook.Name,
				SourceVersion:  m.Version,
			}, true
		}
	}
	return StepScopeCheck{}, false
}

func bundleDeclaredStepPatterns(members []VersionedRulebook) []string {
	rbs := make([]*Rulebook, 0, len(members))
	for _, mem := range members {
		if mem.Rulebook != nil {
			rbs = append(rbs, mem.Rulebook)
		}
	}
	return declaredStepPatterns(rbs)
}

func scopeDenyResult(check StepScopeCheck) *Result {
	return &Result{
		Decision: DecisionDeny,
		Verdicts: []Verdict{
			{
				Rule:           check.Rule,
				Outcome:        OutcomeDenied,
				Severity:       "major",
				Message:        check.Message,
				SourceRulebook: check.SourceRulebook,
				SourceVersion:  check.SourceVersion,
			},
		},
	}
}
