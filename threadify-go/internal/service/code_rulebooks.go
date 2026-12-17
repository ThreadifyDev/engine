package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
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
// (codeRulebookGraph) listing rules, imports and step scope.

const codeRulebookFormat = "code"

// Violation types for code rulebook verdicts.
const (
	ViolationRuleViolated = "rule_violated"
	ViolationRuleError    = "rule_error"
)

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

// ProfileDecisionStore persists immutable audit/replay records for
// profile-backed `before` decisions. Implemented by postgres.LiveRuleStepRepository.
type ProfileDecisionStore interface {
	RecordProfileDecision(ctx context.Context, rec domain.ProfileDecisionRecord) error
	ListProfileDecisions(ctx context.Context, threadID string) ([]domain.ProfileDecisionRecord, error)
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

type cachedCompiledRulebook struct {
	id string
	rb *rulebook.Rulebook
}

type cachedLiveRulebook struct {
	id        string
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
	rulebooks               rulebookRepo
	steps                   ruleStepLog
	guardrails              ThreadGuardrailStore
	decisions               ProfileDecisionStore
	relations               ThreadRelationProvider
	profiles                RulebookProfileResolver
	decisionMetrics         DecisionMetricEvaluator
	threadTeams             ThreadTeamChecker
	decisionTimeout         time.Duration
	enforceProfileDecisions bool
	now                     func() time.Time
	limits                  rulebook.Limits
	logger                  *zap.Logger
	cache                   sync.Map // company/name/version -> cachedCompiledRulebook; versions never change
	liveCache               sync.Map // company/name -> cachedLiveRulebook (only when rulebooks notifies mutations)
	bundleCache             sync.Map // company/name/reqVersion -> cachedRulebookBundle
	sharingCache            sync.Map // company/name -> cachedRulebookSharing (only when rulebooks notifies mutations)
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
	if ds, ok := steps.(ProfileDecisionStore); ok {
		s.decisions = ds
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

// SetProfileDecisionStore configures persistence for profile-backed `before` decisions.
func (s *CodeRulebookService) SetProfileDecisionStore(store ProfileDecisionStore) {
	if s != nil {
		s.decisions = store
	}
}

// RecordProfileDecision persists one profile decision audit/replay record.
func (s *CodeRulebookService) RecordProfileDecision(ctx context.Context, rec domain.ProfileDecisionRecord) error {
	if s == nil || s.decisions == nil {
		return nil
	}
	return s.decisions.RecordProfileDecision(ctx, rec)
}

// ListProfileDecisions returns recorded profile decisions for threadID oldest first.
func (s *CodeRulebookService) ListProfileDecisions(ctx context.Context, threadID string) ([]domain.ProfileDecisionRecord, error) {
	if s == nil || s.decisions == nil {
		return []domain.ProfileDecisionRecord{}, nil
	}
	return s.decisions.ListProfileDecisions(ctx, threadID)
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

// SetProfileDecisionDeps configures profile resolution, live decision metric evaluation, and thread team checks.
func (s *CodeRulebookService) SetProfileDecisionDeps(profiles RulebookProfileResolver, metrics DecisionMetricEvaluator, threadTeams ThreadTeamChecker) {
	if s != nil {
		s.profiles, s.decisionMetrics, s.threadTeams = profiles, metrics, threadTeams
	}
}

// SetDecisionMetricTimeout overrides the default synchronous profile decision timeout budget.
func (s *CodeRulebookService) SetDecisionMetricTimeout(d time.Duration) {
	if s != nil {
		s.decisionTimeout = d
	}
}

// SetProfileDecisionMode sets the rollout mode for profile-backed before rules ("enforce" or "observe").
func (s *CodeRulebookService) SetProfileDecisionMode(mode string) {
	if s != nil {
		s.enforceProfileDecisions = strings.EqualFold(strings.TrimSpace(mode), "enforce")
	}
}

// ObserveProfileDecisions reports whether profile-backed before rules run in observation mode.
func (s *CodeRulebookService) ObserveProfileDecisions() bool {
	return s != nil && !s.enforceProfileDecisions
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

func (s *CodeRulebookService) lookupCachedSingle(companyID, name string, version int, liveKey string, hasNotifier bool) (rulebook.VersionedRulebook, bool) {
	if version > 0 {
		if cached, ok := s.cache.Load(rulebookCacheKey(companyID, name, version)); ok {
			entry := cached.(cachedCompiledRulebook)
			return rulebook.VersionedRulebook{ID: entry.id, Version: version, Rulebook: entry.rb}, true
		}
		return rulebook.VersionedRulebook{}, false
	}
	if version == 0 && hasNotifier {
		if raw, ok := s.liveCache.Load(liveKey); ok {
			if entry := raw.(cachedLiveRulebook); time.Now().Before(entry.expiresAt) {
				return rulebook.VersionedRulebook{ID: entry.id, Version: entry.version, Rulebook: entry.rb}, true
			}
		}
	}
	return rulebook.VersionedRulebook{}, false
}

func resolvedRulebookID(rulebookRec *domain.StoredRulebook, stored *domain.StoredRulebookVersion) string {
	if rulebookRec != nil && rulebookRec.ID != "" {
		return rulebookRec.ID
	}
	if stored != nil {
		return stored.RulebookID
	}
	return ""
}

func validateStoredRulebook(name string, version int, wantLive bool, rulebookRec *domain.StoredRulebook, stored *domain.StoredRulebookVersion) error {
	if stored == nil {
		return fmt.Errorf("rulebook %q v%d not found", name, version)
	}
	if wantLive && rulebookRec.LiveVersion == nil &&
		(stored.Status == domain.RulebookVersionStatusDraft || stored.Status == domain.RulebookVersionStatusArchived) {
		return fmt.Errorf("%w: %q has no published live version", ErrNoLiveRulebookVersion, name)
	}
	return nil
}

func canCacheCodeRulebookVersion(wantLive bool, version int, rulebookRec *domain.StoredRulebook, stored *domain.StoredRulebookVersion) bool {
	if stored.Status == domain.RulebookVersionStatusDraft {
		return false
	}
	if !wantLive {
		return true
	}
	if rulebookRec.LiveVersion != nil && *rulebookRec.LiveVersion == version {
		return true
	}
	return stored.Status != domain.RulebookVersionStatusArchived
}

func (s *CodeRulebookService) storeLiveRulebookCache(liveKey, id string, version int, rb *rulebook.Rulebook, wantLive, hasNotifier bool) {
	if wantLive && hasNotifier {
		s.liveCache.Store(liveKey, cachedLiveRulebook{
			id:        id,
			version:   version,
			rb:        rb,
			expiresAt: time.Now().Add(liveRulebookCacheTTL),
		})
	}
}

func (s *CodeRulebookService) fetchStoredCodeRulebook(
	ctx context.Context,
	name string,
	version int,
	companyID, liveKey string,
	hasNotifier bool,
) (*domain.StoredRulebook, *domain.StoredRulebookVersion, int, error) {
	wantLive := version == 0
	rulebookRec, stored, err := s.rulebooks.GetRulebookAndVersionByName(ctx, name, companyID, version)
	if err != nil && rulebookRec == nil {
		return nil, nil, 0, fmt.Errorf("rulebook %q: %w", name, err)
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
		return nil, nil, 0, fmt.Errorf("rulebook %q v%d: %w", name, version, err)
	}
	return rulebookRec, stored, version, nil
}

// resolveSingle loads and caches one immutable compiled rulebook version.
// When version == 0, it resolves the rulebook's live version (never a draft).
func (s *CodeRulebookService) resolveSingle(ctx context.Context, name string, version int, companyID string) (rulebook.VersionedRulebook, error) {
	_, hasNotifier := s.rulebooks.(rulebookMutateNotifier)
	liveKey := companyID + "\x00" + name
	if cached, ok := s.lookupCachedSingle(companyID, name, version, liveKey, hasNotifier); ok {
		return cached, nil
	}

	wantLive := version == 0
	rulebookRec, stored, version, err := s.fetchStoredCodeRulebook(ctx, name, version, companyID, liveKey, hasNotifier)
	if err != nil {
		return rulebook.VersionedRulebook{}, err
	}
	if err := validateStoredRulebook(name, version, wantLive, rulebookRec, stored); err != nil {
		return rulebook.VersionedRulebook{}, err
	}

	rbID := resolvedRulebookID(rulebookRec, stored)
	key := rulebookCacheKey(companyID, name, version)
	canCache := canCacheCodeRulebookVersion(wantLive, version, rulebookRec, stored)
	if canCache {
		if cached, ok := s.cache.Load(key); ok {
			entry := cached.(cachedCompiledRulebook)
			s.storeLiveRulebookCache(liveKey, entry.id, version, entry.rb, wantLive, hasNotifier)
			return rulebook.VersionedRulebook{ID: entry.id, Version: version, Rulebook: entry.rb}, nil
		}
	}

	compiled, err := rulebook.Compile(stored.Content, s.limits)
	if err != nil {
		return rulebook.VersionedRulebook{}, fmt.Errorf("rulebook %q v%d: %w", name, version, err)
	}
	hydratePinnedProfileReads(compiled, stored.Graph)
	if canCache {
		actual, _ := s.cache.LoadOrStore(key, cachedCompiledRulebook{id: rbID, rb: compiled})
		entry := actual.(cachedCompiledRulebook)
		s.storeLiveRulebookCache(liveKey, entry.id, version, entry.rb, wantLive, hasNotifier)
		return rulebook.VersionedRulebook{ID: entry.id, Version: version, Rulebook: entry.rb}, nil
	}
	return rulebook.VersionedRulebook{ID: rbID, Version: version, Rulebook: compiled}, nil
}

func parseResolveBundleOptions(opts []ResolveBundleOption) resolveBundleOptions {
	var cfg resolveBundleOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	return cfg
}

func (s *CodeRulebookService) lookupCachedBundle(
	ctx context.Context,
	companyID, bundleKey string,
	hasNotifier, checkSharing bool,
) (int, *rulebook.Bundle, bool, error) {
	raw, ok := s.bundleCache.Load(bundleKey)
	if !ok {
		return 0, nil, false, nil
	}
	entry := raw.(cachedRulebookBundle)
	if !entry.immutable && (!hasNotifier || !time.Now().Before(entry.expiresAt)) {
		return 0, nil, false, nil
	}
	if checkSharing {
		if err := s.verifyBundleSharing(ctx, companyID, entry.bundle, nil); err != nil {
			return 0, nil, false, err
		}
	}
	return entry.rootVersion, entry.bundle, true, nil
}

func (s *CodeRulebookService) resolveBundleRoot(
	ctx context.Context,
	name string,
	version int,
	companyID string,
	overrides map[string]*rulebook.Rulebook,
) (rulebook.VersionedRulebook, error) {
	if overrides != nil && overrides[name] != nil {
		return rulebook.VersionedRulebook{Version: 0, Rulebook: overrides[name]}, nil
	}
	return s.resolveSingle(ctx, name, version, companyID)
}

func (s *CodeRulebookService) storeCachedBundle(
	bundleKey string,
	version, rootVersion int,
	bundle *rulebook.Bundle,
	allPinned, hasNotifier bool,
) {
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
	cfg := parseResolveBundleOptions(opts)
	_, hasNotifier := s.rulebooks.(rulebookMutateNotifier)
	bundleKey := rulebookCacheKey(companyID, name, version)
	if len(overrides) == 0 {
		rootVer, cached, hit, err := s.lookupCachedBundle(ctx, companyID, bundleKey, hasNotifier, cfg.checkSharing)
		if err != nil {
			return 0, nil, err
		}
		if hit {
			return rootVer, cached, nil
		}
	}

	root, err := s.resolveBundleRoot(ctx, name, version, companyID, overrides)
	if err != nil {
		return 0, nil, err
	}
	bundle, allPinned, err := s.buildBundleTracked(ctx, companyID, root, overrides)
	if err != nil {
		return 0, nil, err
	}
	if len(overrides) == 0 {
		s.storeCachedBundle(bundleKey, version, root.Version, bundle, allPinned, hasNotifier)
	}
	if cfg.checkSharing {
		if err := s.verifyBundleSharing(ctx, companyID, bundle, overrides); err != nil {
			return 0, nil, err
		}
	}
	return root.Version, bundle, nil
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

func (s *CodeRulebookService) newSharingStateLoader(ctx context.Context, companyID string, capHint int) func(string) (domain.RulebookSharingState, error) {
	states := make(map[string]domain.RulebookSharingState, capHint)
	return func(name string) (domain.RulebookSharingState, error) {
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
}

func codeRBHasOverride(overrides map[string]*rulebook.Rulebook, name string) bool {
	return overrides != nil && overrides[name] != nil
}

func codeRBVerifySingleImport(
	parentName string,
	parentState domain.RulebookSharingState,
	imp rulebook.ImportRef,
	overrides map[string]*rulebook.Rulebook,
	loadState func(string) (domain.RulebookSharingState, error),
) error {
	if codeRBHasOverride(overrides, imp.Name) {
		return nil
	}
	targetState, err := loadState(imp.Name)
	if err != nil {
		return err
	}
	if !targetState.AllowsTeamImport(parentState.TeamID) {
		return &ImportNotSharedError{
			Message: fmt.Sprintf("%s imports %s, which is no longer shared with team %s.", parentName, imp.Name, parentState.TeamLabel()),
		}
	}
	return nil
}

func verifyMemberImportSharing(
	member rulebook.VersionedRulebook,
	overrides map[string]*rulebook.Rulebook,
	loadState func(string) (domain.RulebookSharingState, error),
) error {
	if member.Rulebook == nil || len(member.Rulebook.Imports) == 0 {
		return nil
	}
	if codeRBHasOverride(overrides, member.Rulebook.Name) {
		return nil
	}
	parentState, err := loadState(member.Rulebook.Name)
	if err != nil {
		return err
	}
	for _, imp := range member.Rulebook.Imports {
		if err := codeRBVerifySingleImport(member.Rulebook.Name, parentState, imp, overrides, loadState); err != nil {
			return err
		}
	}
	return nil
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
	loadState := s.newSharingStateLoader(ctx, companyID, len(bundle.Members))
	for _, member := range bundle.Members {
		if err := verifyMemberImportSharing(member, overrides, loadState); err != nil {
			return err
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

type codeRulebookBundleBuilder struct {
	svc        *CodeRulebookService
	companyID  string
	overrides  map[string]*rulebook.Rulebook
	bundle     *rulebook.Bundle
	allPinned  bool
	seenMember map[string]bool
	stack      []string
	inStack    map[string]bool
}

func (b *codeRulebookBundleBuilder) resolveImport(ctx context.Context, imp rulebook.ImportRef) (rulebook.VersionedRulebook, error) {
	if b.overrides != nil && b.overrides[imp.Name] != nil {
		b.allPinned = false
		return rulebook.VersionedRulebook{Version: 0, Rulebook: b.overrides[imp.Name]}, nil
	}
	reqVer := 0
	if imp.Version != nil {
		reqVer = *imp.Version
	} else {
		b.allPinned = false
	}
	dep, err := b.svc.resolveSingle(ctx, imp.Name, reqVer, b.companyID)
	if err != nil {
		return rulebook.VersionedRulebook{}, fmt.Errorf("imported rulebook %q: %w", imp.Name, err)
	}
	return dep, nil
}

func (b *codeRulebookBundleBuilder) addMember(dep rulebook.VersionedRulebook) error {
	key := dep.Key()
	if b.seenMember[key] {
		return nil
	}
	if len(b.bundle.Members)-1 >= rulebook.MaxTransitiveImports {
		return fmt.Errorf("rulebook exceeds maximum of %d transitive imports", rulebook.MaxTransitiveImports)
	}
	b.seenMember[key] = true
	b.bundle.Members = append(b.bundle.Members, dep)
	return nil
}

func (b *codeRulebookBundleBuilder) walk(ctx context.Context, imports []rulebook.ImportRef, depth int) error {
	if depth > rulebook.MaxImportDepth {
		return fmt.Errorf("rulebook imports exceed maximum depth of %d", rulebook.MaxImportDepth)
	}
	for _, imp := range imports {
		if b.inStack[imp.Name] {
			cycle := append(append([]string(nil), b.stack...), imp.Name)
			return fmt.Errorf("%w: %s", ErrCircularRulebookImport, joinChain(cycle))
		}
		dep, err := b.resolveImport(ctx, imp)
		if err != nil {
			return err
		}
		if err := b.addMember(dep); err != nil {
			return err
		}
		if len(dep.Rulebook.Imports) > 0 {
			b.stack = append(b.stack, dep.Rulebook.Name)
			b.inStack[dep.Rulebook.Name] = true
			if err := b.walk(ctx, dep.Rulebook.Imports, depth+1); err != nil {
				return err
			}
			delete(b.inStack, dep.Rulebook.Name)
			b.stack = b.stack[:len(b.stack)-1]
		}
	}
	return nil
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
	builder := &codeRulebookBundleBuilder{
		svc:        s,
		companyID:  companyID,
		overrides:  overrides,
		bundle:     bundle,
		allPinned:  true,
		seenMember: map[string]bool{fmt.Sprintf("%s@%d", root.Rulebook.Name, root.Version): true},
		stack:      []string{root.Rulebook.Name},
		inStack:    map[string]bool{root.Rulebook.Name: true},
	}
	if err := builder.walk(ctx, root.Rulebook.Imports, 1); err != nil {
		return nil, false, err
	}
	return builder.bundle, builder.allPinned, nil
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

func (s *CodeRulebookService) loadRuleThreadDenials(ctx context.Context, threadID string) []rulebook.StepDenial {
	denials, err := s.guardrails.ListDenials(ctx, threadID)
	if err != nil {
		s.logger.Debug("failed to load thread denials for rule evaluation", zap.String("thread_id", threadID), zap.Error(err))
		return nil
	}
	if len(denials) == 0 {
		return nil
	}
	return denials
}

func (s *CodeRulebookService) loadRuleThreadOmittedSteps(ctx context.Context, threadID string) map[string]int64 {
	omitted, err := s.guardrails.GetOmittedSteps(ctx, threadID)
	if err != nil {
		s.logger.Debug("failed to load thread omitted steps for rule evaluation", zap.String("thread_id", threadID), zap.Error(err))
		return nil
	}
	if len(omitted) == 0 {
		return nil
	}
	return omitted
}

func (s *CodeRulebookService) loadRuleThreadNextSteps(ctx context.Context, threadID string) []rulebook.NextStepExpectation {
	nextSteps, err := s.guardrails.GetNextSteps(ctx, threadID)
	if err != nil {
		s.logger.Debug("failed to load thread next steps for rule evaluation", zap.String("thread_id", threadID), zap.Error(err))
		return nil
	}
	if len(nextSteps) == 0 {
		return nil
	}
	return nextSteps
}

// buildRuleThread enriches ruleThread with the thread's coalesced denials and
// capped omitted-step counters (zero DB queries when cached in ThreadMirrorStore).
func (s *CodeRulebookService) buildRuleThread(ctx context.Context, thread *domain.Thread, steps []rulebook.Step) rulebook.Thread {
	rt := ruleThread(thread, steps)
	if s == nil || s.guardrails == nil || thread == nil || thread.ID == "" {
		return rt
	}
	rt.Denials = s.loadRuleThreadDenials(ctx, thread.ID)
	rt.OmittedSteps = s.loadRuleThreadOmittedSteps(ctx, thread.ID)
	rt.NextSteps = s.loadRuleThreadNextSteps(ctx, thread.ID)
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
		Name:           req.StepName,
		IdempotencyKey: req.IdempotencyKey,
		Status:         req.Status,
		Context:        convertContext(req.Context),
		Actor:          ownerID,
		Service:        req.ServiceName,
		At:             recordEventTimestamp(req).UTC().Format(time.RFC3339Nano),
		Retries:        retries,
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

func (s *CodeRulebookService) resolveBeforeProfileSnapshotForMode(
	ctx context.Context,
	rb *rulebook.Bundle,
	thread *domain.Thread,
	stepName string,
	stepCount int,
) (*ProfileDecisionSnapshot, error) {
	snap, err := s.resolveBeforeProfileSnapshot(ctx, rb, thread, stepName)
	if err != nil {
		if s.enforceProfileDecisions || !errors.Is(err, ErrProfileDecisionUnavailable) {
			return nil, err
		}
		return &ProfileDecisionSnapshot{
			AsOf:         s.decisionNow().UTC().Truncate(time.Microsecond),
			StepCount:    stepCount,
			ObserveError: profileDecisionErrorMessage(err),
		}, nil
	}
	if snap != nil {
		snap.StepCount = stepCount
	}
	return snap, nil
}

// EvaluateBeforeWithSnapshot runs `before` rules for a step (`can`) and returns
// both the rulebook result and any resolved profile decision snapshot.
func (s *CodeRulebookService) EvaluateBeforeWithSnapshot(
	ctx context.Context,
	rb *rulebook.Bundle,
	thread *domain.Thread,
	stepName, ownerID string,
	stepContext map[string]any,
) (*rulebook.Result, *ProfileDecisionSnapshot, error) {
	var history []rulebook.Step
	if s.steps != nil {
		var err error
		if history, err = s.steps.List(ctx, thread.ID); err != nil {
			return nil, nil, err
		}
	}
	if stepContext == nil {
		stepContext = map[string]any{}
	}
	step := rulebook.Step{Name: stepName, Status: "pending", Context: stepContext, Actor: ownerID}
	rt := s.buildRuleThread(ctx, thread, history)
	in := rulebook.Input{
		Trigger:   rulebook.TriggerBefore,
		Step:      &step,
		Thread:    rt,
		Relations: s.relationResolverFor(thread),
	}
	if rb != nil && (rb.CheckStepScope(stepName).Action == rulebook.StepScopeDeny ||
		rulebook.CheckStrictNextStep(rt.NextSteps, stepName).Action == rulebook.StepScopeDeny) {
		res, err := rb.Evaluate(ctx, in)
		return res, nil, err
	}
	snap, err := s.resolveBeforeProfileSnapshotForMode(ctx, rb, thread, stepName, len(history))
	if err != nil {
		return nil, nil, err
	}
	if snap != nil {
		in.MemberProfiles = snap.MemberProfiles
	}
	res, err := rb.Evaluate(ctx, in)
	return res, snap, err
}

// EvaluateBefore runs `before` rules for a step that asks to run (`can`).
// stepContext is the data the step will be reported with.
func (s *CodeRulebookService) EvaluateBefore(ctx context.Context, rb *rulebook.Bundle, thread *domain.Thread, stepName, ownerID string, stepContext map[string]any) (*rulebook.Result, error) {
	res, _, err := s.EvaluateBeforeWithSnapshot(ctx, rb, thread, stepName, ownerID, stepContext)
	return res, err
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

// ruleViolations converts failed verdicts to validation notifications.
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
