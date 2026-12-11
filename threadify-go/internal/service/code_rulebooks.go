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

	shderrors "threadify-go/shared/errors"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/pkg/rulebook"
)

// Code rulebooks define runtime thread validation in sandboxed JavaScript.
// A rulebook is stored as a rulebook version: Content holds the compiled
// JavaScript, Source what the author uploaded, and Graph a small JSON record
// (codeRulebookGraph) that marks the version as code and lists its rules.

const codeRulebookFormat = "code"

// Violation types for code rulebook verdicts.
const (
	ViolationRuleViolated = "rule_violated"
	ViolationRuleError    = "rule_error"
)

// ErrNotCodeRulebook is returned for rulebook versions without code rulebook metadata.
var ErrNotCodeRulebook = errors.New("rulebook version is not a code rulebook")

// ErrNoLiveRulebookVersion is returned when a rulebook has only draft/archived versions.
var ErrNoLiveRulebookVersion = errors.New("rulebook has no live published version")

// ErrCircularRulebookImport is returned when rulebook imports form a cycle.
var ErrCircularRulebookImport = errors.New("circular rulebook import")

// ImportNotSharedError indicates a rulebook import is not permitted by sharing rules.
// It matches shderrors.ErrAccessDenied via errors.Is while preserving the exact user-facing message.
type ImportNotSharedError struct {
	Message string
}

func (e *ImportNotSharedError) Error() string { return e.Message }

func (e *ImportNotSharedError) Is(target error) bool { return target == shderrors.ErrAccessDenied }

type resolveBundleOptions struct {
	checkSharing bool
}

// ResolveBundleOption customizes ResolveBundle behavior.
type ResolveBundleOption func(*resolveBundleOptions)

// WithCheckSharing enforces rulebook sharing rules on every import edge in the
// resolved bundle. Used at thread start; omitted on per-step evaluation so
// already-running threads finish cleanly if a shared rulebook is later unshared.
func WithCheckSharing() ResolveBundleOption {
	return func(o *resolveBundleOptions) { o.checkSharing = true }
}

// codeRulebookGraph is stored in rulebook_versions.graph for code rulebooks.
type codeRulebookGraph struct {
	Format   string               `json:"format"`
	Rulebook string               `json:"rulebook"`
	Rules    []rulebook.Rule      `json:"rules"`
	Imports  []rulebook.ImportRef `json:"imports,omitempty"`
	Steps    *rulebook.StepScope  `json:"steps,omitempty"`
}

func codeRulebookGraphJSON(rb *rulebook.Rulebook) (json.RawMessage, error) {
	return json.Marshal(codeRulebookGraph{
		Format:   codeRulebookFormat,
		Rulebook: rb.Name,
		Rules:    rb.Rules,
		Imports:  rb.Imports,
		Steps:    rb.Steps,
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

func isCodeRulebookVersion(v *domain.StoredRulebookVersion) bool {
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

// ThreadGuardrailStore persists a thread's capped omitted-step counters,
// coalesced denied `can` / disallowed step attempts, and active `ctx.next(...)`
// expectations. Implemented by postgres.LiveRuleStepRepository.
type ThreadGuardrailStore interface {
	RecordOmittedStep(ctx context.Context, threadID, stepName string) (map[string]int64, error)
	GetOmittedSteps(ctx context.Context, threadID string) (map[string]int64, error)
	RecordDenial(ctx context.Context, threadID string, denial rulebook.StepDenial) (bool, error)
	ListDenials(ctx context.Context, threadID string) ([]rulebook.StepDenial, error)
	SetNextSteps(ctx context.Context, threadID string, next []rulebook.NextStepExpectation) error
	GetNextSteps(ctx context.Context, threadID string) ([]rulebook.NextStepExpectation, error)
}

type ruleStepLog = RuleStepLog

// rulebookRepo is the narrow rulebook persistence interface needed by CodeRulebookService.
type rulebookRepo interface {
	GetRulebookAndVersionByName(ctx context.Context, name, companyID string, version int) (*domain.StoredRulebook, *domain.StoredRulebookVersion, error)
}

// ThreadRelationProvider creates a company-scoped RelationResolver so rules can
// lazily read linked parent/child threads via thread.parent() / thread.children().
type ThreadRelationProvider interface {
	ForCompany(companyID string) rulebook.RelationResolver
}

type rulebookMutateNotifier interface {
	OnMutate(fn func())
}

type rulebookSharingReader interface {
	GetRulebookSharing(ctx context.Context, companyID, name string) (domain.RulebookSharingState, error)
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

type cachedRulebookSharing struct {
	state     domain.RulebookSharingState
	expiresAt time.Time
}

// CodeRulebookService loads compiled rulebooks and runs them for threads.
type CodeRulebookService struct {
	rulebooks    rulebookRepo
	steps        ruleStepLog
	guardrails   ThreadGuardrailStore
	relations    ThreadRelationProvider
	limits       rulebook.Limits
	logger       *zap.Logger
	cache        sync.Map // company/name/version -> *rulebook.Rulebook; versions never change
	liveCache    sync.Map // company/name -> cachedLiveRulebook (only when rulebooks notifies mutations)
	bundleCache  sync.Map // company/name/reqVersion -> cachedRulebookBundle
	sharingCache sync.Map // company/name -> cachedRulebookSharing (only when rulebooks notifies mutations)
}

// NewCodeRulebookService creates the service. Versions are immutable, so
// compiled rulebooks are cached for the life of the process.
func NewCodeRulebookService(rulebooks rulebookRepo, steps ruleStepLog, logger *zap.Logger) *CodeRulebookService {
	if logger == nil {
		logger = zap.NewNop()
	}
	s := &CodeRulebookService{rulebooks: rulebooks, steps: steps, limits: rulebook.DefaultLimits, logger: logger}
	if gs, ok := steps.(ThreadGuardrailStore); ok {
		s.guardrails = gs
	}
	if notifier, ok := rulebooks.(rulebookMutateNotifier); ok {
		notifier.OnMutate(s.InvalidateLiveCache)
	}
	return s
}

// SetGuardrailStore configures the store used for omitted-step counters and
// coalesced denied `can` attempts.
func (s *CodeRulebookService) SetGuardrailStore(store ThreadGuardrailStore) {
	if s != nil {
		s.guardrails = store
	}
}

// RecordOmittedStep bumps the capped omitted_steps counter map for threadID.
func (s *CodeRulebookService) RecordOmittedStep(ctx context.Context, threadID, stepName string) (map[string]int64, error) {
	if s == nil || s.guardrails == nil {
		return nil, nil
	}
	return s.guardrails.RecordOmittedStep(ctx, threadID, stepName)
}

// GetOmittedSteps returns the thread's capped omitted_steps counter map.
func (s *CodeRulebookService) GetOmittedSteps(ctx context.Context, threadID string) (map[string]int64, error) {
	if s == nil || s.guardrails == nil {
		return map[string]int64{}, nil
	}
	return s.guardrails.GetOmittedSteps(ctx, threadID)
}

// RecordDenial records (and coalesces consecutive identical) denied attempts on threadID.
// Returns inserted=true when a new denial row was created rather than coalesced.
func (s *CodeRulebookService) RecordDenial(ctx context.Context, threadID string, denial rulebook.StepDenial) (bool, error) {
	if s == nil || s.guardrails == nil {
		return false, nil
	}
	return s.guardrails.RecordDenial(ctx, threadID, denial)
}

// ListDenials returns the thread's coalesced denied attempts, oldest first.
func (s *CodeRulebookService) ListDenials(ctx context.Context, threadID string) ([]rulebook.StepDenial, error) {
	if s == nil || s.guardrails == nil {
		return []rulebook.StepDenial{}, nil
	}
	return s.guardrails.ListDenials(ctx, threadID)
}

// GetNextSteps returns the thread's active `ctx.next(...)` expectations.
func (s *CodeRulebookService) GetNextSteps(ctx context.Context, threadID string) ([]rulebook.NextStepExpectation, error) {
	if s == nil || s.guardrails == nil {
		return []rulebook.NextStepExpectation{}, nil
	}
	return s.guardrails.GetNextSteps(ctx, threadID)
}

// SetNextSteps persists the thread's active `ctx.next(...)` expectations.
func (s *CodeRulebookService) SetNextSteps(ctx context.Context, threadID string, next []rulebook.NextStepExpectation) error {
	if s == nil || s.guardrails == nil {
		return nil
	}
	return s.guardrails.SetNextSteps(ctx, threadID, next)
}

// ApplyNextStepTransition updates the thread's pending next-step expectations
// after a step lands and/or rules emit new `ctx.next(...)` declarations,
// skipping persistence when nothing changed.
func (s *CodeRulebookService) ApplyNextStepTransition(
	ctx context.Context,
	threadID string,
	landedStep *rulebook.Step,
	emitted []rulebook.NextStepExpectation,
	at time.Time,
) error {
	if s == nil || s.guardrails == nil || threadID == "" {
		return nil
	}
	current, err := s.guardrails.GetNextSteps(ctx, threadID)
	if err != nil {
		return err
	}
	if len(current) == 0 && len(emitted) == 0 {
		return nil
	}
	setAt := ""
	if !at.IsZero() {
		setAt = at.UTC().Format(time.RFC3339Nano)
	}
	updated := rulebook.ApplyNextStepTransition(current, landedStep, emitted, setAt)
	if rulebook.NextStepsEqual(current, updated) {
		return nil
	}
	return s.guardrails.SetNextSteps(ctx, threadID, updated)
}

// InvalidateLiveCache clears cached live-version pointers, sharing state, and unpinned bundles.
func (s *CodeRulebookService) InvalidateLiveCache() {
	if s == nil {
		return
	}
	s.liveCache.Range(func(k, _ any) bool {
		s.liveCache.Delete(k)
		return true
	})
	s.sharingCache.Range(func(k, _ any) bool {
		s.sharingCache.Delete(k)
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

// Resolve returns the root rulebook for a rulebook name and version. Version 0
// means the live published version; the resolved version is returned so a new
// thread can pin it. Also validates that transitive imports resolve without cycles
// and satisfy sharing permissions for every import edge.
func (s *CodeRulebookService) Resolve(ctx context.Context, name string, version int, companyID string) (int, *rulebook.Rulebook, error) {
	resolvedVersion, bundle, err := s.ResolveBundle(ctx, name, version, companyID, nil, WithCheckSharing())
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

	_, hasNotifier := s.rulebooks.(rulebookMutateNotifier)
	liveKey := companyID + "\x00" + name
	if version == 0 && hasNotifier {
		if raw, ok := s.liveCache.Load(liveKey); ok {
			if entry := raw.(cachedLiveRulebook); time.Now().Before(entry.expiresAt) {
				return entry.version, entry.rb, nil
			}
		}
	}

	wantLive := version == 0
	rulebookRec, stored, err := s.rulebooks.GetRulebookAndVersionByName(ctx, name, companyID, version)
	if err != nil && rulebookRec == nil {
		return 0, nil, fmt.Errorf("rulebook %q: %w", name, err)
	}
	if hasNotifier && rulebookRec != nil {
		s.sharingCache.Store(liveKey, cachedRulebookSharing{
			state:     rulebookRec.SharingState(),
			expiresAt: time.Now().Add(liveRulebookCacheTTL),
		})
	}
	if wantLive {
		if rulebookRec.LiveVersion != nil && *rulebookRec.LiveVersion > 0 {
			version = *rulebookRec.LiveVersion
		} else {
			version = rulebookRec.LatestVersion
		}
	}
	if err != nil {
		return 0, nil, fmt.Errorf("rulebook %q v%d: %w", name, version, err)
	}

	if wantLive && rulebookRec.LiveVersion == nil &&
		(stored.Status == domain.RulebookVersionStatusDraft || stored.Status == domain.RulebookVersionStatusArchived) {
		return 0, nil, fmt.Errorf("%w: %q has no published live version", ErrNoLiveRulebookVersion, name)
	}
	if !isCodeRulebookVersion(stored) {
		return 0, nil, fmt.Errorf("%w: %q v%d is not a code rulebook; republish it as a code rulebook", ErrNotCodeRulebook, name, version)
	}

	key := rulebookCacheKey(companyID, name, version)
	canCacheVersion := !wantLive || (rulebookRec.LiveVersion != nil && *rulebookRec.LiveVersion == version) ||
		(stored.Status != domain.RulebookVersionStatusDraft && stored.Status != domain.RulebookVersionStatusArchived)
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
	opts ...ResolveBundleOption,
) (int, *rulebook.Bundle, error) {
	var cfg resolveBundleOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	_, hasNotifier := s.rulebooks.(rulebookMutateNotifier)
	bundleKey := rulebookCacheKey(companyID, name, version)
	if len(overrides) == 0 {
		if raw, ok := s.bundleCache.Load(bundleKey); ok {
			entry := raw.(cachedRulebookBundle)
			if entry.immutable || (hasNotifier && time.Now().Before(entry.expiresAt)) {
				if cfg.checkSharing {
					if err := s.verifyBundleSharing(ctx, companyID, entry.bundle, nil); err != nil {
						return 0, nil, err
					}
				}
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
	if cfg.checkSharing {
		if err := s.verifyBundleSharing(ctx, companyID, bundle, overrides); err != nil {
			return 0, nil, err
		}
	}
	return rootVersion, bundle, nil
}

func (s *CodeRulebookService) getSharingState(ctx context.Context, companyID, name string) (domain.RulebookSharingState, error) {
	_, hasNotifier := s.rulebooks.(rulebookMutateNotifier)
	key := companyID + "\x00" + name
	if hasNotifier {
		if raw, ok := s.sharingCache.Load(key); ok {
			if entry := raw.(cachedRulebookSharing); time.Now().Before(entry.expiresAt) {
				return entry.state, nil
			}
		}
	}
	var (
		st  domain.RulebookSharingState
		err error
	)
	if sr, ok := s.rulebooks.(rulebookSharingReader); ok {
		st, err = sr.GetRulebookSharing(ctx, companyID, name)
		if err != nil {
			return domain.RulebookSharingState{}, fmt.Errorf("rulebook %q: %w", name, err)
		}
	} else {
		c, _, gErr := s.rulebooks.GetRulebookAndVersionByName(ctx, name, companyID, -1)
		if gErr != nil && c == nil {
			return domain.RulebookSharingState{}, fmt.Errorf("rulebook %q: %w", name, gErr)
		}
		if c == nil {
			return domain.RulebookSharingState{}, fmt.Errorf("rulebook %q not found", name)
		}
		st = c.SharingState()
	}
	if hasNotifier {
		s.sharingCache.Store(key, cachedRulebookSharing{
			state:     st,
			expiresAt: time.Now().Add(liveRulebookCacheTTL),
		})
	}
	return st, nil
}

func (s *CodeRulebookService) verifyBundleSharing(
	ctx context.Context,
	companyID string,
	bundle *rulebook.Bundle,
	overrides map[string]*rulebook.Rulebook,
) error {
	if bundle == nil || len(bundle.Members) == 0 {
		return nil
	}
	states := make(map[string]domain.RulebookSharingState, len(bundle.Members))
	loadState := func(name string) (domain.RulebookSharingState, error) {
		if st, ok := states[name]; ok {
			return st, nil
		}
		st, err := s.getSharingState(ctx, companyID, name)
		if err != nil {
			return domain.RulebookSharingState{}, err
		}
		states[name] = st
		return st, nil
	}

	for _, member := range bundle.Members {
		if member.Rulebook == nil || len(member.Rulebook.Imports) == 0 {
			continue
		}
		if overrides != nil && overrides[member.Rulebook.Name] != nil {
			continue
		}
		parentState, err := loadState(member.Rulebook.Name)
		if err != nil {
			return err
		}
		for _, imp := range member.Rulebook.Imports {
			if overrides != nil && overrides[imp.Name] != nil {
				continue
			}
			targetState, err := loadState(imp.Name)
			if err != nil {
				return err
			}
			if !targetState.AllowsTeamImport(parentState.TeamID) {
				return &ImportNotSharedError{
					Message: fmt.Sprintf("%s imports %s, which is no longer shared with team %s.", member.Rulebook.Name, imp.Name, parentState.TeamLabel()),
				}
			}
		}
	}
	return nil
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
	if thread == nil || thread.RulebookName == "" {
		return nil, errors.New("thread has no rulebook")
	}
	version := 0
	if thread.RulebookVersion != nil {
		version = *thread.RulebookVersion
	}
	_, bundle, err := s.ResolveBundle(ctx, thread.RulebookName, version, thread.CompanyID, nil)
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
		Rulebook:  thread.RulebookName,
		Status:    string(thread.Status),
		StartedAt: startedAt,
		Refs:      thread.Refs,
		Tags:      thread.Tags,
		Steps:     steps,
	}
}

// buildRuleThread enriches ruleThread with the thread's coalesced denials and
// capped omitted-step counters (zero DB queries when cached in ThreadMirrorStore).
func (s *CodeRulebookService) buildRuleThread(ctx context.Context, thread *domain.Thread, steps []rulebook.Step) rulebook.Thread {
	rt := ruleThread(thread, steps)
	if s == nil || s.guardrails == nil || thread == nil || thread.ID == "" {
		return rt
	}
	if denials, err := s.guardrails.ListDenials(ctx, thread.ID); err == nil && len(denials) > 0 {
		rt.Denials = denials
	} else if err != nil {
		s.logger.Debug("failed to load thread denials for rule evaluation", zap.String("thread_id", thread.ID), zap.Error(err))
	}
	if omitted, err := s.guardrails.GetOmittedSteps(ctx, thread.ID); err == nil && len(omitted) > 0 {
		rt.OmittedSteps = omitted
	} else if err != nil {
		s.logger.Debug("failed to load thread omitted steps for rule evaluation", zap.String("thread_id", thread.ID), zap.Error(err))
	}
	if nextSteps, err := s.guardrails.GetNextSteps(ctx, thread.ID); err == nil && len(nextSteps) > 0 {
		rt.NextSteps = nextSteps
	} else if err != nil {
		s.logger.Debug("failed to load thread next steps for rule evaluation", zap.String("thread_id", thread.ID), zap.Error(err))
	}
	return rt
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
		Thread:    s.buildRuleThread(ctx, thread, append(history, step)),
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

// EvaluateBefore runs `before` rules for a step that asks to run (`can`).
// stepContext is the data the step will be reported with.
func (s *CodeRulebookService) EvaluateBefore(ctx context.Context, rb *rulebook.Bundle, thread *domain.Thread, stepName, ownerID string, stepContext map[string]any) (*rulebook.Result, error) {
	history, err := s.steps.List(ctx, thread.ID)
	if err != nil {
		return nil, err
	}
	if stepContext == nil {
		stepContext = map[string]any{}
	}
	step := rulebook.Step{Name: stepName, Status: "pending", Context: stepContext, Actor: ownerID}
	return rb.Evaluate(ctx, rulebook.Input{
		Trigger:   rulebook.TriggerBefore,
		Step:      &step,
		Thread:    s.buildRuleThread(ctx, thread, history),
		Relations: s.relationResolverFor(thread),
	})
}

// EvaluateThreadStart runs rules `on` "$thread.started" when a thread is created.
func (s *CodeRulebookService) EvaluateThreadStart(ctx context.Context, rb *rulebook.Bundle, thread *domain.Thread) (*rulebook.Result, error) {
	return rb.Evaluate(ctx, rulebook.Input{
		Trigger:   rulebook.TriggerThreadStart,
		Thread:    s.buildRuleThread(ctx, thread, nil),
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
		Thread:    s.buildRuleThread(ctx, thread, history),
		Relations: s.relationResolverFor(thread),
	})
}

// EvaluateJobEvent runs rules `on` "$job.completed", "$job.failed"
// or "$job.*" for a finished job run triggered on thread.
func (s *CodeRulebookService) EvaluateJobEvent(ctx context.Context, rb *rulebook.Bundle, thread *domain.Thread, outcome rulebook.JobOutcome) (*rulebook.Result, error) {
	history, err := s.steps.List(ctx, thread.ID)
	if err != nil {
		return nil, err
	}
	return rb.Evaluate(ctx, rulebook.Input{
		Trigger:   rulebook.TriggerJob,
		Thread:    s.buildRuleThread(ctx, thread, history),
		Relations: s.relationResolverFor(thread),
		Job:       &outcome,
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
		Thread:         s.buildRuleThread(ctx, thread, history),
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

// openRulebookGraph lets the step-state transaction record a step without
// static graph constraints: no transitions, prerequisites, terminal steps or retry
// limits. Code rulebook verdicts are passed in alongside it.
func openRulebookGraph() *domain.RulebookGraph { return &domain.RulebookGraph{} }
