// Package webhook runs Threadify Hosted Webhook Handlers (`@threadify/webhooks`):
// TypeScript handlers compiled to CommonJS JavaScript by the CLI and executed
// inside a bounded QuickJS sandbox to map subscribed Fused events onto Threadify threads.
package webhook

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/tdewolff/parse/v2/js"
	"github.com/threadify/engine/pkg/jsanalysis"
	"modernc.org/quickjs"
)

//go:embed sdk.js
var sdkSource string

//go:embed webhooks.d.ts
var typeDefinitions string

// TypeDefinitions returns the TypeScript types for "@threadify/webhooks",
// served by the Engine at GET /webhooks/sdk and installed by the CLI.
func TypeDefinitions() string { return typeDefinitions }

// Limits bound what one webhook handler compilation or execution may consume.
type Limits struct {
	Load   time.Duration
	Run    time.Duration
	Memory uintptr
	Stack  uintptr
}

// DefaultLimits provides tight, fast bounds for deterministic webhook mapping.
var DefaultLimits = Limits{
	Load:   200 * time.Millisecond,
	Run:    500 * time.Millisecond,
	Memory: 16 << 20,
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

// ErrInvalidWebhook wraps validation errors found while compiling or executing a webhook handler.
var ErrInvalidWebhook = errors.New("invalid webhook handler")

// DefaultStepStatus returns the default step status ("success") recorded when omitted.
func DefaultStepStatus() string { return "success" }

// EventInput is the inbound webhook delivery passed to `handle(event)`.
type EventInput struct {
	ID      string            `json:"id"`
	Name    string            `json:"name"`    // "<service>.<event>"
	Service string            `json:"service"` // "<service>"
	Event   string            `json:"event"`   // "<event>"
	Body    map[string]any    `json:"body"`
	Headers map[string]string `json:"headers"`
	Raw     map[string]any    `json:"raw"`
}

// ThreadTarget describes how the returned step connects to an existing or newly created thread.
type ThreadTarget struct {
	RefKey   string `json:"refKey,omitempty"`
	Value    string `json:"value,omitempty"`
	Rulebook string `json:"rulebook,omitempty"`
	Label    string `json:"label,omitempty"`
}

// StepOutput is the validated result returned by `handle(event)`: a step to record,
// or a Skip reason when the handler chose to ignore the event.
type StepOutput struct {
	Skip               string            `json:"skip,omitempty"`
	Step               string            `json:"step"`
	Status             string            `json:"status"`
	Thread             ThreadTarget      `json:"thread"`
	Context            map[string]string `json:"context"`
	Refs               map[string]string `json:"refs"`
	HasExplicitContext bool              `json:"hasExplicitContext"`
	DurationMs         int64             `json:"durationMs"`
}

// Handler is a compiled, validated `@threadify/webhooks` definition safe for concurrent calls.
type Handler struct {
	Name          string
	Description   string
	Events        []string
	DeclaredSteps []string
	bytecode      []byte
	limits        Limits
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

func newConfiguredVM(limits Limits) (*quickjs.VM, error) {
	bc, err := compiledSDK()
	if err != nil {
		return nil, err
	}
	vm, err := quickjs.NewVM()
	if err != nil {
		return nil, err
	}
	if limits.Memory > 0 {
		vm.SetMemoryLimit(limits.Memory)
	}
	if limits.Stack > 0 {
		vm.SetMaxStackSize(limits.Stack)
	}
	if _, err := vm.EvalBytecode(bc); err != nil {
		vm.Close()
		return nil, err
	}
	return vm, nil
}

func wrap(code string) string {
	return "(function (module, exports, require) {\n" + code +
		"\n})(__threadifyWebhookModule, __threadifyWebhookModule.exports, __threadifyWebhookRequire);"
}

// Compile validates compiled CommonJS `@threadify/webhooks` code in QuickJS and
// extracts its name, description, subscribed `<service>.<event>` paths, and step hints.
func Compile(code string, limits Limits) (*Handler, error) {
	if strings.TrimSpace(code) == "" {
		return nil, fmt.Errorf("%w: the file is empty", ErrInvalidWebhook)
	}
	limits = effectiveLimits(limits)

	vm, err := newConfiguredVM(limits)
	if err != nil {
		return nil, err
	}
	defer vm.Close()

	script := wrap(code)
	bytecode, err := vm.Compile(script, quickjs.EvalGlobal)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidWebhook, err)
	}
	if err := vm.SetEvalTimeout(limits.Load); err != nil {
		return nil, err
	}
	if _, err := vm.EvalBytecode(bytecode); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidWebhook, err)
	}
	raw, err := vm.Call("__threadifyWebhookDescribe")
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidWebhook, err)
	}
	var described struct {
		Name        string   `json:"name"`
		Description string   `json:"description"`
		Events      []string `json:"events"`
	}
	if err := json.Unmarshal([]byte(fmt.Sprint(raw)), &described); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidWebhook, err)
	}
	if strings.TrimSpace(described.Name) == "" {
		return nil, fmt.Errorf("%w: webhook handler name is required", ErrInvalidWebhook)
	}
	if len(described.Events) == 0 {
		return nil, fmt.Errorf("%w: webhook handler must subscribe to at least one event", ErrInvalidWebhook)
	}
	return &Handler{
		Name:          strings.TrimSpace(described.Name),
		Description:   described.Description,
		Events:        described.Events,
		DeclaredSteps: ExtractDeclaredSteps(code),
		bytecode:      bytecode,
		limits:        limits,
	}, nil
}

// Execute runs `handle(event)` in a fresh, isolated QuickJS VM and returns the validated step contribution.
func (h *Handler) Execute(ctx context.Context, in EventInput) (*StepOutput, error) {
	if h == nil {
		return nil, errors.New("webhook handler is nil")
	}
	in = normalizeEventInput(in)

	started := time.Now()
	vm, err := newConfiguredVM(h.limits)
	if err != nil {
		return nil, err
	}
	defer vm.Close()

	stopInterrupt := context.AfterFunc(ctx, vm.Interrupt)
	defer stopInterrupt()

	if err := h.loadIntoVM(vm); err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(in)
	if err != nil {
		return nil, fmt.Errorf("webhook %q: encode event: %w", h.Name, err)
	}
	if err := vm.SetEvalTimeout(h.limits.Run); err != nil {
		return nil, err
	}
	rawOut, err := vm.Call("__threadifyWebhookHandle", string(encoded))
	if err != nil {
		return nil, h.formatRunErr(err)
	}
	return decodeStepOutput(h.Name, rawOut, started)
}

func normalizeEventInput(in EventInput) EventInput {
	if in.Body == nil {
		in.Body = map[string]any{}
	}
	if in.Headers == nil {
		in.Headers = map[string]string{}
	}
	if in.Raw == nil {
		in.Raw = in.Body
	}
	if in.Name == "" && in.Service != "" && in.Event != "" {
		in.Name = in.Service + "." + in.Event
	}
	return in
}

func (h *Handler) loadIntoVM(vm *quickjs.VM) error {
	if err := vm.SetEvalTimeout(h.limits.Load); err != nil {
		return err
	}
	if _, err := vm.EvalBytecode(h.bytecode); err != nil {
		return fmt.Errorf("webhook %q: load: %w", h.Name, err)
	}
	return nil
}

func decodeStepOutput(handlerName string, rawOut any, started time.Time) (*StepOutput, error) {
	var out StepOutput
	if err := json.Unmarshal([]byte(fmt.Sprint(rawOut)), &out); err != nil {
		return nil, fmt.Errorf("webhook %q: decode output: %w", handlerName, err)
	}
	if out.Context == nil {
		out.Context = map[string]string{}
	}
	if out.Refs == nil {
		out.Refs = map[string]string{}
	}
	out.DurationMs = time.Since(started).Milliseconds()
	return &out, nil
}

func (h *Handler) formatRunErr(err error) error {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "interrupted"):
		return fmt.Errorf("webhook %q timed out after %s", h.Name, h.limits.Run)
	case strings.Contains(msg, "out of memory"):
		return fmt.Errorf("webhook %q exceeded memory limit", h.Name)
	default:
		return fmt.Errorf("webhook %q: %w", h.Name, err)
	}
}

// ExtractDeclaredSteps collects only the step on objects returned by handle.
// Nested callbacks and properties inside context or refs are not outputs.
func ExtractDeclaredSteps(code string) []string {
	out := []string{}
	fn := webhookCallback(code)
	if fn == nil {
		return out
	}
	seen := map[js.IExpr]bool{}
	names := map[string]bool{}
	var collect func(js.IExpr, bool)
	collect = func(value js.IExpr, step bool) {
		value = fn.Resolve(value)
		if value == nil || seen[value] {
			return
		}
		seen[value] = true
		if cond, ok := value.(*js.CondExpr); ok {
			collect(cond.X, step)
			collect(cond.Y, step)
		} else if step {
			raw, _ := jsanalysis.String(value)
			if name := strings.TrimSpace(raw); name != "" && !names[name] {
				names[name] = true
				out = append(out, name)
			}
		} else if obj, ok := value.(*js.ObjectExpr); ok {
			collect(stepProperty(obj), true)
		}
	}
	walkHandlerReturns(fn, func(value js.IExpr) { collect(value, false) })
	return out
}

func walkHandlerReturns(fn *jsanalysis.Function, visit func(js.IExpr)) {
	jsanalysis.Inspect(fn.Body, func(node js.INode) bool {
		switch n := node.(type) {
		case *js.FuncDecl, *js.MethodDecl, *js.ArrowFunc:
			return false
		case *js.ReturnStmt:
			visit(n.Value)
			return false
		}
		return true
	})
}

func webhookCallback(code string) *jsanalysis.Function {
	if fn := jsanalysis.DefinitionCallback(code, "@threadify/webhooks", "webhook", "handle"); fn != nil {
		return fn
	}
	// Source previews may supply only the body of handle(event).
	fn, _ := jsanalysis.ParseFunction("function(event){" + code + "\n}")
	return fn
}

func stepProperty(obj *js.ObjectExpr) js.IExpr {
	// A later step property overrides an earlier one.
	for i := len(obj.List) - 1; i >= 0; i-- {
		prop := obj.List[i]
		if jsanalysis.PropertyName(prop.Name) == "step" {
			return prop.Value
		}
	}
	return nil
}

// GenerateWebhookEventsDTS produces `.threadify/types/webhook-events.d.ts` augmenting
// `@threadify/webhooks` `WebhookEvents` with `<service>.<event>` paths (and optional
// typed `event.body` JSON Schemas) collected from all connected webhook providers
// (for example Fused, Nango, etc.).
func GenerateWebhookEventsDTS(sources []string, specs []EventSpec) (string, []string) {
	byKey, allKeys := dedupeEventSpecs(specs)

	var b strings.Builder
	writeWebhookDTSHeader(&b, sources)
	b.WriteString("declare module \"@threadify/webhooks\" {\n")
	if len(allKeys) == 0 {
		b.WriteString("  interface WebhookEvents {}\n")
	} else {
		b.WriteString("  interface WebhookEvents {\n")
		for _, key := range allKeys {
			writeWebhookEventEntry(&b, key, byKey[key])
		}
		b.WriteString("  }\n")
	}
	b.WriteString("}\n")
	return b.String(), allKeys
}

func dedupeEventSpecs(specs []EventSpec) (map[string]EventSpec, []string) {
	byKey := make(map[string]EventSpec, len(specs))
	allKeys := make([]string, 0, len(specs))
	for _, spec := range specs {
		key := strings.TrimSpace(spec.Key)
		if key == "" || strings.Contains(key, "*") {
			continue
		}
		existing, seen := byKey[key]
		if !seen {
			byKey[key] = spec
			allKeys = append(allKeys, key)
			continue
		}
		// Prefer the richer entry when multiple providers/sources report the same event key.
		byKey[key] = mergeEventSpec(existing, spec)
	}
	sort.Strings(allKeys)
	return byKey, allKeys
}

func mergeEventSpec(existing, incoming EventSpec) EventSpec {
	if len(existing.Schema) == 0 && len(incoming.Schema) > 0 {
		return incoming
	}
	if existing.Summary == "" && incoming.Summary != "" {
		existing.Summary = incoming.Summary
	}
	return existing
}

func writeWebhookDTSHeader(b *strings.Builder, sources []string) {
	b.WriteString("// Auto-generated by Threadify from your connected webhook providers.\n")
	cleanSources := make([]string, 0, len(sources))
	for _, src := range sources {
		if s := strings.TrimSpace(src); s != "" {
			cleanSources = append(cleanSources, s)
		}
	}
	if len(cleanSources) > 0 {
		b.WriteString("// Sources: " + strings.Join(cleanSources, ", ") + "\n")
	}
	b.WriteString("// Refresh anytime with `threadify webhook init`.\n\n")
	b.WriteString("import \"@threadify/webhooks\";\n\n")
}

func writeWebhookEventEntry(b *strings.Builder, key string, spec EventSpec) {
	rawKey, _ := json.Marshal(key)
	tsType := "Record<string, any>"
	if len(spec.Schema) > 0 {
		tsType = renderJSONSchemaToTS(spec.Schema, spec.Components, map[string]bool{}, 0, "    ")
	}
	docLine := strings.TrimSpace(spec.Summary)
	if docLine == "" {
		docLine = strings.TrimSpace(spec.Description)
	}
	if docLine != "" {
		docLine = strings.ReplaceAll(docLine, "*/", "* /")
		docLine = strings.ReplaceAll(docLine, "\n", " ")
		b.WriteString("    /** " + docLine + " */\n")
	}
	b.WriteString("    " + string(rawKey) + ": " + tsType + ";\n")
}
