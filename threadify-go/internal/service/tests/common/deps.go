package common

import (
	"testing"

	"github.com/golang/mock/gomock"
	"github.com/threadify/engine/internal/service"
	enginemocks "github.com/threadify/engine/internal/service/mocks/engine"
	"go.uber.org/zap"
)

// MockedDependencies holds mocked versions of service dependencies shared across tests.
type MockedDependencies struct {
	Ctrl *gomock.Controller

	RulebookRepo  *enginemocks.MockRulebookRepository
	ActorRepo     *enginemocks.MockActorRepository
	AuthRepo      *enginemocks.MockAuthRepository
	StepStateRepo *enginemocks.MockStepStateRepository
	ThreadRepo    *enginemocks.MockThreadRepository
	ActivityRepo  *enginemocks.MockActivityRepository

	CacheManager *enginemocks.MockCacheManager

	PlanSvc *enginemocks.MockPlanService

	Logger *zap.Logger
}

// NewMockDeps constructs fresh GoMock dependencies for service unit tests.
func NewMockDeps(t *testing.T) *MockedDependencies {
	ctrl := gomock.NewController(t)
	return &MockedDependencies{
		Ctrl: ctrl,

		RulebookRepo:  enginemocks.NewMockRulebookRepository(ctrl),
		ActorRepo:     enginemocks.NewMockActorRepository(ctrl),
		AuthRepo:      enginemocks.NewMockAuthRepository(ctrl),
		StepStateRepo: enginemocks.NewMockStepStateRepository(ctrl),
		ThreadRepo:    enginemocks.NewMockThreadRepository(ctrl),
		ActivityRepo:  enginemocks.NewMockActivityRepository(ctrl),

		CacheManager: enginemocks.NewMockCacheManager(ctrl),

		PlanSvc: enginemocks.NewMockPlanService(ctrl),

		Logger: zap.NewNop(),
	}
}

func (d *MockedDependencies) NewRulebookService() *service.RulebookService {
	return service.NewRulebookService(
		d.RulebookRepo,
		d.PlanSvc,
		d.Logger,
	)
}

func (d *MockedDependencies) NewValidationService() *service.ValidationService {
	return service.NewValidationService(d.ThreadRepo)
}

func (d *MockedDependencies) NewAuthService(cacheTTL int) *service.AuthService {
	return service.NewAuthService(d.AuthRepo, cacheTTL)
}
