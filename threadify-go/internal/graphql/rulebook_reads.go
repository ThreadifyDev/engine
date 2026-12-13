package graphql

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/vektah/gqlparser/v2/gqlerror"

	shderrors "threadify-go/shared/errors"
	"threadify-go/shared/teams"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/graphql/generated"
	"github.com/threadify/engine/internal/mapper"
	"github.com/threadify/engine/internal/repository/postgres"
	"github.com/threadify/engine/internal/service"
	"github.com/threadify/engine/pkg/rulebook"
)

// Every rulebook read the CLI, the dashboard and the agent make goes through
// these queries; writes (sync, status changes, deletes) stay on the REST API.

const (
	defaultRulebookPage = 50
	maxRulebookPage     = 200
)

func toGraphRulebook(c *domain.StoredRulebook, companyID string, scope postgres.TeamScope) *generated.Rulebook {
	rb := &generated.Rulebook{
		ID:            c.ID,
		Name:          c.Name,
		Description:   nonEmptyPtr(c.Description),
		LatestVersion: c.LatestVersion,
		LiveVersion:   c.LiveVersion,
		IsOwner:       c.CompanyID != "" && c.CompanyID == companyID,
		Team: &generated.TeamRef{
			ID:        c.TeamID,
			Name:      c.TeamName,
			Slug:      c.TeamSlug,
			IsDefault: c.TeamIsDefault,
			Deleted:   c.TeamDeleted,
		},
		SharedWith:        []*generated.TeamRef{},
		Deprecation:       c.Deprecation(),
		DeprecatedImports: []*generated.RulebookImportRef{},
		UnsharedImports:   []*generated.RulebookImportRef{},
		CreatedAt:         timeString(c.CreatedAt),
		UpdatedAt:         timeString(c.UpdatedAt),
	}
	if scope.AllowsTeam(c.TeamID) {
		sh := c.EffectiveSharing()
		rb.Sharing = &sh
		if sh == domain.RulebookSharingTeams && len(c.SharedTeamIDs) > 0 {
			rb.SharedWith = make([]*generated.TeamRef, 0, len(c.SharedTeamIDs))
			for _, tid := range c.SharedTeamIDs {
				rb.SharedWith = append(rb.SharedWith, &generated.TeamRef{ID: tid})
			}
		}
	}
	return rb
}

func (r *queryResolver) enrichRulebooks(ctx context.Context, companyID string, items ...*generated.Rulebook) {
	if len(items) == 0 {
		return
	}
	r.attachRulebookTeams(ctx, companyID, items...)
	r.resolveSharedTeamRefs(ctx, companyID, items)
	r.populateRulebookImportStatuses(ctx, companyID, items)
}

func collectUnresolvedSharedTeamIDs(items []*generated.Rulebook) []string {
	seen := map[string]struct{}{}
	var teamIDs []string
	for _, rb := range items {
		if rb == nil {
			continue
		}
		for _, tr := range rb.SharedWith {
			if tr == nil || tr.ID == "" || tr.Name != "" {
				continue
			}
			if _, ok := seen[tr.ID]; !ok {
				seen[tr.ID] = struct{}{}
				teamIDs = append(teamIDs, tr.ID)
			}
		}
	}
	return teamIDs
}

func applyResolvedSharedTeamRefs(items []*generated.Rulebook, refs map[string]teams.TeamRef) {
	for _, rb := range items {
		if rb == nil {
			continue
		}
		for i, tr := range rb.SharedWith {
			if tr == nil {
				continue
			}
			if full, ok := refs[tr.ID]; ok {
				rb.SharedWith[i] = toGraphTeamRef(full)
			}
		}
	}
}

func (r *queryResolver) resolveSharedTeamRefs(ctx context.Context, companyID string, items []*generated.Rulebook) {
	pool := r.dbPool()
	if pool == nil {
		return
	}
	teamIDs := collectUnresolvedSharedTeamIDs(items)
	if len(teamIDs) == 0 {
		return
	}
	if refs, err := teams.GetByIDs(ctx, pool, companyID, teamIDs); err == nil {
		applyResolvedSharedTeamRefs(items, refs)
	}
}

func collectRulebookIDs(items []*generated.Rulebook) []string {
	ids := make([]string, 0, len(items))
	for _, rb := range items {
		if rb != nil && rb.ID != "" {
			ids = append(ids, rb.ID)
		}
	}
	return ids
}

func applyRulebookImportStatus(rb *generated.Rulebook, st domain.RulebookImportStatuses) {
	for _, d := range st.Deprecated {
		depCopy := d.Deprecation
		rb.DeprecatedImports = append(rb.DeprecatedImports, &generated.RulebookImportRef{
			Name:        d.Name,
			Version:     d.Version,
			Deprecation: &depCopy,
		})
	}
	for _, u := range st.Unshared {
		rb.UnsharedImports = append(rb.UnsharedImports, &generated.RulebookImportRef{
			Name:    u.Name,
			Version: u.Version,
		})
	}
}

func (r *queryResolver) populateRulebookImportStatuses(ctx context.Context, companyID string, items []*generated.Rulebook) {
	if r.rulebooks == nil || r.rulebooks.Store() == nil {
		return
	}
	ids := collectRulebookIDs(items)
	if len(ids) == 0 {
		return
	}
	statuses, err := r.rulebooks.Store().GetImportStatusesBatch(ctx, companyID, ids)
	if err != nil {
		return
	}
	for _, rb := range items {
		if rb == nil {
			continue
		}
		if st, ok := statuses[rb.ID]; ok {
			applyRulebookImportStatus(rb, st)
		}
	}
}

// versionRules reads the rules a code rulebook version declares from its stored graph.
func versionRules(graph json.RawMessage) []*generated.RulebookRule {
	var stored struct {
		Rules []struct {
			rulebook.Rule
			// Versions synced before thread events existed; it ran on any end.
			LegacyAtThreadEnd bool `json:"atThreadEnd"`
		} `json:"rules"`
	}
	out := []*generated.RulebookRule{}
	if len(graph) == 0 || json.Unmarshal(graph, &stored) != nil {
		return out
	}
	for _, rule := range stored.Rules {
		gr := &generated.RulebookRule{
			Name:        rule.Name,
			Description: nonEmptyPtr(rule.Description),
			Severity:    rule.Severity,
			On:          append([]string{}, rule.On...),
			Before:      append([]string{}, rule.Before...),
		}
		if rule.LegacyAtThreadEnd && !slices.Contains(gr.On, "$thread.*") {
			gr.On = append(gr.On, "$thread.*")
		}
		if a := rule.After; a != nil {
			gr.After = &generated.RulebookRuleAfter{
				Steps: append([]string{}, a.Steps...), StepStatus: nonEmptyPtr(a.StepStatus), Wait: a.Wait, WaitMs: int(a.WaitMs),
			}
		}
		out = append(out, gr)
	}
	return out
}

func toGraphVersion(c *domain.StoredRulebook, v *domain.StoredRulebookVersion) (*generated.RulebookVersion, error) {
	d, err := mapper.ToRulebookVersionDTO(v, c.Name)
	if err != nil || d == nil {
		return nil, gqlerror.Errorf("Failed to read version %d of %s", v.Version, c.Name)
	}
	out := &generated.RulebookVersion{
		ID:           d.ID,
		RulebookID:   c.ID,
		Name:         c.Name,
		Version:      d.Version,
		Status:       d.Status,
		Origin:       nonEmptyPtr(d.Origin),
		GitCommit:    d.GitCommit,
		Source:       d.Source,
		Compiled:     d.Content,
		ContentHash:  d.ContentHash,
		SourceFormat: d.SourceFormat,
		Rules:        versionRules(d.Graph),
		Imports:      []*generated.RulebookImportRef{},
		CreatedAt:    timeString(d.CreatedAt),
		CreatedBy:    nonEmptyPtr(d.CreatedBy),
		PublishedBy:  d.PublishedBy,
	}
	if d.PublishedAt != nil {
		at := timeString(*d.PublishedAt)
		out.PublishedAt = &at
	}
	for _, imp := range d.Imports {
		out.Imports = append(out.Imports, &generated.RulebookImportRef{Name: imp.Name, Version: imp.Version})
	}
	return out, nil
}

func notFound(err error) bool {
	return errors.Is(err, shderrors.ErrRulebookNotFound)
}

func (r *queryResolver) loadReach(ctx context.Context, store service.RulebookStore, companyID, name string) (*domain.RulebookReach, error) {
	reach, err := store.GetImporters(ctx, companyID, name)
	if err != nil {
		return nil, err
	}
	if reach == nil {
		reach = &domain.RulebookReach{}
	}
	if reach.FollowingLatest == nil {
		reach.FollowingLatest = []domain.RulebookImporter{}
	}
	if reach.Pinned == nil {
		reach.Pinned = []domain.RulebookImporter{}
	}
	return reach, nil
}

func (r *queryResolver) reachOf(ctx context.Context, store service.RulebookStore, companyID, name string) *domain.RulebookReach {
	reach, err := r.loadReach(ctx, store, companyID, name)
	if err != nil {
		return &domain.RulebookReach{
			FollowingLatest: []domain.RulebookImporter{},
			Pinned:          []domain.RulebookImporter{},
		}
	}
	return reach
}

func (r *queryResolver) rulebookList(ctx context.Context, search *string, team *string, limit *int, offset *int) (*generated.RulebookList, error) {
	companyID, err := r.rulebookReader(ctx)
	if err != nil {
		return nil, err
	}
	ctx, err = r.applyTeamFilter(ctx, companyID, team)
	if err != nil {
		return nil, gqlerror.Errorf("Failed to resolve team filter")
	}
	opts := domain.RulebookListOptions{Limit: defaultRulebookPage}
	if search != nil {
		opts.Search = strings.TrimSpace(*search)
	}
	if limit != nil && *limit > 0 {
		opts.Limit = min(*limit, maxRulebookPage)
	}
	if offset != nil && *offset > 0 {
		opts.Offset = *offset
	}
	res, err := r.rulebooks.Store().GetAllByCompany(ctx, companyID, opts)
	if err != nil {
		return nil, gqlerror.Errorf("Failed to list rulebooks")
	}
	scope := postgres.TeamScopeFromContext(ctx)
	out := &generated.RulebookList{Items: make([]*generated.Rulebook, 0, len(res.Rulebooks)), TotalCount: res.TotalCount}
	for _, c := range res.Rulebooks {
		out.Items = append(out.Items, toGraphRulebook(c, companyID, scope))
	}
	r.enrichRulebooks(ctx, companyID, out.Items...)
	return out, nil
}

func emptyRulebookReach() *domain.RulebookReach {
	return &domain.RulebookReach{
		FollowingLatest: []domain.RulebookImporter{},
		Pinned:          []domain.RulebookImporter{},
	}
}

func rulebookTeamForbiddenError() *gqlerror.Error {
	return &gqlerror.Error{
		Message:    "Access denied. This rulebook belongs to another team.",
		Extensions: map[string]any{"status": 403, "code": "FORBIDDEN"},
	}
}

func checkRulebookReadAccess(c *domain.StoredRulebook, companyID string, scope postgres.TeamScope) error {
	if c.CompanyID != companyID && !c.IsPublic {
		return gqlerror.Errorf("Access denied. This rulebook is private.")
	}
	if c.CompanyID == companyID && !scope.AllowsRulebookRead(c) {
		return rulebookTeamForbiddenError()
	}
	return nil
}

func parseRulebookTargetVersion(version *int, status *string) (int, bool, error) {
	if version != nil {
		if *version <= 0 {
			return 0, false, gqlerror.Errorf("version must be a positive integer")
		}
		return *version, false, nil
	}
	if status != nil && strings.TrimSpace(*status) != "" {
		if !strings.EqualFold(strings.TrimSpace(*status), domain.RulebookVersionStatusLive) {
			return 0, false, gqlerror.Errorf(`status can only be "live"`)
		}
		return 0, true, nil
	}
	return -1, false, nil
}

func validateRulebookLiveAndVersion(c *domain.StoredRulebook, v *domain.StoredRulebookVersion, err error, wantLive bool) error {
	if wantLive && (c.LiveVersion == nil || *c.LiveVersion <= 0) {
		return gqlerror.Errorf("Rulebook %q has no live published version", c.Name)
	}
	if err != nil || v == nil {
		if err != nil && !notFound(err) {
			return gqlerror.Errorf("Failed to load rulebook version")
		}
		return gqlerror.Errorf("Rulebook version not found")
	}
	return nil
}

func loadRulebookAndVersionByID(ctx context.Context, store service.RulebookStore, companyID string, scope postgres.TeamScope, id string, targetVer int, wantLive bool) (*domain.StoredRulebook, *domain.StoredRulebookVersion, error) {
	c, v, err := store.GetRulebookAndVersionByID(ctx, id, targetVer)
	if c == nil || c.IsDeleted {
		if err != nil && !notFound(err) {
			return nil, nil, gqlerror.Errorf("Failed to load rulebook")
		}
		return nil, nil, gqlerror.Errorf("Rulebook not found")
	}
	if accessErr := checkRulebookReadAccess(c, companyID, scope); accessErr != nil {
		return nil, nil, accessErr
	}
	if verErr := validateRulebookLiveAndVersion(c, v, err, wantLive); verErr != nil {
		return nil, nil, verErr
	}
	return c, v, nil
}

func loadRulebookAndVersionByName(ctx context.Context, store service.RulebookStore, companyID string, scope postgres.TeamScope, name string, targetVer int, wantLive bool) (*domain.StoredRulebook, *domain.StoredRulebookVersion, error) {
	c, v, err := store.GetRulebookAndVersionByName(ctx, name, companyID, targetVer)
	if c == nil {
		if err != nil && !notFound(err) {
			return nil, nil, gqlerror.Errorf("Failed to load rulebook")
		}
		return nil, nil, gqlerror.Errorf("Rulebook %q not found", name)
	}
	if !scope.AllowsRulebookRead(c) {
		return nil, nil, rulebookTeamForbiddenError()
	}
	if verErr := validateRulebookLiveAndVersion(c, v, err, wantLive); verErr != nil {
		return nil, nil, verErr
	}
	return c, v, nil
}

func (r *queryResolver) rulebookOne(ctx context.Context, id, name *string, version *int, status *string) (*generated.RulebookWithVersion, error) {
	companyID, err := r.rulebookReader(ctx)
	if err != nil {
		return nil, err
	}
	targetVer, wantLive, err := parseRulebookTargetVersion(version, status)
	if err != nil {
		return nil, err
	}

	store := r.rulebooks.Store()
	scope := postgres.TeamScopeFromContext(ctx)

	var (
		c *domain.StoredRulebook
		v *domain.StoredRulebookVersion
	)
	switch {
	case optionalString(id) != "":
		c, v, err = loadRulebookAndVersionByID(ctx, store, companyID, scope, optionalString(id), targetVer, wantLive)
	case optionalString(name) != "":
		c, v, err = loadRulebookAndVersionByName(ctx, store, companyID, scope, optionalString(name), targetVer, wantLive)
	default:
		return nil, gqlerror.Errorf("Give the rulebook's id or name")
	}
	if err != nil {
		return nil, err
	}

	gv, err := toGraphVersion(c, v)
	if err != nil {
		return nil, err
	}
	rb := toGraphRulebook(c, companyID, scope)
	r.enrichRulebooks(ctx, companyID, rb)
	reach := emptyRulebookReach()
	if ExtractFieldSelections(ctx).Has("reach") {
		reach = r.reachOf(ctx, store, companyID, c.Name)
	}
	return &generated.RulebookWithVersion{
		Rulebook: rb,
		Version:  gv,
		Reach:    reach,
	}, nil
}

func rulebookLoadError(qErr error, hasID bool, trimmedName string) error {
	if qErr != nil && !notFound(qErr) {
		return gqlerror.Errorf("Failed to load rulebook")
	}
	if !hasID && trimmedName != "" {
		return gqlerror.Errorf("Rulebook %q not found", trimmedName)
	}
	return gqlerror.Errorf("Rulebook not found")
}

func toGraphRulebookVersions(c *domain.StoredRulebook, versions []*domain.StoredRulebookVersion) ([]*generated.RulebookVersion, error) {
	out := make([]*generated.RulebookVersion, 0, len(versions))
	for _, v := range versions {
		gv, err := toGraphVersion(c, v)
		if err != nil {
			return nil, err
		}
		out = append(out, gv)
	}
	return out, nil
}

func (r *queryResolver) rulebookAllVersions(ctx context.Context, id, name *string) (*generated.RulebookWithVersions, error) {
	companyID, err := r.rulebookReader(ctx)
	if err != nil {
		return nil, err
	}
	trimmedID := optionalString(id)
	trimmedName := optionalString(name)
	if trimmedID == "" && trimmedName == "" {
		return nil, gqlerror.Errorf("Give the rulebook's id or name")
	}

	store := r.rulebooks.Store()
	wantReach := ExtractFieldSelections(ctx).Has("reach")
	c, versions, reach, qErr := store.GetRulebookWithAllVersions(ctx, companyID, id, name, wantReach)
	if qErr != nil || c == nil || c.IsDeleted {
		return nil, rulebookLoadError(qErr, trimmedID != "", trimmedName)
	}
	scope := postgres.TeamScopeFromContext(ctx)
	if accessErr := checkRulebookReadAccess(c, companyID, scope); accessErr != nil {
		return nil, accessErr
	}
	if reach == nil {
		reach = emptyRulebookReach()
	}
	graphVersions, err := toGraphRulebookVersions(c, versions)
	if err != nil {
		return nil, err
	}
	rb := toGraphRulebook(c, companyID, scope)
	r.enrichRulebooks(ctx, companyID, rb)
	return &generated.RulebookWithVersions{
		Rulebook: rb,
		Versions: graphVersions,
		Reach:    reach,
	}, nil
}

func (r *queryResolver) rulebookReachOf(ctx context.Context, name string) (*domain.RulebookReach, error) {
	companyID, err := r.rulebookReader(ctx)
	if err != nil {
		return nil, err
	}
	store := r.rulebooks.Store()
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return nil, gqlerror.Errorf("Give the rulebook's id or name")
	}
	c, reach, qErr := store.GetRulebookReachByName(ctx, companyID, trimmed)
	if qErr != nil || c == nil {
		if qErr != nil && !notFound(qErr) {
			return nil, gqlerror.Errorf("Failed to load rulebook")
		}
		return nil, gqlerror.Errorf("Rulebook %q not found", trimmed)
	}
	if !postgres.TeamScopeFromContext(ctx).AllowsRulebookRead(c) {
		return nil, &gqlerror.Error{
			Message:    "Access denied. This rulebook belongs to another team.",
			Extensions: map[string]any{"status": 403, "code": "FORBIDDEN"},
		}
	}
	return reach, nil
}

func (r *queryResolver) rulebookSharingImpact(ctx context.Context, name string, sharing string, teamRefs []string) ([]*domain.RulebookImporter, error) {
	companyID, err := r.rulebookReader(ctx)
	if err != nil {
		return nil, err
	}
	status, body := r.rulebooks.GetSharingImpact(ctx, companyID, strings.TrimSpace(name), sharing, teamRefs)
	if status != 200 {
		return nil, rulebookError(status, body)
	}
	importers, ok := body.([]domain.RulebookImporter)
	if !ok {
		return nil, gqlerror.Errorf("Failed to compute rulebook sharing impact")
	}
	out := make([]*domain.RulebookImporter, 0, len(importers))
	for i := range importers {
		imp := importers[i]
		out = append(out, &imp)
	}
	return out, nil
}

func toGraphBacktest(bt service.BacktestRulebookResponse) *generated.RulebookBacktest {
	depImports := make([]*generated.RulebookImportRef, 0, len(bt.DeprecatedImports))
	for _, d := range bt.DeprecatedImports {
		depCopy := d.Deprecation
		depImports = append(depImports, &generated.RulebookImportRef{
			Name:        d.Name,
			Version:     d.Version,
			Deprecation: &depCopy,
		})
	}
	warnings := append([]string{}, bt.Warnings...)
	if warnings == nil {
		warnings = []string{}
	}
	out := &generated.RulebookBacktest{
		Rulebook: bt.Rulebook, BaselineVersion: bt.BaselineVersion, OverridesUsed: append([]string{}, bt.OverridesUsed...),
		ThreadsEvaluated: bt.ThreadsEvaluated, WouldPass: bt.WouldPass, WouldFail: bt.WouldFail,
		BaselineViolations: bt.BaselineViolations, CandidateViolations: bt.CandidateViolations,
		NewViolations: bt.NewViolations, ResolvedViolations: bt.ResolvedViolations, UnchangedViolations: bt.UnchangedViolations,
		Examples:          make([]*generated.RulebookBacktestExample, 0, len(bt.Examples)),
		DeprecatedImports: depImports,
		Warnings:          warnings,
	}
	for _, ex := range bt.Examples {
		ge := &generated.RulebookBacktestExample{
			ThreadID: ex.ThreadID, Status: ex.Status, Tags: append([]string{}, ex.Tags...),
			Added: toBacktestViolations(ex.Added), Resolved: toBacktestViolations(ex.Resolved),
			Unchanged: toBacktestViolations(ex.Unchanged), WouldPass: ex.WouldPass,
		}
		if len(ex.Refs) > 0 {
			ge.Refs = ex.Refs
		}
		out.Examples = append(out.Examples, ge)
	}
	return out
}

func (r *queryResolver) rulebookBacktest(ctx context.Context, input generated.RulebookTestInput) (*generated.RulebookBacktest, error) {
	companyID, err := r.rulebookReader(ctx)
	if err != nil {
		return nil, err
	}
	sel, err := toBacktestSelector(input.Selectors)
	if err != nil {
		return nil, err
	}
	req := service.BacktestRulebookRequest{Compiled: input.Compiled, PrivateKeys: input.PrivateKeys, Selectors: sel}
	if input.Source != nil {
		req.Source = *input.Source
	}
	if input.AgainstVersion != nil {
		req.AgainstVersion = *input.AgainstVersion
	}
	for _, o := range input.Overrides {
		if o == nil {
			continue
		}
		if req.Overrides == nil {
			req.Overrides = map[string]service.BacktestOverride{}
		}
		req.Overrides[o.Name] = service.BacktestOverride{Compiled: o.Compiled}
	}
	status, body := r.rulebooks.BacktestRulebook(ctx, companyID, req)
	if status != 200 {
		return nil, rulebookError(status, body)
	}
	bt, ok := body.(service.BacktestRulebookResponse)
	if !ok {
		return nil, gqlerror.Errorf("Failed to backtest the rulebook")
	}
	return toGraphBacktest(bt), nil
}

func (r *queryResolver) rulesSdkTypes(ctx context.Context) (*generated.RulesSdk, error) {
	if _, err := r.rulebookReader(ctx); err != nil {
		return nil, err
	}
	types := rulebook.TypeDefinitions()
	sum := sha256.Sum256([]byte(types))
	return &generated.RulesSdk{Etag: hex.EncodeToString(sum[:8]), Types: types}, nil
}
