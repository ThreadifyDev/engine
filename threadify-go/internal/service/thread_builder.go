package service

import (
	"context"
	"errors"
	"fmt"

	"threadify-go/shared/rbac"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/threadify/engine/internal/config"
	"github.com/threadify/engine/internal/database"
	"github.com/threadify/engine/internal/domain"
	natsrepo "github.com/threadify/engine/internal/repository/nats"
	"github.com/threadify/engine/internal/repository/postgres"
	"github.com/threadify/engine/internal/workerpool"
	"go.uber.org/zap"
)

const (
	rbacPermissionsPath = "./shared/rbac/permissions.json"
	rbacRolesPath       = "./shared/rbac/roles.json"
)

// ThreadServiceBuilder builds a ThreadService with dependency injection.
type ThreadServiceBuilder struct {
	cfg                   *config.Config
	db                    *database.PostgresDB
	liveNotifier          *postgres.LiveNotifier
	threadMirror          *postgres.ThreadMirrorStore
	ruleStepLog           ruleStepLog
	contractRepo          *postgres.ContractRepository
	codeRulebooks         *CodeRulebookService
	stepEventService      *StepEventService
	threadRepo            domain.ThreadRepository
	contractTTLSeconds    int
	natsClient            *natsrepo.Client
	natsPublisher         domain.NotificationPublisher
	natsArchivalPublisher *natsrepo.ArchivalPublisher
	authService           *AuthService
	planService           domain.PlanService
	workerPools           *workerpool.Pools
	cacheManager          domain.CacheManager
	logger                *zap.Logger
}

// NewThreadServiceBuilder creates a new builder.
func NewThreadServiceBuilder() *ThreadServiceBuilder {
	return &ThreadServiceBuilder{}
}

func (b *ThreadServiceBuilder) WithConfig(cfg *config.Config) *ThreadServiceBuilder {
	b.cfg = cfg
	return b
}

func (b *ThreadServiceBuilder) WithDatabase(db *database.PostgresDB) *ThreadServiceBuilder {
	b.db = db
	return b
}

func (b *ThreadServiceBuilder) WithLiveNotifier(notifier *postgres.LiveNotifier) *ThreadServiceBuilder {
	b.liveNotifier = notifier
	return b
}

func (b *ThreadServiceBuilder) WithThreadMirror(mirror *postgres.ThreadMirrorStore) *ThreadServiceBuilder {
	b.threadMirror = mirror
	return b
}

func (b *ThreadServiceBuilder) WithRuleStepLog(steps ruleStepLog) *ThreadServiceBuilder {
	b.ruleStepLog = steps
	return b
}

func (b *ThreadServiceBuilder) WithStepEventService(ses *StepEventService) *ThreadServiceBuilder {
	b.stepEventService = ses
	return b
}

func (b *ThreadServiceBuilder) WithThreadRepository(threadRepo domain.ThreadRepository) *ThreadServiceBuilder {
	b.threadRepo = threadRepo
	return b
}

func (b *ThreadServiceBuilder) WithContractTTL(ttl int) *ThreadServiceBuilder {
	b.contractTTLSeconds = ttl
	return b
}

func (b *ThreadServiceBuilder) WithNATSClient(client *natsrepo.Client) *ThreadServiceBuilder {
	b.natsClient = client
	return b
}

func (b *ThreadServiceBuilder) WithNATSPublisher(publisher domain.NotificationPublisher) *ThreadServiceBuilder {
	b.natsPublisher = publisher
	return b
}

func (b *ThreadServiceBuilder) WithNATSArchivalPublisher(publisher *natsrepo.ArchivalPublisher) *ThreadServiceBuilder {
	b.natsArchivalPublisher = publisher
	return b
}

func (b *ThreadServiceBuilder) WithAuthService(authService *AuthService) *ThreadServiceBuilder {
	b.authService = authService
	return b
}

func (b *ThreadServiceBuilder) WithPlanService(planService domain.PlanService) *ThreadServiceBuilder {
	b.planService = planService
	return b
}

func (b *ThreadServiceBuilder) WithWorkerPools(pools *workerpool.Pools) *ThreadServiceBuilder {
	b.workerPools = pools
	return b
}

func (b *ThreadServiceBuilder) WithCacheManager(cm domain.CacheManager) *ThreadServiceBuilder {
	b.cacheManager = cm
	return b
}

func (b *ThreadServiceBuilder) WithLogger(logger *zap.Logger) *ThreadServiceBuilder {
	b.logger = logger
	return b
}

func (b *ThreadServiceBuilder) WithContractRepository(repo *postgres.ContractRepository) *ThreadServiceBuilder {
	b.contractRepo = repo
	return b
}

func (b *ThreadServiceBuilder) WithCodeRulebooks(svc *CodeRulebookService) *ThreadServiceBuilder {
	b.codeRulebooks = svc
	return b
}

// Build constructs a ThreadService with all dependencies wired up.
func (b *ThreadServiceBuilder) Build() (*ThreadService, error) {
	if err := b.validate(); err != nil {
		return nil, err
	}

	// --- Repositories ---

	contractRepo := b.contractRepo
	if contractRepo == nil {
		contractRepo = postgres.NewContractRepository(b.db.Pool)
	}
	postgresAccessRepo := postgres.NewAccessRepository(b.db.Pool)
	activityRepo := natsrepo.NewActivityRepository(b.natsArchivalPublisher, b.logger)

	// --- RBAC ---

	rbacLoader, err := rbac.NewEmbeddedLoader()
	if err != nil {
		b.logger.Warn("failed to load RBAC, permissions will be empty", zap.Error(err))
		rbacLoader = nil
	}

	// --- Worker pools ---

	var validationPool, notificationPool, writeBackPool *workerpool.Pool
	if b.workerPools != nil {
		validationPool = b.workerPools.Validation
		notificationPool = b.workerPools.Notification
		writeBackPool = b.workerPools.WriteBack
	}

	mirror := b.threadMirror
	if mirror == nil {
		mirror = postgres.NewThreadMirrorStore()
	}
	pgLiveAccess := postgres.NewLiveAccessRepository(b.db.Pool, postgresAccessRepo, mirror, b.logger)
	pgLiveAccess.SetRBACLoader(rbacLoader)
	pgLiveAccess.SetNotifier(b.liveNotifier)

	stepStateRepo := postgres.NewLiveStepStateRepository(b.db.Pool, postgres.NewStepStateRepository(b.db.Pool), mirror, b.liveNotifier, b.logger)
	waitRepo := postgres.NewLiveWaitRepository(b.db.Pool, b.liveNotifier)
	var ruleSteps ruleStepLog
	if b.ruleStepLog != nil {
		ruleSteps = b.ruleStepLog
	} else {
		ruleSteps = postgres.NewLiveRuleStepRepository(b.db.Pool, mirror)
	}

	// --- Services ---

	cacheService := b.cacheManager
	if cacheService == nil {
		cacheService = NewCacheService(b.logger)
	}
	accessService := NewThreadAccessService(pgLiveAccess, cacheService, rbacLoader, b.logger)
	validationService := NewValidationService(b.threadRepo)

	// Initialize timeout monitor if NATS client is available
	var timeoutMonitor *TimeoutMonitor
	if b.natsClient != nil && b.natsPublisher != nil {
		var err error
		timeoutMonitor, err = InitializeTimeoutMonitor(
			b.natsClient.Conn(),
			b.natsPublisher,
			b.logger,
		)
		if err != nil {
			b.logger.Warn("failed to initialize timeout monitor", zap.Error(err))
		}
	}

	notificationService := NewNotificationService(
		validationService, activityRepo, stepStateRepo, b.threadRepo, cacheService,
		b.natsPublisher, b.natsArchivalPublisher,
		accessService, rbacLoader,
		validationPool, notificationPool,
		timeoutMonitor,
		b.logger,
	)

	notificationService.waitRepo = waitRepo
	codeRulebooks := b.codeRulebooks
	if codeRulebooks == nil {
		codeRulebooks = NewCodeRulebookService(contractRepo, ruleSteps, b.logger)
		if b.db != nil && b.db.Pool != nil {
			codeRulebooks.SetRelationProvider(postgres.NewLiveThreadRelationProvider(b.db.Pool, ruleSteps))
		}
	}
	notificationService.codeRulebooks = codeRulebooks
	if timeoutMonitor != nil {
		timeoutMonitor.SetRuleAfterHandler(notificationService.EvaluateCodeRulebookAfterTimeout)
	}

	scopeResolver := NewScopeResolver(b.cfg, b.threadRepo, b.logger)
	var notificationConsumer *NotificationConsumer
	if b.natsClient != nil {
		notificationConsumer = NewNotificationConsumer(b.natsClient, scopeResolver, b.logger)
	}

	var dbPool *pgxpool.Pool
	if b.db != nil {
		dbPool = b.db.Pool
	}

	svc := &ThreadService{
		dbPool:                dbPool,
		threadMirror:          mirror,
		liveNotifier:          b.liveNotifier,
		natsClient:            b.natsClient,
		waitRepo:              waitRepo,
		codeRulebooks:         codeRulebooks,
		timeoutMonitor:        timeoutMonitor,
		repo:                  b.threadRepo,
		accessRepo:            pgLiveAccess,
		activityRepo:          activityRepo,
		stepEventService:      b.stepEventService,
		cacheManager:          cacheService,
		connectionMgr:         NewConnectionService(b.logger),
		authService:           b.authService,
		accessService:         accessService,
		validationService:     validationService,
		notificationService:   notificationService,
		invitationService:     NewInvitationTokenService(b.cfg.JWT.Secret, b.cfg.JWT.Issuer),
		scopeResolver:         scopeResolver,
		notificationConsumer:  notificationConsumer,
		planService:           b.planService,
		natsArchivalPublisher: b.natsArchivalPublisher,
		rbacLoader:            rbacLoader,
		writeBackPool:         writeBackPool,
		logger:                b.logger,
	}
	notificationService.SetThreadCloser(svc.AutoCloseThread)
	if timeoutMonitor != nil {
		timeoutMonitor.SetMaxDurationHandler(func(ctx context.Context, event domain.TimeoutEvent) (bool, error) {
			reason := fmt.Sprintf("Thread exceeded rulebook maxDuration of %s", event.Timeout)
			return svc.AutoCloseThread(ctx, event.ThreadID, domain.ThreadStatusClosed, reason, event.DeadlineAt.UTC())
		})
	}
	return svc, nil
}

// validate checks that all required fields are set before building.
func (b *ThreadServiceBuilder) validate() error {
	switch {
	case b.cfg == nil:
		return errors.New("config is required")
	case b.db == nil:
		return errors.New("database is required")
	case b.threadRepo == nil:
		return errors.New("thread repository is required")
	case b.logger == nil:
		return errors.New("logger is required")
	}
	return nil
}
