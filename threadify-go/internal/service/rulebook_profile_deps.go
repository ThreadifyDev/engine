package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	shderrors "threadify-go/shared/errors"
	"threadify-go/shared/metricbuilder"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/repository/postgres"
	"github.com/threadify/engine/pkg/profiledef"
	"github.com/threadify/engine/pkg/rulebook"
)

// ProfileAccessDeniedError indicates a rulebook attempted to bind a profile it
// is not permitted to access under team boundaries.
type ProfileAccessDeniedError struct{ Message string }

func (e *ProfileAccessDeniedError) Error() string        { return e.Message }
func (e *ProfileAccessDeniedError) Is(target error) bool { return target == shderrors.ErrAccessDenied }

// RulebookProfileBinding describes a resolved versioned profile definition used
// to validate and pin rulebook profile dependencies.
type RulebookProfileBinding struct {
	ProfileID   string
	Slug        string
	TeamID      string
	Version     int
	LiveVersion *int
	Status      string
	Refs        []string
	Metrics     []profiledef.MetricSpec
}

// RulebookProfileResolver loads profile definitions for rulebook publish-time
// validation/pinning and runtime evaluation.
type RulebookProfileResolver interface {
	ResolveProfileForRulebook(ctx context.Context, companyID, slug string, version int, requireLive bool) (*RulebookProfileBinding, error)
}

type rulebookVersionGraphUpdater interface {
	SetVersionStatusWithGraph(
		ctx context.Context,
		rulebookID string,
		version int,
		status string,
		publishedBy *string,
		publishedAt *time.Time,
		setLive bool,
		graph json.RawMessage,
	) (*domain.StoredRulebook, *domain.StoredRulebookVersion, error)
}

// SetProfileResolver configures profile lookup for publish-time dependency
// validation and version pinning on rulebooks that read `ctx.profiles.*`.
func (s *RulebookAPIService) SetProfileResolver(resolver RulebookProfileResolver) {
	if s != nil {
		s.profiles = resolver
	}
}

// ResolveProfileForRulebook implements RulebookProfileResolver on ProfileCodeService.
func (s *ProfileCodeService) ResolveProfileForRulebook(
	ctx context.Context,
	companyID, slug string,
	version int,
	requireLive bool,
) (*RulebookProfileBinding, error) {
	if s == nil || s.store == nil {
		return nil, errors.New("profile store is not available")
	}
	slug = strings.TrimSpace(slug)
	if slug == "" {
		return nil, nil
	}
	rec, verRec, err := s.rulebookProfileVersion(ctx, companyID, slug, version, requireLive)
	if err != nil || rec == nil {
		return nil, err
	}

	binding := &RulebookProfileBinding{
		ProfileID:   rec.ID,
		Slug:        rec.Slug,
		TeamID:      rec.TeamID,
		LiveVersion: rec.LiveVersion,
		Refs:        append([]string(nil), rec.Refs...),
	}
	if verRec == nil {
		return binding, nil
	}

	binding.Version, binding.Status = verRec.Version, verRec.Status
	manifest, status, _ := profileCodeExtractVersionManifest(verRec)
	if status != 0 || manifest == nil {
		return nil, fmt.Errorf("profile %q v%d has an unreadable manifest", slug, verRec.Version)
	}
	binding.Refs = append([]string(nil), manifest.Refs...)
	binding.Metrics = append([]profiledef.MetricSpec(nil), manifest.Metrics...)
	return binding, nil
}

func (s *ProfileCodeService) rulebookProfileVersion(ctx context.Context, companyID, slug string, version int, requireLive bool) (*profileRecord, *profileVersionRecord, error) {
	rec, ver, err := s.store.GetProfileAndVersionBySlug(ctx, companyID, slug, max(0, version))
	if err != nil || rec == nil || ver != nil || version > 0 || requireLive {
		return rec, ver, err
	}
	// Draft rulebooks may bind the latest version when none is live yet.
	return s.store.GetProfileAndVersionBySlug(ctx, companyID, slug, -1)
}

func (b *RulebookProfileBinding) liveVersion() int {
	if b.LiveVersion != nil && *b.LiveVersion > 0 && b.Version == *b.LiveVersion {
		return b.Version
	}
	return 0
}

func (b *RulebookProfileBinding) metric(key string) *profiledef.MetricSpec {
	if b != nil {
		for i := range b.Metrics {
			if b.Metrics[i].Key == key {
				return &b.Metrics[i]
			}
		}
	}
	return nil
}

func rulebookHasProfileReads(rb *rulebook.Rulebook) bool {
	if rb == nil {
		return false
	}
	for _, r := range rb.Rules {
		if len(r.ProfileReads) > 0 {
			return true
		}
	}
	return false
}

// validateAndPinProfileReads validates every statically extracted profile read
// against profile definitions, team boundaries, scalar live-decision compatibility,
// private keys, and ref keys, pinning ProfileVersion, Refs, and ProfileTeamID in place.
func (s *RulebookAPIService) validateAndPinProfileReads(
	ctx context.Context,
	companyID, rulebookTeamID string,
	compiled *rulebook.Rulebook,
	publish bool,
	privateKeys []string,
) error {
	if !rulebookHasProfileReads(compiled) {
		return nil
	}
	if s.profiles == nil {
		return errors.New("profile definitions are not available on this engine; cannot bind rulebook profile reads")
	}
	privSet := profilePrivateKeySet(privateKeys)
	cache := make(map[string]*RulebookProfileBinding)
	for ri := range compiled.Rules {
		rule := &compiled.Rules[ri]
		if len(rule.ProfileReads) == 0 {
			continue
		}
		if !rule.SupportsProfileReads() {
			return fmt.Errorf("rule %q: profile reads are currently only supported in before rules", rule.Name)
		}
		for di := range rule.ProfileReads {
			if err := s.validateAndPinDep(ctx, companyID, rulebookTeamID, rule.Name, &rule.ProfileReads[di], publish, privateKeys, privSet, cache); err != nil {
				return err
			}
		}
	}
	return nil
}

func profilePrivateKeySet(privateKeys []string) map[string]bool {
	privSet := make(map[string]bool, len(privateKeys))
	for _, k := range privateKeys {
		if norm := strings.ToLower(strings.TrimSpace(k)); norm != "" {
			privSet[norm] = true
		}
	}
	return privSet
}

func (s *RulebookAPIService) validateAndPinDep(
	ctx context.Context,
	companyID, rulebookTeamID, ruleName string,
	dep *rulebook.ProfileRead,
	publish bool,
	privateKeys []string,
	privSet map[string]bool,
	cache map[string]*RulebookProfileBinding,
) error {
	if err := normalizeProfileReadWindow(ruleName, dep); err != nil {
		return err
	}
	binding, ok := cache[dep.Profile]
	if !ok {
		var err error
		if binding, err = s.profiles.ResolveProfileForRulebook(ctx, companyID, dep.Profile, 0, publish); err != nil {
			return fmt.Errorf("rule %q: failed to load profile %q: %w", ruleName, dep.Profile, err)
		}
		cache[dep.Profile] = binding
	}
	if err := validateProfileBinding(ctx, rulebookTeamID, ruleName, dep, binding, publish, privSet); err != nil {
		return err
	}
	if err := validateProfileDecisionMetric(ruleName, dep, binding, privateKeys); err != nil {
		return err
	}
	dep.ProfileVersion = binding.liveVersion()
	dep.Refs = append([]string(nil), binding.Refs...)
	dep.ProfileTeamID = binding.TeamID
	return nil
}

func normalizeProfileReadWindow(ruleName string, dep *rulebook.ProfileRead) error {
	if !dep.AllTime {
		norm, ms, err := rulebook.ParseProfileWindow(dep.Window)
		if err != nil {
			return fmt.Errorf("rule %q: %w", ruleName, err)
		}
		dep.Window, dep.WindowMs = norm, ms
	} else if dep.Window != "" {
		return fmt.Errorf("rule %q: profile read %s.%s cannot set both allTime and window", ruleName, dep.Profile, dep.Metric)
	}
	return nil
}

func validateProfileBinding(ctx context.Context, rulebookTeamID, ruleName string, dep *rulebook.ProfileRead, binding *RulebookProfileBinding, publish bool, privSet map[string]bool) error {
	if binding == nil {
		return fmt.Errorf("rule %q: profile %q not found", ruleName, dep.Profile)
	}
	if !postgres.TeamScopeFromContext(ctx).AllowsTeam(binding.TeamID) ||
		(rulebookTeamID != "" && binding.TeamID != "" && binding.TeamID != rulebookTeamID) {
		return &ProfileAccessDeniedError{Message: fmt.Sprintf("rule %q: profile %q belongs to another team", ruleName, dep.Profile)}
	}
	if publish && binding.liveVersion() == 0 {
		return fmt.Errorf("rule %q: profile %q has no published live version; publish it before publishing this rulebook", ruleName, dep.Profile)
	}
	return validateProfileRefsForDecision(ruleName, dep.Profile, binding.Refs, privSet)
}

func validateProfileDecisionMetric(ruleName string, dep *rulebook.ProfileRead, binding *RulebookProfileBinding, privateKeys []string) error {
	metricSpec := binding.metric(dep.Metric)
	if metricSpec == nil {
		return fmt.Errorf("rule %q: profile %q (v%d) does not define metric %q", ruleName, dep.Profile, binding.Version, dep.Metric)
	}
	if len(metricSpec.Query) == 0 {
		return fmt.Errorf("rule %q: metric %s.%s has no compiled query AST; define it with query.steps(...)", ruleName, dep.Profile, dep.Metric)
	}
	var ast metricbuilder.QueryAST
	if err := json.Unmarshal(metricSpec.Query, &ast); err != nil {
		return fmt.Errorf("rule %q: metric %s.%s has invalid query AST: %w", ruleName, dep.Profile, dep.Metric, err)
	}
	timeMode := metricbuilder.DecisionTimeRolling
	if dep.AllTime {
		timeMode = metricbuilder.DecisionTimeAllTime
	}
	if err := metricbuilder.ValidateDecisionQueryAST(&ast, metricbuilder.DecisionCompileOptions{
		TimeMode: timeMode, SourceMode: metricbuilder.DecisionSourceLive, PrivateKeys: privateKeys,
	}); err != nil {
		return fmt.Errorf("rule %q: metric %s.%s is not supported in rulebook decisions: %w", ruleName, dep.Profile, dep.Metric, err)
	}
	return nil
}

func validateProfileRefsForDecision(ruleName, slug string, refs []string, privSet map[string]bool) error {
	if len(refs) == 0 {
		return fmt.Errorf("rule %q: profile %q declares no entity ref keys", ruleName, slug)
	}
	seen := make(map[string]bool, len(refs))
	for _, r := range refs {
		k := strings.TrimSpace(r)
		if k == "" || seen[k] {
			return fmt.Errorf("rule %q: profile %q has empty or duplicate ref key %q", ruleName, slug, r)
		}
		seen[k] = true
		if privSet[strings.ToLower(k)] {
			return fmt.Errorf("rule %q: profile %q ref key %q is marked private", ruleName, slug, k)
		}
	}
	return nil
}

func (s *RulebookAPIService) syncValidateProfileReads(
	ctx context.Context,
	companyID, rulebookTeamID string,
	compiled *rulebook.Rulebook,
	publish bool,
	privateKeys []string,
) (int, any) {
	err := s.validateAndPinProfileReads(ctx, companyID, rulebookTeamID, compiled, publish, privateKeys)
	if err == nil {
		return 0, nil
	}
	status := 400
	if errors.Is(err, shderrors.ErrAccessDenied) {
		status = 403
	}
	return status, map[string]any{
		"message": "Rulebook profile dependencies are not valid",
		"errors":  []string{err.Error()},
	}
}

func (s *RulebookAPIService) setVersionStatusPersistGraph(
	ctx context.Context,
	rulebookID string,
	version int,
	status string,
	publishedBy *string,
	publishedAt *time.Time,
	setLive bool,
	graph json.RawMessage,
) (*domain.StoredRulebook, *domain.StoredRulebookVersion, error) {
	if len(graph) > 0 {
		if updater, ok := s.store.(rulebookVersionGraphUpdater); ok {
			return updater.SetVersionStatusWithGraph(ctx, rulebookID, version, status, publishedBy, publishedAt, setLive, graph)
		}
	}
	return s.store.SetVersionStatus(ctx, rulebookID, version, status, publishedBy, publishedAt, setLive)
}

func hydratePinnedProfileReads(compiled *rulebook.Rulebook, graphRaw json.RawMessage) {
	if len(graphRaw) == 0 || !rulebookHasProfileReads(compiled) {
		return
	}
	var graph codeRulebookGraph
	if json.Unmarshal(graphRaw, &graph) != nil {
		return
	}
	type depKey struct {
		rule, profile, metric, window string
		allTime                       bool
	}
	pinned := make(map[depKey]rulebook.ProfileRead)
	for _, gr := range graph.Rules {
		for _, pr := range gr.ProfileReads {
			pinned[depKey{gr.Name, pr.Profile, pr.Metric, pr.Window, pr.AllTime}] = pr
		}
	}
	for ri := range compiled.Rules {
		for di := range compiled.Rules[ri].ProfileReads {
			dep := &compiled.Rules[ri].ProfileReads[di]
			if p, ok := pinned[depKey{compiled.Rules[ri].Name, dep.Profile, dep.Metric, dep.Window, dep.AllTime}]; ok {
				applyProfilePin(dep, p)
			}
		}
	}
}

func applyProfilePin(dep *rulebook.ProfileRead, pin rulebook.ProfileRead) {
	if pin.ProfileVersion > 0 {
		dep.ProfileVersion = pin.ProfileVersion
	}
	if len(pin.Refs) > 0 {
		dep.Refs = append([]string(nil), pin.Refs...)
	}
	if pin.ProfileTeamID != "" {
		dep.ProfileTeamID = pin.ProfileTeamID
	}
}
