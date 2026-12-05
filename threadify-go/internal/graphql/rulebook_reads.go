package graphql

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"strings"

	"github.com/vektah/gqlparser/v2/gqlerror"

	shderrors "threadify-go/shared/errors"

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

func toGraphRulebook(c *domain.Contract, companyID string) *generated.Rulebook {
	return &generated.Rulebook{
		ID:            c.ID,
		Name:          c.Name,
		Description:   nonEmptyPtr(c.Description),
		LatestVersion: c.LatestVersion,
		LiveVersion:   c.LiveVersion,
		IsOwner:       c.CompanyID != "" && c.CompanyID == companyID,
		Team:          &generated.TeamRef{ID: c.TeamID},
		CreatedAt:     timeString(c.CreatedAt),
		UpdatedAt:     timeString(c.UpdatedAt),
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

func toGraphVersion(c *domain.Contract, v *domain.ContractVersion) (*generated.RulebookVersion, error) {
	d, err := mapper.ToContractVersionDTO(v, c.Name)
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
	return errors.Is(err, shderrors.ErrContractNotFound)
}

// findRulebook finds a rulebook by id (yours, or another company's public one)
// or by name (yours), enforcing the caller's TeamScope within the company.
func (r *queryResolver) findRulebook(ctx context.Context, store service.RulebookStore, companyID string, id, name *string) (*domain.Contract, error) {
	scope := postgres.TeamScopeFromContext(ctx)
	switch {
	case id != nil && strings.TrimSpace(*id) != "":
		c, err := store.GetByID(ctx, strings.TrimSpace(*id))
		if err != nil || c == nil || c.IsDeleted {
			if err != nil && !notFound(err) {
				return nil, gqlerror.Errorf("Failed to load rulebook")
			}
			return nil, gqlerror.Errorf("Rulebook not found")
		}
		if c.CompanyID != companyID && !c.IsPublic {
			return nil, gqlerror.Errorf("Access denied. This rulebook is private.")
		}
		if c.CompanyID == companyID && !scope.AllowsTeam(c.TeamID) {
			return nil, &gqlerror.Error{
				Message: "Access denied. This rulebook belongs to another team.",
				Extensions: map[string]any{
					"status": 403,
					"code":   "FORBIDDEN",
				},
			}
		}
		return c, nil
	case name != nil && strings.TrimSpace(*name) != "":
		n := strings.TrimSpace(*name)
		c, err := store.GetByNameAndCompany(ctx, n, companyID)
		if err != nil || c == nil {
			if err != nil && !notFound(err) {
				return nil, gqlerror.Errorf("Failed to load rulebook")
			}
			return nil, gqlerror.Errorf("Rulebook %q not found", n)
		}
		if !scope.AllowsTeam(c.TeamID) {
			return nil, &gqlerror.Error{
				Message: "Access denied. This rulebook belongs to another team.",
				Extensions: map[string]any{
					"status": 403,
					"code":   "FORBIDDEN",
				},
			}
		}
		return c, nil
	default:
		return nil, gqlerror.Errorf("Give the rulebook's id or name")
	}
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
	if reach.HiddenImporters == 0 && r.contractRepo != nil {
		if _, isPG := store.(*postgres.ContractRepository); !isPG {
			if hidden, hErr := r.contractRepo.CountHiddenImporters(ctx, companyID, name); hErr == nil {
				reach.HiddenImporters = hidden
			}
		}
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
	opts := domain.ContractListOptions{Limit: defaultRulebookPage}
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
	out := &generated.RulebookList{Items: make([]*generated.Rulebook, 0, len(res.Contracts)), TotalCount: res.TotalCount}
	for _, c := range res.Contracts {
		out.Items = append(out.Items, toGraphRulebook(c, companyID))
	}
	r.attachRulebookTeams(ctx, companyID, out.Items...)
	return out, nil
}

func (r *queryResolver) rulebookOne(ctx context.Context, id, name *string, version *int, status *string) (*generated.RulebookWithVersion, error) {
	companyID, err := r.rulebookReader(ctx)
	if err != nil {
		return nil, err
	}
	store := r.rulebooks.Store()
	c, err := r.findRulebook(ctx, store, companyID, id, name)
	if err != nil {
		return nil, err
	}
	var v *domain.ContractVersion
	switch {
	case version != nil:
		if *version <= 0 {
			return nil, gqlerror.Errorf("version must be a positive integer")
		}
		v, err = store.GetVersion(ctx, c.ID, *version)
	case status != nil && strings.EqualFold(strings.TrimSpace(*status), domain.ContractVersionStatusLive):
		if c.LiveVersion == nil || *c.LiveVersion <= 0 {
			return nil, gqlerror.Errorf("Rulebook %q has no live published version", c.Name)
		}
		v, err = store.GetVersion(ctx, c.ID, *c.LiveVersion)
	case status != nil && strings.TrimSpace(*status) != "":
		return nil, gqlerror.Errorf(`status can only be "live"`)
	default:
		v, err = store.GetLatestVersion(ctx, c.ID)
	}
	if err != nil || v == nil {
		if err != nil && !notFound(err) {
			return nil, gqlerror.Errorf("Failed to load rulebook version")
		}
		return nil, gqlerror.Errorf("Rulebook version not found")
	}
	gv, err := toGraphVersion(c, v)
	if err != nil {
		return nil, err
	}
	rb := toGraphRulebook(c, companyID)
	r.attachRulebookTeams(ctx, companyID, rb)
	return &generated.RulebookWithVersion{
		Rulebook: rb,
		Version:  gv,
		Reach:    r.reachOf(ctx, store, companyID, c.Name),
	}, nil
}

func (r *queryResolver) rulebookAllVersions(ctx context.Context, id, name *string) (*generated.RulebookWithVersions, error) {
	companyID, err := r.rulebookReader(ctx)
	if err != nil {
		return nil, err
	}
	store := r.rulebooks.Store()
	c, err := r.findRulebook(ctx, store, companyID, id, name)
	if err != nil {
		return nil, err
	}
	versions, err := store.GetAllVersions(ctx, c.ID)
	if err != nil {
		return nil, gqlerror.Errorf("Failed to list rulebook versions")
	}
	rb := toGraphRulebook(c, companyID)
	r.attachRulebookTeams(ctx, companyID, rb)
	out := &generated.RulebookWithVersions{
		Rulebook: rb,
		Versions: make([]*generated.RulebookVersion, 0, len(versions)),
		Reach:    r.reachOf(ctx, store, companyID, c.Name),
	}
	for _, v := range versions {
		gv, err := toGraphVersion(c, v)
		if err != nil {
			return nil, err
		}
		out.Versions = append(out.Versions, gv)
	}
	// Newest first, whatever order the store keeps them in.
	sort.Slice(out.Versions, func(i, j int) bool { return out.Versions[i].Version > out.Versions[j].Version })
	return out, nil
}

func (r *queryResolver) rulebookReachOf(ctx context.Context, name string) (*domain.RulebookReach, error) {
	companyID, err := r.rulebookReader(ctx)
	if err != nil {
		return nil, err
	}
	store := r.rulebooks.Store()
	if _, err := r.findRulebook(ctx, store, companyID, nil, &name); err != nil {
		return nil, err
	}
	reach, err := r.loadReach(ctx, store, companyID, strings.TrimSpace(name))
	if err != nil {
		return nil, gqlerror.Errorf("Failed to inspect rulebook reach")
	}
	return reach, nil
}

func toGraphBacktest(bt service.BacktestRulebookResponse) *generated.RulebookBacktest {
	out := &generated.RulebookBacktest{
		Rulebook: bt.Rulebook, BaselineVersion: bt.BaselineVersion, OverridesUsed: append([]string{}, bt.OverridesUsed...),
		ThreadsEvaluated: bt.ThreadsEvaluated, WouldPass: bt.WouldPass, WouldFail: bt.WouldFail,
		BaselineViolations: bt.BaselineViolations, CandidateViolations: bt.CandidateViolations,
		NewViolations: bt.NewViolations, ResolvedViolations: bt.ResolvedViolations, UnchangedViolations: bt.UnchangedViolations,
		Examples: make([]*generated.RulebookBacktestExample, 0, len(bt.Examples)),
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
