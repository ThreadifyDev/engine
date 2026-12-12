// Package rulebook runs code rulebooks: TypeScript rules, compiled to
// JavaScript by the CLI, that judge a thread.
//
// Every evaluation gets a fresh QuickJS VM, so nothing carries over between
// threads, and each rule runs under time and memory limits. The VM only has
// standard JavaScript built-ins (no file system, environment, network, timers
// or console), and sdk.js removes the clock and randomness, so a thread always
// gets the same verdicts.
package rulebook

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"modernc.org/quickjs"
)

//go:embed sdk.js
var sdkSource string

//go:embed rules.d.ts
var typeDefinitions string

// TypeDefinitions returns the TypeScript types for "@threadify/rules", which
// the CLI downloads so editors can autocomplete rulebooks.
func TypeDefinitions() string { return typeDefinitions }

// Limits bound what one evaluation may use.
type Limits struct {
	PerRule time.Duration // time allowed for each rule's check
	Load    time.Duration // time allowed to load the rulebook code
	Memory  uintptr       // memory for the whole VM, in bytes
	Stack   uintptr       // maximum stack size, in bytes
}

// DefaultLimits keeps checks fast enough for the waitFor path.
var DefaultLimits = Limits{
	PerRule: 50 * time.Millisecond,
	Load:    200 * time.Millisecond,
	Memory:  32 << 20,
	Stack:   512 << 10,
}

// Trigger says why a rulebook is being evaluated.
type Trigger string

const (
	TriggerStep        Trigger = "step"         // a step landed; runs `on` rules
	TriggerBefore      Trigger = "before"       // a step asks to run; runs `before` rules
	TriggerThreadStart Trigger = "thread_start" // the thread started; runs rules `on` "$thread.started"
	TriggerThreadEnd   Trigger = "thread_end"   // the thread ended; runs rules `on` "$thread.completed", "$thread.cancelled" or "$thread.*" (Thread.Status says which)
	TriggerAfter       Trigger = "after"        // a timer expired; runs `after` rules
	TriggerJob         Trigger = "job"          // a triggered job run finished; runs rules `on` "$job.completed", "$job.failed" or "$job.*"
)

// Verdict outcomes.
const (
	OutcomePassed   = "passed"
	OutcomeViolated = "violated"
	OutcomeDenied   = "denied"
	OutcomeError    = "error"
)

// Decisions for TriggerBefore evaluations.
const (
	DecisionAllow = "allow"
	DecisionDeny  = "deny"
	DecisionError = "error"
)

// Limits for transitive rulebook imports and related thread lookups.
const (
	MaxTransitiveImports = 16
	MaxImportDepth       = 8
	MaxRelationLookups   = 16
)

// RelationResolver lazily loads a thread's direct parent or child threads when
// a rule calls `thread.parent()`, `thread.children(rulebook?)`, or
// `thread.child(rulebook?)`. Implementations must scope lookups to the owning company.
type RelationResolver interface {
	Parent(ctx context.Context, threadID string, refs map[string]string) (*Thread, error)
	Children(ctx context.Context, threadID string, refs map[string]string, rulebook string) ([]Thread, error)
}

// ImportRef names another rulebook imported by this rulebook.
// Version is nil when the import follows the latest published version.
type ImportRef struct {
	Name    string `json:"name"`
	Version *int   `json:"version,omitempty"`
}

// AfterSpec describes a time-based rule trigger: either `wait` after thread
// start (when Steps is empty) or `wait` after any step in Steps lands.
type AfterSpec struct {
	Steps      []string `json:"steps,omitempty"`
	StepStatus string   `json:"stepStatus,omitempty"`
	Wait       string   `json:"wait"`
	WaitMs     int64    `json:"waitMs"`
}

// WaitDuration returns the parsed delay before the rule is evaluated.
func (a *AfterSpec) WaitDuration() time.Duration {
	if a == nil || a.WaitMs <= 0 {
		return 0
	}
	return time.Duration(a.WaitMs) * time.Millisecond
}

// MatchesStep reports whether a recorded step starts this timer.
func (a *AfterSpec) MatchesStep(stepName, status string) bool {
	if a == nil || len(a.Steps) == 0 {
		return false
	}
	if a.StepStatus != "" && a.StepStatus != "*" && a.StepStatus != status {
		return false
	}
	for _, s := range a.Steps {
		if MatchStepPattern(s, stepName) {
			return true
		}
	}
	return false
}

// NextTargetSpec describes a statically extracted `ctx.next(...)` transition
// declared inside a rule's check function.
type NextTargetSpec struct {
	Steps []string     `json:"steps"`
	Mode  NextStepMode `json:"mode,omitempty"`
}

// Rule describes one rule, as declared in the rulebook.
type Rule struct {
	Name           string           `json:"name"`
	Description    string           `json:"description"`
	On             []string         `json:"on"` // step names, thread events ("$thread.completed", "$thread.cancelled", "$thread.*") and job events ("$job.completed", "$job.failed", "$job.*")
	Before         []string         `json:"before"`
	After          *AfterSpec       `json:"after,omitempty"`
	Severity       string           `json:"severity"`
	Triggers       []string         `json:"triggers,omitempty"`
	NextTargets    []NextTargetSpec `json:"nextTargets,omitempty"`
	StepReferences []string         `json:"stepReferences,omitempty"` // Inferred lookups; these do not imply required steps or ordering.
}

// Step is a recorded step as rules see it.
type Step struct {
	Name    string         `json:"name"`
	Status  string         `json:"status"`
	Context map[string]any `json:"context"`
	Actor   string         `json:"actor"`
	Service string         `json:"service"`
	At      string         `json:"at"`
	Retries int            `json:"retries"`
}

// Thread is the thread as rules see it. Steps are oldest first.
type Thread struct {
	ID           string                `json:"id"`
	Rulebook     string                `json:"rulebook"`
	Status       string                `json:"status"`
	StartedAt    string                `json:"startedAt,omitempty"`
	Refs         map[string]string     `json:"refs"`
	Tags         []string              `json:"tags"`
	Steps        []Step                `json:"steps"`
	Denials      []StepDenial          `json:"denials,omitempty"`
	OmittedSteps map[string]int64      `json:"omittedSteps,omitempty"`
	NextSteps    []NextStepExpectation `json:"nextSteps,omitempty"`
}

// Input is one evaluation request.
type Input struct {
	Trigger Trigger `json:"trigger"`
	// Step is the step that landed (TriggerStep), wants to run (TriggerBefore),
	// or started a step-based timer (TriggerAfter).
	Step *Step `json:"step,omitempty"`
	// RuleName restricts TriggerAfter evaluation to a single named rule.
	RuleName string `json:"ruleName,omitempty"`
	// SourceRulebook restricts TriggerAfter evaluation in a Bundle to one member rulebook.
	SourceRulebook string `json:"-"`
	// DeadlineAt is the deterministic ISO 8601 timestamp when a TriggerAfter timer fired.
	DeadlineAt string `json:"deadlineAt,omitempty"`
	Thread     Thread `json:"thread"`
	// Relations lazily resolves parent/child threads when a rule calls
	// thread.parent(), thread.children(), or thread.child(). Optional.
	Relations RelationResolver `json:"-"`
	// PrivateKeys are context keys whose values checks may read but never report.
	PrivateKeys []string `json:"-"`
	// Job describes the finished run for TriggerJob evaluations (ctx.job).
	Job *JobOutcome `json:"job,omitempty"`
}

// JobOutcome is a finished job run, exposed to rules as ctx.job.
type JobOutcome struct {
	Name          string         `json:"name"`
	RunID         string         `json:"runId"`
	Kind          string         `json:"kind,omitempty"`
	Version       int            `json:"version"`
	WorkerVersion string         `json:"workerVersion,omitempty"`
	Status        string         `json:"status"` // "completed" | "failed"
	Error         string         `json:"error,omitempty"`
	Output        any            `json:"output,omitempty"`
	Attempts      int            `json:"attempts"`
	Rule          string         `json:"rule,omitempty"`     // rule that triggered the run
	Rulebook      string         `json:"rulebook,omitempty"` // rulebook that triggered the run
	Input         map[string]any `json:"input"`
}

// CloseThreadAction requests closing the thread when a rule check finishes.
type CloseThreadAction struct {
	Status         string `json:"status"`
	Reason         string `json:"reason,omitempty"`
	Rule           string `json:"rule,omitempty"`
	SourceRulebook string `json:"sourceRulebook,omitempty"`
	SourceVersion  int    `json:"sourceVersion,omitempty"`
}

// TriggerAction requests dispatching a hosted job asynchronously when a rule check finishes.
type TriggerAction struct {
	Job            string         `json:"job"`
	Input          map[string]any `json:"input,omitempty"`
	Rule           string         `json:"rule,omitempty"`
	SourceRulebook string         `json:"sourceRulebook,omitempty"`
	SourceVersion  int            `json:"sourceVersion,omitempty"`
}

// Verdict is one rule's result.
type Verdict struct {
	Rule           string               `json:"rule"`
	Outcome        string               `json:"outcome"`
	Severity       string               `json:"severity"`
	Message        string               `json:"message,omitempty"`
	Evidence       any                  `json:"evidence,omitempty"`
	CloseThread    *CloseThreadAction   `json:"closeThread,omitempty"`
	Triggers       []TriggerAction      `json:"triggers,omitempty"`
	NextStep       *NextStepExpectation `json:"nextStep,omitempty"`
	SourceRulebook string               `json:"sourceRulebook,omitempty"`
	SourceVersion  int                  `json:"sourceVersion,omitempty"`
}

// Result is the outcome of one evaluation.
type Result struct {
	Verdicts []Verdict
	// Decision is set for TriggerBefore: deny if any rule denied, error if a
	// rule failed to run and none denied, otherwise allow.
	Decision string
	// CloseThread is set when any rule called ctx.closeThread(...) during
	// TriggerStep or TriggerAfter evaluation (first rule wins).
	CloseThread *CloseThreadAction
	// Triggers lists all job dispatch actions emitted via ctx.triggerJob(...).
	Triggers []TriggerAction
	// NextSteps lists all next-step expectations emitted via ctx.next(...) (or
	// active STRICT expectations that caused a TriggerBefore denial).
	NextSteps []NextStepExpectation
}

// Rulebook is compiled rulebook code, safe to evaluate from many goroutines.
type Rulebook struct {
	Name          string
	Rules         []Rule
	Imports       []ImportRef
	MaxDuration   string
	MaxDurationMs int64
	Steps         *StepScope
	bytecode      []byte
	limits        Limits
}

// MaxDurationValue returns the parsed rulebook thread maxDuration, or 0 if unset.
func (rb *Rulebook) MaxDurationValue() time.Duration {
	if rb == nil || rb.MaxDurationMs <= 0 {
		return 0
	}
	return time.Duration(rb.MaxDurationMs) * time.Millisecond
}

// VersionedRulebook pairs a compiled rulebook with its version (0 for local/unsynced).
type VersionedRulebook struct {
	Version  int
	Rulebook *Rulebook
}

// Bundle is a root rulebook plus its flattened, deduplicated transitive imports.
// Members holds the root first, followed by each resolved import in deterministic order.
type Bundle struct {
	Root    VersionedRulebook
	Members []VersionedRulebook
}

// Name returns the root rulebook's name.
func (b *Bundle) Name() string {
	if b == nil || b.Root.Rulebook == nil {
		return ""
	}
	return b.Root.Rulebook.Name
}

// Evaluate runs the root rulebook and every imported rulebook in the bundle,
// tagging each verdict with the rulebook and version that produced it.
func (b *Bundle) Evaluate(ctx context.Context, in Input) (*Result, error) {
	if b == nil || len(b.Members) == 0 {
		return nil, errors.New("rulebook: empty bundle")
	}
	if in.Trigger == TriggerBefore && in.Step != nil {
		if scopeCheck := b.CheckStepScope(in.Step.Name); scopeCheck.Action == StepScopeDeny {
			return scopeDenyResult(scopeCheck), nil
		}
		if strictCheck := CheckStrictNextStep(in.Thread.NextSteps, in.Step.Name); strictCheck.Action == StepScopeDeny {
			res := scopeDenyResult(strictCheck)
			for _, exp := range in.Thread.NextSteps {
				if exp.Mode == NextStepModeStrict {
					res.NextSteps = append(res.NextSteps, cloneNextStepExpectation(exp))
				}
			}
			return res, nil
		}
	}
	combined := &Result{Verdicts: make([]Verdict, 0)}
	for _, m := range b.Members {
		if m.Rulebook == nil {
			continue
		}
		if in.Trigger == TriggerAfter && in.SourceRulebook != "" && m.Rulebook.Name != in.SourceRulebook {
			continue
		}
		res, err := m.Rulebook.evaluateRules(ctx, in)
		if err != nil {
			return nil, err
		}
		for _, v := range res.Verdicts {
			v.SourceRulebook = m.Rulebook.Name
			v.SourceVersion = m.Version
			if v.CloseThread != nil {
				v.CloseThread.Rule = v.Rule
				v.CloseThread.SourceRulebook = m.Rulebook.Name
				v.CloseThread.SourceVersion = m.Version
				if combined.CloseThread == nil {
					cp := *v.CloseThread
					combined.CloseThread = &cp
				}
			}
			for j := range v.Triggers {
				v.Triggers[j].Rule = v.Rule
				v.Triggers[j].SourceRulebook = m.Rulebook.Name
				v.Triggers[j].SourceVersion = m.Version
			}
			if v.NextStep != nil {
				v.NextStep.Rule = v.Rule
				v.NextStep.Rulebook = m.Rulebook.Name
				combined.NextSteps = append(combined.NextSteps, cloneNextStepExpectation(*v.NextStep))
			}
			combined.Verdicts = append(combined.Verdicts, v)
		}
		for _, tr := range res.Triggers {
			tr.SourceRulebook = m.Rulebook.Name
			tr.SourceVersion = m.Version
			combined.Triggers = append(combined.Triggers, tr)
		}
	}
	if in.Trigger == TriggerBefore {
		combined.Decision = decide(combined.Verdicts)
	}
	return combined, nil
}

// ErrInvalidRulebook wraps every problem found while loading rulebook code.
var ErrInvalidRulebook = errors.New("invalid rulebook")

var (
	sdkOnce     sync.Once
	sdkBytecode []byte
	sdkErr      error
)

func compiledSDK() ([]byte, error) {
	sdkOnce.Do(func() {
		vm, err := quickjs.NewVM()
		if err != nil {
			sdkErr = err
			return
		}
		defer vm.Close()
		sdkBytecode, sdkErr = vm.Compile(sdkSource, quickjs.EvalGlobal)
	})
	return sdkBytecode, sdkErr
}

// wrap turns CommonJS output (what the CLI's compiler produces) into a script
// whose only import is "@threadify/rules".
func wrap(code string) string {
	return "(function (module, exports, require) {\n" + code +
		"\n})(__threadifyModule, __threadifyModule.exports, __threadifyRequire);"
}

// acquireVM returns a single-use sandboxed VM with the SDK pre-loaded.
func acquireVM(limits Limits) (*quickjs.VM, error) {
	return defaultVMPool.acquire(limits)
}

func releaseVM(vm *quickjs.VM) {
	defaultVMPool.release(vm)
}

// Compile checks rulebook code and prepares it for evaluation. The code is
// the CommonJS JavaScript the CLI produces from a .rulebook.ts file.
func Compile(code string, limits Limits) (*Rulebook, error) {
	if strings.TrimSpace(code) == "" {
		return nil, fmt.Errorf("%w: the file is empty", ErrInvalidRulebook)
	}
	vm, err := acquireVM(limits)
	if err != nil {
		return nil, err
	}
	defer releaseVM(vm)

	script := wrap(code)
	bytecode, err := vm.Compile(script, quickjs.EvalGlobal)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidRulebook, err)
	}
	if err := vm.SetEvalTimeout(limits.Load); err != nil {
		return nil, err
	}
	if _, err := vm.EvalBytecode(bytecode); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidRulebook, err)
	}
	raw, err := vm.Call("__threadifyDescribe")
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidRulebook, err)
	}
	var described struct {
		Name          string      `json:"name"`
		Rules         []Rule      `json:"rules"`
		Imports       []ImportRef `json:"imports"`
		MaxDuration   string      `json:"maxDuration"`
		MaxDurationMs int64       `json:"maxDurationMs"`
		Steps         *StepScope  `json:"steps"`
	}
	if err := json.Unmarshal([]byte(fmt.Sprint(raw)), &described); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidRulebook, err)
	}
	return &Rulebook{
		Name:          described.Name,
		Rules:         described.Rules,
		Imports:       described.Imports,
		MaxDuration:   described.MaxDuration,
		MaxDurationMs: described.MaxDurationMs,
		Steps:         described.Steps,
		bytecode:      bytecode,
		limits:        limits,
	}, nil
}

// Evaluate judges a thread. It runs every rule that matches the trigger in a
// fresh VM; a rule that throws, runs too long or uses too much memory gets an
// error verdict and the other rules still run.
func (rb *Rulebook) Evaluate(ctx context.Context, in Input) (*Result, error) {
	if in.Trigger == TriggerBefore && in.Step != nil {
		if scopeCheck := rb.CheckStepScope(in.Step.Name); scopeCheck.Action == StepScopeDeny {
			return scopeDenyResult(scopeCheck), nil
		}
		if strictCheck := CheckStrictNextStep(in.Thread.NextSteps, in.Step.Name); strictCheck.Action == StepScopeDeny {
			res := scopeDenyResult(strictCheck)
			for _, exp := range in.Thread.NextSteps {
				if exp.Mode == NextStepModeStrict {
					res.NextSteps = append(res.NextSteps, cloneNextStepExpectation(exp))
				}
			}
			return res, nil
		}
	}
	return rb.evaluateRules(ctx, in)
}

func (rb *Rulebook) evaluateRules(ctx context.Context, in Input) (*Result, error) {
	switch in.Trigger {
	case TriggerStep, TriggerBefore:
		if in.Step == nil {
			return nil, fmt.Errorf("rulebook: %s evaluation needs a step", in.Trigger)
		}
	case TriggerThreadStart, TriggerThreadEnd, TriggerAfter:
	case TriggerJob:
		if in.Job == nil {
			return nil, fmt.Errorf("rulebook: %s evaluation needs a job outcome", in.Trigger)
		}
	default:
		return nil, fmt.Errorf("rulebook: unknown trigger %q", in.Trigger)
	}
	payload, err := json.Marshal(in)
	if err != nil {
		return nil, fmt.Errorf("rulebook: encode input: %w", err)
	}

	vm, err := acquireVM(rb.limits)
	if err != nil {
		return nil, err
	}
	defer releaseVM(vm)
	loadedRelated, err := registerRelationHostFuncs(ctx, vm, in)
	if err != nil {
		return nil, fmt.Errorf("rulebook %q: relations: %w", rb.Name, err)
	}
	if err := vm.SetEvalTimeout(rb.limits.Load); err != nil {
		return nil, err
	}
	if _, err := vm.EvalBytecode(rb.bytecode); err != nil {
		return nil, fmt.Errorf("rulebook %q: load: %w", rb.Name, err)
	}
	raw, err := vm.Call("__threadifyPrepare", string(payload))
	if err != nil {
		return nil, fmt.Errorf("rulebook %q: prepare: %w", rb.Name, err)
	}
	var indexes []int
	if err := json.Unmarshal([]byte(fmt.Sprint(raw)), &indexes); err != nil {
		return nil, fmt.Errorf("rulebook %q: prepare: %w", rb.Name, err)
	}

	result := &Result{Verdicts: make([]Verdict, 0, len(indexes))}
	for _, i := range indexes {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		v := rb.runRule(vm, i)
		if v.CloseThread != nil {
			v.CloseThread.Rule = v.Rule
			v.CloseThread.SourceRulebook = rb.Name
			if result.CloseThread == nil {
				cp := *v.CloseThread
				result.CloseThread = &cp
			}
		}
		for j := range v.Triggers {
			v.Triggers[j].Rule = v.Rule
			v.Triggers[j].SourceRulebook = rb.Name
			result.Triggers = append(result.Triggers, cloneTriggerAction(v.Triggers[j]))
		}
		if v.NextStep != nil {
			v.NextStep.Rule = v.Rule
			v.NextStep.Rulebook = rb.Name
			result.NextSteps = append(result.NextSteps, cloneNextStepExpectation(*v.NextStep))
		}
		result.Verdicts = append(result.Verdicts, v)
	}
	scrubPrivate(result.Verdicts, in, *loadedRelated)
	if in.Trigger == TriggerBefore {
		result.Decision = decide(result.Verdicts)
	}
	return result, nil
}

// registerRelationHostFuncs binds lazy, allowlist-scoped parent/child lookup
// callbacks on the VM. Only thread IDs reachable from the root thread via
// parent/child links can be queried, up to MaxRelationLookups per evaluation.
func registerRelationHostFuncs(ctx context.Context, vm *quickjs.VM, in Input) (*[]Thread, error) {
	loaded := new([]Thread)
	if in.Relations == nil {
		return loaded, nil
	}
	allowed := map[string]bool{in.Thread.ID: true}
	parentCache := map[string]string{}
	childrenCache := map[string]string{}
	lookups := 0

	parseRefs := func(raw string) map[string]string {
		if raw == "" {
			return nil
		}
		var out map[string]string
		_ = json.Unmarshal([]byte(raw), &out)
		return out
	}

	if err := vm.RegisterHostFunc("__threadifyParent", func(args []any) (any, error) {
		if len(args) < 1 {
			return "null", nil
		}
		threadID := fmt.Sprint(args[0])
		if !allowed[threadID] {
			return nil, errors.New("parent lookup is only allowed on the evaluated thread or its linked relatives")
		}
		if cached, ok := parentCache[threadID]; ok {
			return cached, nil
		}
		if lookups >= MaxRelationLookups {
			return nil, fmt.Errorf("exceeded maximum of %d parent/child lookups in one evaluation", MaxRelationLookups)
		}
		lookups++
		refsRaw := ""
		if len(args) >= 2 && args[1] != nil {
			refsRaw = fmt.Sprint(args[1])
		}
		parent, err := in.Relations.Parent(ctx, threadID, parseRefs(refsRaw))
		if err != nil {
			return nil, err
		}
		if parent == nil {
			parentCache[threadID] = "null"
			return "null", nil
		}
		allowed[parent.ID] = true
		*loaded = append(*loaded, *parent)
		encoded, err := json.Marshal(parent)
		if err != nil {
			return nil, err
		}
		parentCache[threadID] = string(encoded)
		return string(encoded), nil
	}); err != nil {
		return nil, err
	}

	if err := vm.RegisterHostFunc("__threadifyChildren", func(args []any) (any, error) {
		if len(args) < 1 {
			return "[]", nil
		}
		threadID := fmt.Sprint(args[0])
		if !allowed[threadID] {
			return nil, errors.New("children lookup is only allowed on the evaluated thread or its linked relatives")
		}
		refsRaw, rulebook := "", ""
		if len(args) >= 2 && args[1] != nil {
			refsRaw = fmt.Sprint(args[1])
		}
		if len(args) >= 3 && args[2] != nil {
			rulebook = strings.TrimSpace(fmt.Sprint(args[2]))
		}
		cacheKey := threadID + "\x00" + rulebook
		if cached, ok := childrenCache[cacheKey]; ok {
			return cached, nil
		}
		if lookups >= MaxRelationLookups {
			return nil, fmt.Errorf("exceeded maximum of %d parent/child lookups in one evaluation", MaxRelationLookups)
		}
		lookups++
		children, err := in.Relations.Children(ctx, threadID, parseRefs(refsRaw), rulebook)
		if err != nil {
			return nil, err
		}
		if children == nil {
			children = []Thread{}
		}
		for _, child := range children {
			allowed[child.ID] = true
			*loaded = append(*loaded, child)
		}
		encoded, err := json.Marshal(children)
		if err != nil {
			return nil, err
		}
		childrenCache[cacheKey] = string(encoded)
		return string(encoded), nil
	}); err != nil {
		return nil, err
	}

	return loaded, nil
}

func (rb *Rulebook) runRule(vm *quickjs.VM, index int) Verdict {
	rule := rb.Rules[index]
	failed := func(msg string) Verdict {
		return Verdict{Rule: rule.Name, Outcome: OutcomeError, Severity: rule.Severity, Message: msg}
	}
	if err := vm.SetEvalTimeout(rb.limits.PerRule); err != nil {
		return failed(err.Error())
	}
	raw, err := vm.Call("__threadifyRunRule", index)
	if err != nil {
		msg := err.Error()
		switch {
		case strings.Contains(msg, "interrupted"):
			msg = fmt.Sprintf("Check took longer than %s", rb.limits.PerRule)
		case strings.Contains(msg, "out of memory"):
			msg = "Check used more memory than allowed"
		}
		return failed(msg)
	}
	var v Verdict
	if err := json.Unmarshal([]byte(fmt.Sprint(raw)), &v); err != nil {
		return failed("Check returned an unreadable verdict")
	}
	return v
}

func decide(verdicts []Verdict) string {
	decision := DecisionAllow
	for _, v := range verdicts {
		switch v.Outcome {
		case OutcomeDenied:
			return DecisionDeny
		case OutcomeError:
			decision = DecisionError
		}
	}
	return decision
}

const hidden = "[private]"

// scrubPrivate hides private context values in what checks report, including
// any values read from linked parent/child threads.
func scrubPrivate(verdicts []Verdict, in Input, related []Thread) {
	if len(in.PrivateKeys) == 0 {
		return
	}
	private := map[string]bool{}
	for _, k := range in.PrivateKeys {
		private[k] = true
	}
	var values []string
	collect := func(s *Step) {
		if s == nil {
			return
		}
		for k, v := range s.Context {
			if private[k] && v != nil {
				if text := fmt.Sprint(v); text != "" {
					values = append(values, text)
				}
			}
		}
	}
	collect(in.Step)
	for i := range in.Thread.Steps {
		collect(&in.Thread.Steps[i])
	}
	for i := range related {
		for j := range related[i].Steps {
			collect(&related[i].Steps[j])
		}
	}
	if len(values) == 0 {
		return
	}
	hide := func(s string) string {
		for _, v := range values {
			s = strings.ReplaceAll(s, v, hidden)
		}
		return s
	}
	for i := range verdicts {
		verdicts[i].Message = hide(verdicts[i].Message)
		verdicts[i].Evidence = scrubValue(verdicts[i].Evidence, hide)
		for j := range verdicts[i].Triggers {
			if verdicts[i].Triggers[j].Input != nil {
				if scrubbed, ok := scrubValue(verdicts[i].Triggers[j].Input, hide).(map[string]any); ok {
					verdicts[i].Triggers[j].Input = scrubbed
				}
			}
		}
	}
}

func cloneTriggerAction(t TriggerAction) TriggerAction {
	cp := t
	if t.Input != nil {
		raw, err := json.Marshal(t.Input)
		if err == nil {
			var m map[string]any
			if json.Unmarshal(raw, &m) == nil {
				cp.Input = m
			}
		}
	}
	return cp
}

func scrubValue(v any, hide func(string) string) any {
	switch t := v.(type) {
	case string:
		return hide(t)
	case nil:
		return nil
	case float64, bool:
		if text := fmt.Sprint(t); hide(text) != text {
			return hidden
		}
		return t
	case []any:
		for i := range t {
			t[i] = scrubValue(t[i], hide)
		}
		return t
	case map[string]any:
		for k := range t {
			t[k] = scrubValue(t[k], hide)
		}
		return t
	default:
		return v
	}
}
