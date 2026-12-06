package graphql

import (
	"context"
	sharedrepo "threadify-go/shared/repository"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/repository/postgres"
	"github.com/threadify/engine/internal/service"
	"go.uber.org/zap"
)

type ThreadLiveReader interface {
	GetThreadWithPermissionCheck(ctx context.Context, threadID, companyID string) (*domain.Thread, error)
	GetCompletedSteps(ctx context.Context, threadID string, opts ...domain.ThreadReadOptions) ([]string, error)
	GetPostgresRepo() *postgres.ThreadRepository
}

type StepStateLiveReader interface {
	GetStepsWithPermissionCheck(ctx context.Context, threadID, userID, companyID string, permCheck *domain.PermissionCheckResult, stepName, idempotencyKey, status *string) ([]*domain.StepStateInfo, error)
	GetStepHistoryWithPermissionCheck(ctx context.Context, threadID, userID, stepIdentifier string, limit, offset int, startAt, endAt, activityType, actorFilter *string) ([]domain.StepHistory, error)
}

type ValidationLiveReader interface {
	GetValidationResultsWithCache(ctx context.Context, threadID, stepName, idempotencyKey string) ([]*domain.ValidationResultInfo, error)
	GetValidationResultsWithPermissionCheck(ctx context.Context, threadID, userID string, permCheck *domain.PermissionCheckResult, options *domain.ValidationQueryOptions) ([]*domain.ValidationResultInfo, error)
	GetPostgresRepo() *postgres.ValidationRepository
}

type AccessPermissionChecker interface {
	CheckUserReadPermission(ctx context.Context, threadID, userID string) (*domain.PermissionCheckResult, error)
}

type Resolver struct {
	threadRepo            ThreadLiveReader
	stepStateRepo         StepStateLiveReader
	validationRepo        ValidationLiveReader
	accessRepo            AccessPermissionChecker // For permission checks (hot path)
	threadAccessService   *service.ThreadAccessService
	codeRulebooks         *service.CodeRulebookService
	contractRepo          *postgres.ContractRepository
	refsRepo              *postgres.ThreadRefsRepository         // For batch loading refs
	stepStatePostgres     *postgres.StepStateRepository          // For batch loading steps
	activityRepo          *postgres.ActivityRepository           // For hash chain verification
	actorRepo             *postgres.ActorRepository              // For resolving actor names
	notificationRepo      *postgres.ThreadNotificationRepository // For querying thread notifications
	subStepRepo           *postgres.SubStepRepository            // For querying sub-steps
	entityProfileRepo     sharedrepo.EntityProfileRepository
	entityProfileTypeRepo sharedrepo.EntityProfileTypeRepository
	metricsRepo           *postgres.MetricsRepository
	planService           domain.PlanService
	classifier            service.DecisionClassifier
	rulebooks             *service.RulebookAPIService // Code rulebook views (results, generation)
	profileCode           *service.ProfileCodeService // Code entity profiles (reads, backtest)
	workflows             *service.WorkflowService    // Hosted workflows (reads, runs, flow graph)
	settings              SettingsReads               // Settings and account queries
	rbac                  domain.RBACLoader
	logger                *zap.Logger
}

func (r *Resolver) SetProfileCode(svc *service.ProfileCodeService, rbacLoader domain.RBACLoader) {
	r.profileCode = svc
	if rbacLoader != nil {
		r.rbac = rbacLoader
	}
}

func (r *Resolver) SetWorkflows(svc *service.WorkflowService, rbacLoader domain.RBACLoader) {
	r.workflows = svc
	if rbacLoader != nil {
		r.rbac = rbacLoader
	}
}

func (r *Resolver) SetDecisionClassifier(classifier service.DecisionClassifier) {
	r.classifier = classifier
}

func NewResolver(
	threadRepo ThreadLiveReader,
	stepStateRepo StepStateLiveReader,
	validationRepo ValidationLiveReader,
	accessRepo AccessPermissionChecker,
	threadAccessService *service.ThreadAccessService,
	codeRulebooks *service.CodeRulebookService,
	contractRepo *postgres.ContractRepository,
	refsRepo *postgres.ThreadRefsRepository,
	stepStatePostgres *postgres.StepStateRepository,
	activityRepo *postgres.ActivityRepository,
	actorRepo *postgres.ActorRepository,
	notificationRepo *postgres.ThreadNotificationRepository,
	subStepRepo *postgres.SubStepRepository,
	entityProfileRepo sharedrepo.EntityProfileRepository,
	entityProfileTypeRepo sharedrepo.EntityProfileTypeRepository,
	metricsRepo *postgres.MetricsRepository,
	planService domain.PlanService,
	logger *zap.Logger,
) *Resolver {
	return &Resolver{
		threadRepo:            threadRepo,
		stepStateRepo:         stepStateRepo,
		validationRepo:        validationRepo,
		accessRepo:            accessRepo,
		threadAccessService:   threadAccessService,
		codeRulebooks:         codeRulebooks,
		contractRepo:          contractRepo,
		refsRepo:              refsRepo,
		stepStatePostgres:     stepStatePostgres,
		activityRepo:          activityRepo,
		actorRepo:             actorRepo,
		notificationRepo:      notificationRepo,
		subStepRepo:           subStepRepo,
		entityProfileRepo:     entityProfileRepo,
		entityProfileTypeRepo: entityProfileTypeRepo,
		metricsRepo:           metricsRepo,
		planService:           planService,
		logger:                logger,
	}
}
