package rulebook

import (
	"fmt"
	"strings"
)

// NextStepMode controls whether a `ctx.next(...)` expectation is advisory
// (threadify.GUIDED) or strictly enforced (threadify.STRICT).
type NextStepMode string

const (
	NextStepModeGuided NextStepMode = "$threadify.guided"
	NextStepModeStrict NextStepMode = "$threadify.strict"
)

// NextStepStrictRuleName is the synthetic rule identifier recorded when a step
// is blocked because an active `threadify.STRICT` next-step expectation requires
// a different next step.
const NextStepStrictRuleName = "$next.strict"

// MaxActiveNextSteps bounds the number of concurrent pending next-step
// expectations stored on one thread to prevent unbounded ledger growth.
const MaxActiveNextSteps = 32

// NextStepExpectation describes what a rule declared the next step in a thread
// should be via `ctx.next(steps, { reason?, mode? })`.
type NextStepExpectation struct {
	Steps    []string     `json:"steps"`
	Mode     NextStepMode `json:"mode"`
	Reason   string       `json:"reason,omitempty"`
	Rule     string       `json:"rule,omitempty"`
	Rulebook string       `json:"rulebook,omitempty"`
	SetAt    string       `json:"setAt,omitempty"`
}

func cloneNextStepExpectation(e NextStepExpectation) NextStepExpectation {
	cp := e
	if len(e.Steps) > 0 {
		cp.Steps = append([]string(nil), e.Steps...)
	}
	return cp
}

// CheckStrictNextStep checks whether stepName satisfies every active
// `threadify.STRICT` next-step expectation on the thread.
// If any active STRICT expectation is not matched by stepName, it returns
// StepScopeDeny with rule "$next.strict".
func CheckStrictNextStep(expected []NextStepExpectation, stepName string) StepScopeCheck {
	for _, exp := range expected {
		if exp.Mode != NextStepModeStrict || len(exp.Steps) == 0 {
			continue
		}
		if matchAnyStepPattern(exp.Steps, stepName) {
			continue
		}
		quoted := make([]string, len(exp.Steps))
		for i, s := range exp.Steps {
			quoted[i] = fmt.Sprintf("%q", s)
		}
		var msg string
		if len(quoted) == 1 {
			msg = fmt.Sprintf("Expected next step %s before %q", quoted[0], stepName)
		} else {
			msg = fmt.Sprintf("Expected next step to be one of [%s] before %q", strings.Join(quoted, ", "), stepName)
		}
		if exp.Reason != "" {
			msg += ": " + exp.Reason
		}
		return StepScopeCheck{
			Action:         StepScopeDeny,
			Rule:           NextStepStrictRuleName,
			Message:        msg,
			SourceRulebook: exp.Rulebook,
		}
	}
	return StepScopeCheck{Action: StepScopeAllow}
}

// ApplyNextStepTransition computes the thread's updated pending next-step
// expectations after a step lands and/or rules emit new `ctx.next(...)` calls:
//  1. If landedStep succeeded (status == "success"), any expectation matched by
//     landedStep.Name is satisfied and cleared.
//  2. Each emitted expectation replaces any prior expectation from the same
//     (Rulebook, Rule) or appends at the end, bounded to MaxActiveNextSteps.
func ApplyNextStepTransition(
	current []NextStepExpectation,
	landedStep *Step,
	emitted []NextStepExpectation,
	setAt string,
) []NextStepExpectation {
	out := retainUnsatisfiedNextSteps(current, landedStep, len(emitted))
	for _, next := range emitted {
		out = upsertNextStepExpectation(out, next, setAt)
	}
	if len(out) > MaxActiveNextSteps {
		out = out[len(out)-MaxActiveNextSteps:]
	}
	return out
}

func retainUnsatisfiedNextSteps(current []NextStepExpectation, landedStep *Step, extraCap int) []NextStepExpectation {
	out := make([]NextStepExpectation, 0, len(current)+extraCap)
	landedOK := landedStep != nil && landedStep.Status == "success"
	for _, exp := range current {
		if landedOK && matchAnyStepPattern(exp.Steps, landedStep.Name) {
			continue
		}
		out = append(out, cloneNextStepExpectation(exp))
	}
	return out
}

func upsertNextStepExpectation(out []NextStepExpectation, next NextStepExpectation, setAt string) []NextStepExpectation {
	if len(next.Steps) == 0 {
		return out
	}
	cp := cloneNextStepExpectation(next)
	if cp.Mode == "" {
		cp.Mode = NextStepModeGuided
	}
	if cp.SetAt == "" && setAt != "" {
		cp.SetAt = setAt
	}
	if cp.Rule != "" {
		for i := range out {
			if out[i].Rulebook == cp.Rulebook && out[i].Rule == cp.Rule {
				out[i] = cp
				return out
			}
		}
	}
	return append(out, cp)
}

// NextStepsEqual reports whether two expectation slices have identical contents.
func NextStepsEqual(a, b []NextStepExpectation) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !nextStepExpectationEqual(a[i], b[i]) {
			return false
		}
	}
	return true
}

func nextStepExpectationEqual(a, b NextStepExpectation) bool {
	if a.Mode != b.Mode || a.Reason != b.Reason || a.Rule != b.Rule || a.Rulebook != b.Rulebook || a.SetAt != b.SetAt {
		return false
	}
	return stringSlicesEqual(a.Steps, b.Steps)
}

func stringSlicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// HasThreadStartRules reports whether any rule in the rulebook listens to "$thread.started".
func (rb *Rulebook) HasThreadStartRules() bool {
	if rb == nil {
		return false
	}
	for _, r := range rb.Rules {
		for _, on := range r.On {
			if on == "$thread.started" {
				return true
			}
		}
	}
	return false
}

// HasThreadStartRules reports whether any rulebook in the bundle listens to "$thread.started".
func (b *Bundle) HasThreadStartRules() bool {
	if b == nil {
		return false
	}
	for _, m := range b.Members {
		if m.Rulebook.HasThreadStartRules() {
			return true
		}
	}
	return false
}
