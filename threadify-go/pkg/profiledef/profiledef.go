// Package profiledef compiles code-defined Entity Profiles (`@threadify/profiles`):
// TypeScript definitions, compiled to CommonJS JavaScript by the CLI, that declare
// entity identity refs, typed metric Query ASTs, and Overview layouts.
//
// Every compilation runs in a fresh QuickJS VM under strict time, memory, and stack
// limits with no filesystem, network, clock, randomness, or imports outside
// `@threadify/profiles`.
package profiledef

import (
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

//go:embed profiles.d.ts
var typeDefinitions string

// TypeDefinitions returns the TypeScript types for "@threadify/profiles", which
// the CLI installs into `.threadify/profiles.d.ts` for editor autocomplete.
func TypeDefinitions() string { return typeDefinitions }

// Limits bound the resources a single profile compilation may consume.
type Limits struct {
	Load   time.Duration // time allowed to evaluate and extract the profile manifest
	Memory uintptr       // memory for the whole VM, in bytes
	Stack  uintptr       // maximum stack size, in bytes
}

// DefaultLimits matches the sandbox bounds used for code rulebooks.
var DefaultLimits = Limits{
	Load:   200 * time.Millisecond,
	Memory: 32 << 20,
	Stack:  512 << 10,
}

// ErrInvalidProfile wraps every problem found while compiling or validating a profile.
var ErrInvalidProfile = errors.New("invalid profile")

// Manifest is the canonical JSON-serializable profile definition extracted from
// compiled `.profile.ts` code.
type Manifest struct {
	Slug        string        `json:"slug"`
	Name        string        `json:"name"`
	Description string        `json:"description,omitempty"`
	Refs        []string      `json:"refs"`
	Sections    []SectionSpec `json:"sections,omitempty"`
	Metrics     []MetricSpec  `json:"metrics"`
	Overview    *OverviewSpec `json:"overview,omitempty"`
}

// SectionSpec groups related execution-backed fields and metrics under a stable
// API-addressable section key.
type SectionSpec struct {
	Key         string       `json:"key"`
	Label       string       `json:"label"`
	Description string       `json:"description,omitempty"`
	Fields      []MetricSpec `json:"fields"`
}

// MetricSpec describes a single custom field or metric declared on a profile.
// Query holds the raw canonical Query AST JSON (parsed by shared/metricbuilder).
type MetricSpec struct {
	Key         string          `json:"key"`
	Section     string          `json:"section,omitempty"`
	Label       string          `json:"label"`
	Description string          `json:"description,omitempty"`
	Unit        string          `json:"unit,omitempty"`
	Query       json.RawMessage `json:"query,omitempty"`
}

// EffectiveSections returns the ordered sections for this manifest. Any flat
// top-level metrics not assigned to a section are grouped under a "default"
// section so API and UI consumers always work with a uniform sectioned shape.
func (m *Manifest) EffectiveSections() []SectionSpec {
	if m == nil {
		return nil
	}
	out := make([]SectionSpec, 0, len(m.Sections)+1)
	out = append(out, m.Sections...)
	var unsectioned []MetricSpec
	for _, metric := range m.Metrics {
		if metric.Section == "" {
			unsectioned = append(unsectioned, metric)
		}
	}
	if len(unsectioned) > 0 {
		out = append(out, SectionSpec{
			Key:    "default",
			Label:  "Metrics",
			Fields: unsectioned,
		})
	}
	return out
}

// OverviewSpec describes the Overview layout declared via `view(...)`.
type OverviewSpec struct {
	SchemaVersion int                 `json:"schemaVersion"`
	Title         string              `json:"title"`
	Description   string              `json:"description"`
	Range         string              `json:"range"`
	Columns       int                 `json:"columns"`
	Blocks        []OverviewBlockSpec `json:"blocks"`
}

// OverviewBlockSpec describes one block inside an Overview layout.
type OverviewBlockSpec struct {
	ID        string   `json:"id"`
	Source    string   `json:"source"`
	Title     string   `json:"title"`
	MetricKey string   `json:"metricKey,omitempty"`
	Display   string   `json:"display,omitempty"`
	Accent    string   `json:"accent,omitempty"`
	Width     string   `json:"width,omitempty"`
	Goal      *float64 `json:"goal,omitempty"`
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

// wrap turns CommonJS output (what the CLI's compiler produces) into a script
// whose only import is "@threadify/profiles".
func wrap(code string) string {
	return "(function (module, exports, require) {\n" + code +
		"\n})(__threadifyModule, __threadifyModule.exports, __threadifyRequire);"
}

func effectiveLimits(limits Limits) Limits {
	if limits.Load <= 0 {
		limits.Load = DefaultLimits.Load
	}
	if limits.Memory == 0 {
		limits.Memory = DefaultLimits.Memory
	}
	if limits.Stack == 0 {
		limits.Stack = DefaultLimits.Stack
	}
	return limits
}

// newVM returns a sandboxed QuickJS VM with the profiles SDK preloaded.
func newVM(limits Limits) (*quickjs.VM, error) {
	sdk, err := compiledSDK()
	if err != nil {
		return nil, fmt.Errorf("load profiles SDK: %w", err)
	}
	vm, err := quickjs.NewVM()
	if err != nil {
		return nil, err
	}
	vm.SetMemoryLimit(limits.Memory)
	vm.SetMaxStackSize(limits.Stack)
	if _, err := vm.EvalBytecode(sdk); err != nil {
		vm.Close()
		return nil, fmt.Errorf("load profiles SDK: %w", err)
	}
	return vm, nil
}

func formatVMErr(err error, limits Limits) error {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "interrupted"):
		return fmt.Errorf("%w: profile evaluation took longer than %s", ErrInvalidProfile, limits.Load)
	case strings.Contains(msg, "out of memory"):
		return fmt.Errorf("%w: profile evaluation exceeded memory limit", ErrInvalidProfile)
	default:
		return fmt.Errorf("%w: %v", ErrInvalidProfile, err)
	}
}

// Compile evaluates CommonJS JavaScript produced from a `.profile.ts` file inside
// a fresh sandboxed QuickJS VM and extracts the validated profile Manifest.
func Compile(jsCode string, limits Limits) (*Manifest, error) {
	if strings.TrimSpace(jsCode) == "" {
		return nil, fmt.Errorf("%w: the file is empty", ErrInvalidProfile)
	}
	limits = effectiveLimits(limits)

	vm, err := newVM(limits)
	if err != nil {
		return nil, err
	}
	defer vm.Close()

	script := wrap(jsCode)
	bytecode, err := vm.Compile(script, quickjs.EvalGlobal)
	if err != nil {
		return nil, formatVMErr(err, limits)
	}
	if err := vm.SetEvalTimeout(limits.Load); err != nil {
		return nil, err
	}
	if _, err := vm.EvalBytecode(bytecode); err != nil {
		return nil, formatVMErr(err, limits)
	}
	raw, err := vm.Call("__threadifyDescribeProfile")
	if err != nil {
		return nil, formatVMErr(err, limits)
	}
	return decodeProfileManifest(raw)
}

func decodeProfileManifest(raw any) (*Manifest, error) {
	var manifest Manifest
	if err := json.Unmarshal([]byte(fmt.Sprint(raw)), &manifest); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidProfile, err)
	}
	if manifest.Slug == "" || manifest.Name == "" || len(manifest.Refs) == 0 {
		return nil, fmt.Errorf("%w: incomplete profile manifest", ErrInvalidProfile)
	}
	if manifest.Metrics == nil {
		manifest.Metrics = []MetricSpec{}
	}
	return &manifest, nil
}
