package graphql

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/vektah/gqlparser/v2/gqlerror"

	sharedauth "threadify-go/shared/auth"

	"github.com/threadify/engine/internal/graphql/generated"
	"github.com/threadify/engine/internal/service"
	"github.com/threadify/engine/pkg/profiledef"
)

const profileReadPermission = "entity_profile_type.read"

// profileReader verifies authentication and entity_profile_type.read permission
// (including OAuth scopes) for all code-profile GraphQL read queries.
func (r *Resolver) profileReader(ctx context.Context, requireService bool) (string, error) {
	auth, err := getUserInfoFromContext(ctx)
	if err != nil {
		return "", fmt.Errorf("authentication required: %w", err)
	}
	if requireService && r.profileCode == nil {
		return "", gqlerror.Errorf("Code profiles aren't available on this engine")
	}
	if granted, _ := ctx.Value(sharedauth.CtxOAuthAccess).(bool); granted {
		claims, _ := ctx.Value(sharedauth.CtxClaims).(*sharedauth.TokenClaims)
		if claims == nil || !sharedauth.OAuthCanUse(ctx, claims, profileReadPermission) {
			return "", &gqlerror.Error{
				Message: "OAuth scope does not permit reading entity profiles",
				Extensions: map[string]any{
					"status": 403,
					"code":   "FORBIDDEN",
				},
			}
		}
		return auth.CompanyID, nil
	}
	if err := r.requirePermission(ctx, profileReadPermission); err != nil {
		return "", err
	}
	return auth.CompanyID, nil
}

func (r *Resolver) attachProfileDefTeams(ctx context.Context, companyID string, items ...*generated.ProfileDefinition) {
	attachTeamRefs(ctx, r.dbPool(), companyID, items, func(it *generated.ProfileDefinition) **generated.TeamRef { return &it.Team })
}

func toGraphProfileDefinition(d service.ProfileDefinitionDTO) *generated.ProfileDefinition {
	team := &generated.TeamRef{ID: d.TeamID}
	if d.Team != nil {
		team.ID = d.Team.ID
		team.Name = d.Team.Name
		team.Slug = d.Team.Slug
		team.IsDefault = d.Team.IsDefault
		team.Deleted = d.Team.Deleted
	}
	refs := append([]string{}, d.Refs...)
	if refs == nil {
		refs = []string{}
	}
	status := d.Status
	if status == "" {
		status = service.ProfileVersionStatusLive
	}
	return &generated.ProfileDefinition{
		ID:            d.ID,
		Slug:          d.Slug,
		Name:          d.Name,
		Description:   nonEmptyPtr(d.Description),
		Refs:          refs,
		Status:        status,
		LatestVersion: d.LatestVersion,
		LiveVersion:   d.LiveVersion,
		Team:          team,
		CreatedAt:     d.CreatedAt,
		UpdatedAt:     d.UpdatedAt,
	}
}

func toGraphProfileVersion(v service.ProfileDefinitionVersionDTO) *generated.ProfileDefinitionVersion {
	refs := append([]string{}, v.Refs...)
	if refs == nil {
		refs = []string{}
	}
	metrics := make([]*generated.ProfileMetricDef, 0, len(v.Metrics))
	for _, m := range v.Metrics {
		var queryAst any
		if len(m.QueryAst) > 0 {
			queryAst = json.RawMessage(m.QueryAst)
		}
		metrics = append(metrics, &generated.ProfileMetricDef{
			Key:      m.Key,
			Label:    m.Label,
			Unit:     nonEmptyPtr(m.Unit),
			QueryAst: queryAst,
		})
	}
	var overview any
	if len(v.Overview) > 0 {
		overview = json.RawMessage(v.Overview)
	}
	return &generated.ProfileDefinitionVersion{
		ID:          v.ID,
		Slug:        v.Slug,
		Version:     v.Version,
		Status:      v.Status,
		Origin:      nonEmptyPtr(v.Origin),
		GitCommit:   v.GitCommit,
		Source:      v.Source,
		Compiled:    v.Compiled,
		ContentHash: v.ContentHash,
		Refs:        refs,
		Metrics:     metrics,
		Overview:    overview,
		CreatedAt:   v.CreatedAt,
		CreatedBy:   nonEmptyPtr(v.CreatedBy),
		PublishedAt: v.PublishedAt,
		PublishedBy: v.PublishedBy,
	}
}

func toGraphProfileBacktest(bt service.ProfileBacktestResult) *generated.ProfileBacktest {
	refs := append([]string{}, bt.Refs...)
	if refs == nil {
		refs = []string{}
	}
	warnings := append([]string{}, bt.Warnings...)
	if warnings == nil {
		warnings = []string{}
	}
	metrics := make([]*generated.ProfileBacktestMetric, 0, len(bt.Metrics))
	for _, m := range bt.Metrics {
		metrics = append(metrics, &generated.ProfileBacktestMetric{
			Key:          m.Key,
			Label:        m.Label,
			Unit:         nonEmptyPtr(m.Unit),
			SQL:          nonEmptyPtr(m.SQL),
			ExplainOk:    m.ExplainOk,
			ExplainError: nonEmptyPtr(m.ExplainError),
		})
	}
	entities := make([]*generated.ProfileBacktestEntity, 0, len(bt.Entities))
	for _, e := range bt.Entities {
		emList := make([]*generated.ProfileBacktestEntityMetric, 0, len(e.Metrics))
		for _, em := range e.Metrics {
			emList = append(emList, &generated.ProfileBacktestEntityMetric{
				Key:       em.Key,
				Label:     em.Label,
				Value:     em.Value,
				LiveValue: em.LiveValue,
				Changed:   em.Changed,
				Error:     nonEmptyPtr(em.Error),
			})
		}
		entities = append(entities, &generated.ProfileBacktestEntity{
			RefValue:     e.RefValue,
			ProfileID:    nonEmptyPtr(e.ProfileID),
			ExistsInLive: e.ExistsInLive,
			Name:         nonEmptyPtr(e.Name),
			Metrics:      emList,
		})
	}
	return &generated.ProfileBacktest{
		Slug:                bt.Slug,
		Name:                bt.Name,
		Refs:                refs,
		Range:               bt.Range,
		LiveVersion:         bt.LiveVersion,
		EntitiesMatched:     bt.EntitiesMatched,
		ExistingProfiles:    bt.ExistingProfiles,
		WouldCreateProfiles: bt.WouldCreateProfiles,
		Metrics:             metrics,
		Entities:            entities,
		OverviewValid:       bt.OverviewValid,
		Warnings:            warnings,
	}
}

func (r *queryResolver) profilesSdkTypes(ctx context.Context) (*generated.ProfilesSdk, error) {
	if _, err := r.profileReader(ctx, false); err != nil {
		return nil, err
	}
	types := profiledef.TypeDefinitions()
	sum := sha256.Sum256([]byte(types))
	return &generated.ProfilesSdk{
		Etag:  hex.EncodeToString(sum[:8]),
		Types: types,
	}, nil
}

func (r *queryResolver) profileDefinitionList(ctx context.Context, search *string, team *string, limit *int, offset *int) (*generated.ProfileDefinitionList, error) {
	companyID, err := r.profileReader(ctx, true)
	if err != nil {
		return nil, err
	}
	ctx, err = r.applyTeamFilter(ctx, companyID, team)
	if err != nil {
		return nil, gqlerror.Errorf("Failed to resolve team filter")
	}
	var searchStr string
	if search != nil {
		searchStr = strings.TrimSpace(*search)
	}
	lim, off := 0, 0
	if limit != nil {
		lim = *limit
	}
	if offset != nil {
		off = *offset
	}
	status, body := r.profileCode.ListProfileDefinitions(ctx, companyID, searchStr, "", lim, off)
	if status != 200 {
		return nil, rulebookError(status, body)
	}
	list, ok := body.(service.ProfileDefinitionListDTO)
	if !ok {
		return nil, gqlerror.Errorf("Failed to list profile definitions")
	}
	out := &generated.ProfileDefinitionList{
		Items:      make([]*generated.ProfileDefinition, 0, len(list.Items)),
		TotalCount: list.TotalCount,
	}
	for _, item := range list.Items {
		out.Items = append(out.Items, toGraphProfileDefinition(item))
	}
	r.attachProfileDefTeams(ctx, companyID, out.Items...)
	return out, nil
}

func (r *queryResolver) profileDefinitionOne(ctx context.Context, slug string, version *int, statusArg *string) (*generated.ProfileDefinitionWithVersion, error) {
	companyID, err := r.profileReader(ctx, true)
	if err != nil {
		return nil, err
	}
	if version != nil && *version <= 0 {
		return nil, gqlerror.Errorf("version must be a positive integer")
	}
	var statusStr string
	if statusArg != nil {
		statusStr = strings.TrimSpace(*statusArg)
	}
	status, body := r.profileCode.GetProfileDefinition(ctx, companyID, slug, version, statusStr)
	if status != 200 {
		return nil, rulebookError(status, body)
	}
	detail, ok := body.(service.ProfileDetailDTO)
	if !ok {
		return nil, gqlerror.Errorf("Failed to load profile definition")
	}
	gp := toGraphProfileDefinition(detail.Profile)
	r.attachProfileDefTeams(ctx, companyID, gp)
	return &generated.ProfileDefinitionWithVersion{
		Profile: gp,
		Version: toGraphProfileVersion(detail.Version),
	}, nil
}

func (r *queryResolver) profileAllVersions(ctx context.Context, slug string) (*generated.ProfileDefinitionWithVersions, error) {
	companyID, err := r.profileReader(ctx, true)
	if err != nil {
		return nil, err
	}
	status, body := r.profileCode.ListProfileVersions(ctx, companyID, slug)
	if status != 200 {
		return nil, rulebookError(status, body)
	}
	res, ok := body.(service.ProfileVersionsDTO)
	if !ok {
		return nil, gqlerror.Errorf("Failed to list profile versions")
	}
	gp := toGraphProfileDefinition(res.Profile)
	r.attachProfileDefTeams(ctx, companyID, gp)
	versions := make([]*generated.ProfileDefinitionVersion, 0, len(res.Versions))
	for _, v := range res.Versions {
		versions = append(versions, toGraphProfileVersion(v))
	}
	return &generated.ProfileDefinitionWithVersions{
		Profile:  gp,
		Versions: versions,
	}, nil
}

func (r *queryResolver) profileBacktest(ctx context.Context, input generated.ProfileTestInput) (*generated.ProfileBacktest, error) {
	companyID, err := r.profileReader(ctx, true)
	if err != nil {
		return nil, err
	}
	svcInput := service.ProfileTestInput{
		Compiled: input.Compiled,
	}
	if input.Source != nil {
		svcInput.Source = *input.Source
	}
	if input.RefValue != nil {
		svcInput.RefValue = *input.RefValue
	}
	if input.Range != nil {
		svcInput.Range = *input.Range
	}
	if input.Limit != nil {
		svcInput.Limit = *input.Limit
	}
	if input.IncludeSQL != nil {
		svcInput.IncludeSQL = *input.IncludeSQL
	}
	status, body := r.profileCode.TestProfile(ctx, companyID, svcInput)
	if status != 200 {
		return nil, rulebookError(status, body)
	}
	res, ok := body.(service.ProfileBacktestResult)
	if !ok {
		return nil, gqlerror.Errorf("Failed to backtest profile definition")
	}
	return toGraphProfileBacktest(res), nil
}
