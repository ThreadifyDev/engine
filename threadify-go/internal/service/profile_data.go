package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"go.uber.org/zap"

	"threadify-go/shared/metricbuilder"

	"github.com/threadify/engine/internal/repository/postgres"
	"github.com/threadify/engine/pkg/profiledef"
)

const (
	defaultProfileDataRange = "30d"
	defaultExportLimit      = 50
	maxExportLimit          = 200
)

// ProfileSectionDefDTO describes one declared section in a profile version.
type ProfileSectionDefDTO struct {
	Key         string                `json:"key"`
	Label       string                `json:"label"`
	Description string                `json:"description,omitempty"`
	Fields      []ProfileMetricDefDTO `json:"fields"`
}

// ProfileDataMeta identifies the profile definition version that produced a response.
type ProfileDataMeta struct {
	Slug    string   `json:"slug"`
	Name    string   `json:"name"`
	Version int      `json:"version"`
	Refs    []string `json:"refs"`
}

// ProfileDataEntityMeta identifies the entity evaluated by a profile data request.
type ProfileDataEntityMeta struct {
	ID           string `json:"id,omitempty"`
	Ref          string `json:"ref"`
	Name         string `json:"name,omitempty"`
	CreatedAt    string `json:"createdAt,omitempty"`
	LastActiveAt string `json:"lastActiveAt,omitempty"`
}

// ProfileSectionDataDTO holds one section's metadata and evaluated field values.
type ProfileSectionDataDTO struct {
	Key         string         `json:"key"`
	Label       string         `json:"label"`
	Description string         `json:"description,omitempty"`
	Data        map[string]any `json:"data"`
}

// ProfileDataRequest configures an entity profile data read.
type ProfileDataRequest struct {
	Slug     string
	RefValue string
	Sections []string
	Range    string
	Version  *int
}

// ProfileDataResponse is the canonical JSON payload for GET /v1/profiles/:slug/entities/:refValue.
type ProfileDataResponse struct {
	Profile      ProfileDataMeta                  `json:"profile"`
	Entity       ProfileDataEntityMeta            `json:"entity"`
	Range        string                           `json:"range"`
	EvaluatedAt  string                           `json:"evaluatedAt"`
	Sections     map[string]ProfileSectionDataDTO `json:"sections"`
	Data         map[string]map[string]any        `json:"data"`
	SectionOrder []ProfileSectionDataDTO          `json:"-"`
}

// ProfileSectionResponse is the JSON payload for GET /v1/profiles/:slug/entities/:refValue/sections/:section.
type ProfileSectionResponse struct {
	Profile     ProfileDataMeta       `json:"profile"`
	Entity      ProfileDataEntityMeta `json:"entity"`
	Range       string                `json:"range"`
	EvaluatedAt string                `json:"evaluatedAt"`
	Section     ProfileSectionDataDTO `json:"section"`
}

// ProfileEntitiesExportRequest configures bulk/incremental entity profile pulls for ETLs.
type ProfileEntitiesExportRequest struct {
	Slug         string
	Sections     []string
	Range        string
	Version      *int
	UpdatedSince *time.Time
	Limit        int
	Offset       int
	IncludeData  bool
}

// ProfileEntityExportItem pairs one entity record with its evaluated sections.
type ProfileEntityExportItem struct {
	Entity   ProfileDataEntityMeta            `json:"entity"`
	Sections map[string]ProfileSectionDataDTO `json:"sections,omitempty"`
	Data     map[string]map[string]any        `json:"data,omitempty"`
}

// ProfileEntitiesExportResponse is returned by GET /v1/profiles/:slug/entities.
type ProfileEntitiesExportResponse struct {
	Profile     ProfileDataMeta           `json:"profile"`
	Range       string                    `json:"range"`
	EvaluatedAt string                    `json:"evaluatedAt"`
	TotalCount  int                       `json:"totalCount"`
	Limit       int                       `json:"limit"`
	Offset      int                       `json:"offset"`
	Items       []ProfileEntityExportItem `json:"items"`
}

type compiledSectionField struct {
	sectionKey string
	spec       profiledef.MetricSpec
	sql        string
	params     map[string]any
	singleRow  bool
}

type resolvedProfileDataDef struct {
	rec      *profileRecord
	ver      *profileVersionRecord
	manifest *profiledef.Manifest
	sections []profiledef.SectionSpec
	rangeVal string
	start    time.Time
	end      time.Time
}

func parseProfileDataWindow(raw string, fallback string, now time.Time) (string, time.Time, time.Time, error) {
	r := strings.TrimSpace(strings.ToLower(raw))
	if r == "" {
		r = strings.TrimSpace(strings.ToLower(fallback))
	}
	if r == "" {
		r = defaultProfileDataRange
	}
	switch r {
	case "7d":
		return "7d", now.AddDate(0, 0, -7), now, nil
	case "30d":
		return "30d", now.AddDate(0, 0, -30), now, nil
	case "90d":
		return "90d", now.AddDate(0, 0, -90), now, nil
	case "all":
		return "all", time.Unix(0, 0).UTC(), now, nil
	default:
		return "", time.Time{}, time.Time{}, fmt.Errorf("range must be one of 7d, 30d, 90d, or all")
	}
}

func selectProfileSections(all []profiledef.SectionSpec, requested []string) ([]profiledef.SectionSpec, error) {
	if len(requested) == 0 {
		return all, nil
	}
	byKey := make(map[string]profiledef.SectionSpec, len(all))
	avail := make([]string, 0, len(all))
	for _, sec := range all {
		byKey[sec.Key] = sec
		avail = append(avail, sec.Key)
	}
	seen := make(map[string]bool, len(requested))
	out := make([]profiledef.SectionSpec, 0, len(requested))
	for _, rawKey := range requested {
		key := strings.TrimSpace(rawKey)
		if key == "" || seen[key] {
			continue
		}
		sec, ok := byKey[key]
		if !ok {
			return nil, fmt.Errorf("unknown section %q (available: %s)", key, strings.Join(avail, ", "))
		}
		seen[key] = true
		out = append(out, sec)
	}
	if len(out) == 0 {
		return all, nil
	}
	return out, nil
}

func astExprHasAgg(expr *metricbuilder.QueryExpr) bool {
	if expr == nil {
		return false
	}
	if expr.Kind == "agg" {
		return true
	}
	return astExprHasAgg(expr.Arg) || astExprHasAgg(expr.Left) || astExprHasAgg(expr.Right)
}

func astIsSingleRow(ast *metricbuilder.QueryAST) bool {
	if ast == nil || len(ast.GroupBy) > 0 {
		return false
	}
	if ast.Limit == 1 {
		return true
	}
	for _, sel := range ast.Select {
		if astExprHasAgg(sel.Expr) {
			return true
		}
	}
	return false
}

func compileSectionsForEval(sections []profiledef.SectionSpec) ([]compiledSectionField, error) {
	var fields []compiledSectionField
	for _, sec := range sections {
		for _, f := range sec.Fields {
			if len(f.Query) == 0 {
				continue
			}
			var ast metricbuilder.QueryAST
			if err := json.Unmarshal(f.Query, &ast); err != nil {
				return nil, fmt.Errorf("field %q: invalid query AST", f.Key)
			}
			compiled, err := metricbuilder.CompileQueryAST(&ast)
			if err != nil {
				return nil, fmt.Errorf("field %q: %w", f.Key, err)
			}
			fields = append(fields, compiledSectionField{
				sectionKey: sec.Key,
				spec:       f,
				sql:        compiled.SQL,
				params:     compiled.Params,
				singleRow:  astIsSingleRow(&ast),
			})
		}
	}
	return fields, nil
}

func normalizeProfileJSONRow(row map[string]any) map[string]any {
	out := make(map[string]any, len(row))
	for k, v := range row {
		out[k] = normalizeMetricCell(v)
	}
	return out
}

func shapeProfileFieldValue(rows []map[string]any, singleRow bool) any {
	if singleRow {
		if len(rows) == 0 {
			return nil
		}
		norm := normalizeProfileJSONRow(rows[0])
		if len(norm) == 1 {
			for _, v := range norm {
				return v
			}
		}
		return norm
	}
	out := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		out = append(out, normalizeProfileJSONRow(r))
	}
	return out
}

func parseVersionSelector(reqVersion *int) (int, error) {
	if reqVersion == nil {
		return 0, nil
	}
	if *reqVersion <= 0 {
		return 0, fmt.Errorf("version must be a positive integer")
	}
	return *reqVersion, nil
}

func defaultProfileWindow(manifest *profiledef.Manifest) string {
	if manifest != nil && manifest.Overview != nil && manifest.Overview.Range != "" {
		return manifest.Overview.Range
	}
	return defaultProfileDataRange
}

func (s *ProfileCodeService) loadAuthorizedProfileVersion(
	ctx context.Context,
	companyID, slug string,
	reqVersion *int,
) (*profileRecord, *profileVersionRecord, int, any) {
	versionSelector, err := parseVersionSelector(reqVersion)
	if err != nil {
		return nil, nil, http.StatusBadRequest, map[string]string{"message": err.Error()}
	}
	rec, ver, err := s.store.GetProfileAndVersionBySlug(ctx, companyID, strings.TrimSpace(slug), versionSelector)
	if err != nil {
		s.logger.Error("load profile definition for data failed", zap.String("slug", slug), zap.Error(err))
		return nil, nil, http.StatusInternalServerError, map[string]string{"message": "Failed to load profile definition"}
	}
	if rec == nil || ver == nil {
		return nil, nil, http.StatusNotFound, map[string]string{"message": fmt.Sprintf("Profile %q not found", slug)}
	}
	if !postgres.TeamScopeFromContext(ctx).AllowsTeam(rec.TeamID) {
		return nil, nil, http.StatusForbidden, map[string]string{"message": "Access denied: profile belongs to another team"}
	}
	return rec, ver, 0, nil
}

func (s *ProfileCodeService) resolveProfileDataDef(
	ctx context.Context,
	companyID, slug string,
	reqVersion *int,
	reqSections []string,
	reqRange string,
) (*resolvedProfileDataDef, int, any) {
	rec, ver, status, errBody := s.loadAuthorizedProfileVersion(ctx, companyID, slug, reqVersion)
	if status != 0 {
		return nil, status, errBody
	}
	manifest, status, errBody := profileCodeExtractVersionManifest(ver)
	if status != 0 {
		return nil, status, errBody
	}
	selectedSections, err := selectProfileSections(manifest.EffectiveSections(), reqSections)
	if err != nil {
		return nil, http.StatusNotFound, map[string]string{"message": err.Error()}
	}
	rangeVal, start, end, err := parseProfileDataWindow(reqRange, defaultProfileWindow(manifest), s.profileNow().UTC())
	if err != nil {
		return nil, http.StatusBadRequest, map[string]string{"message": err.Error()}
	}
	return &resolvedProfileDataDef{
		rec:      rec,
		ver:      ver,
		manifest: manifest,
		sections: selectedSections,
		rangeVal: rangeVal,
		start:    start,
		end:      end,
	}, 0, nil
}

func (s *ProfileCodeService) lookupEntityMeta(ctx context.Context, profileTypeID, refValue string) ProfileDataEntityMeta {
	meta := ProfileDataEntityMeta{Ref: refValue}
	if s.pool == nil {
		return meta
	}
	var id string
	var name *string
	var createdAt, lastActiveAt time.Time
	err := s.pool.QueryRow(ctx, `
		SELECT id, name, created_at, last_active_at
		FROM entity_profile
		WHERE entity_profile_type_id = $1 AND ref_key = $2
		LIMIT 1
	`, profileTypeID, refValue).Scan(&id, &name, &createdAt, &lastActiveAt)
	if err != nil {
		return meta
	}
	meta.ID = id
	if name != nil {
		meta.Name = *name
	}
	meta.CreatedAt = formatTimeRFC3339(createdAt)
	meta.LastActiveAt = formatTimeRFC3339(lastActiveAt)
	return meta
}

func (s *ProfileCodeService) evaluateSectionsForEntity(
	ctx context.Context,
	def *resolvedProfileDataDef,
	compiled []compiledSectionField,
	refValue string,
) (map[string]ProfileSectionDataDTO, []ProfileSectionDataDTO, map[string]map[string]any) {
	evalCtx := ctx
	if def.rec.TeamID != "" {
		evalCtx = postgres.WithMetricTeamIDs(ctx, []string{def.rec.TeamID})
	}
	batch := make([]postgres.MetricBatchQuery, 0, len(compiled))
	for _, f := range compiled {
		batch = append(batch, postgres.MetricBatchQuery{
			Key:       f.spec.Key,
			SQL:       f.sql,
			StartTime: def.start,
			EndTime:   def.end,
			Params:    f.params,
		})
	}
	var batchResults map[string][]map[string]any
	if len(batch) > 0 {
		batchResults, _ = s.store.EvaluateMetricsBatch(evalCtx, refValue, def.manifest.Refs, batch)
	}

	fieldByKey := make(map[string]compiledSectionField, len(compiled))
	for _, f := range compiled {
		fieldByKey[f.spec.Key] = f
	}

	secMap := make(map[string]ProfileSectionDataDTO, len(def.sections))
	secOrder := make([]ProfileSectionDataDTO, 0, len(def.sections))
	dataMap := make(map[string]map[string]any, len(def.sections))

	for _, sec := range def.sections {
		secData := make(map[string]any, len(sec.Fields))
		for _, f := range sec.Fields {
			cf := fieldByKey[f.Key]
			secData[f.Key] = shapeProfileFieldValue(batchResults[f.Key], cf.singleRow)
		}
		dto := ProfileSectionDataDTO{
			Key:         sec.Key,
			Label:       sec.Label,
			Description: sec.Description,
			Data:        secData,
		}
		secMap[sec.Key] = dto
		secOrder = append(secOrder, dto)
		dataMap[sec.Key] = secData
	}
	return secMap, secOrder, dataMap
}

// GetProfileData evaluates the requested sections (or all sections) for one entity.
func (s *ProfileCodeService) GetProfileData(ctx context.Context, companyID string, req ProfileDataRequest) (int, any) {
	if s == nil {
		return http.StatusServiceUnavailable, map[string]string{"message": "profile service unavailable"}
	}
	refValue := strings.TrimSpace(req.RefValue)
	if strings.TrimSpace(companyID) == "" || strings.TrimSpace(req.Slug) == "" || refValue == "" {
		return http.StatusBadRequest, map[string]string{"message": "slug and refValue are required"}
	}
	def, status, errBody := s.resolveProfileDataDef(ctx, companyID, req.Slug, req.Version, req.Sections, req.Range)
	if status != 0 {
		return status, errBody
	}
	compiled, err := compileSectionsForEval(def.sections)
	if err != nil {
		return http.StatusInternalServerError, map[string]string{"message": err.Error()}
	}
	secMap, secOrder, dataMap := s.evaluateSectionsForEntity(ctx, def, compiled, refValue)
	entity := s.lookupEntityMeta(ctx, def.rec.ID, refValue)

	return http.StatusOK, ProfileDataResponse{
		Profile: ProfileDataMeta{
			Slug:    def.rec.Slug,
			Name:    def.rec.Name,
			Version: def.ver.Version,
			Refs:    append([]string{}, def.manifest.Refs...),
		},
		Entity:       entity,
		Range:        def.rangeVal,
		EvaluatedAt:  def.end.UTC().Format(time.RFC3339),
		Sections:     secMap,
		Data:         dataMap,
		SectionOrder: secOrder,
	}
}

// GetProfileSectionData evaluates a single named section for one entity.
func (s *ProfileCodeService) GetProfileSectionData(ctx context.Context, companyID, slug, refValue, sectionKey, rangeVal string, version *int) (int, any) {
	sectionKey = strings.TrimSpace(sectionKey)
	if sectionKey == "" {
		return http.StatusBadRequest, map[string]string{"message": "section key is required"}
	}
	code, resp := s.GetProfileData(ctx, companyID, ProfileDataRequest{
		Slug:     slug,
		RefValue: refValue,
		Sections: []string{sectionKey},
		Range:    rangeVal,
		Version:  version,
	})
	if code != http.StatusOK {
		return code, resp
	}
	full := resp.(ProfileDataResponse)
	sec, ok := full.Sections[sectionKey]
	if !ok {
		return http.StatusNotFound, map[string]string{"message": fmt.Sprintf("section %q not found", sectionKey)}
	}
	return http.StatusOK, ProfileSectionResponse{
		Profile:     full.Profile,
		Entity:      full.Entity,
		Range:       full.Range,
		EvaluatedAt: full.EvaluatedAt,
		Section:     sec,
	}
}

func (s *ProfileCodeService) queryExportEntities(
	ctx context.Context,
	profileTypeID string,
	updatedSince *time.Time,
	limit, offset int,
) ([]ProfileDataEntityMeta, int, error) {
	if s.pool == nil {
		return []ProfileDataEntityMeta{}, 0, nil
	}
	where := "entity_profile_type_id = $1"
	args := []any{profileTypeID}
	if updatedSince != nil && !updatedSince.IsZero() {
		where += " AND last_active_at >= $2"
		args = append(args, updatedSince.UTC())
	}

	var total int
	if err := s.pool.QueryRow(ctx, "SELECT COUNT(*) FROM entity_profile WHERE "+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	limitPos := len(args) + 1
	offsetPos := len(args) + 2
	listSQL := fmt.Sprintf(`
		SELECT id, ref_key, name, created_at, last_active_at
		FROM entity_profile
		WHERE %s
		ORDER BY last_active_at DESC, id ASC
		LIMIT $%d OFFSET $%d
	`, where, limitPos, offsetPos)
	rows, err := s.pool.Query(ctx, listSQL, append(args, limit, offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	return scanExportEntities(rows, total)
}

func scanExportEntities(rows pgx.Rows, total int) ([]ProfileDataEntityMeta, int, error) {
	items := []ProfileDataEntityMeta{}
	for rows.Next() {
		var id, refKey string
		var name *string
		var createdAt, lastActiveAt time.Time
		if err := rows.Scan(&id, &refKey, &name, &createdAt, &lastActiveAt); err != nil {
			return nil, 0, err
		}
		meta := ProfileDataEntityMeta{
			ID:           id,
			Ref:          refKey,
			CreatedAt:    formatTimeRFC3339(createdAt),
			LastActiveAt: formatTimeRFC3339(lastActiveAt),
		}
		if name != nil {
			meta.Name = *name
		}
		items = append(items, meta)
	}
	return items, total, rows.Err()
}

// ListProfileEntitiesData returns a paginated list of entities with their evaluated sections for ETL pipelines.
func (s *ProfileCodeService) ListProfileEntitiesData(ctx context.Context, companyID string, req ProfileEntitiesExportRequest) (int, any) {
	if s == nil {
		return http.StatusServiceUnavailable, map[string]string{"message": "profile service unavailable"}
	}
	def, status, errBody := s.resolveProfileDataDef(ctx, companyID, req.Slug, req.Version, req.Sections, req.Range)
	if status != 0 {
		return status, errBody
	}
	limit, offset := clampExportPagination(req.Limit, req.Offset)
	entities, total, err := s.queryExportEntities(ctx, def.rec.ID, req.UpdatedSince, limit, offset)
	if err != nil {
		s.logger.Error("list profile entities for export failed", zap.String("slug", req.Slug), zap.Error(err))
		return http.StatusInternalServerError, map[string]string{"message": "Failed to list profile entities"}
	}

	var compiled []compiledSectionField
	if req.IncludeData {
		compiled, err = compileSectionsForEval(def.sections)
		if err != nil {
			return http.StatusInternalServerError, map[string]string{"message": err.Error()}
		}
	}

	items := make([]ProfileEntityExportItem, 0, len(entities))
	for _, entity := range entities {
		item := ProfileEntityExportItem{Entity: entity}
		if req.IncludeData {
			secMap, _, dataMap := s.evaluateSectionsForEntity(ctx, def, compiled, entity.Ref)
			item.Sections = secMap
			item.Data = dataMap
		}
		items = append(items, item)
	}

	return http.StatusOK, ProfileEntitiesExportResponse{
		Profile: ProfileDataMeta{
			Slug:    def.rec.Slug,
			Name:    def.rec.Name,
			Version: def.ver.Version,
			Refs:    append([]string{}, def.manifest.Refs...),
		},
		Range:       def.rangeVal,
		EvaluatedAt: def.end.UTC().Format(time.RFC3339),
		TotalCount:  total,
		Limit:       limit,
		Offset:      offset,
		Items:       items,
	}
}

func clampExportPagination(limit, offset int) (int, int) {
	if limit <= 0 {
		limit = defaultExportLimit
	}
	if limit > maxExportLimit {
		limit = maxExportLimit
	}
	if offset < 0 {
		offset = 0
	}
	return limit, offset
}
