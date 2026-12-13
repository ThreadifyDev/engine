package graphql

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/graphql/generated"
	"github.com/threadify/engine/internal/repository/postgres"
	"go.uber.org/zap"
)

const deliveryTrendBatchKey = "__daily_outcomes__"

type resolvedMetricSlot struct {
	key      string
	config   *generated.EntityTypeMetricConfig
	template postgres.MetricsTemplate
	params   map[string]any
}

type resolvedProfileType struct {
	metricsConfig []*generated.EntityTypeMetricConfig
	refKeys       []string
	teamID        string
}

func parseMetricsTimeRange(rangeArg *string, end time.Time) (rangeVal string, start time.Time, days int, err error) {
	rangeVal = "7d"
	if rangeArg != nil && *rangeArg != "" {
		rangeVal = *rangeArg
	}
	switch rangeVal {
	case "7d":
		return rangeVal, end.AddDate(0, 0, -7), 7, nil
	case "30d":
		return rangeVal, end.AddDate(0, 0, -30), 30, nil
	case "90d":
		return rangeVal, end.AddDate(0, 0, -90), 90, nil
	default:
		return "", time.Time{}, 0, fmt.Errorf("unsupported range format, expected 7d, 30d, or 90d")
	}
}

func (r *entityProfileResolver) resolveProfileTypeForMetrics(ctx context.Context, obj *generated.EntityProfile, purpose string, cacheOnObj bool) (resolvedProfileType, bool) {
	if obj.ProfileType != nil {
		if obj.ProfileType.CompanyID != obj.CompanyID {
			r.logger.Warn("security: pre-loaded profile type company mismatch",
				zap.String("profileTypeID", obj.ProfileTypeID),
				zap.String("expectedCompany", obj.CompanyID),
				zap.String("actualCompany", obj.ProfileType.CompanyID))
			return resolvedProfileType{}, false
		}
		var teamID string
		if obj.ProfileType.Team != nil {
			teamID = obj.ProfileType.Team.ID
		}
		return resolvedProfileType{
			metricsConfig: obj.ProfileType.MetricsConfig,
			refKeys:       obj.ProfileType.Type,
			teamID:        teamID,
		}, true
	}
	return r.lazyLoadProfileTypeForMetrics(ctx, obj, purpose, cacheOnObj)
}

func (r *entityProfileResolver) lazyLoadProfileTypeForMetrics(ctx context.Context, obj *generated.EntityProfile, purpose string, cacheOnObj bool) (resolvedProfileType, bool) {
	if obj.ProfileTypeID == "" || r.entityProfileTypeRepo == nil {
		return resolvedProfileType{}, false
	}
	pType, err := r.entityProfileTypeRepo.GetProfileTypeByID(ctx, obj.ProfileTypeID)
	if err != nil {
		r.logger.Warn("failed to fetch profile type for "+purpose, zap.String("profileTypeID", obj.ProfileTypeID), zap.Error(err))
		return resolvedProfileType{}, false
	}
	if pType == nil || pType.CompanyID != obj.CompanyID {
		actualCompany := ""
		if pType != nil {
			actualCompany = pType.CompanyID
		}
		r.logger.Warn("security: lazy profile type company mismatch",
			zap.String("profileTypeID", obj.ProfileTypeID),
			zap.String("expectedCompany", obj.CompanyID),
			zap.String("actualCompany", actualCompany))
		return resolvedProfileType{}, false
	}
	res := resolvedProfileType{
		refKeys: pType.Type,
		teamID:  pType.TeamID,
	}
	if cacheOnObj {
		graphqlType := toGraphQLProfileType(pType)
		obj.ProfileType = graphqlType
		res.metricsConfig = graphqlType.MetricsConfig
	}
	return res, true
}

func computedMetricsCacheVersion(metricsConfig []*generated.EntityTypeMetricConfig) (string, error) {
	configBytes, err := json.Marshal(metricsConfig)
	if err != nil {
		return "", fmt.Errorf("failed to marshal metrics config: %w", err)
	}
	configHash := fmt.Sprintf("%x", sha256.Sum256(configBytes))
	// Cache invalidation relies on active invalidation in the Archiver combined with a 30m TTL.
	// We no longer include LastActiveAt here to prevent unbounded cache entry growth.
	timeWindow := time.Now().Truncate(5 * time.Minute).Unix()
	return fmt.Sprintf("metric_bindings_v1:%s:%d", configHash, timeWindow), nil
}

func extractMetricTemplateIDs(metricsConfig []*generated.EntityTypeMetricConfig) []string {
	templateIDs := make([]string, 0, len(metricsConfig))
	for _, config := range metricsConfig {
		templateIDs = append(templateIDs, config.TemplateID)
	}
	return templateIDs
}

func buildComputedMetricBatchQueries(
	logger *zap.Logger,
	metricsConfig []*generated.EntityTypeMetricConfig,
	templateMap map[string]postgres.MetricsTemplate,
	start, end time.Time,
) ([]postgres.MetricBatchQuery, []resolvedMetricSlot) {
	batchQueries := make([]postgres.MetricBatchQuery, 0, len(metricsConfig))
	slots := make([]resolvedMetricSlot, 0, len(metricsConfig))
	for i, metricConfig := range metricsConfig {
		template, exists := templateMap[metricConfig.TemplateID]
		if !exists {
			logger.Warn("metric template not found", zap.String("template_id", metricConfig.TemplateID))
			continue
		}
		params, ok := metricConfig.Parameters.(map[string]interface{})
		if !ok {
			params = make(map[string]any)
		}
		qKey := fmt.Sprintf("m_%d", i)
		batchQueries = append(batchQueries, postgres.MetricBatchQuery{
			Key:       qKey,
			SQL:       template.SQLContent,
			StartTime: start,
			EndTime:   end,
			Params:    params,
		})
		slots = append(slots, resolvedMetricSlot{
			key:      qKey,
			config:   metricConfig,
			template: template,
			params:   params,
		})
	}
	return batchQueries, slots
}

func extractCustomMetricFilterParams(cfg *generated.EntityTypeMetricConfig) (filterStrs []string, filterKey string, filterCount int) {
	if cfg.CustomDefinition == nil || cfg.CustomDefinition.Filters == nil {
		return nil, "", 0
	}
	filtersSlice, ok := cfg.CustomDefinition.Filters.([]interface{})
	if !ok {
		return nil, "", 0
	}
	for _, item := range filtersSlice {
		f, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		key, _ := f["key"].(string)
		value, _ := f["value"].(string)
		if key != "" && value != "" {
			filterStrs = append(filterStrs, key+":"+value)
			filterKey = key
			filterCount++
		}
	}
	return filterStrs, filterKey, filterCount
}

func formatMetricParamSuffix(cfg *generated.EntityTypeMetricConfig, params map[string]any) (suffix string, filterKey string, filterCount int) {
	var paramStrs []string
	// Code-defined QueryAST metrics (template IDs prefixed with "code_") bind
	// compiler-generated @p1/@p2/... literals; omit those internal params so
	// metric display names stay clean.
	if !strings.HasPrefix(cfg.TemplateID, "code_") {
		for k, v := range params {
			paramStrs = append(paramStrs, k+":"+fmt.Sprint(v))
		}
	}
	var filterStrs []string
	filterStrs, filterKey, filterCount = extractCustomMetricFilterParams(cfg)
	paramStrs = append(paramStrs, filterStrs...)
	sort.Strings(paramStrs)
	if len(paramStrs) > 0 {
		suffix = " (" + strings.Join(paramStrs, ", ") + ")"
	}
	return suffix, filterKey, filterCount
}

func resolveComputedMetricDisplayName(cfg *generated.EntityTypeMetricConfig, tpl postgres.MetricsTemplate, filterKey string, filterCount int) string {
	// For custom metrics with exactly one filter, derive display name from the filter key.
	if filterCount == 1 && filterKey != "" {
		return filterKey
	}
	if cfg.Name != nil && *cfg.Name != "" {
		return *cfg.Name
	}
	if tpl.MetricsName != "" {
		return tpl.MetricsName
	}
	return cfg.TemplateID
}

func emptyComputedMetricValue(cfg *generated.EntityTypeMetricConfig) interface{} {
	if cfg.CustomDefinition != nil && cfg.CustomDefinition.GroupBy != nil {
		groupBy := *cfg.CustomDefinition.GroupBy
		if groupBy != "" && groupBy != "none" {
			return []interface{}{}
		}
	}
	return 0
}

func recordComputedMetricSlot(
	combinedResults, metricResults map[string]interface{},
	slot resolvedMetricSlot,
	results []map[string]interface{},
) {
	paramSuffix, filterKey, filterCount := formatMetricParamSuffix(slot.config, slot.params)
	displayName := resolveComputedMetricDisplayName(slot.config, slot.template, filterKey, filterCount)
	metricKey := toSnakeCase(displayName)
	if results == nil {
		results = []map[string]interface{}{}
	}
	if slot.config.ID != nil {
		metricResults[*slot.config.ID] = results
	}
	switch len(results) {
	case 0:
		combinedResults[metricKey+paramSuffix] = emptyComputedMetricValue(slot.config)
	case 1:
		if len(results[0]) == 1 {
			for k, v := range results[0] {
				combinedResults[metricKey+":"+k+paramSuffix] = v
			}
			return
		}
		combinedResults[metricKey+paramSuffix] = results[0]
	default:
		combinedResults[metricKey+paramSuffix] = results
	}
}

func collectComputedMetricResults(
	logger *zap.Logger,
	slots []resolvedMetricSlot,
	batchResults map[string][]map[string]interface{},
	batchErrs map[string]error,
) (combinedResults, metricResults map[string]interface{}) {
	combinedResults = make(map[string]interface{})
	metricResults = make(map[string]interface{})
	for _, slot := range slots {
		if evalErr, hasErr := batchErrs[slot.key]; hasErr && evalErr != nil {
			logger.Warn("failed to evaluate metric query",
				zap.String("template_id", slot.config.TemplateID),
				zap.Error(evalErr),
			)
			continue
		}
		recordComputedMetricSlot(combinedResults, metricResults, slot, batchResults[slot.key])
	}
	return combinedResults, metricResults
}

func buildDeliveryHealthQueries(
	templates []postgres.MetricsTemplate,
	start, end time.Time,
	trendSQL string,
	trendStart, trendEnd time.Time,
	trendParams map[string]any,
	trendBuildErr error,
) []postgres.MetricBatchQuery {
	emptyParams := make(map[string]any)
	batchQueries := make([]postgres.MetricBatchQuery, 0, len(templates)+1)
	for _, template := range templates {
		batchQueries = append(batchQueries, postgres.MetricBatchQuery{
			Key:       template.ID,
			SQL:       template.SQLContent,
			StartTime: start,
			EndTime:   end,
			Params:    emptyParams,
		})
	}
	if trendBuildErr == nil {
		batchQueries = append(batchQueries, postgres.MetricBatchQuery{
			Key:                     deliveryTrendBatchKey,
			SQL:                     trendSQL,
			StartTime:               trendStart,
			EndTime:                 trendEnd,
			Params:                  trendParams,
			SkipTeamScopeValidation: true,
		})
	}
	return batchQueries
}

func collapseMetricResultRows(results []map[string]interface{}) interface{} {
	if len(results) == 0 {
		return 0
	}
	if len(results) == 1 {
		if len(results[0]) == 1 {
			for _, v := range results[0] {
				return v
			}
		}
		return results[0]
	}
	return results
}

func collectDeliveryHealthMetrics(
	logger *zap.Logger,
	templates []postgres.MetricsTemplate,
	batchResults map[string][]map[string]interface{},
	batchErrs map[string]error,
) map[string]interface{} {
	combinedResults := make(map[string]interface{})
	for _, template := range templates {
		if err, failed := batchErrs[template.ID]; failed {
			logger.Warn("failed to evaluate delivery health query",
				zap.String("template_id", template.ID),
				zap.Error(err),
			)
			continue
		}
		metricKey := toSnakeCase(template.MetricsName)
		combinedResults[metricKey] = map[string]interface{}{
			"value":       collapseMetricResultRows(batchResults[template.ID]),
			"description": template.Description,
		}
	}
	return combinedResults
}

func attachDeliveryOutcomeTrend(
	logger *zap.Logger,
	combinedResults map[string]interface{},
	trendBuildErr error,
	batchResults map[string][]map[string]interface{},
	batchErrs map[string]error,
) {
	if trendBuildErr != nil {
		logger.Warn("failed to load delivery outcome trend", zap.Error(trendBuildErr))
		return
	}
	if trendErr, failed := batchErrs[deliveryTrendBatchKey]; failed {
		logger.Warn("failed to load delivery outcome trend", zap.Error(trendErr))
		return
	}
	combinedResults["daily_outcomes"] = map[string]interface{}{
		"value":       batchResults[deliveryTrendBatchKey],
		"description": "Current outcomes by thread creation day (UTC). Failure includes cancelled threads; today is partial.",
	}
}

func parseStringRefFilter(refs map[string]any) (map[string]string, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	refFilter := make(map[string]string, len(refs))
	for k, v := range refs {
		key := strings.TrimSpace(k)
		if key == "" {
			continue
		}
		str, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("refs filter value for %q must be a string", k)
		}
		refFilter[key] = str
	}
	return refFilter, nil
}

func extractAuthIdentity(ctx context.Context) (ownerID, companyID string, err error) {
	authCtx, err := getUserInfoFromContext(ctx)
	if authCtx != nil {
		ownerID = authCtx.OwnerID
		companyID = authCtx.CompanyID
	}
	if err != nil {
		return ownerID, companyID, fmt.Errorf("authentication required: %w", err)
	}
	return ownerID, companyID, nil
}

func (r *queryResolver) buildThreadConnection(ctx context.Context, threads []*domain.Thread, totalCount int) (*domain.ThreadConnection, error) {
	if len(threads) > 0 {
		if err := r.BatchLoadThreadData(ctx, threads); err != nil {
			return nil, err
		}
	}
	return &domain.ThreadConnection{
		Threads:    threads,
		TotalCount: totalCount,
	}, nil
}

func (r *threadResolver) populateStepHashes(ctx context.Context, threadID string, sels *FieldSelection, items []*domain.StepStateInfo) {
	if r.activityRepo == nil {
		return
	}
	needVerify := sels.Has("verified") || sels.Has("verificationError")
	if needVerify || sels.Has("hash") || sels.Has("prevHash") {
		_ = r.activityRepo.BatchPopulateStepHashes(ctx, threadID, items, needVerify)
	}
}

func collectUnloadedSubStepIDs(items []*domain.StepStateInfo) []string {
	stepIDs := make([]string, 0, len(items))
	for _, it := range items {
		if it != nil && it.LatestStepID != "" && !it.SubStepsLoaded {
			stepIDs = append(stepIDs, it.LatestStepID)
		}
	}
	return stepIDs
}

func applySubSteps(items []*domain.StepStateInfo, byStep map[string][]*domain.SubStep) {
	for _, it := range items {
		if it == nil || it.SubStepsLoaded {
			continue
		}
		if byStep != nil {
			it.CachedSubSteps = byStep[it.LatestStepID]
		}
		if it.CachedSubSteps == nil {
			it.CachedSubSteps = []*domain.SubStep{}
		}
		it.SubStepsLoaded = true
	}
}

func (r *threadResolver) populateStepSubSteps(ctx context.Context, sels *FieldSelection, items []*domain.StepStateInfo) {
	if r.subStepRepo == nil || !sels.Has("subSteps") {
		return
	}
	stepIDs := collectUnloadedSubStepIDs(items)
	if len(stepIDs) == 0 {
		applySubSteps(items, nil)
		return
	}
	if byStep, subErr := r.subStepRepo.GetSubStepsByStepIDs(ctx, stepIDs); subErr == nil {
		applySubSteps(items, byStep)
	}
}

func (r *threadResolver) populateStepDetails(ctx context.Context, threadID string, items []*domain.StepStateInfo) []*domain.StepStateInfo {
	if len(items) == 0 {
		return items
	}
	sels := ExtractFieldSelections(ctx)
	r.populateStepHashes(ctx, threadID, sels, items)
	r.populateStepSubSteps(ctx, sels, items)
	return items
}

func archivedStepCaughtUp(archived, live *domain.StepStateInfo) bool {
	return archived.Status == live.Status &&
		archived.LatestStepID == live.LatestStepID &&
		!archived.LastUpdatedAt.Before(live.LastUpdatedAt)
}

func (r *threadResolver) preferArchivedStepIfCaughtUp(
	ctx context.Context,
	threadID, ownerID, companyID string,
	permCheck *domain.PermissionCheckResult,
	stepName, idempotencyKey, status *string,
	liveSteps []*domain.StepStateInfo,
) []*domain.StepStateInfo {
	if stepName == nil || idempotencyKey == nil || len(liveSteps) != 1 {
		return liveSteps
	}
	var actorFilter *string
	if !permCheck.HasFullRead && permCheck.HasOwnRead {
		actorFilter = &ownerID
	}
	archived, err := r.stepStatePostgres.GetStepsWithPermissionCheck(ctx, threadID, companyID, stepName, idempotencyKey, status, actorFilter)
	if err == nil && len(archived) == 1 && archivedStepCaughtUp(archived[0], liveSteps[0]) {
		return archived
	}
	return liveSteps
}

func (r *threadResolver) tryLoadLiveSteps(
	ctx context.Context,
	threadID, ownerID, companyID string,
	stepName, idempotencyKey, status *string,
) ([]*domain.StepStateInfo, bool) {
	if r.accessRepo == nil {
		return nil, false
	}
	permCheck, err := r.accessRepo.CheckUserReadPermission(ctx, threadID, ownerID)
	if err != nil || permCheck == nil {
		return nil, false
	}
	if permCheck.RuntimeRole != "" && !permCheck.HasAccess {
		return []*domain.StepStateInfo{}, true
	}
	if !permCheck.HasAccess {
		return nil, false
	}
	steps, err := r.stepStateRepo.GetStepsWithPermissionCheck(ctx, threadID, ownerID, companyID, permCheck, stepName, idempotencyKey, status)
	if err != nil {
		return nil, false
	}
	steps = r.preferArchivedStepIfCaughtUp(ctx, threadID, ownerID, companyID, permCheck, stepName, idempotencyKey, status, steps)
	return r.populateStepDetails(ctx, threadID, steps), true
}

func (r *threadResolver) tryLoadLiveValidationResults(
	ctx context.Context,
	threadID, ownerID, companyID string,
	options *domain.ValidationQueryOptions,
) ([]*domain.ValidationResultInfo, bool) {
	if r.accessRepo == nil {
		return nil, false
	}
	permCheck, err := r.accessRepo.CheckUserReadPermission(ctx, threadID, ownerID)
	if err != nil || permCheck == nil {
		return nil, false
	}
	if permCheck.RuntimeRole != "" && !permCheck.HasAccess {
		return []*domain.ValidationResultInfo{}, true
	}
	if !permCheck.HasAccess {
		return nil, false
	}
	results, err := r.validationRepo.GetValidationResultsWithPermissionCheck(ctx, threadID, companyID, permCheck, options)
	if err != nil {
		return nil, false
	}
	return results, true
}
