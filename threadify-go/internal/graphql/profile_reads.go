package graphql

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/vektah/gqlparser/v2/gqlerror"

	sharedauth "threadify-go/shared/auth"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/graphql/generated"
	"github.com/threadify/engine/internal/repository/postgres"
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

func toGraphProfileMetricDef(m service.ProfileMetricDefDTO) *generated.ProfileMetricDef {
	var queryAst any
	if len(m.QueryAst) > 0 {
		queryAst = json.RawMessage(m.QueryAst)
	}
	return &generated.ProfileMetricDef{
		Key:         m.Key,
		Section:     nonEmptyPtr(m.Section),
		Label:       m.Label,
		Description: nonEmptyPtr(m.Description),
		Unit:        nonEmptyPtr(m.Unit),
		QueryAst:    queryAst,
	}
}

func toGraphProfileVersion(v service.ProfileDefinitionVersionDTO) *generated.ProfileDefinitionVersion {
	refs := append([]string{}, v.Refs...)
	if refs == nil {
		refs = []string{}
	}
	metrics := make([]*generated.ProfileMetricDef, 0, len(v.Metrics))
	for _, m := range v.Metrics {
		metrics = append(metrics, toGraphProfileMetricDef(m))
	}
	sections := make([]*generated.ProfileSectionDef, 0, len(v.Sections))
	for _, sec := range v.Sections {
		fields := make([]*generated.ProfileMetricDef, 0, len(sec.Fields))
		for _, f := range sec.Fields {
			fields = append(fields, toGraphProfileMetricDef(f))
		}
		sections = append(sections, &generated.ProfileSectionDef{
			Key:         sec.Key,
			Label:       sec.Label,
			Description: nonEmptyPtr(sec.Description),
			Fields:      fields,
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
		Sections:    sections,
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

func formatNanoTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func formatNanoTimePtr(t *time.Time) *string {
	if t == nil || t.IsZero() {
		return nil
	}
	s := t.UTC().Format(time.RFC3339Nano)
	return &s
}

func parseProfileAsOf(raw *string) (*time.Time, error) {
	if raw == nil || strings.TrimSpace(*raw) == "" {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(*raw))
	if err != nil {
		return nil, rulebookError(400, map[string]string{"message": "asOf must be an RFC 3339 timestamp"})
	}
	return &t, nil
}

func toServiceProfileMetricReqs(in []*generated.ProfileMetricValueRequest) []service.ProfileMetricValueReq {
	out := make([]service.ProfileMetricValueReq, 0, len(in))
	for _, m := range in {
		if m == nil {
			continue
		}
		item := service.ProfileMetricValueReq{Metric: m.Metric}
		if m.Window != nil {
			item.Window = *m.Window
		}
		if m.AllTime != nil {
			item.AllTime = *m.AllTime
		}
		out = append(out, item)
	}
	return out
}

func (r *queryResolver) resolveProfileValues(ctx context.Context, input generated.ProfileValuesInput) (*generated.ProfileValuesSnapshot, error) {
	companyID, err := r.profileReader(ctx, true)
	if err != nil {
		return nil, err
	}
	asOf, err := parseProfileAsOf(input.AsOf)
	if err != nil {
		return nil, err
	}
	status, body := r.profileCode.EvaluateProfileValues(ctx, companyID, service.ProfileValuesRequest{
		Slug: input.Slug, RefValue: input.RefValue, Version: input.Version, AsOf: asOf, Metrics: toServiceProfileMetricReqs(input.Metrics),
	})
	if status != 200 {
		return nil, rulebookError(status, body)
	}
	snap, ok := body.(service.ProfileValuesSnapshotDTO)
	if !ok {
		return nil, gqlerror.Errorf("Failed to evaluate profile values")
	}
	vals := make([]*generated.ProfileMetricValue, 0, len(snap.Values))
	for _, v := range snap.Values {
		vals = append(vals, &generated.ProfileMetricValue{
			Metric: v.Metric, Window: nonEmptyPtr(v.Window), AllTime: v.AllTime, StartTime: formatNanoTimePtr(v.StartTime), Value: int(v.Value),
		})
	}
	refKeys := append([]string{}, snap.RefKeys...)
	if refKeys == nil {
		refKeys = []string{}
	}
	return &generated.ProfileValuesSnapshot{
		ProfileID: snap.ProfileID, Slug: snap.Slug, Version: snap.Version, TeamID: snap.TeamID,
		RefKeys: refKeys, RefValue: snap.RefValue, AsOf: formatNanoTime(snap.AsOf), Values: vals,
	}, nil
}

func toGraphProfileDataPayload(res service.ProfileDataResponse) *generated.ProfileDataPayload {
	secs := make([]*generated.ProfileSectionData, 0, len(res.SectionOrder))
	for _, s := range res.SectionOrder {
		secs = append(secs, &generated.ProfileSectionData{
			Key:         s.Key,
			Label:       s.Label,
			Description: nonEmptyPtr(s.Description),
			Data:        s.Data,
		})
	}
	refs := append([]string{}, res.Profile.Refs...)
	if refs == nil {
		refs = []string{}
	}
	return &generated.ProfileDataPayload{
		Slug:         res.Profile.Slug,
		Name:         res.Profile.Name,
		Version:      res.Profile.Version,
		Refs:         refs,
		RefValue:     res.Entity.Ref,
		EntityID:     nonEmptyPtr(res.Entity.ID),
		EntityName:   nonEmptyPtr(res.Entity.Name),
		CreatedAt:    nonEmptyPtr(res.Entity.CreatedAt),
		LastActiveAt: nonEmptyPtr(res.Entity.LastActiveAt),
		Range:        res.Range,
		EvaluatedAt:  res.EvaluatedAt,
		Sections:     secs,
		Data:         res.Data,
	}
}

func (r *queryResolver) resolveProfileData(
	ctx context.Context,
	slug, refValue string,
	sections []string,
	rangeArg *string,
	version *int,
) (*generated.ProfileDataPayload, error) {
	companyID, err := r.profileReader(ctx, true)
	if err != nil {
		return nil, err
	}
	rangeVal := ""
	if rangeArg != nil {
		rangeVal = *rangeArg
	}
	status, body := r.profileCode.GetProfileData(ctx, companyID, service.ProfileDataRequest{
		Slug:     slug,
		RefValue: refValue,
		Sections: sections,
		Range:    rangeVal,
		Version:  version,
	})
	if status != 200 {
		return nil, rulebookError(status, body)
	}
	res, ok := body.(service.ProfileDataResponse)
	if !ok {
		return nil, gqlerror.Errorf("Failed to evaluate profile data")
	}
	return toGraphProfileDataPayload(res), nil
}

func (r *entityProfileResolver) lookupEntityProfileSlug(ctx context.Context, profileTypeID string) string {
	if r.entityProfileTypeRepo == nil || profileTypeID == "" {
		return ""
	}
	pt, err := r.entityProfileTypeRepo.GetProfileTypeByID(ctx, profileTypeID)
	if err != nil || pt == nil {
		return ""
	}
	return pt.Slug
}

func (r *entityProfileResolver) resolveEntityProfileData(
	ctx context.Context,
	obj *generated.EntityProfile,
	sections []string,
	rangeArg *string,
) (*generated.ProfileDataPayload, error) {
	if obj == nil || r.profileCode == nil {
		return nil, nil
	}
	companyID, err := r.profileReader(ctx, true)
	if err != nil {
		return nil, err
	}
	slug := r.lookupEntityProfileSlug(ctx, obj.ProfileTypeID)
	if slug == "" {
		return nil, nil
	}
	status, body := r.profileCode.GetProfileData(ctx, companyID, service.ProfileDataRequest{
		Slug:     slug,
		RefValue: obj.RefKey,
		Sections: sections,
		Range:    derefString(rangeArg),
	})
	if status != 200 {
		return nil, rulebookError(status, body)
	}
	res, ok := body.(service.ProfileDataResponse)
	if !ok {
		return nil, nil
	}
	return toGraphProfileDataPayload(res), nil
}

func (r *threadResolver) resolveThreadProfileDecisions(ctx context.Context, threadID string) ([]*generated.ProfileDecision, error) {
	if r.codeRulebooks == nil || threadID == "" {
		return []*generated.ProfileDecision{}, nil
	}
	if _, err := r.profileReader(ctx, false); err != nil {
		return nil, err
	}
	scope := postgres.TeamScopeFromContext(ctx)
	recs, err := r.codeRulebooks.ListProfileDecisions(ctx, threadID)
	if err != nil {
		return nil, fmt.Errorf("failed to load thread profile decisions: %w", err)
	}
	out := make([]*generated.ProfileDecision, 0, len(recs))
	for _, rec := range recs {
		if !visibleProfileDecision(scope, rec) {
			continue
		}
		inputs := make([]*generated.ProfileDecisionInput, 0, len(rec.Inputs))
		for _, in := range rec.Inputs {
			inputs = append(inputs, &generated.ProfileDecisionInput{
				ProfileID: in.ProfileID, Profile: in.Profile, ProfileVersion: in.ProfileVersion, ProfileTeamID: in.ProfileTeamID,
				Metric: in.Metric, Window: nonEmptyPtr(in.Window), AllTime: in.AllTime, StartTime: formatNanoTimePtr(in.StartTime),
				RefKey: in.RefKey, RefValue: in.RefValue, Value: int(in.Value),
			})
		}
		out = append(out, &generated.ProfileDecision{
			Seq: int(rec.Seq), InvocationID: nonEmptyPtr(rec.InvocationID), StepName: rec.StepName, Actor: nonEmptyPtr(rec.Actor),
			Decision: rec.Decision, RulebookName: rec.RulebookName, RulebookVersion: rec.RulebookVersion,
			AsOf: formatNanoTime(rec.AsOf), StepCount: rec.StepCount, Inputs: inputs, Message: nonEmptyPtr(rec.Message),
		})
	}
	return out, nil
}

// Messages and outcomes can reveal the same information as the inputs.
func visibleProfileDecision(scope postgres.TeamScope, rec domain.ProfileDecisionRecord) bool {
	if scope.All {
		return true
	}
	for _, id := range rec.ProfileTeamIDs {
		if id == "" || !scope.AllowsTeam(id) {
			return false
		}
	}
	for _, in := range rec.Inputs {
		if in.ProfileTeamID == "" || !scope.AllowsTeam(in.ProfileTeamID) {
			return false
		}
	}
	return len(rec.ProfileTeamIDs)+len(rec.Inputs) > 0
}
