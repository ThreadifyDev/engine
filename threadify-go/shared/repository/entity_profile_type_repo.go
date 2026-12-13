package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	sharedauth "threadify-go/shared/auth"
	"threadify-go/shared/domain"
	serror "threadify-go/shared/errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var paramRegex = regexp.MustCompile(`(?:^|[^a-zA-Z0-9_])@([a-zA-Z0-9_]+)`)

type EntityProfileTypeRepo struct {
	pool *pgxpool.Pool
}

func NewEntityProfileTypeRepository(pool *pgxpool.Pool) *EntityProfileTypeRepo {
	return &EntityProfileTypeRepo{pool: pool}
}

const eptMetricsSubquery = `
	COALESCE((
		SELECT jsonb_agg(jsonb_build_object(
			'id', m.id,
			'template_id', m.metrics_template_id,
			'custom_name', m.name,
			'template_name', t.metrics_name,
			'parameters', m.parameters,
			'custom_definition', m.custom_definition
		))
		FROM entity_profile_type_metrics m
		LEFT JOIN metrics_template t ON t.id = m.metrics_template_id
		WHERE m.entity_profile_type_id = ept.id
	), '[]'::jsonb) AS metrics_json`

type encodedEPTMetric struct {
	ID               string          `json:"id"`
	TemplateID       string          `json:"template_id"`
	CustomName       *string         `json:"custom_name"`
	TemplateName     *string         `json:"template_name"`
	Parameters       map[string]any  `json:"parameters"`
	CustomDefinition json.RawMessage `json:"custom_definition"`
}

func decodeEPTMetrics(raw []byte) ([]domain.EntityTypeMetric, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var items []encodedEPTMetric
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fmt.Errorf("decode profile type metrics: %w", err)
	}
	if len(items) == 0 {
		return nil, nil
	}
	out := make([]domain.EntityTypeMetric, 0, len(items))
	for _, m := range items {
		metric, err := decodeEPTMetric(m)
		if err != nil {
			return nil, err
		}
		out = append(out, metric)
	}
	return out, nil
}

func decodeEPTMetric(m encodedEPTMetric) (domain.EntityTypeMetric, error) {
	name := ""
	if m.TemplateName != nil && *m.TemplateName != "" {
		name = *m.TemplateName
	}
	if m.CustomName != nil && *m.CustomName != "" {
		name = *m.CustomName
	}
	var customDef *domain.MetricDefinition
	if len(m.CustomDefinition) > 0 && string(m.CustomDefinition) != "null" {
		customDef = &domain.MetricDefinition{}
		if err := json.Unmarshal(m.CustomDefinition, customDef); err != nil {
			return domain.EntityTypeMetric{}, fmt.Errorf("unmarshal custom_definition: %w", err)
		}
	}
	return domain.EntityTypeMetric{
		ID:               m.ID,
		TemplateID:       m.TemplateID,
		Name:             name,
		Parameters:       m.Parameters,
		CustomDefinition: customDef,
	}, nil
}

func (r *EntityProfileTypeRepo) GetProfileTypesByCompanyID(ctx context.Context, companyID string) ([]*domain.EntityProfileType, error) {
	teamID, scoped := sharedauth.CallerTeamScope(ctx)
	query := `
		SELECT ept.id, ept.company_id, ept.team_id, ept.name, ept.slug, ept.type,
		       COALESCE(ept.description, '') AS description, ept.archived_at, ept.created_at, ept.updated_at,
		       COALESCE(tm.name, ''), COALESCE(tm.slug, ''), COALESCE(tm.is_default, false), (tm.deleted_at IS NOT NULL),
		       ` + eptMetricsSubquery + `
		FROM entity_profile_type ept
		LEFT JOIN teams tm ON tm.id = ept.team_id
		WHERE ept.company_id = $1 AND ept.archived_at IS NULL
	`
	args := []any{companyID}
	if scoped {
		query += ` AND ept.team_id = $2`
		args = append(args, teamID)
	}
	query += ` ORDER BY ept.created_at ASC`

	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("get entity profile types: %w", err)
	}
	defer rows.Close()

	var profileTypes []*domain.EntityProfileType
	for rows.Next() {
		var pt domain.EntityProfileType
		var metricsRaw []byte
		if err := rows.Scan(
			&pt.ID,
			&pt.CompanyID,
			&pt.TeamID,
			&pt.Name,
			&pt.Slug,
			&pt.Type,
			&pt.Description,
			&pt.ArchivedAt,
			&pt.CreatedAt,
			&pt.UpdatedAt,
			&pt.TeamName,
			&pt.TeamSlug,
			&pt.TeamIsDefault,
			&pt.TeamDeleted,
			&metricsRaw,
		); err != nil {
			return nil, fmt.Errorf("get entity profile types: scan: %w", err)
		}
		metrics, err := decodeEPTMetrics(metricsRaw)
		if err != nil {
			return nil, err
		}
		pt.Metrics = metrics
		profileTypes = append(profileTypes, &pt)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get entity profile types: rows: %w", err)
	}
	return profileTypes, nil
}

func (r *EntityProfileTypeRepo) GetProfileTypeByID(ctx context.Context, profileTypeID string) (*domain.EntityProfileType, error) {
	teamID, scoped := sharedauth.CallerTeamScope(ctx)
	query := `
		SELECT ept.id, ept.company_id, ept.team_id, ept.name, ept.slug, ept.type,
		       COALESCE(ept.description, '') AS description, ept.archived_at, ept.created_at, ept.updated_at,
		       COALESCE(tm.name, ''), COALESCE(tm.slug, ''), COALESCE(tm.is_default, false), (tm.deleted_at IS NOT NULL),
		       ` + eptMetricsSubquery + `
		FROM entity_profile_type ept
		LEFT JOIN teams tm ON tm.id = ept.team_id
		WHERE ept.id = $1 AND ept.archived_at IS NULL
	`
	args := []any{profileTypeID}
	if scoped {
		query += ` AND ept.team_id = $2`
		args = append(args, teamID)
	}
	var pt domain.EntityProfileType
	var metricsRaw []byte
	if err := r.pool.QueryRow(ctx, query, args...).Scan(
		&pt.ID,
		&pt.CompanyID,
		&pt.TeamID,
		&pt.Name,
		&pt.Slug,
		&pt.Type,
		&pt.Description,
		&pt.ArchivedAt,
		&pt.CreatedAt,
		&pt.UpdatedAt,
		&pt.TeamName,
		&pt.TeamSlug,
		&pt.TeamIsDefault,
		&pt.TeamDeleted,
		&metricsRaw,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, serror.ErrEntityProfileTypeNotFound
		}
		return nil, fmt.Errorf("get entity profile type by id: %w", err)
	}
	metrics, err := decodeEPTMetrics(metricsRaw)
	if err != nil {
		return nil, err
	}
	pt.Metrics = metrics
	return &pt, nil
}

func (r *EntityProfileTypeRepo) GetProfileTypeByType(ctx context.Context, companyID, profileType string) (*domain.EntityProfileType, error) {
	teamID, scoped := sharedauth.CallerTeamScope(ctx)
	query := `
		SELECT ept.id, ept.company_id, ept.team_id, ept.name, ept.slug, ept.type,
		       COALESCE(ept.description, '') AS description, ept.archived_at, ept.created_at, ept.updated_at,
		       COALESCE(tm.name, ''), COALESCE(tm.slug, ''), COALESCE(tm.is_default, false), (tm.deleted_at IS NOT NULL),
		       ` + eptMetricsSubquery + `
		FROM entity_profile_type ept
		LEFT JOIN teams tm ON tm.id = ept.team_id
		WHERE ept.company_id = $1 AND ept.slug = $2 AND ept.archived_at IS NULL
	`
	args := []any{companyID, profileType}
	if scoped {
		query += ` AND ept.team_id = $3`
		args = append(args, teamID)
	}
	var pt domain.EntityProfileType
	var metricsRaw []byte
	if err := r.pool.QueryRow(ctx, query, args...).Scan(
		&pt.ID,
		&pt.CompanyID,
		&pt.TeamID,
		&pt.Name,
		&pt.Slug,
		&pt.Type,
		&pt.Description,
		&pt.ArchivedAt,
		&pt.CreatedAt,
		&pt.UpdatedAt,
		&pt.TeamName,
		&pt.TeamSlug,
		&pt.TeamIsDefault,
		&pt.TeamDeleted,
		&metricsRaw,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, serror.ErrEntityProfileTypeNotFound
		}
		return nil, fmt.Errorf("get entity profile type by type: %w", err)
	}
	metrics, err := decodeEPTMetrics(metricsRaw)
	if err != nil {
		return nil, err
	}
	pt.Metrics = metrics
	return &pt, nil
}

// ArchiveProfileTypeBySlug archives a non-archived profile type by slug in a single SQL CTE,
// distinguishing not-found from caller team-scope denial.
func (r *EntityProfileTypeRepo) ArchiveProfileTypeBySlug(ctx context.Context, companyID, slug string) (bool, error) {
	callerTeam, restricted := sharedauth.CallerTeamScope(ctx)
	callerTeam = strings.TrimSpace(callerTeam)
	var found, updated bool
	err := r.pool.QueryRow(ctx, `
		WITH target AS (
			SELECT id, COALESCE(BTRIM(team_id), '') AS team_id
			  FROM entity_profile_type
			 WHERE company_id = $1 AND slug = $2 AND archived_at IS NULL
		),
		upd AS (
			UPDATE entity_profile_type ept
			   SET archived_at = NOW(),
			       updated_at = NOW()
			  FROM target t
			 WHERE ept.id = t.id
			   AND (NOT $3::boolean OR ($4::text <> '' AND t.team_id <> '' AND t.team_id = $4))
			RETURNING ept.id
		)
		SELECT EXISTS(SELECT 1 FROM target), EXISTS(SELECT 1 FROM upd)`,
		companyID, slug, restricted, callerTeam,
	).Scan(&found, &updated)
	if err != nil {
		return false, fmt.Errorf("archive entity profile type: %w", err)
	}
	if !found {
		return false, serror.ErrEntityProfileTypeNotFound
	}
	return updated, nil
}

var paramCommentRegex = regexp.MustCompile(`(?m)^--\s*@param\s+([a-zA-Z0-9_]+)\s+(enum\([^)]+\)|[a-zA-Z0-9_]+)(?:\s+(.*))?$`)

func extractParameters(sqlQuery string) []domain.ParameterDef {
	ignoredParams := map[string]struct{}{
		"ref_value":  {},
		"ref_keys":   {},
		"start_time": {},
		"end_time":   {},
		"team_ids":   {},
	}

	commentMatches := paramCommentRegex.FindAllStringSubmatch(sqlQuery, -1)
	defs := parseParamCommentDefs(commentMatches, ignoredParams)

	sqlWithoutComments := stripSQLSingleLineComments(sqlQuery)
	matches := paramRegex.FindAllStringSubmatch(sqlWithoutComments, -1)
	collectFallbackParamDefs(matches, ignoredParams, defs)

	params := make([]domain.ParameterDef, 0)
	seen := make(map[string]struct{})
	params = appendOrderedParamDefs(params, commentMatches, defs, seen)
	params = appendOrderedParamDefs(params, matches, defs, seen)
	return params
}

func parseParamCommentDefs(commentMatches [][]string, ignored map[string]struct{}) map[string]domain.ParameterDef {
	defs := make(map[string]domain.ParameterDef)
	for _, match := range commentMatches {
		if len(match) < 3 {
			continue
		}
		name := match[1]
		if _, ok := ignored[name]; ok {
			continue
		}
		desc := ""
		if len(match) > 3 {
			desc = match[3]
		}
		paramType, values := parseParamType(match[2])
		defs[name] = domain.ParameterDef{
			Name:        name,
			Type:        paramType,
			Description: desc,
			Values:      values,
		}
	}
	return defs
}

func parseParamType(typeStr string) (string, []string) {
	if !strings.HasPrefix(typeStr, "enum(") || !strings.HasSuffix(typeStr, ")") || len(typeStr) <= 5 {
		return typeStr, nil
	}
	inner := typeStr[5 : len(typeStr)-1]
	parts := strings.Split(inner, ",")
	values := make([]string, 0, len(parts))
	for _, v := range parts {
		values = append(values, strings.TrimSpace(v))
	}
	return "enum", values
}

func stripSQLSingleLineComments(sqlQuery string) string {
	var lines []string
	for _, line := range strings.Split(sqlQuery, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "--") {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n")
}

func collectFallbackParamDefs(matches [][]string, ignored map[string]struct{}, defs map[string]domain.ParameterDef) {
	for _, match := range matches {
		if len(match) <= 1 {
			continue
		}
		paramName := match[1]
		if _, ok := ignored[paramName]; ok {
			continue
		}
		if _, ok := defs[paramName]; ok {
			continue
		}
		defs[paramName] = domain.ParameterDef{
			Name: paramName,
			Type: "string",
		}
	}
}

func appendOrderedParamDefs(
	params []domain.ParameterDef,
	matches [][]string,
	defs map[string]domain.ParameterDef,
	seen map[string]struct{},
) []domain.ParameterDef {
	for _, match := range matches {
		if len(match) <= 1 {
			continue
		}
		name := match[1]
		if _, ok := seen[name]; ok {
			continue
		}
		if def, ok := defs[name]; ok {
			params = append(params, def)
			seen[name] = struct{}{}
		}
	}
	return params
}

func (r *EntityProfileTypeRepo) ListMetricsTemplates(ctx context.Context) ([]*domain.MetricsTemplate, error) {
	query := `
		SELECT id, metrics_name, sql_content
		FROM metrics_template
		WHERE is_system = false
		ORDER BY metrics_name ASC
	`
	rows, err := r.pool.Query(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("failed to query metrics templates: %w", err)
	}
	defer rows.Close()

	var templates []*domain.MetricsTemplate
	for rows.Next() {
		var id, name, sqlContent string
		if err := rows.Scan(&id, &name, &sqlContent); err != nil {
			return nil, fmt.Errorf("failed to scan metrics template: %w", err)
		}

		templates = append(templates, &domain.MetricsTemplate{
			ID:                   id,
			MetricsName:          name,
			ParameterDefinitions: extractParameters(sqlContent),
			SQLContent:           sqlContent,
		})
	}

	return templates, rows.Err()
}

func (r *EntityProfileTypeRepo) GetMetricsTemplate(ctx context.Context, id string) (*domain.MetricsTemplate, error) {
	query := `
		SELECT id, metrics_name, sql_content
		FROM metrics_template
		WHERE id = $1
	`
	var tmpl domain.MetricsTemplate
	err := r.pool.QueryRow(ctx, query, id).Scan(&tmpl.ID, &tmpl.MetricsName, &tmpl.SQLContent)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("metrics template not found: %s", id)
		}
		return nil, fmt.Errorf("failed to get metrics template: %w", err)
	}

	tmpl.ParameterDefinitions = extractParameters(tmpl.SQLContent)
	return &tmpl, nil
}
