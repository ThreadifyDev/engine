package graphql

import (
	"context"
	"fmt"
	"strings"

	"github.com/threadify/engine/internal/domain"
)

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
