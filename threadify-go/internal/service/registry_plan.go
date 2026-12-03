package service

import (
	"context"

	"github.com/threadify/engine/internal/domain"
	"threadify-go/shared/registry"
)

// RegistryPlanService enforces Registry license verification for company operations.
type RegistryPlanService struct{}

var _ domain.PlanService = (*RegistryPlanService)(nil)

// NewRegistryPlanService creates a PlanService backed by the active Registry runtime.
func NewRegistryPlanService() *RegistryPlanService { return &RegistryPlanService{} }

// CheckCompany verifies that the active Registry license authorizes operations for companyID.
func (s *RegistryPlanService) CheckCompany(_ context.Context, companyID string) error {
	return registry.Default().CheckCompany(companyID)
}
