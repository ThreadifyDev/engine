package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/pkg/rulebook"
)

// Code rulebooks define runtime thread validation in sandboxed JavaScript.
// A rulebook is stored as a contract version: Content holds the compiled
// JavaScript, Source what the author uploaded, and Graph a small JSON record
// (codeRulebookGraph) that marks the version as code and lists its rules.

const codeRulebookFormat = "code"

// Violation types for code rulebook verdicts.
const (
	ViolationRuleViolated = "rule_violated"
	ViolationRuleError    = "rule_error"
)

// ErrNotCodeRulebook is returned for contract versions without code rulebook metadata.
var ErrNotCodeRulebook = errors.New("contract version is not a code rulebook")

// ErrNoLiveRulebookVersion is returned when a rulebook has only draft/archived versions.
var ErrNoLiveRulebookVersion = errors.New("rulebook has no live published version")

// ErrCircularRulebookImport is returned when rulebook imports form a cycle.
var ErrCircularRulebookImport = errors.New("circular rulebook import")

// codeRulebookGraph is stored in contract_versions.graph for code rulebooks.
type codeRulebookGraph struct {
	Format   string               `json:"format"`
	Rulebook string               `json:"rulebook"`
	Rules    []rulebook.Rule      `json:"rules"`
	Imports  []rulebook.ImportRef `json:"imports,omitempty"`
}

func codeRulebookGraphJSON(rb *rulebook.Rulebook) (json.RawMessage, error) {
	return json.Marshal(codeRulebookGraph{
		Format:   codeRulebookFormat,
		Rulebook: rb.Name,
		Rules:    rb.Rules,
		Imports:  rb.Imports,
	})
}

func domainImportsFromRulebook(rb *rulebook.Rulebook) []domain.RulebookImport {
	if rb == nil || len(rb.Imports) == 0 {
		return nil
	}
	out := make([]domain.RulebookImport, len(rb.Imports))
	for i, imp := range rb.Imports {
		out[i] = domain.RulebookImport{TargetName: imp.Name, PinnedVersion: imp.Version}
	}
	return out
}

func isCodeRulebookVersion(v *domain.ContractVersion) bool {
	if v == nil || len(v.Graph) == 0 {
		return false
	}
	var marker struct {
		Format string `json:"format"`
	}
	return json.Unmarshal(v.Graph, &marker) == nil && marker.Format == codeRulebookFormat
}

// RuleStepLog stores a thread's ordered step history for code rulebooks.
type RuleStepLog interface {
	Append(ctx context.Context, threadID string, step rulebook.Step) error
	List(ctx context.Context, threadID string) ([]rulebook.Step, error)
}

type ruleStepLog = RuleStepLog

// contractRepo is the narrow contract persistence interface needed by CodeRulebookService.
type contractRepo interface {
	GetContractAndVersionByName(ctx context.Context, name, companyID string, version int) (*domain.Contract, *domain.ContractVersion, error)
}

// ThreadRelationProvider creates a company-scoped RelationResolver so rules can
// lazily read linked parent/child threads via thread.parent() / thread.children().
type ThreadRelationProvider interface {
	ForCompany(companyID string) rulebook.RelationResolver
}

type contractMutateNotifier interface {
	OnMutate(fn func())
}

const liveRulebookCacheTTL = 1 * time.Second

type cachedLiveRulebook struct {
	version   int
	rb        *rulebook.Rulebook
	expiresAt time.Time
}

type cachedRulebookBundle struct {
	rootVersion int
	bundle      *rulebook.Bundle
	immutable   bool
	expiresAt   time.Time
}

// CodeRulebookService loads compiled rulebooks and runs them for threads.
type CodeRulebookService struct {
	contracts   contractRepo
	steps       ruleStepLog
	relations   ThreadRelationProvider
	limits      rulebook.Limits
	logger      *zap.Logger
	cache       sync.Map // company/name/version -> *rulebook.Rulebook; versions never change
	liveCache   sync.Map // company/name -> cachedLiveRulebook (only when contracts notifies mutations)
	bundleCache sync.Map // company/name/reqVersion -> cachedRulebookBundle
}

// NewCodeRulebookService creates the service. Versions are immutable, so
// compiled rulebooks are cached for the life of the process.
func NewCodeRulebookService(contracts contractRepo, steps ruleStepLog, logger *zap.Logger) *CodeRulebookService {
	if logger == nil {
		logger = zap.NewNop()
	}
	s := &CodeRulebookService{contracts: contracts, steps: steps, limits: rulebook.DefaultLimits, logger: logger}
	if notifier, ok := contracts.(contractMutateNotifier); ok {
		notifier.OnMutate(s.InvalidateLiveCache)
	}
	return s
}

// InvalidateLiveCache clears cached live-version pointers and unpinned bundles.
func (s *CodeRulebookService) InvalidateLiveCache() {
	if s == nil {
		return
	}
	s.liveCache.Range(func(k, _ any) bool {
		s.liveCache.Delete(k)
		return true
	})
	s.bundleCache.Range(func(k, v any) bool {
		if entry, ok := v.(cachedRulebookBundle); !ok || !entry.immutable {
			s.bundleCache.Delete(k)
		}
		return true
	})
}

// SetRelationProvider enables lazy parent/child thread lookups inside rules.
func (s *CodeRulebookService) SetRelationProvider(provider ThreadRelationProvider) {
	if s != nil {
		s.relations = provider
	}
}

func (s *CodeRulebookService) relationResolverFor(thread *domain.Thread) rulebook.RelationResolver {
	if s == nil || s.relations == nil || thread == nil || thread.CompanyID == "" {
		return nil
	}
	return s.relations.ForCompany(thread.CompanyID)
}

func rulebookCacheKey(companyID, name string, version int) string {
	return companyID + "\x00" + name + "\x00" + strconv.Itoa(version)
}

// Resolve returns the root rulebook for a contract name and version. Version 0
// means the live published version; the resolved version is returned so a new
// thread can pin it. Also validates that transitive imports resolve without cycles.
func (s *CodeRulebookService) Resolve(ctx context.Context, name string, version int, companyID string) (int, *rulebook.Rulebook, error) {
	resolvedVersion, bundle, err := s.ResolveBundle(ctx, name, version, companyID, nil)
	if err != nil {
		return 0, nil, err
	}
	return resolvedVersion, bundle.Root.Rulebook, nil
}

// resolveSingle loads and caches one immutable compiled rulebook version.
// When version == 0, it resolves the rulebook's live version (never a draft).
func (s *CodeRulebookService) resolveSingle(ctx context.Context, name string, version int, companyID string) (int, *rulebook.Rulebook, error) {
	if version > 0 {
		if cached, ok := s.cache.Load(rulebookCacheKey(companyID, name, version)); ok {
			return version, cached.(*rulebook.Rulebook), nil
		}
	}

	_, hasNotifier := s.contracts.(contractMutateNotifier)
	liveKey := companyID + "\x00" + name
	if version == 0 && hasNotifier {
		if raw, ok := s.liveCache.Load(liveKey); ok {
			if entry := raw.(cachedLiveRulebook); time.Now().Before(entry.expiresAt) {
				return entry.version, entry.rb, nil
			}
		}
	}

	wantLive := version == 0
	contract, stored, err := s.contracts.GetContractAndVersionByName(ctx, name, companyID, version)
	if err != nil && contract == nil {
		return 0, nil, fmt.Errorf("rulebook %q: %w", name, err)
	}
	if wantLive {
		if contract.LiveVersion != nil && *contract.LiveVersion > 0 {
			version = *contract.LiveVersion
		} else {
			version = contract.LatestVersion
		}
	}
	if err != nil {
		return 0, nil, fmt.Errorf("rulebook %q v%d: %w", name, version, err)
	}

	if wantLive && contract.LiveVersion == nil &&
		(stored.Status == domain.ContractVersionStatusDraft || stored.Status == domain.ContractVersionStatusArchived) {
		return 0, nil, fmt.Errorf("%w: %q has no published live version", ErrNoLiveRulebookVersion, name)
	}
	if !isCodeRulebookVersion(stored) {
		return 0, nil, fmt.Errorf("%w: %q v%d is not a code rulebook; republish it as a code rulebook", ErrNotCodeRulebook, name, version)
	}

	key := rulebookCacheKey(companyID, name, version)
	canCacheVersion := !wantLive || (contract.LiveVersion != nil && *contract.LiveVersion == version) ||
		(stored.Status != domain.ContractVersionStatusDraft && stored.Status != domain.ContractVersionStatusArchived)
	if canCacheVersion {
		if cached, ok := s.cache.Load(key); ok {
			rb := cached.(*rulebook.Rulebook)
			if wantLive && hasNotifier {
				s.liveCache.Store(liveKey, cachedLiveRulebook{
					version:   version,
					rb:        rb,
					expiresAt: time.Now().Add(liveRulebookCacheTTL),
				})
			}
			return version, rb, nil
		}
	}

	compiled, err := rulebook.Compile(stored.Content, s.limits)
	if err != nil {
		return 0, nil, fmt.Errorf("rulebook %q v%d: %w", name, version, err)
	}
	if canCacheVersion {
		actual, _ := s.cache.LoadOrStore(key, compiled)
		compiled = actual.(*rulebook.Rulebook)
		if wantLive && hasNotifier {
			s.liveCache.Store(liveKey, cachedLiveRulebook{
				version:   version,
				rb:        compiled,
				expiresAt: time.Now().Add(liveRulebookCacheTTL),
			})
		}
	}
	return version, compiled, nil
}

// ResolveBundle resolves a root rulebook and all of its transitive imports into a
// deterministic, cycle-free Bundle. Optional overrides supply local unsynced
// compiled rulebooks by name (used by backtest `rule test`).
func (s *CodeRulebookService) ResolveBundle(
	ctx context.Context,
	name string,
	version int,
	companyID string,
	overrides map[string]*rulebook.Rulebook,
) (int, *rulebook.Bundle, error) {
	_, hasNotifier := s.contracts.(contractMutateNotifier)
	bundleKey := rulebookCacheKey(companyID, name, version)
	if len(overrides) == 0 {
		if raw, ok := s.bundleCache.Load(bundleKey); ok {
			entry := raw.(cachedRulebookBundle)
			if entry.immutable || (hasNotifier && time.Now().Before(entry.expiresAt)) {
				return entry.rootVersion, entry.bundle, nil
			}
		}
	}

	var rootVersion int
	var root *rulebook.Rulebook
	var err error
	if overrides != nil && overrides[name] != nil {
		root = overrides[name]
		rootVersion = 0
	} else {
		rootVersion, root, err = s.resolveSingle(ctx, name, version, companyID)
		if err != nil {
			return 0, nil, err
		}
	}
	bundle, allPinned, err := s.buildBundleTracked(ctx, companyID, rulebook.VersionedRulebook{Version: rootVersion, Rulebook: root}, overrides)
	if err != nil {
		return 0, nil, err
	}
	if len(overrides) == 0 {
		immutable := version > 0 && allPinned
		if immutable || hasNotifier {
			s.bundleCache.Store(bundleKey, cachedRulebookBundle{
				rootVersion: rootVersion,
				bundle:      bundle,
				immutable:   immutable,
				expiresAt:   time.Now().Add(liveRulebookCacheTTL),
			})
		}
	}
	return rootVersion, bundle, nil
}

// BuildBundleForCandidate resolves transitive imports for an unsynced compiled
// rulebook (and optional local overrides).
func (s *CodeRulebookService) BuildBundleForCandidate(
	ctx context.Context,
	companyID string,
	candidate *rulebook.Rulebook,
	overrides map[string]*rulebook.Rulebook,
) (*rulebook.Bundle, error) {
	bundle, _, err := s.buildBundleTracked(ctx, companyID, rulebook.VersionedRulebook{Version: 0, Rulebook: candidate}, overrides)
	return bundle, err
}

func (s *CodeRulebookService) buildBundleTracked(
	ctx context.Context,
	companyID string,
	root rulebook.VersionedRulebook,
	overrides map[string]*rulebook.Rulebook,
) (*rulebook.Bundle, bool, error) {
	bundle := &rulebook.Bundle{
		Root:    root,
		Members: []rulebook.VersionedRulebook{root},
	}
	if len(root.Rulebook.Imports) == 0 {
		return bundle, true, nil
	}
	allPinned := true
	seenMember := map[string]bool{fmt.Sprintf("%s@%d", root.Rulebook.Name, root.Version): true}
	stack := []string{root.Rulebook.Name}
	inStack := map[string]bool{root.Rulebook.Name: true}

	var walk func(imports []rulebook.ImportRef, depth int) error
	walk = func(imports []rulebook.ImportRef, depth int) error {
		if depth > rulebook.MaxImportDepth {
			return fmt.Errorf("rulebook imports exceed maximum depth of %d", rulebook.MaxImportDepth)
		}
		for _, imp := range imports {
			if inStack[imp.Name] {
				cycle := append(append([]string(nil), stack...), imp.Name)
				return fmt.Errorf("%w: %s", ErrCircularRulebookImport, joinChain(cycle))
			}
			var depVer int
			var depRB *rulebook.Rulebook
			var err error
			if overrides != nil && overrides[imp.Name] != nil {
				depRB = overrides[imp.Name]
				depVer = 0
				allPinned = false
			} else {
				reqVer := 0
				if imp.Version != nil {
					reqVer = *imp.Version
				} else {
					allPinned = false
				}
				depVer, depRB, err = s.resolveSingle(ctx, imp.Name, reqVer, companyID)
				if err != nil {
					return fmt.Errorf("imported rulebook %q: %w", imp.Name, err)
				}
			}
			key := fmt.Sprintf("%s@%d", depRB.Name, depVer)
			if !seenMember[key] {
				if len(bundle.Members)-1 >= rulebook.MaxTransitiveImports {
					return fmt.Errorf("rulebook exceeds maximum of %d transitive imports", rulebook.MaxTransitiveImports)
				}
				seenMember[key] = true
				bundle.Members = append(bundle.Members, rulebook.VersionedRulebook{Version: depVer, Rulebook: depRB})
			}
			if len(depRB.Imports) > 0 {
				stack = append(stack, depRB.Name)
				inStack[depRB.Name] = true
				if err := walk(depRB.Imports, depth+1); err != nil {
					return err
				}
				delete(inStack, depRB.Name)
				stack = stack[:len(stack)-1]
			}
		}
		return nil
	}
	if err := walk(root.Rulebook.Imports, 1); err != nil {
		return nil, false, err
	}
	return bundle, allPinned, nil
}

func joinChain(names []string) string {
	out := ""
	for i, n := range names {
		if i > 0 {
			out += " -> "
		}
		out += n
	}
	return out
}

// ForThread returns the resolved rulebook bundle a thread is pinned to.
func (s *CodeRulebookService) ForThread(ctx context.Context, thread *domain.Thread) (*rulebook.Bundle, error) {
	if thread == nil || thread.ContractName == "" {
		return nil, errors.New("thread has no rulebook")
	}
	version := 0
	if thread.ContractVersion != nil {
		version = *thread.ContractVersion
	}
	_, bundle, err := s.ResolveBundle(ctx, thread.ContractName, version, thread.CompanyID, nil)
	return bundle, err
}

// ruleThread builds the thread as rules see it.
func ruleThread(thread *domain.Thread, steps []rulebook.Step) rulebook.Thread {
	if steps == nil {
		steps = []rulebook.Step{}
	}
	startedAt := ""
	if !thread.StartedAt.IsZero() {
		startedAt = thread.StartedAt.UTC().Format(time.RFC3339Nano)
	}
	return rulebook.Thread{
		ID:        thread.ID,
		Contract:  thread.ContractName,
		Status:    string(thread.Status),
		StartedAt: startedAt,
		Refs:      thread.Refs,
		Tags:      thread.Tags,
		Steps:     steps,
	}
}

// ruleStepFromEvent describes a recorded step for rules. Retries counts the
// earlier attempts of the same step that didn't succeed.
func ruleStepFromEvent(req *domain.RecordEventCmd, ownerID string, history []rulebook.Step) rulebook.Step {
	retries := 0
	for _, s := range history {
		if s.Name == req.StepName && s.Status != StepStatusSuccess {
			retries++
		}
	}
	return rulebook.Step{
		Name:    req.StepName,
		Status:  req.Status,
		Context: convertContext(req.Context),
		Actor:   ownerID,
		Service: req.ServiceName,
		At:      recordEventTimestamp(req).UTC().Format(time.RFC3339Nano),
		Retries: retries,
	}
}

// EvaluateStepOnly runs `on` rules against the thread's current step log and
// returns the evaluated rulebook.Step alongside the rulebook.Result WITHOUT
// appending to the step log yet (used when the backend commits step log, step
// state, and wait result in a single atomic SQL CTE).
func (s *CodeRulebookService) EvaluateStepOnly(ctx context.Context, rb *rulebook.Bundle, thread *domain.Thread, req *domain.RecordEventCmd, ownerID string) (rulebook.Step, *rulebook.Result, error) {
	history, err := s.steps.List(ctx, thread.ID)
	if err != nil {
		return rulebook.Step{}, nil, err
	}
	step := ruleStepFromEvent(req, ownerID, history)
	result, err := rb.Evaluate(ctx, rulebook.Input{
		Trigger:   rulebook.TriggerStep,
		Step:      &step,
		Thread:    ruleThread(thread, append(history, step)),
		Relations: s.relationResolverFor(thread),
	})
	if err != nil {
		return rulebook.Step{}, nil, err
	}
	return step, result, nil
}

// EvaluateStep runs `on` rules for a step that landed and adds the step to the
// thread's step log. Rules see the thread with the new step at the end.
func (s *CodeRulebookService) EvaluateStep(ctx context.Context, rb *rulebook.Bundle, thread *domain.Thread, req *domain.RecordEventCmd, ownerID string) (*rulebook.Result, error) {
	step, result, err := s.EvaluateStepOnly(ctx, rb, thread, req, ownerID)
	if err != nil {
		return nil, err
	}
	if err := s.steps.Append(ctx, thread.ID, step); err != nil {
		s.logger.Error("failed to record step for rulebooks", zap.String("thread_id", thread.ID), zap.Error(err))
	}
	return result, nil
}

// EvaluateBefore runs `before` rules for a step that asks to run.
func (s *CodeRulebookService) EvaluateBefore(ctx context.Context, rb *rulebook.Bundle, thread *domain.Thread, stepName, ownerID string) (*rulebook.Result, error) {
	history, err := s.steps.List(ctx, thread.ID)
	if err != nil {
		return nil, err
	}
	step := rulebook.Step{Name: stepName, Status: "pending", Context: map[string]any{}, Actor: ownerID}
	return rb.Evaluate(ctx, rulebook.Input{
		Trigger:   rulebook.TriggerBefore,
		Step:      &step,
		Thread:    ruleThread(thread, history),
		Relations: s.relationResolverFor(thread),
	})
}

// EvaluateThreadEnd runs rules `on` "$thread.completed", "$thread.cancelled" or
// "$thread.*", matched against the thread's status.
func (s *CodeRulebookService) EvaluateThreadEnd(ctx context.Context, rb *rulebook.Bundle, thread *domain.Thread) (*rulebook.Result, error) {
	history, err := s.steps.List(ctx, thread.ID)
	if err != nil {
		return nil, err
	}
	return rb.Evaluate(ctx, rulebook.Input{
		Trigger:   rulebook.TriggerThreadEnd,
		Thread:    ruleThread(thread, history),
		Relations: s.relationResolverFor(thread),
	})
}

// EvaluateWorkflowEvent runs rules `on` "$workflow.completed", "$workflow.failed"
// or "$workflow.*" for a finished workflow run triggered on thread.
func (s *CodeRulebookService) EvaluateWorkflowEvent(ctx context.Context, rb *rulebook.Bundle, thread *domain.Thread, outcome rulebook.WorkflowOutcome) (*rulebook.Result, error) {
	history, err := s.steps.List(ctx, thread.ID)
	if err != nil {
		return nil, err
	}
	return rb.Evaluate(ctx, rulebook.Input{
		Trigger:   rulebook.TriggerWorkflow,
		Thread:    ruleThread(thread, history),
		Relations: s.relationResolverFor(thread),
		Workflow:  &outcome,
	})
}

// EvaluateAfter runs a single `after` rule when its deadline expires.
func (s *CodeRulebookService) EvaluateAfter(
	ctx context.Context,
	rb *rulebook.Bundle,
	thread *domain.Thread,
	sourceRulebook, ruleName string,
	triggerStep *rulebook.Step,
	deadlineAt time.Time,
) (*rulebook.Result, error) {
	history, err := s.steps.List(ctx, thread.ID)
	if err != nil {
		return nil, err
	}
	return rb.Evaluate(ctx, rulebook.Input{
		Trigger:        rulebook.TriggerAfter,
		Step:           triggerStep,
		RuleName:       ruleName,
		SourceRulebook: sourceRulebook,
		DeadlineAt:     deadlineAt.UTC().Format(time.RFC3339Nano),
		Thread:         ruleThread(thread, history),
		Relations:      s.relationResolverFor(thread),
	})
}

// ruleViolations turns verdicts that didn't pass into validation
// notifications, the same shape the legacy checks produce.
func ruleViolations(rulebookName string, verdicts []rulebook.Verdict) []domain.ValidationNotification {
	var out []domain.ValidationNotification
	for _, v := range verdicts {
		if v.Outcome == rulebook.OutcomePassed {
			continue
		}
		kind, message := ViolationRuleViolated, v.Message
		if v.Outcome == rulebook.OutcomeError {
			kind = ViolationRuleError
			message = fmt.Sprintf("Rule %q couldn't run: %s", v.Rule, v.Message)
		}
		details := map[string]interface{}{"rule": v.Rule, "rulebook": rulebookName, "outcome": v.Outcome}
		if v.SourceRulebook != "" && v.SourceRulebook != rulebookName {
			details["sourceRulebook"] = v.SourceRulebook
			if v.SourceVersion > 0 {
				details["sourceVersion"] = v.SourceVersion
			}
		}
		if v.Evidence != nil {
			details["evidence"] = v.Evidence
		}
		out = append(out, domain.ValidationNotification{
			ViolationType: kind,
			Severity:      v.Severity,
			Message:       message,
			Details:       details,
		})
	}
	return out
}

// openContractGraph lets the step-state transaction record a step without
// static graph constraints: no transitions, prerequisites, terminal steps or retry
// limits. Code rulebook verdicts are passed in alongside it.
func openContractGraph() *domain.ContractGraph { return &domain.ContractGraph{} }

// openWaitGraph lets a waitFor claim through once `before` rules allowed it.
func openWaitGraph(stepName string) *domain.ContractGraph {
	g := openContractGraph()
	g.Graph.EntryPoints = []string{stepName}
	return g
}
