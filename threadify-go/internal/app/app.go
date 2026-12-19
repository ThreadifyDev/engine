package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/99designs/gqlgen/graphql/handler"
	"github.com/99designs/gqlgen/graphql/handler/extension"
	"github.com/99designs/gqlgen/graphql/handler/lru"
	"github.com/99designs/gqlgen/graphql/handler/transport"
	"github.com/99designs/gqlgen/graphql/playground"
	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/spf13/viper"
	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/gqlerror"
	"go.uber.org/zap"

	sharedauth "threadify-go/shared/auth"
	"threadify-go/shared/rbac"
	sharedrepo "threadify-go/shared/repository"

	"threadify-go/shared/registry"

	gqlgen "github.com/99designs/gqlgen/graphql"
	"github.com/threadify/engine/internal/archiver"
	"github.com/threadify/engine/internal/broker"
	"github.com/threadify/engine/internal/config"
	"github.com/threadify/engine/internal/dashboard"
	"github.com/threadify/engine/internal/database"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/graphql"
	"github.com/threadify/engine/internal/graphql/generated"
	"github.com/threadify/engine/internal/handlers"
	"github.com/threadify/engine/internal/middleware"
	"github.com/threadify/engine/internal/perf"
	natsrepo "github.com/threadify/engine/internal/repository/nats"
	"github.com/threadify/engine/internal/repository/postgres"
	"github.com/threadify/engine/internal/retention"
	"github.com/threadify/engine/internal/service"
	"github.com/threadify/engine/internal/workerpool"
	"github.com/threadify/engine/pkg/ledger"
)

type App struct {
	closeOnce sync.Once
	closeErr  error
	Handler   http.Handler
	infra     *infra
	svcs      *services
	hdlrs     *appHandlers
	logger    *zap.Logger
	cfg       *config.Config
	agent     *agentConnection
}

type infra struct {
	cleanupOnce  sync.Once
	liveNotifier *postgres.LiveNotifier
	threadMirror *postgres.ThreadMirrorStore
	registry     *registry.Runtime
	broker       *broker.Runtime
	persistence  *archiver.Runtime
	retention    *retention.Cleaner
	db           *database.PostgresDB
	natsPool     *natsrepo.Pool
	workerPools  *workerpool.Pools
	shuttingDown atomic.Bool
}

func (i *infra) close() {
	i.cleanupOnce.Do(func() {
		if i.retention != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			_ = i.retention.Stop(ctx)
			cancel()
		}
		i.registry.Close()
		if i.persistence != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			_ = i.persistence.Close(ctx)
			cancel()
		}
		if i.workerPools != nil {
			i.workerPools.ShutdownNow()
		}
		if i.natsPool != nil {
			i.natsPool.Close()
		}
		if i.broker != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = i.broker.Close(ctx)
			cancel()
		}
		if i.liveNotifier != nil {
			i.liveNotifier.Close()
		}
		if i.db != nil {
			i.db.Close()
		}
	})
}

type services struct {
	manager         *service.ServiceManager
	auth            *service.AuthService
	thread          *service.ThreadService
	threadKey       *service.ThreadKeyService
	stepEvent       *service.StepEventService
	threadAccess    *service.ThreadAccessService
	plan            domain.PlanService
	rulebook        *service.RulebookService
	rulebookAPI     *service.RulebookAPIService
	profileCode     *service.ProfileCodeService
	job             *service.JobService
	webhook         *service.WebhookService
	fused           *service.FusedService
	fusedSubscriber *service.FusedWebhookSubscriberManager
	invitation      *service.InvitationTokenService
	rbacLoader      *rbac.Loader
}

type appHandlers struct {
	sdkDispatcher        *handlers.SDKDispatcher
	rpcHandler           *handlers.SDKRPCHandler
	rulebookStoreHandler *handlers.RulebookStoreHandler
	rulebookHandler      *handlers.RulebookHandler
	profileCodeHandler   *handlers.ProfileCodeHandler
	jobHandler           *handlers.JobHandler
	webhookHandler       *handlers.WebhookHandler
	fusedHandler         *handlers.FusedHandler
	notifRouter          *handlers.NotificationRouter
	graphqlResolver      *graphql.Resolver
}

func (s *services) stopAll(ctx context.Context) error {
	if s == nil {
		return nil
	}
	var result error
	if s.fusedSubscriber != nil {
		result = errors.Join(result, s.fusedSubscriber.Stop(ctx))
	}
	if s.job != nil {
		// Stop claiming new runs first; in-flight runs finish on the job pool.
		result = errors.Join(result, s.job.Stop(ctx))
	}
	if s.thread != nil {
		result = errors.Join(result, s.thread.StopContext(ctx), s.thread.WaitBackground(ctx))
	}
	if s.auth != nil {
		s.auth.Stop()
	}
	if s.manager != nil {
		result = errors.Join(result, s.manager.StopAllContext(ctx))
	}
	return result
}

func (s *services) cleanup() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = s.stopAll(ctx)
}

func New(ctx context.Context, cfg *config.Config, logger *zap.Logger) (_ *App, retErr error) {
	if err := ValidateAgentConfiguration(cfg); err != nil {
		return nil, err
	}
	inf, err := initInfra(ctx, cfg, logger)
	if err != nil {
		return nil, err
	}
	defer func() {
		if retErr != nil {
			inf.close()
		}
	}()

	licensed, err := registry.Start(ctx, cfg.Registry, inf.db.Pool, inf.natsPool.GetClient().JetStream())
	if err != nil {
		return nil, err
	}
	inf.registry = licensed
	registry.SetDefault(licensed)

	if cfg.RuntimeMode == "writer" {
		return newWriterApp(ctx, cfg, inf, logger)
	}
	return newEngineApp(ctx, cfg, inf, licensed, logger)
}

func newWriterApp(ctx context.Context, cfg *config.Config, inf *infra, logger *zap.Logger) (*App, error) {
	if err := startPersistence(ctx, cfg, inf, logger); err != nil {
		return nil, err
	}
	router := gin.New()
	router.Use(gin.Recovery())
	router.GET("/health", healthHandler(inf))
	router.GET("/metrics", gin.WrapH(promhttp.Handler()))
	return &App{Handler: router, infra: inf, logger: logger, cfg: cfg}, nil
}

func newEngineApp(ctx context.Context, cfg *config.Config, inf *infra, licensed *registry.Runtime, logger *zap.Logger) (_ *App, retErr error) {
	rbacLoader, err := loadRBAC()
	if err != nil {
		return nil, fmt.Errorf("load rbac: %w", err)
	}
	repos, err := initRepositories(ctx, cfg, inf, rbacLoader, logger)
	if err != nil {
		return nil, err
	}
	if cfg.RuntimeMode != "engine" && cfg.Archiver.Enabled {
		if err := startPersistence(ctx, cfg, inf, logger); err != nil {
			return nil, err
		}
	}
	svcs, err := initServices(ctx, cfg, inf, repos, rbacLoader, logger)
	if err != nil {
		return nil, err
	}
	defer func() {
		if retErr != nil {
			svcs.cleanup()
		}
	}()
	hdlrs, err := initHandlers(cfg, inf, svcs, repos, logger)
	if err != nil {
		return nil, err
	}
	return assembleHTTPApp(ctx, cfg, inf, svcs, repos, hdlrs, licensed, rbacLoader, logger)
}

func assembleHTTPApp(
	ctx context.Context,
	cfg *config.Config,
	inf *infra,
	svcs *services,
	repos *repositories,
	hdlrs *appHandlers,
	licensed *registry.Runtime,
	rbacLoader *rbac.Loader,
	logger *zap.Logger,
) (*App, error) {
	browser, err := sharedauth.NewBrowserService(ctx, inf.db.Pool, licensed)
	if err != nil {
		return nil, fmt.Errorf("initialize browser authentication: %w", err)
	}
	sharedauth.SetBrowserService(browser)
	agent, aiDefaults := initAgentWithSettings(ctx, cfg, inf, browser, logger)
	mgmt := newManagementHandlers(inf, repos, svcs.rbacLoader, logger)
	// Every read the CLI and the dashboard make is a GraphQL query; these call
	// the same functions the management writes use.
	hdlrs.graphqlResolver.SetSettings(&settingsReads{
		inf: inf, browser: browser, mgmt: mgmt, roles: svcs.rbacLoader, agent: agent,
		publicURL: cfg.Server.PublicURL, aiDefaults: aiDefaults,
		fused: svcs.fused,
	})
	if hdlrs.fusedHandler != nil {
		// Give FusedHandler the browser service so OAuth redirect URIs & webhook URLs match request origin.
		hdlrs.fusedHandler = handlers.NewFusedHandler(svcs.fused, svcs.thread, svcs.rbacLoader, browser, logger)
	}
	baseRouter, err := buildRouter(cfg, inf, svcs, repos, hdlrs, logger, agent, mgmt, browser)
	if err != nil {
		return nil, fmt.Errorf("build HTTP router: %w", err)
	}
	router := browser.AISettingsHandler(aiDefaults, func(eff sharedauth.EffectiveAIGateway) {
		agent.ApplyGateway(toBundleGateway(eff))
	}, browser.EngineSettingsHandler(cfg.Server.PublicURL,
		browser.UserManagement(baseRouter)))
	appHandler, err := browser.OAuthServer(ctx, rbacLoader, cfg.Server.PublicURL, dashboard.Wrap(browser.Wrap(licensed.WrapEngine(router))))
	if err != nil {
		return nil, fmt.Errorf("initialize OAuth server: %w", err)
	}
	hdlrs.rpcHandler = handlers.NewSDKRPCHandler(hdlrs.sdkDispatcher)
	return &App{
		Handler: hdlrs.rpcHandler.Wrap(appHandler),
		infra:   inf,
		svcs:    svcs,
		hdlrs:   hdlrs,
		logger:  logger,
		cfg:     cfg,
		agent:   agent,
	}, nil
}

func initAgentWithSettings(
	ctx context.Context,
	cfg *config.Config,
	inf *infra,
	browser *sharedauth.BrowserService,
	logger *zap.Logger,
) (*agentConnection, sharedauth.AIGatewayDefaults) {
	agent := newAgentConnection(cfg, logger)
	aiDefaults := buildAIGatewayDefaults(cfg, inf.registry.InstallationID(), agent.mode())
	if eff, err := browser.ResolveEffectiveAIGateway(ctx, aiDefaults); err != nil {
		logger.Warn("failed to load persisted AI settings; using config defaults", zap.Error(err))
	} else if eff.Source == "ui" || eff.BaseURL != "" {
		agent.ApplyGateway(toBundleGateway(eff))
	}
	return agent, aiDefaults
}

func startPersistence(ctx context.Context, cfg *config.Config, inf *infra, logger *zap.Logger) error {
	runtime, err := archiver.NewRuntime(inf.natsPool.GetClient().JetStream(), inf.db.Pool, cfg, logger, true)
	if err != nil {
		return fmt.Errorf("initialize persistence: %w", err)
	}
	inf.persistence = runtime
	if err := runtime.Start(ctx); err != nil {
		return fmt.Errorf("start persistence: %w", err)
	}
	companyID := inf.registry.CompanyID()
	if companyID == "" {
		return fmt.Errorf("thread retention requires a bound company")
	}
	cleaner := retention.NewCleaner(inf.db.Pool, companyID, logger)
	inf.retention = cleaner
	cleaner.Start()
	return nil
}

func (a *App) BeginShutdown() {
	a.infra.shuttingDown.Store(true)
	if a.hdlrs != nil && a.hdlrs.rpcHandler != nil {
		a.hdlrs.rpcHandler.BeginShutdown()
	}
}

func (a *App) Close(ctx context.Context) error {
	a.closeOnce.Do(func() {
		a.BeginShutdown()
		a.closeErr = errors.Join(a.closeErr, a.closeHandlers(ctx))
		if a.infra.retention != nil {
			a.closeErr = errors.Join(a.closeErr, a.infra.retention.Stop(ctx))
		}
		a.closeErr = errors.Join(a.closeErr, a.svcs.stopAll(ctx))
		// Producers finish while the broker and persistence consumers are still live.
		a.closeErr = errors.Join(a.closeErr, a.closeInfraResources(ctx))
		a.infra.close()
	})
	return a.closeErr
}

func (a *App) closeHandlers(ctx context.Context) error {
	var err error
	if a.agent != nil {
		err = errors.Join(err, a.agent.close())
	}
	if a.hdlrs == nil {
		return err
	}
	if a.hdlrs.rpcHandler != nil {
		err = errors.Join(err, a.hdlrs.rpcHandler.Shutdown(ctx))
	}
	if a.hdlrs.notifRouter != nil {
		_ = a.hdlrs.notifRouter.Stop()
	}
	return err
}

func (a *App) closeInfraResources(ctx context.Context) error {
	var err error
	if a.infra.workerPools != nil {
		err = errors.Join(err, shutdownWorkerPools(ctx, a.infra.workerPools))
	}
	if a.infra.persistence != nil {
		err = errors.Join(err, a.infra.persistence.Close(ctx))
	}
	if a.infra.registry != nil {
		a.infra.registry.Close()
	}
	if a.infra.natsPool != nil {
		err = errors.Join(err, a.infra.natsPool.Drain(ctx))
	}
	if a.infra.broker != nil {
		err = errors.Join(err, a.infra.broker.Close(ctx))
	}
	return err
}

func shutdownWorkerPools(ctx context.Context, pools *workerpool.Pools) error {
	var err error
	for _, pool := range []*workerpool.Pool{pools.Validation, pools.Activity, pools.Notification, pools.Archival, pools.WriteBack, pools.Job} {
		if pool != nil {
			err = errors.Join(err, pool.Shutdown(ctx))
		}
	}
	return err
}

func initInfra(ctx context.Context, cfg *config.Config, logger *zap.Logger) (_ *infra, retErr error) {
	inf := &infra{}
	defer func() {
		if retErr != nil {
			inf.close()
		}
	}()

	db, err := database.NewPostgresDB(cfg.Postgres.URL, cfg.Postgres.MaxConnections)
	if err != nil {
		return nil, fmt.Errorf("connect postgres: %w", err)
	}
	inf.db = db

	perf.Initialize(cfg.Performance.MonitoringEnabled, logger)
	if cfg.Performance.MonitoringEnabled {
		logger.Info("performance monitoring enabled")
	}

	if err := db.InitSchema(ctx); err != nil {
		return nil, fmt.Errorf("init schema: %w", err)
	}

	inf.threadMirror = postgres.NewThreadMirrorStore()
	inf.liveNotifier = postgres.NewLiveNotifier(db.Pool, logger)
	inf.liveNotifier.SetInvalidator(inf.threadMirror.MarkDirty, inf.threadMirror.MarkAllDirty)
	inf.liveNotifier.SetEvictor(inf.threadMirror.Evict)

	embedded, err := broker.Start(ctx, broker.Options{
		Mode: cfg.NATS.Mode, StoreDir: cfg.NATS.StoreDir,
		MaxMemoryBytes: cfg.NATS.MaxMemoryBytes, MaxStoreBytes: cfg.NATS.MaxStoreBytes,
	})
	if err != nil {
		return nil, fmt.Errorf("start broker: %w", err)
	}
	inf.broker = embedded
	// Shrink retained streams that already exceed the embedded JetStream ceiling before opening the client pool.
	if err := embedded.ReconcileOvercommittedStore(ctx, natsrepo.NewShrinkReconciler(&cfg.NATS, logger)); err != nil {
		return nil, fmt.Errorf("reconcile embedded nats store: %w", err)
	}
	natsPool, err := natsrepo.NewPool(&cfg.NATS, cfg.NATS.PoolSize, logger, embedded.ClientOptions()...)
	if err != nil {
		return nil, fmt.Errorf("connect nats: %w", err)
	}
	inf.natsPool = natsPool

	inf.workerPools = workerpool.NewPools(workerpool.NewPrometheusMetrics())
	logger.Info("worker pools initialized",
		zap.Int32("validation", inf.workerPools.Validation.Stats().TotalWorkers),
		zap.Int32("notification", inf.workerPools.Notification.Stats().TotalWorkers),
		zap.Int32("writeback", inf.workerPools.WriteBack.Stats().TotalWorkers),
		zap.Int32("activity", inf.workerPools.Activity.Stats().TotalWorkers),
	)

	return inf, nil
}

// repositories holds all data-access objects — no business logic.
type repositories struct {
	// postgres
	auth              *postgres.AuthRepository
	thread            *postgres.ThreadRepository
	stepState         *postgres.StepStateRepository
	validation        *postgres.ValidationRepository
	rulebook          *postgres.RulebookRepository
	refs              *postgres.ThreadRefsRepository
	activity          *postgres.ActivityRepository
	actor             *postgres.ActorRepository
	notification      *postgres.ThreadNotificationRepository
	subStep           *postgres.SubStepRepository
	entityProfile     *sharedrepo.EntityProfileRepo
	entityProfileType sharedrepo.EntityProfileTypeRepository
	metrics           *postgres.MetricsRepository
	signingKeys       *postgres.SigningKeyRepository
	job               *postgres.JobRepository
	webhook           *postgres.WebhookHandlerRepository
	fused             *postgres.FusedRepository

	// live-state repositories (PostgreSQL-direct with local in-memory cache)
	threadCache     liveThreadRepo
	stepStateCache  graphql.StepStateLiveReader
	validationCache graphql.ValidationLiveReader
	access          domain.LiveAccessRepository
	threadKey       domain.ThreadKeyCorrelationRepository
	hashStore       domain.ThreadHashStore
	ruleSteps       service.RuleStepLog

	// nats
	natsArchival     *natsrepo.ArchivalPublisher
	natsNotification *natsrepo.Publisher
}

type liveThreadRepo interface {
	domain.ThreadRepository
	graphql.ThreadLiveReader
	service.ThreadTeamChecker
}

func initRepositories(
	ctx context.Context,
	cfg *config.Config,
	inf *infra,
	rbacLoader domain.RBACLoader,
	logger *zap.Logger) (*repositories, error) {
	r := &repositories{}

	// --- postgres ---
	masterKey := strings.TrimSpace(cfg.Security.SigningMasterKey)
	if masterKey == "" {
		masterKey = strings.TrimSpace(os.Getenv("THREADIFY_SIGNING_MASTER_KEY"))
	}
	r.signingKeys = postgres.NewSigningKeyRepository(inf.db.Pool, masterKey)
	activeKey, err := r.signingKeys.EnsureActiveKey(ctx)
	if err != nil {
		return nil, fmt.Errorf("initialize signing key: %w", err)
	}
	logger.Info("thread integrity signing key ready",
		zap.String("key_id", activeKey.KeyID),
		zap.String("algorithm", activeKey.Algorithm),
		zap.Bool("seed_encrypted", masterKey != ""),
	)

	r.auth = postgres.NewAuthRepository(inf.db.Pool)
	r.thread = postgres.NewThreadRepository(inf.db.Pool)
	r.stepState = postgres.NewStepStateRepository(inf.db.Pool)
	r.validation = postgres.NewValidationRepository(inf.db.Pool)
	r.rulebook = postgres.NewRulebookRepository(inf.db.Pool)
	r.refs = postgres.NewThreadRefsRepository(inf.db.Pool)
	r.activity = postgres.NewActivityRepository(inf.db.Pool, r.signingKeys)
	r.actor = postgres.NewActorRepository(inf.db.Pool)
	r.notification = postgres.NewThreadNotificationRepository(inf.db.Pool)
	r.subStep = postgres.NewSubStepRepository(inf.db.Pool)
	r.entityProfile = sharedrepo.NewEntityProfileRepo(inf.db.Pool)
	r.entityProfileType = sharedrepo.NewEntityProfileTypeRepository(inf.db.Pool)
	r.metrics = postgres.NewMetricsRepository(inf.db.Pool, logger)
	r.job = postgres.NewJobRepository(inf.db.Pool)
	r.webhook = postgres.NewWebhookHandlerRepository(inf.db.Pool)
	r.fused = postgres.NewFusedRepository(inf.db.Pool)

	// --- live state (PostgreSQL + Engine-local ThreadMirror) ---
	liveThread := postgres.NewLiveThreadRepository(inf.db.Pool, r.thread, inf.liveNotifier, inf.threadMirror, logger)
	liveThread.SetSigningKeyRepository(r.signingKeys)
	r.threadCache = liveThread
	r.hashStore = liveThread
	r.stepStateCache = postgres.NewLiveStepStateRepository(inf.db.Pool, r.stepState, inf.threadMirror, inf.liveNotifier, logger)
	r.validationCache = postgres.NewLiveValidationRepository(r.validation)

	liveAccess := postgres.NewLiveAccessRepository(inf.db.Pool, postgres.NewAccessRepository(inf.db.Pool), inf.threadMirror, logger)
	liveAccess.SetRBACLoader(rbacLoader)
	liveAccess.SetNotifier(inf.liveNotifier)
	r.access = liveAccess
	r.threadKey = postgres.NewLiveThreadKeyRepository(inf.db.Pool, 24*time.Hour, 30*time.Second)
	r.ruleSteps = postgres.NewLiveRuleStepRepository(inf.db.Pool, inf.threadMirror)

	// --- nats ---
	natsClient := inf.natsPool.GetClient()
	r.natsArchival = natsrepo.NewArchivalPublisher(natsClient, logger)
	r.natsNotification = natsrepo.NewPublisher(natsClient)

	return r, nil
}

func initServices(
	ctx context.Context,
	cfg *config.Config,
	inf *infra,
	repos *repositories,
	rbacLoader *rbac.Loader,
	logger *zap.Logger,
) (_ *services, retErr error) {
	svcs := &services{
		rbacLoader: rbacLoader,
	}
	defer func() {
		if retErr != nil {
			svcs.cleanup()
		}
	}()
	sm := service.NewServiceManager(logger)
	svcs.manager = sm

	// --- auth ---
	authSvc := service.NewAuthService(repos.auth, cfg.Auth.CacheTTLSeconds)
	svcs.auth = authSvc
	authSvc.SetWriteBackPool(inf.workerPools.WriteBack)
	svcs.auth = authSvc

	// --- step events ---
	stepEventSvc := service.NewStepEventService(
		repos.hashStore, repos.threadCache, repos.natsArchival, cfg, logger,
	)
	sm.Register(stepEventSvc)
	svcs.stepEvent = stepEventSvc

	// --- thread access ---
	svcs.threadAccess = service.NewThreadAccessService(
		repos.access, service.NewCacheService(logger),
		rbacLoader, logger,
	)

	// Registry supplies all limits; no local credit billing services are started.
	planSvc := service.NewRegistryPlanService()
	svcs.plan = planSvc

	// --- rulebook & rulebooks ---
	svcs.rulebook = service.NewRulebookService(repos.rulebook, planSvc, logger)
	codeRulebooksSvc := service.NewCodeRulebookService(repos.rulebook, repos.ruleSteps, logger)
	codeRulebooksSvc.SetRelationProvider(postgres.NewLiveThreadRelationProvider(inf.db.Pool, repos.ruleSteps))
	svcs.rulebookAPI = service.NewRulebookAPIService(
		repos.rulebook,
		planSvc,
		codeRulebooksSvc,
		postgres.NewBacktestRepository(inf.db.Pool),
		logger,
	)
	svcs.profileCode = service.NewProfileCodeService(
		inf.db.Pool,
		repos.metrics,
		logger,
	)
	svcs.rulebookAPI.SetProfileResolver(svcs.profileCode)
	codeRulebooksSvc.SetProfileDecisionDeps(svcs.profileCode, repos.metrics, repos.threadCache)
	codeRulebooksSvc.SetProfileDecisionMode(cfg.Rules.ProfileDecisions)

	// --- thread ---
	natsClient := inf.natsPool.GetClient()
	rulebookTTL := int(time.Duration(cfg.Cache.RulebookTTLMs) * time.Millisecond / time.Second)
	var err error
	svcs.thread, err = service.NewThreadServiceBuilder().
		WithConfig(cfg).
		WithDatabase(inf.db).
		WithLiveNotifier(inf.liveNotifier).
		WithThreadMirror(inf.threadMirror).
		WithRuleStepLog(repos.ruleSteps).
		WithRulebookRepository(repos.rulebook).
		WithCodeRulebooks(codeRulebooksSvc).
		WithStepEventService(stepEventSvc).
		WithThreadRepository(repos.threadCache).
		WithRulebookTTL(rulebookTTL).
		WithNATSClient(natsClient).
		WithNATSPublisher(repos.natsNotification).
		WithNATSArchivalPublisher(repos.natsArchival).
		WithAuthService(authSvc).
		WithPlanService(planSvc).
		WithCacheManager(service.NewCacheService(logger)).
		WithWorkerPools(inf.workerPools).
		WithLogger(logger).
		Build()
	if err != nil {
		return nil, fmt.Errorf("build thread service: %w", err)
	}
	svcs.threadKey = service.NewThreadKeyService(svcs.thread, repos.threadKey, logger)

	wfLedger := service.NewThreadJobLedger(svcs.thread, repos.job, repos.ruleSteps)
	svcs.job = service.NewJobService(
		repos.job,
		wfLedger,
		repos.rulebook,
		planSvc,
		inf.workerPools.Job,
		cfg.Jobs,
		logger,
	)
	var browserKey []byte
	if inf.registry != nil {
		browserKey = inf.registry.BrowserKey()
	}
	fusedCipher := service.NewFusedCipher(
		browserKey,
		[]byte(strings.TrimSpace(cfg.Security.SigningMasterKey)),
		[]byte(strings.TrimSpace(cfg.JWT.Secret)),
	)
	svcs.webhook = service.NewWebhookService(repos.webhook, logger)
	svcs.webhook.SetThreadLookup(repos.fused)
	svcs.fused = service.NewFusedService(repos.fused, fusedCipher, nil, cfg.Server.PublicURL, logger)
	svcs.fused.SetWebhookService(svcs.webhook)
	svcs.webhook.RegisterEventProvider(svcs.fused)
	svcs.fusedSubscriber = service.NewFusedWebhookSubscriberManager(svcs.fused, svcs.thread, logger)
	svcs.fused.SetOnConnectionSaved(svcs.fusedSubscriber.TriggerSync)
	svcs.webhook.SetOnChanged(svcs.fusedSubscriber.TriggerSync)
	svcs.job.SetFusedService(svcs.fused)
	svcs.thread.SetJobTrigger(svcs.job.HandleTrigger)
	svcs.thread.SetJobDispatcher(svcs.job)
	svcs.job.SetOutcomeHandler(svcs.thread.PublishJobOutcome)

	svcs.invitation = service.NewInvitationTokenService(cfg.JWT.Secret, cfg.JWT.Issuer)

	if err := sm.StartAll(); err != nil {
		return nil, fmt.Errorf("start background services: %w", err)
	}
	// Resumes queued, retrying and orphaned job runs (including any left
	// behind by a previous process).
	svcs.job.Start()
	svcs.fusedSubscriber.Start()

	return svcs, nil
}

func initHandlers(
	cfg *config.Config,
	inf *infra,
	svcs *services,
	repos *repositories,
	logger *zap.Logger,
) (*appHandlers, error) {
	h := &appHandlers{}

	h.rulebookStoreHandler = handlers.NewRulebookStoreHandler(svcs.rulebook, logger)
	h.rulebookHandler = handlers.NewRulebookHandler(svcs.rulebookAPI, logger)
	h.profileCodeHandler = handlers.NewProfileCodeHandler(svcs.profileCode, logger)
	h.jobHandler = handlers.NewJobHandler(svcs.job, logger)
	if svcs.webhook != nil {
		h.webhookHandler = handlers.NewWebhookHandler(svcs.webhook, logger)
	}
	if svcs.fused != nil {
		h.fusedHandler = handlers.NewFusedHandler(svcs.fused, svcs.thread, svcs.rbacLoader, nil, logger)
	}

	natsClient := inf.natsPool.GetClient()
	notifRouter, err := handlers.NewNotificationRouter(natsClient.Conn(), &cfg.NATS, logger)
	if err != nil {
		return nil, fmt.Errorf("create notification router: %w", err)
	}
	svcs.manager.Register(notifRouter)
	h.notifRouter = notifRouter

	svcs.job.SetNATSConn(natsClient.Conn())

	h.sdkDispatcher = handlers.NewSDKDispatcher(
		svcs.thread, svcs.stepEvent, svcs.invitation,
		svcs.thread.GetNotificationConsumer(), notifRouter,
		svcs.plan,
		&cfg.SDK, logger,
	)
	h.sdkDispatcher.SetJobService(svcs.job)

	h.graphqlResolver = graphql.NewResolver(
		repos.threadCache, repos.stepStateCache, repos.validationCache, repos.access,
		svcs.threadAccess, svcs.thread.GetCodeRulebooks(), repos.rulebook,
		repos.refs, repos.stepState, repos.activity, repos.actor,
		repos.notification, repos.subStep,
		repos.entityProfile, repos.entityProfileType, repos.metrics,
		svcs.plan, logger,
	)
	h.graphqlResolver.SetRulebooks(svcs.rulebookAPI, svcs.rbacLoader)
	h.graphqlResolver.SetProfileCode(svcs.profileCode, svcs.rbacLoader)
	h.graphqlResolver.SetJobs(svcs.job, svcs.rbacLoader)

	return h, nil
}

func loadRBAC() (*rbac.Loader, error) {
	return rbac.NewEmbeddedLoader()
}

func newGraphQLServer(resolver *graphql.Resolver) *handler.Server {
	srv := handler.New(generated.NewExecutableSchema(generated.Config{Resolvers: resolver}))
	srv.AddTransport(transport.Options{})
	srv.AddTransport(transport.POST{})
	srv.SetQueryCache(lru.New[*ast.QueryDocument](1000))
	srv.Use(extension.FixedComplexityLimit(1000))
	srv.Use(extension.Introspection{})
	srv.Use(extension.AutomaticPersistedQuery{
		Cache: lru.New[string](100),
	})
	srv.SetErrorPresenter(sanitizeGraphQLError)
	return srv
}

func inProcessGraphQLHandler(gqlHandler http.Handler, browser *sharedauth.BrowserService) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		ctx := graphql.WithRequestCache(req.Context())
		if browser != nil {
			ctx = graphql.WithRequestOrigin(ctx, browser.RequestOrigin(req))
		}
		gqlHandler.ServeHTTP(w, req.WithContext(ctx))
	})
}

func buildRouter(cfg *config.Config, inf *infra, svcs *services, repos *repositories, hdlrs *appHandlers, logger *zap.Logger, agent *agentConnection, mgmt *managementHandlers, browser *sharedauth.BrowserService) (http.Handler, error) {
	gqlHandler := newGraphQLServer(hdlrs.graphqlResolver)

	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.Use(gin.Recovery())
	r.Use(shutdownGuard(&inf.shuttingDown))
	r.Use(requestLogger(logger))
	r.Use(middleware.PrometheusMiddleware())

	// Infrastructure endpoints.
	r.GET("/metrics", gin.WrapH(promhttp.Handler()))
	r.GET("/health", healthHandler(inf))
	r.GET("/.well-known/threadify-keys.json", publicKeysHandler(repos.signingKeys))
	r.Any("/api/harnest/*path",
		middleware.AuthMiddleware(svcs.auth, middleware.AuthDual),
		managementPermission(svcs.rbacLoader, "agent.use"),
		middleware.CreditUsageMiddleware(svcs.plan, logger),
		gin.WrapH(agent),
	)
	r.GET("/v1/agent/identity",
		middleware.AuthMiddleware(svcs.auth, middleware.AuthDual),
		managementPermission(svcs.rbacLoader, "agent.use"),
		agentIdentity(svcs.rbacLoader),
	)
	r.POST("/v1/agent/draft-preview",
		middleware.AuthMiddleware(svcs.auth, middleware.AuthJWT),
		managementPermission(svcs.rbacLoader, "agent.use"),
		agentDraftPreview(),
	)
	r.POST("/v1/agent/attachments",
		middleware.AuthMiddleware(svcs.auth, middleware.AuthJWT),
		managementPermission(svcs.rbacLoader, "agent.use"),
		agentAttachment(),
	)

	// Thread SSE events.
	r.GET("/v1/threads/:id/events",
		middleware.AuthMiddleware(svcs.auth, middleware.AuthJWT),
		threadEvents(repos.threadCache, inf.natsPool.GetClient().Conn()),
	)

	// GraphQL.
	r.POST("/graphql",
		middleware.AuthMiddleware(svcs.auth, middleware.AuthDual),
		middleware.CreditUsageMiddleware(svcs.plan, logger),
		graphqlMiddleware(gqlHandler, browser),
	)
	r.GET("/graphql/playground", gin.WrapH(playground.Handler("GraphQL Playground", "/graphql")))

	// Streamable HTTP MCP endpoint.
	mcpGroup := r.Group("/mcp")
	metadataURL := strings.TrimRight(cfg.Server.PublicURL, "/") + "/.well-known/oauth-protected-resource/mcp"
	mcpGroup.Use(func(c *gin.Context) {
		c.Set("oauth_resource_metadata", metadataURL)
		c.Next()
	})
	mcpGroup.Use(middleware.AuthMiddleware(svcs.auth, middleware.AuthDual))
	mcpGroup.Use(middleware.CreditUsageMiddleware(svcs.plan, logger))
	if err := mountMCPServer(mcpGroup, cfg, logger, inProcessGraphQLHandler(gqlHandler, browser)); err != nil {
		return nil, err
	}

	// Public v1.
	v1Public := r.Group("/v1")
	v1Public.GET("/pricing", pricingHandler(cfg))
	if fh := hdlrs.fusedHandler; fh != nil {
		v1Public.GET("/connectors/fused/oauth/callback", fh.OAuthCallbackRedirect)
		v1Public.POST("/webhooks/fused", fh.HandleWebhook)
		v1Public.POST("/webhooks/fused/:teamSlug", fh.HandleWebhook)
	}
	if wh := hdlrs.jobHandler; wh != nil {
		r.GET("/jobs/sdk", wh.JobsSDK)
	}
	if wbh := hdlrs.webhookHandler; wbh != nil {
		r.GET("/webhooks/sdk", wbh.WebhooksSDK)
	}

	// Authenticated v1.
	v1 := r.Group("/v1")
	v1.Use(middleware.AuthMiddleware(svcs.auth, middleware.AuthDual))
	mountRulebookRoutes(v1, hdlrs, svcs.rbacLoader, svcs.plan, logger)
	mountManagementRoutes(v1, mgmt, inf, svcs.rbacLoader)
	mountTeamRoutes(v1, inf, svcs, svcs.rbacLoader)
	mountThreadManagementRoutes(v1, repos.thread, svcs.thread, svcs.rbacLoader, logger)
	v1.PUT("/entity-profiles", middleware.CreditUsageMiddleware(svcs.plan, logger),
		middleware.RulebookRBACMiddleware(svcs.rbacLoader, "entity_profile_type.update"),
		handlers.PutProfile(repos.entityProfile))
	if ph := hdlrs.profileCodeHandler; ph != nil {
		profiles := v1.Group("/profiles")
		profileReadGuard := middleware.RulebookRBACMiddleware(svcs.rbacLoader, "entity_profile_type.read")
		profileWriteGuard := middleware.RulebookRBACMiddleware(svcs.rbacLoader, "entity_profile_type.update")
		profiles.GET("/:slug/entities", profileReadGuard, ph.ListProfileEntitiesData)
		profiles.GET("/:slug/entities/:refValue", profileReadGuard, ph.GetProfileEntityData)
		profiles.GET("/:slug/entities/:refValue/sections/:section", profileReadGuard, ph.GetProfileEntitySectionData)
		profiles.POST("/sync", middleware.CreditUsageMiddleware(svcs.plan, logger), profileWriteGuard, ph.SyncProfile)
		profiles.POST("/:slug/versions/:version/status", profileWriteGuard, ph.TransitionStatus)
	}
	if wh := hdlrs.jobHandler; wh != nil {
		wf := v1.Group("/jobs")
		wfReadGuard := middleware.RulebookRBACMiddleware(svcs.rbacLoader, "rulebook.read.*")
		wfWriteGuard := middleware.RulebookRBACMiddleware(svcs.rbacLoader, "rulebook.update.*")
		wf.POST("/sync", middleware.CreditUsageMiddleware(svcs.plan, logger), wfWriteGuard, wh.SyncJob)
		wf.POST("/:name/versions/:version/status", wfWriteGuard, wh.TransitionStatus)
		wf.POST("/test", wfReadGuard, wh.TestJob)
		wf.POST("/runs/:id/retry", wfWriteGuard, wh.RetryRun)
	}
	if wbh := hdlrs.webhookHandler; wbh != nil {
		whGroup := v1.Group("/webhooks")
		whReadGuard := anyPermissionRBACMiddleware(svcs.rbacLoader, "fused_connector.read", "rulebook.read.*")
		whWriteGuard := anyPermissionRBACMiddleware(svcs.rbacLoader, "fused_connector.update", "rulebook.update.*")
		whGroup.GET("", whReadGuard, wbh.ListWebhooks)
		whGroup.GET("/types", whReadGuard, wbh.GetWebhookTypes)
		whGroup.POST("/sync", middleware.CreditUsageMiddleware(svcs.plan, logger), whWriteGuard, wbh.SyncWebhook)
		whGroup.POST("/test", whReadGuard, wbh.TestWebhook)
		whGroup.GET("/:name", whReadGuard, wbh.GetWebhook)
		whGroup.GET("/:name/versions", whReadGuard, wbh.ListVersions)
		whGroup.POST("/:name/versions/:version/status", whWriteGuard, wbh.TransitionStatus)
		whGroup.PATCH("/:name", whWriteGuard, wbh.SetEnabled)
	}
	if fh := hdlrs.fusedHandler; fh != nil {
		fusedReadGuard := middleware.RulebookRBACMiddleware(svcs.rbacLoader, "fused_connector.read")
		fusedWriteGuard := middleware.RulebookRBACMiddleware(svcs.rbacLoader, "fused_connector.update")
		fusedMappingSyncGuard := anyPermissionRBACMiddleware(svcs.rbacLoader, "fused_connector.update", "rulebook.update.*")

		fc := v1.Group("/connectors/fused")
		fc.GET("", fusedReadGuard, fh.GetStatus)
		fc.POST("", fusedWriteGuard, fh.SaveDirect)
		fc.DELETE("", fusedWriteGuard, fh.Disconnect)
		fc.POST("/oauth/start", fusedWriteGuard, fh.StartOAuth)
		fc.POST("/oauth/exchange", fusedWriteGuard, fh.ExchangeOAuth)
		fc.GET("/apps", fusedReadGuard, fh.ListRemoteApps)
		fc.GET("/versions", fusedReadGuard, fh.ListRemoteVersions)
		fc.POST("/select-app", fusedWriteGuard, fh.SelectOAuthApp)
		fc.POST("/switch-version", fusedWriteGuard, fh.SwitchVersion)
		fc.POST("/test", fusedReadGuard, fh.TestConnection)
		fc.GET("/openapi", fusedReadGuard, fh.GetOpenAPI)
		fc.GET("/mappings", fusedReadGuard, fh.ListMappings)
		fc.POST("/mappings", middleware.CreditUsageMiddleware(svcs.plan, logger), fusedMappingSyncGuard, fh.SyncMappings)
		fc.DELETE("/mappings/:id", fusedMappingSyncGuard, fh.DeleteMapping)

		fm := v1.Group("/fused/mappings")
		fm.GET("", fusedReadGuard, fh.ListMappings)
		fm.POST("/sync", middleware.CreditUsageMiddleware(svcs.plan, logger), fusedMappingSyncGuard, fh.SyncMappings)
		fm.DELETE("/:id", fusedMappingSyncGuard, fh.DeleteMapping)
	}

	return r, nil
}

func anyPermissionRBACMiddleware(rbacLoader *rbac.Loader, permissions ...string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if rbacLoader == nil {
			c.Next()
			return
		}
		roles := c.GetStringSlice(sharedauth.CtxRoles)
		for _, perm := range permissions {
			if rbacLoader.HasPermission(roles, perm) {
				c.Next()
				return
			}
		}
		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
			"error":   "insufficient_permissions",
			"message": "Insufficient permissions for this Fused operation",
		})
	}
}

func mountRulebookRoutes(rg *gin.RouterGroup, hdlrs *appHandlers, rbac domain.RBACLoader, plan domain.PlanService, logger *zap.Logger) {
	ch := hdlrs.rulebookStoreHandler

	rulebooks := rg.Group("/rulebooks")
	writeGuard := middleware.RulebookRBACMiddleware(rbac, "rulebook.update.*")
	deleteGuard := middleware.RulebookRBACMiddleware(rbac, "rulebook.delete.*")
	creditGuard := middleware.CreditUsageMiddleware(plan, logger)

	// Reads are GraphQL (rulebooks, rulebook, rulebookVersions, ...), shared by
	// the CLI, the dashboard and the agent. Writes stay here.
	rulebooks.DELETE("/:name", rulebookIDParam, deleteGuard, ch.DeleteRulebook)
	rulebooks.DELETE("/:name/versions/:version", rulebookIDParam, deleteGuard, ch.DeleteRulebookVersion)
	rulebooks.POST("", creditGuard, middleware.RulebookRBACMiddleware(rbac, "rulebook.create"), ch.CreateRulebook)
	rulebooks.PUT("/:name", rulebookIDParam, creditGuard, writeGuard, ch.UpdateRulebook)

	// Code rulebook writes, shared by the `threadify rule` CLI and the Rulebook
	// page. Reads, backtests and the rules SDK types are GraphQL queries.
	if rh := hdlrs.rulebookHandler; rh != nil {
		rb := rg.Group("/rulebooks")
		rb.POST("/sync", creditGuard, writeGuard, rh.SyncRulebook)
		rb.POST("/:name/versions/:version/status", writeGuard, rh.TransitionStatus)
		rb.PUT("/:name/sharing", writeGuard, rh.UpdateSharing)
		rb.PUT("/:name/deprecation", writeGuard, rh.SetDeprecation)
		rb.DELETE("/:name/deprecation", writeGuard, rh.ClearDeprecation)
	}
}

// rulebookIDParam shares the /rulebooks/:name segment with the by-ID handlers.
func rulebookIDParam(c *gin.Context) {
	c.Params = append(c.Params, gin.Param{Key: "id", Value: c.Param("name")})
	c.Next()
}

func pricingHandler(cfg *config.Config) gin.HandlerFunc {
	return func(c *gin.Context) {
		snapshot, err := registry.Default().Snapshot()
		if err != nil {
			c.JSON(registry.StatusCode(err), gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"billing_source": "registry", "limits": snapshot.Entitlements})
	}
}

func publicKeysHandler(signingKeys *postgres.SigningKeyRepository) gin.HandlerFunc {
	return func(c *gin.Context) {
		if signingKeys == nil {
			c.Header("Cache-Control", "public, max-age=300")
			c.JSON(http.StatusOK, gin.H{"keys": []ledger.PublicKey{}})
			return
		}
		keys, err := signingKeys.ListPublicKeys(c.Request.Context())
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to load signing keys"})
			return
		}
		c.Header("Cache-Control", "public, max-age=300")
		c.JSON(http.StatusOK, gin.H{"keys": keys})
	}
}

func healthHandler(inf *infra) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		status := http.StatusOK
		response := gin.H{
			"status":   "ok",
			"postgres": "ok",
		}
		if err := inf.db.Pool.Ping(ctx); err != nil {
			status = http.StatusServiceUnavailable
			response["postgres"] = "error"
		}
		if inf.natsPool == nil || !inf.natsPool.IsHealthy() || (inf.broker != nil && !inf.broker.IsHealthy()) {
			status = http.StatusServiceUnavailable
			response["nats"] = "error"
		} else {
			response["nats"] = "ok"
		}
		if inf.persistence != nil {
			response["persistence"] = "ok"
			if !inf.persistence.IsHealthy() {
				status = http.StatusServiceUnavailable
				response["persistence"] = "error"
			}
		} else {
			response["persistence"] = "disabled"
		}
		if inf.shuttingDown.Load() {
			status = http.StatusServiceUnavailable
		}
		if status != http.StatusOK {
			response["status"] = "unavailable"
		}
		c.JSON(status, response)
	}
}

func requestLogger(logger *zap.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		path := c.Request.URL.Path
		query := c.Request.URL.RawQuery
		c.Next()
		logger.Info("request",
			zap.String("method", c.Request.Method),
			zap.String("path", path),
			zap.String("query", query),
			zap.String("ip", c.ClientIP()),
			zap.Int("status", c.Writer.Status()),
			zap.Duration("latency", time.Since(start)),
			zap.String("user_agent", c.Request.UserAgent()),
		)
	}
}

func shutdownGuard(shuttingDown *atomic.Bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		if shuttingDown.Load() {
			c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": "server is shutting down"})
			return
		}
		c.Next()
	}
}

func graphqlMiddleware(h *handler.Server, browser *sharedauth.BrowserService) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := graphql.WithRequestCache(sharedauth.ContextFromGin(c))
		if browser != nil {
			ctx = graphql.WithRequestOrigin(ctx, browser.RequestOrigin(c.Request))
		}
		h.ServeHTTP(c.Writer, c.Request.WithContext(ctx))
	}
}

var internalErrorPatterns = []string{
	"SQLSTATE",
	"violates foreign key",
	"connection refused",
	"threadify-go/",
	"plunk.so",
	"api.plunk",
	"useplunk",
}

func sanitizeGraphQLError(ctx context.Context, err error) *gqlerror.Error {
	msg := err.Error()
	for _, pattern := range internalErrorPatterns {
		if strings.Contains(strings.ToLower(msg), strings.ToLower(pattern)) {
			return gqlerror.Errorf("An internal error occurred. Please try again or contact support.")
		}
	}
	// Keep the error's own message, path and extensions (status, code) for clients.
	return gqlgen.DefaultErrorPresenter(ctx, err)
}

// LoadConfigPath loads the selected Engine configuration independently of the
// source working directory. Plan allowances come exclusively from Registry.
func LoadConfigPath(path string) (*config.Config, error) {
	v := viper.New()
	v.SetConfigType("yaml")
	v.AutomaticEnv()
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	if path != "" {
		v.SetConfigFile(path)
	} else {
		for _, dir := range []string{"./config", "../../config", "../../../config"} {
			v.AddConfigPath(dir)
		}
		v.SetConfigName("config")
	}
	if err := v.ReadInConfig(); err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	cfg, err := config.LoadFromViper(v)
	if err != nil {
		return nil, err
	}
	cfg.ConfigPath, err = filepath.Abs(v.ConfigFileUsed())
	if err != nil {
		return nil, fmt.Errorf("resolve config path: %w", err)
	}
	return cfg, nil
}
