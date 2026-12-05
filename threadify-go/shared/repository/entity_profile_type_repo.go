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

func (r *EntityProfileTypeRepo) populateMetrics(ctx context.Context, profileTypes []*domain.EntityProfileType) error {
	if len(profileTypes) == 0 {
		return nil
	}

	var typeIDs []string
	typeMap := make(map[string]*domain.EntityProfileType)
	for _, pt := range profileTypes {
		typeIDs = append(typeIDs, pt.ID)
		typeMap[pt.ID] = pt
	}

	query := `
		SELECT m.id, m.entity_profile_type_id, m.metrics_template_id, m.name, t.metrics_name, m.parameters, m.custom_definition
		FROM entity_profile_type_metrics m
		LEFT JOIN metrics_template t ON t.id = m.metrics_template_id
		WHERE m.entity_profile_type_id = ANY($1)
	`
	rows, err := r.pool.Query(ctx, query, typeIDs)
	if err != nil {
		return fmt.Errorf("populate metrics: query: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var metricID string
		var typeID, tmplID string
		var tmplName *string
		var customName *string
		var params map[string]any
		var customDefRaw []byte

		if err := rows.Scan(&metricID, &typeID, &tmplID, &customName, &tmplName, &params, &customDefRaw); err != nil {
			return fmt.Errorf("populate metrics: scan: %w", err)
		}

		name := ""
		if tmplName != nil && *tmplName != "" {
			name = *tmplName
		}
		if customName != nil && *customName != "" {
			name = *customName
		}

		var customDef *domain.MetricDefinition
		if len(customDefRaw) > 0 {
			customDef = &domain.MetricDefinition{}
			if err := json.Unmarshal(customDefRaw, customDef); err != nil {
				return fmt.Errorf("populate metrics: unmarshal custom_definition: %w", err)
			}
		}

		if pt, ok := typeMap[typeID]; ok {
			pt.Metrics = append(pt.Metrics, domain.EntityTypeMetric{
				ID:               metricID,
				TemplateID:       tmplID,
				Name:             name,
				Parameters:       params,
				CustomDefinition: customDef,
			})
		}
	}

	return rows.Err()
}

func (r *EntityProfileTypeRepo) GetProfileTypesByCompanyID(ctx context.Context, companyID string) ([]*domain.EntityProfileType, error) {
	teamID, scoped := sharedauth.CallerTeamScope(ctx)
	query := `
		SELECT id, company_id, team_id, name, slug, type, COALESCE(description, '') AS description, archived_at, created_at, updated_at
		FROM entity_profile_type
		WHERE company_id = $1 AND archived_at IS NULL
	`
	args := []any{companyID}
	if scoped {
		query += ` AND team_id = $2`
		args = append(args, teamID)
	}
	query += ` ORDER BY created_at ASC`

	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("get entity profile types: %w", err)
	}
	defer rows.Close()

	var profileTypes []*domain.EntityProfileType
	for rows.Next() {
		var pt domain.EntityProfileType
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
		); err != nil {
			return nil, fmt.Errorf("get entity profile types: scan: %w", err)
		}
		profileTypes = append(profileTypes, &pt)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get entity profile types: rows: %w", err)
	}

	if err := r.populateMetrics(ctx, profileTypes); err != nil {
		return nil, err
	}

	return profileTypes, nil
}

func (r *EntityProfileTypeRepo) GetProfileTypeByID(ctx context.Context, profileTypeID string) (*domain.EntityProfileType, error) {
	teamID, scoped := sharedauth.CallerTeamScope(ctx)
	query := `
		SELECT id, company_id, team_id, name, slug, type, COALESCE(description, '') AS description, archived_at, created_at, updated_at
		FROM entity_profile_type
		WHERE id = $1 AND archived_at IS NULL
	`
	args := []any{profileTypeID}
	if scoped {
		query += ` AND team_id = $2`
		args = append(args, teamID)
	}
	var pt domain.EntityProfileType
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
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, serror.ErrEntityProfileTypeNotFound
		}
		return nil, fmt.Errorf("get entity profile type by id: %w", err)
	}

	if err := r.populateMetrics(ctx, []*domain.EntityProfileType{&pt}); err != nil {
		return nil, err
	}

	return &pt, nil
}

func (r *EntityProfileTypeRepo) GetProfileTypeByType(ctx context.Context, companyID, profileType string) (*domain.EntityProfileType, error) {
	teamID, scoped := sharedauth.CallerTeamScope(ctx)
	query := `
		SELECT id, company_id, team_id, name, slug, type, COALESCE(description, '') AS description, archived_at, created_at, updated_at
		FROM entity_profile_type
		WHERE company_id = $1 AND slug = $2 AND archived_at IS NULL
	`
	args := []any{companyID, profileType}
	if scoped {
		query += ` AND team_id = $3`
		args = append(args, teamID)
	}
	var pt domain.EntityProfileType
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
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, serror.ErrEntityProfileTypeNotFound
		}
		return nil, fmt.Errorf("get entity profile type by type: %w", err)
	}

	if err := r.populateMetrics(ctx, []*domain.EntityProfileType{&pt}); err != nil {
		return nil, err
	}

	return &pt, nil
}

func (r *EntityProfileTypeRepo) ArchiveProfileType(ctx context.Context, companyID, profileTypeID string) error {
	teamID, scoped := sharedauth.CallerTeamScope(ctx)
	query := `
		UPDATE entity_profile_type SET
			archived_at = NOW(),
			updated_at  = NOW()
		WHERE id = $1 AND company_id = $2 AND archived_at IS NULL
	`
	args := []any{profileTypeID, companyID}
	if scoped {
		query += ` AND team_id = $3`
		args = append(args, teamID)
	}
	tag, err := r.pool.Exec(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("archive entity profile type: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return serror.ErrEntityProfileTypeNotFound
	}
	return nil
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

	// 1. Parse explicit parameter definitions from comments
	defs := make(map[string]domain.ParameterDef)
	commentMatches := paramCommentRegex.FindAllStringSubmatch(sqlQuery, -1)
	for _, match := range commentMatches {
		if len(match) < 3 {
			continue
		}
		name := match[1]
		if _, ok := ignoredParams[name]; ok {
			continue
		}
		typeStr := match[2]
		desc := ""
		if len(match) > 3 {
			desc = match[3]
		}

		def := domain.ParameterDef{
			Name:        name,
			Type:        typeStr,
			Description: desc,
		}

		// Extract enum values
		if len(typeStr) > 5 && typeStr[:5] == "enum(" && typeStr[len(typeStr)-1] == ')' {
			inner := typeStr[5 : len(typeStr)-1]
			var values []string
			for _, v := range strings.Split(inner, ",") {
				values = append(values, strings.TrimSpace(v))
			}
			def.Type = "enum"
			def.Values = values
		}

		defs[name] = def
	}

	// 2. Fall back to regex-discovered @bindings for params without comments
	// Strip single-line comments to avoid matching @param inside -- comments
	var lines []string
	for _, line := range strings.Split(sqlQuery, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "--") {
			lines = append(lines, line)
		}
	}
	sqlWithoutComments := strings.Join(lines, "\n")

	matches := paramRegex.FindAllStringSubmatch(sqlWithoutComments, -1)
	for _, match := range matches {
		if len(match) <= 1 {
			continue
		}
		paramName := match[1]
		if _, ok := ignoredParams[paramName]; ok {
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

	// 3. Build ordered slice (preserve comment order, then fallback order)
	params := make([]domain.ParameterDef, 0)
	seen := make(map[string]struct{})
	for _, match := range commentMatches {
		name := match[1]
		if _, ok := seen[name]; ok {
			continue
		}
		if def, ok := defs[name]; ok {
			params = append(params, def)
			seen[name] = struct{}{}
		}
	}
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
