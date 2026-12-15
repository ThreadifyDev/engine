// Package job runs Threadify Hosted Jobs (`@threadify/jobs`):
// TypeScript jobs compiled to CommonJS JavaScript by the CLI and executed
// inside a bounded QuickJS sandbox with checkpointed steps and outbound HTTP.
package job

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

//go:embed jobs.d.ts
var typeDefinitions string

// TypeDefinitions returns the TypeScript types for "@threadify/jobs",
// served by the Engine at GET /jobs/sdk and installed by the CLI.
func TypeDefinitions() string { return typeDefinitions }

// Limits bound what one job compilation or execution may consume.
type Limits struct {
	Load   time.Duration // time allowed to load/describe the job code
	Run    time.Duration // total time allowed for job execution
	Memory uintptr       // memory for the whole VM, in bytes
	Stack  uintptr       // maximum stack size, in bytes
}

// DefaultLimits provides safe execution bounds for QuickJS job runs.
var DefaultLimits = Limits{
	Load:   200 * time.Millisecond,
	Run:    60 * time.Second,
	Memory: 32 << 20,
	Stack:  512 << 10,
}

func effectiveLimits(l Limits) Limits {
	if l.Load <= 0 {
		l.Load = DefaultLimits.Load
	}
	if l.Run <= 0 {
		l.Run = DefaultLimits.Run
	}
	if l.Memory == 0 {
		l.Memory = DefaultLimits.Memory
	}
	if l.Stack == 0 {
		l.Stack = DefaultLimits.Stack
	}
	return l
}

// DefaultMaxPayloadBytes caps job inputs, step results, and run results (256 KB).
const DefaultMaxPayloadBytes = 256 * 1024

// ErrInvalidJob wraps every problem found while compiling or validating job code.
var ErrInvalidJob = errors.New("invalid job")

// NonRetryableError marks a job failure that must not be retried.
type NonRetryableError struct {
	Message string
}

func (e *NonRetryableError) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

// IsNonRetryable reports whether err signals an immediate non-retryable failure.
func IsNonRetryable(err error) bool {
	if err == nil {
		return false
	}
	var target *NonRetryableError
	return errors.As(err, &target)
}

// CheckPayloadSize verifies that a JSON payload stays within maxBytes.
func CheckPayloadSize(label string, raw []byte, maxBytes int) error {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxPayloadBytes
	}
	if len(raw) > maxBytes {
		return &NonRetryableError{
			Message: fmt.Sprintf("%s exceeds the %d-byte limit (%d bytes); store the large payload externally and pass a reference instead", label, maxBytes, len(raw)),
		}
	}
	return nil
}

// JobTriggerContext describes the rule evaluation that triggered a job run.
type JobTriggerContext struct {
	Rulebook        string `json:"rulebook"`
	RulebookVersion int    `json:"rulebookVersion"`
	Rule            string `json:"rule"`
	TriggerType     string `json:"triggerType"` // "step" | "after" | "thread_end" | "manual"
	EventID         string `json:"eventId"`
	StepName        string `json:"stepName,omitempty"`
}

// Step mirrors a recorded step in the ThreadSnapshot exposed to job code.
type Step struct {
	Name    string         `json:"name"`
	Status  string         `json:"status"`
	Context map[string]any `json:"context"`
	Actor   string         `json:"actor"`
	Service string         `json:"service"`
	At      string         `json:"at"`
	Retries int            `json:"retries"`
}

// ThreadSnapshot is the read-only thread view passed to ctx.thread.
type ThreadSnapshot struct {
	ID        string            `json:"id"`
	Rulebook  string            `json:"rulebook"`
	Status    string            `json:"status"`
	StartedAt string            `json:"startedAt,omitempty"`
	ParentID  string            `json:"parentId,omitempty"`
	Refs      map[string]string `json:"refs"`
	Tags      []string          `json:"tags"`
	Steps     []Step            `json:"steps"`
}

// StepIdempotencyKey computes the deterministic idempotency key for a job step.
func StepIdempotencyKey(runID string, seq int, stepName string) string {
	return fmt.Sprintf("wf:%s:%d:%s", runID, seq, stepName)
}

// StepRecord describes a completed ctx.step(...) invocation to persist on the thread ledger and run journal.
type StepRecord struct {
	Seq              int               `json:"seq"`
	StepName         string            `json:"stepName"`
	IdempotencyKey   string            `json:"idempotencyKey"`
	Result           json.RawMessage   `json:"result"`
	Context          map[string]any    `json:"context"`
	Refs             map[string]string `json:"refs,omitempty"`
	PrivateKeys      []string          `json:"privateKeys,omitempty"`
	WrappedResult    bool              `json:"wrappedResult,omitempty"`
	HasCustomContext bool              `json:"hasCustomContext,omitempty"`
	Replayed         bool              `json:"replayed,omitempty"`
}

// RunInput is the input to Job.Run.
type RunInput struct {
	RunID           string                       `json:"runId"`
	Attempt         int                          `json:"attempt,omitempty"`
	Version         string                       `json:"version,omitempty"`
	Input           map[string]any               `json:"input"`
	Trigger         JobTriggerContext            `json:"trigger"`
	Thread          ThreadSnapshot               `json:"thread"`
	MaxPayloadBytes int                          `json:"-"`
	HTTPConfig      HTTPConfig                   `json:"-"`
	DryRun          bool                         `json:"-"`
	LiveHTTP        bool                         `json:"-"`
	MockHTTP        map[string]MockHTTPResponse  `json:"-"`
	LiveNango       bool                         `json:"-"`
	MockNango       map[string]MockNangoResponse `json:"-"`
	LiveFused       bool                         `json:"-"`
	MockFused       map[string]MockFusedResponse `json:"-"`
}

// RunDeps supplies host callbacks for secrets, Fused target resolution, ledger checkpoints, and step persistence.
type RunDeps struct {
	CallNango    func(context.Context, NangoAction) (NangoResponse, error)
	Secret       func(name string) (string, bool)
	ResolveFused func(ctx context.Context) (FusedTargetConfig, error)
	LoadStep     func(ctx context.Context, seq int, stepName, idempotencyKey string) (hit bool, result json.RawMessage, err error)
	SaveStep     func(ctx context.Context, rec StepRecord) error
}

// RunResult summarizes a job execution (for both live runs and dry-run tests).
type RunResult struct {
	NangoCalls    []NangoCallRecord `json:"nangoCalls"`
	Steps         []StepRecord      `json:"steps"`
	HTTPCalls     []HTTPCallRecord  `json:"httpCalls"`
	FusedCalls    []FusedCallRecord `json:"fusedCalls"`
	ExtractedRefs map[string]string `json:"extractedRefs,omitempty"`
	Output        json.RawMessage   `json:"output,omitempty"`
	DurationMs    int64             `json:"durationMs"`
}

// Job is a compiled, validated `@threadify/jobs` definition safe for concurrent runs.
type Job struct {
	Name             string
	Description      string
	Timeout          time.Duration
	RetryAttempts    int
	RetryBackoff     time.Duration
	DeclaredSteps    []string
	DeclaredFusedOps []string
	bytecode         []byte
	limits           Limits
}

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

func wrap(code string) string {
	return "(function (module, exports, require) {\n" + code +
		"\n})(__threadifyModule, __threadifyModule.exports, __threadifyRequire);"
}

func acquireVM(limits Limits) (*quickjs.VM, error) {
	return defaultVMPool.acquire(limits)
}

func releaseVM(vm *quickjs.VM) {
	defaultVMPool.release(vm)
}

// Compile validates compiled CommonJS job code in a fresh QuickJS VM and
// extracts its metadata and statically declared steps.
func Compile(code string, limits Limits) (*Job, error) {
	if strings.TrimSpace(code) == "" {
		return nil, fmt.Errorf("%w: the file is empty", ErrInvalidJob)
	}
	limits = effectiveLimits(limits)

	vm, err := acquireVM(limits)
	if err != nil {
		return nil, err
	}
	defer releaseVM(vm)

	script := wrap(code)
	bytecode, err := vm.Compile(script, quickjs.EvalGlobal)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidJob, err)
	}
	if err := vm.SetEvalTimeout(limits.Load); err != nil {
		return nil, err
	}
	if _, err := vm.EvalBytecode(bytecode); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidJob, err)
	}
	raw, err := vm.Call("__threadifyJobDescribe")
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidJob, err)
	}

	var described struct {
		Name           string `json:"name"`
		Description    string `json:"description"`
		TimeoutMs      int64  `json:"timeoutMs"`
		RetryAttempts  int    `json:"retryAttempts"`
		RetryBackoffMs int64  `json:"retryBackoffMs"`
	}
	if err := json.Unmarshal([]byte(fmt.Sprint(raw)), &described); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidJob, err)
	}
	if strings.TrimSpace(described.Name) == "" {
		return nil, fmt.Errorf("%w: job name is required", ErrInvalidJob)
	}

	steps, ops := declarations(jobCallback(code))
	return &Job{
		Name:             strings.TrimSpace(described.Name),
		Description:      described.Description,
		Timeout:          time.Duration(described.TimeoutMs) * time.Millisecond,
		RetryAttempts:    described.RetryAttempts,
		RetryBackoff:     time.Duration(described.RetryBackoffMs) * time.Millisecond,
		DeclaredSteps:    steps,
		DeclaredFusedOps: ops,
		bytecode:         bytecode,
		limits:           limits,
	}, nil
}

// Run executes the job in a fresh QuickJS VM, pumping pending Promise jobs
// until async `run(ctx)` settles or hits timeout / memory / context limits.
func (w *Job) Run(ctx context.Context, in RunInput, deps RunDeps) (*RunResult, error) {
	if w == nil {
		return nil, errors.New("job is nil")
	}
	in, err := normalizeAndValidateRunInput(in)
	if err != nil {
		return newEmptyRunResult(), err
	}

	started := time.Now()
	result := newEmptyRunResult()

	vm, err := acquireVM(w.limits)
	if err != nil {
		return result, err
	}
	defer releaseVM(vm)

	stopInterrupt := context.AfterFunc(ctx, vm.Interrupt)
	defer stopInterrupt()

	if err := w.startRunVM(ctx, vm, in, deps, result); err != nil {
		return result, err
	}
	return w.awaitJobCompletion(ctx, vm, in.MaxPayloadBytes, started, result)
}

func newEmptyRunResult() *RunResult {
	return &RunResult{
		Steps:         []StepRecord{},
		HTTPCalls:     []HTTPCallRecord{},
		FusedCalls:    []FusedCallRecord{},
		NangoCalls:    []NangoCallRecord{},
		ExtractedRefs: map[string]string{},
	}
}

func normalizeAndValidateRunInput(in RunInput) (RunInput, error) {
	if in.Input == nil {
		in.Input = map[string]any{}
	}
	if rawInput, err := json.Marshal(in.Input); err == nil {
		if sizeErr := CheckPayloadSize("job input", rawInput, in.MaxPayloadBytes); sizeErr != nil {
			return in, sizeErr
		}
	}
	if in.Attempt <= 0 {
		in.Attempt = 1
	}
	if in.Thread.Refs == nil {
		in.Thread.Refs = map[string]string{}
	}
	if in.Thread.Tags == nil {
		in.Thread.Tags = []string{}
	}
	if in.Thread.Steps == nil {
		in.Thread.Steps = []Step{}
	}
	return in, nil
}

func (w *Job) startRunVM(ctx context.Context, vm *quickjs.VM, in RunInput, deps RunDeps, result *RunResult) error {
	if err := w.registerHostFuncs(ctx, vm, in, deps, result); err != nil {
		return fmt.Errorf("job %q: register host funcs: %w", w.Name, err)
	}
	if err := vm.SetEvalTimeout(w.limits.Load); err != nil {
		return err
	}
	if _, err := vm.EvalBytecode(w.bytecode); err != nil {
		return fmt.Errorf("job %q: load: %w", w.Name, err)
	}
	payload, err := json.Marshal(in)
	if err != nil {
		return fmt.Errorf("job %q: encode input: %w", w.Name, err)
	}
	if err := vm.SetEvalTimeout(w.limits.Run); err != nil {
		return err
	}
	if _, err := vm.Call("__threadifyJobStart", string(payload)); err != nil {
		return w.formatRunErr(err)
	}
	return nil
}

type jobRunStatus struct {
	Done      bool            `json:"done"`
	Error     string          `json:"error"`
	Retryable *bool           `json:"retryable"`
	HasOutput bool            `json:"hasOutput"`
	Output    json.RawMessage `json:"output"`
}

func (w *Job) awaitJobCompletion(
	ctx context.Context,
	vm *quickjs.VM,
	maxPayloadBytes int,
	started time.Time,
	result *RunResult,
) (*RunResult, error) {
	defer func() {
		result.DurationMs = time.Since(started).Milliseconds()
	}()
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if _, err := vm.ExecutePendingJobs(); err != nil {
		return result, w.formatRunErr(err)
	}
	rawStatus, err := vm.Call("__threadifyJobStatus")
	if err != nil {
		return result, w.formatRunErr(err)
	}
	var st jobRunStatus
	if err := json.Unmarshal([]byte(fmt.Sprint(rawStatus)), &st); err != nil {
		return result, fmt.Errorf("job %q: unreadable status: %w", w.Name, err)
	}
	if !st.Done {
		// Prevent infinite busy loop if an external unresolved promise somehow lingers.
		return result, fmt.Errorf("job %q did not settle (unresolved pending promise)", w.Name)
	}
	return w.finalizeJobStatus(st, maxPayloadBytes, result)
}

func (w *Job) finalizeJobStatus(st jobRunStatus, maxPayloadBytes int, result *RunResult) (*RunResult, error) {
	if st.Error != "" {
		if st.Retryable != nil && !*st.Retryable {
			return result, &NonRetryableError{Message: fmt.Sprintf("job %q failed: %s", w.Name, st.Error)}
		}
		return result, fmt.Errorf("job %q failed: %s", w.Name, st.Error)
	}
	if st.HasOutput {
		if sizeErr := CheckPayloadSize("job result", st.Output, maxPayloadBytes); sizeErr != nil {
			return result, sizeErr
		}
		result.Output = st.Output
	}
	return result, nil
}

func (w *Job) formatRunErr(err error) error {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "interrupted"):
		return fmt.Errorf("job %q timed out after %s", w.Name, w.limits.Run)
	case strings.Contains(msg, "out of memory"):
		return fmt.Errorf("job %q exceeded memory limit", w.Name)
	default:
		return fmt.Errorf("job %q: %w", w.Name, err)
	}
}

func (w *Job) registerHostFuncs(ctx context.Context, vm *quickjs.VM, in RunInput, deps RunDeps, result *RunResult) error {
	bridge := &jobHostBridge{ctx: ctx, in: in, deps: deps, result: result}
	funcs := []struct {
		name string
		fn   func([]any) (any, error)
	}{
		{"__threadifyWfSecret", bridge.handleSecret},
		{"__threadifyWfHttp", bridge.handleHTTP},
		{"__threadifyWfFused", bridge.handleFused},
		{"__threadifyWfNango", bridge.handleNango},
		{"__threadifyWfStepLoad", bridge.handleStepLoad},
		{"__threadifyWfStepSave", bridge.handleStepSave},
	}
	for _, f := range funcs {
		if err := vm.RegisterHostFunc(f.name, f.fn); err != nil {
			return err
		}
	}
	return nil
}

type jobHostBridge struct {
	ctx    context.Context
	in     RunInput
	deps   RunDeps
	result *RunResult
}

func (b *jobHostBridge) handleSecret(args []any) (any, error) {
	if len(args) < 1 || b.deps.Secret == nil {
		return `{"found":false}`, nil
	}
	name := strings.TrimSpace(fmt.Sprint(args[0]))
	val, ok := b.deps.Secret(name)
	if !ok {
		return `{"found":false}`, nil
	}
	raw, _ := json.Marshal(struct {
		Found bool   `json:"found"`
		Value string `json:"value"`
	}{Found: true, Value: val})
	return string(raw), nil
}

func (b *jobHostBridge) handleHTTP(args []any) (any, error) {
	if len(args) < 1 {
		return `{"error":"missing HTTP request payload"}`, nil
	}
	var req httpExecRequest
	if err := json.Unmarshal([]byte(fmt.Sprint(args[0])), &req); err != nil {
		raw, _ := json.Marshal(httpExecResponse{Error: err.Error()})
		return string(raw), nil
	}
	resp, rec := executeJobHTTP(b.ctx, b.in.RunID, b.in.HTTPConfig, b.in.DryRun, b.in.LiveHTTP, b.in.MockHTTP, req)
	b.result.HTTPCalls = append(b.result.HTTPCalls, rec)
	raw, err := json.Marshal(resp)
	if err != nil {
		return `{"error":"failed to encode HTTP response"}`, nil
	}
	return string(raw), nil
}

func (b *jobHostBridge) handleFused(args []any) (any, error) {
	if len(args) < 1 {
		return `{"error":"missing Fused request payload"}`, nil
	}
	var req fusedExecRequest
	if err := json.Unmarshal([]byte(fmt.Sprint(args[0])), &req); err != nil {
		raw, _ := json.Marshal(fusedExecResponse{Error: err.Error()})
		return string(raw), nil
	}
	resp, rec := executeJobFused(b.ctx, b.in.RunID, b.deps.ResolveFused, b.in.HTTPConfig, b.in.DryRun, b.in.LiveFused, b.in.MockFused, req)
	b.result.FusedCalls = append(b.result.FusedCalls, rec)
	raw, err := json.Marshal(resp)
	if err != nil {
		return `{"error":"failed to encode Fused response"}`, nil
	}
	return string(raw), nil
}

func (b *jobHostBridge) handleNango(args []any) (any, error) {
	if len(args) < 1 {
		return `{"error":"missing Nango request payload"}`, nil
	}
	var req nangoExecRequest
	if err := json.Unmarshal([]byte(fmt.Sprint(args[0])), &req); err != nil {
		return `{"error":"invalid Nango request"}`, nil
	}
	resp, rec := executeJobNango(b.ctx, b.in, b.deps, req)
	b.result.NangoCalls = append(b.result.NangoCalls, rec)
	raw, err := json.Marshal(resp)
	if err != nil {
		return `{"error":"failed to encode Nango response"}`, nil
	}
	return string(raw), nil
}

func (b *jobHostBridge) handleStepLoad(args []any) (any, error) {
	if len(args) < 1 {
		return `{"hit":false}`, nil
	}
	var req struct {
		Seq  int    `json:"seq"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal([]byte(fmt.Sprint(args[0])), &req); err != nil {
		return marshalHostError(err), nil
	}
	if b.deps.LoadStep == nil {
		return `{"hit":false}`, nil
	}
	idempKey := StepIdempotencyKey(b.in.RunID, req.Seq, req.Name)
	hit, resJSON, err := b.deps.LoadStep(b.ctx, req.Seq, req.Name, idempKey)
	if err != nil {
		return marshalHostError(err), nil
	}
	if !hit {
		return `{"hit":false}`, nil
	}
	if len(resJSON) == 0 {
		resJSON = json.RawMessage("null")
	}
	b.result.Steps = append(b.result.Steps, StepRecord{
		Seq:            req.Seq,
		StepName:       req.Name,
		IdempotencyKey: idempKey,
		Result:         resJSON,
		Replayed:       true,
	})
	raw, _ := json.Marshal(struct {
		Hit    bool            `json:"hit"`
		Result json.RawMessage `json:"result"`
	}{Hit: true, Result: resJSON})
	return string(raw), nil
}

func (b *jobHostBridge) handleStepSave(args []any) (any, error) {
	if len(args) < 1 {
		return `{"error":"missing step save payload"}`, nil
	}
	var payload struct {
		Seq              int               `json:"seq"`
		Name             string            `json:"name"`
		Result           json.RawMessage   `json:"result"`
		Context          map[string]any    `json:"context"`
		Refs             map[string]string `json:"refs"`
		PrivateKeys      []string          `json:"privateKeys"`
		WrappedResult    bool              `json:"wrappedResult"`
		HasCustomContext bool              `json:"hasCustomContext"`
	}
	if err := json.Unmarshal([]byte(fmt.Sprint(args[0])), &payload); err != nil {
		return marshalHostError(err), nil
	}
	if err := CheckPayloadSize(fmt.Sprintf("step %q result", payload.Name), payload.Result, b.in.MaxPayloadBytes); err != nil {
		return marshalHostError(err), nil
	}
	rec := StepRecord{
		Seq:              payload.Seq,
		StepName:         payload.Name,
		IdempotencyKey:   StepIdempotencyKey(b.in.RunID, payload.Seq, payload.Name),
		Result:           payload.Result,
		Context:          payload.Context,
		Refs:             payload.Refs,
		PrivateKeys:      payload.PrivateKeys,
		WrappedResult:    payload.WrappedResult,
		HasCustomContext: payload.HasCustomContext,
	}
	if rec.Context == nil {
		rec.Context = map[string]any{"ok": true}
	}
	for k, v := range rec.Refs {
		b.result.ExtractedRefs[k] = v
	}
	if b.deps.SaveStep != nil {
		if err := b.deps.SaveStep(b.ctx, rec); err != nil {
			return marshalHostError(err), nil
		}
	}
	b.result.Steps = append(b.result.Steps, rec)
	return `{"ok":true}`, nil
}

func marshalHostError(err error) string {
	raw, _ := json.Marshal(map[string]any{"error": err.Error()})
	return string(raw)
}
