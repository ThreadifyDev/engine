package domain

import "context"

//go:generate mockgen -package=enginemocks -destination=../service/mocks/engine/plan_service_mock.go github.com/threadify/engine/internal/domain PlanService

// PlanService verifies that the deployment's Registry license permits operations for a company.
type PlanService interface {
	CheckCompany(ctx context.Context, companyID string) error
}
