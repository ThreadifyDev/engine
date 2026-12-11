package service

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/threadify/engine/internal/broker"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/repository/postgres"
	"github.com/threadify/engine/pkg/rulebook"
)

const slaRulebookJS = `
const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("order_sla", [
  buildRule("First response within 5m", {
    after: "5m",
    severity: "major",
    check({ thread, deadlineAt, violate }) {
      if (!thread.succeeded("order_acknowledged")) {
        violate("Order not acknowledged by " + deadlineAt, {
          evidence: { startedAt: thread.startedAt },
        });
      }
    },
  }),
  buildRule("Ship within 30m of payment", {
    after: { step: "payment_captured", wait: "30m" },
    severity: "critical",
    check({ thread, step, violate }) {
      if (!thread.succeeded("order_shipped")) {
        violate("Order not shipped within 30m of " + (step ? step.name : "payment"));
      }
    },
  }),
]);
`

type stubTimeoutMonitor struct {
	scheduled []domain.TimeoutEvent
	cancelled []string
}

func (m *stubTimeoutMonitor) ScheduleTimeout(_ context.Context, event domain.TimeoutEvent) error {
	m.scheduled = append(m.scheduled, event)
	return nil
}

func (m *stubTimeoutMonitor) CancelTimeout(_ context.Context, timeoutID, _, _ string) error {
	m.cancelled = append(m.cancelled, timeoutID)
	return nil
}

type stubThreadRepoForAfter struct {
	domain.ThreadRepository
	mu      sync.RWMutex
	threads map[string]*domain.Thread
}

func (r *stubThreadRepoForAfter) Get(_ context.Context, id string, _ ...domain.ThreadReadOptions) (*domain.Thread, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if t, ok := r.threads[id]; ok {
		cp := *t
		return &cp, nil
	}
	return nil, nil
}

func (r *stubThreadRepoForAfter) put(t *domain.Thread) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cp := *t
	r.threads[t.ID] = &cp
}

type stubRulebooksForAfter struct {
	rulebooks map[string]*domain.StoredRulebook
	versions  map[string]*domain.StoredRulebookVersion
}

func (m *stubRulebooksForAfter) GetRulebookAndVersionByName(_ context.Context, name, _ string, version int) (*domain.StoredRulebook, *domain.StoredRulebookVersion, error) {
	c := m.rulebooks[name]
	if c == nil {
		return nil, nil, nil
	}
	vNum := version
	if vNum == -1 {
		vNum = c.LatestVersion
	} else if vNum == 0 {
		if c.LiveVersion != nil && *c.LiveVersion > 0 {
			vNum = *c.LiveVersion
		} else {
			vNum = c.LatestVersion
		}
	}
	return c, m.versions[c.ID+":"+string(rune('0'+vNum))], nil
}

type stubStepLogForAfter struct {
	mu    sync.RWMutex
	steps map[string][]rulebook.Step
}

func (m *stubStepLogForAfter) Append(_ context.Context, threadID string, step rulebook.Step) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.steps == nil {
		m.steps = map[string][]rulebook.Step{}
	}
	m.steps[threadID] = append(m.steps[threadID], step)
	return nil
}

func (m *stubStepLogForAfter) List(_ context.Context, threadID string) ([]rulebook.Step, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return append([]rulebook.Step(nil), m.steps[threadID]...), nil
}

type stubPublisherForAfter struct {
	mu        sync.Mutex
	published []domain.ValidationNotification
}

func (p *stubPublisherForAfter) PublishNotification(_ context.Context, n domain.ValidationNotification) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.published = append(p.published, n)
	return nil
}

func (p *stubPublisherForAfter) snapshot() []domain.ValidationNotification {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]domain.ValidationNotification(nil), p.published...)
}

func TestCodeRulebookAfterLiveScheduleFireAndCancel(t *testing.T) {
	ctx := context.Background()
	rulebooks := &stubRulebooksForAfter{
		rulebooks: map[string]*domain.StoredRulebook{
			"order_sla": {ID: "c-sla", Name: "order_sla", CompanyID: "co-1", LatestVersion: 1},
		},
		versions: map[string]*domain.StoredRulebookVersion{
			"c-sla:1": {
				ID:      "v-1",
				Version: 1,
				Content: slaRulebookJS,
				Graph:   []byte(`{"format":"code"}`),
			},
		},
	}
	steps := &stubStepLogForAfter{}
	codeSvc := NewCodeRulebookService(rulebooks, steps, zap.NewNop())

	baseTime := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	ver := 1
	thread := &domain.Thread{
		ID:              "th-sla-1",
		CompanyID:       "co-1",
		OwnerID:         "owner-1",
		RulebookName:    "order_sla",
		RulebookVersion: &ver,
		Status:          domain.ThreadStatusActive,
		StartedAt:       baseTime,
	}

	monitor := &stubTimeoutMonitor{}
	pub := &stubPublisherForAfter{}
	threadRepo := &stubThreadRepoForAfter{threads: map[string]*domain.Thread{thread.ID: thread}}

	notifSvc := &NotificationService{
		codeRulebooks:  codeSvc,
		threadRepo:     threadRepo,
		natsPublisher:  pub,
		timeoutMonitor: monitor,
		logger:         zap.NewNop(),
	}

	// 1. Thread start schedules only the thread-start `after` rule ("5m").
	notifSvc.ScheduleThreadStartAfterRules(ctx, thread)
	require.Len(t, monitor.scheduled, 1)
	startEvent := monitor.scheduled[0]
	require.Equal(t, domain.TimeoutTypeRuleAfter, startEvent.Type)
	require.Equal(t, baseTime.Add(5*time.Minute), startEvent.DeadlineAt)
	require.Equal(t, "First response within 5m", startEvent.Metadata["rule_name"])

	// 2. Firing the thread-start timer before `order_acknowledged` violates and publishes.
	violated, err := notifSvc.EvaluateCodeRulebookAfterTimeout(ctx, startEvent)
	require.NoError(t, err)
	require.True(t, violated)
	require.Len(t, pub.published, 1)
	require.Equal(t, domain.NotificationTypeRuleViolated, pub.published[0].NotificationType)
	require.Equal(t, "First response within 5m", pub.published[0].Details["rule"])
	require.Equal(t, "after", pub.published[0].Details["trigger"])

	// 3. Once `order_acknowledged` succeeds, re-evaluating passes with no new violation.
	ackStep := rulebook.Step{
		Name:   "order_acknowledged",
		Status: StepStatusSuccess,
		At:     baseTime.Add(2 * time.Minute).Format(time.RFC3339Nano),
	}
	require.NoError(t, steps.Append(ctx, thread.ID, ackStep))
	violated, err = notifSvc.EvaluateCodeRulebookAfterTimeout(ctx, startEvent)
	require.NoError(t, err)
	require.False(t, violated)
	require.Len(t, pub.published, 1)

	// 4. Recording `payment_captured` schedules the 30m step-to-step `after` rule.
	_, bundle, err := codeSvc.ResolveBundle(ctx, "order_sla", 1, "co-1", nil)
	require.NoError(t, err)
	payTime := baseTime.Add(10 * time.Minute)
	payStep := rulebook.Step{
		Name:   "payment_captured",
		Status: StepStatusSuccess,
		At:     payTime.Format(time.RFC3339Nano),
	}
	require.NoError(t, steps.Append(ctx, thread.ID, payStep))
	notifSvc.scheduleStepAfterRules(ctx, bundle, thread, "step-pay-1", payStep, payTime)
	require.Len(t, monitor.scheduled, 2)
	stepEvent := monitor.scheduled[1]
	require.Equal(t, "payment_captured", stepEvent.FromStep)
	require.Equal(t, payTime.Add(30*time.Minute), stepEvent.DeadlineAt)

	// 5. Firing the 30m timer without `order_shipped` produces a critical violation.
	violated, err = notifSvc.EvaluateCodeRulebookAfterTimeout(ctx, stepEvent)
	require.NoError(t, err)
	require.True(t, violated)
	require.Len(t, pub.published, 2)
	require.Equal(t, "critical", pub.published[1].Severity)
	require.Equal(t, "payment_captured", pub.published[1].StepName)
	require.Contains(t, pub.published[1].Message, "payment_captured")

	// 6. Closing the thread cancels timers and skips any late callback.
	notifSvc.CancelThreadAfterRules(ctx, thread.ID, "thread completed")
	require.Contains(t, monitor.cancelled, ThreadTimeoutCancellationID(thread.ID))
	thread.Status = domain.ThreadStatusCompleted
	threadRepo.put(thread)
	violated, err = notifSvc.EvaluateCodeRulebookAfterTimeout(ctx, stepEvent)
	require.NoError(t, err)
	require.False(t, violated)
	require.Len(t, pub.snapshot(), 2)
}

func TestCodeRulebookAfterEndToEndWithEmbeddedNATS(t *testing.T) {
	ctx := context.Background()
	rt, err := broker.Start(ctx, broker.Options{
		Mode:           "embedded",
		StoreDir:       t.TempDir(),
		MaxMemoryBytes: 32 << 20,
		MaxStoreBytes:  128 << 20,
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = rt.Close(stopCtx)
	})

	nc, err := nats.Connect(nats.DefaultURL, rt.ClientOptions()...)
	require.NoError(t, err)
	t.Cleanup(nc.Close)

	const fastRulebook = `
const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("fast_sla", [
  buildRule("Ack within 250ms", {
    after: "250ms",
    severity: "major",
    check({ thread, violate }) {
      if (!thread.succeeded("ack")) {
        violate("ack did not arrive within 250ms");
      }
    },
  }),
  buildRule("Ship within 250ms of pay", {
    after: { step: "pay", wait: "250ms" },
    severity: "critical",
    check({ thread, violate }) {
      if (!thread.succeeded("ship")) {
        violate("ship did not happen within 250ms of pay");
      }
    },
  }),
]);
`
	rulebooks := &stubRulebooksForAfter{
		rulebooks: map[string]*domain.StoredRulebook{
			"fast_sla": {ID: "c-fast", Name: "fast_sla", CompanyID: "co-1", LatestVersion: 1},
		},
		versions: map[string]*domain.StoredRulebookVersion{
			"c-fast:1": {ID: "v-1", Version: 1, Content: fastRulebook, Graph: []byte(`{"format":"code"}`)},
		},
	}
	steps := &stubStepLogForAfter{}
	codeSvc := NewCodeRulebookService(rulebooks, steps, zap.NewNop())
	pub := &stubPublisherForAfter{}
	threadRepo := &stubThreadRepoForAfter{threads: map[string]*domain.Thread{}}

	monitor, err := InitializeTimeoutMonitor(nc, pub, zap.NewNop())
	require.NoError(t, err)
	t.Cleanup(func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = monitor.StopContext(stopCtx)
	})

	notifSvc := &NotificationService{
		codeRulebooks:  codeSvc,
		threadRepo:     threadRepo,
		natsPublisher:  pub,
		timeoutMonitor: monitor,
		logger:         zap.NewNop(),
	}
	monitor.SetRuleAfterHandler(notifSvc.EvaluateCodeRulebookAfterTimeout)

	_, bundle, err := codeSvc.ResolveBundle(ctx, "fast_sla", 1, "co-1", nil)
	require.NoError(t, err)

	ver := 1
	now := time.Now().UTC()

	// Thread 1: never acks -> thread-start timer fires over real NATS -> violation.
	thMissingAck := &domain.Thread{
		ID: "e2e-missing-ack", CompanyID: "co-1", OwnerID: "owner-1",
		RulebookName: "fast_sla", RulebookVersion: &ver, Status: domain.ThreadStatusActive, StartedAt: now,
	}
	threadRepo.put(thMissingAck)
	notifSvc.ScheduleThreadStartAfterRules(ctx, thMissingAck)

	// Thread 2: pays, never ships -> step-to-step timer fires over real NATS -> critical violation.
	thMissingShip := &domain.Thread{
		ID: "e2e-missing-ship", CompanyID: "co-1", OwnerID: "owner-1",
		RulebookName: "fast_sla", RulebookVersion: &ver, Status: domain.ThreadStatusActive, StartedAt: now,
	}
	threadRepo.put(thMissingShip)
	payStep := rulebook.Step{Name: "pay", Status: StepStatusSuccess, At: now.Format(time.RFC3339Nano)}
	require.NoError(t, steps.Append(ctx, thMissingShip.ID, payStep))
	notifSvc.scheduleStepAfterRules(ctx, bundle, thMissingShip, "step-pay-2", payStep, now)

	// Thread 3: pays and ships immediately -> timer fires over real NATS -> passes (no violation).
	thOnTime := &domain.Thread{
		ID: "e2e-on-time", CompanyID: "co-1", OwnerID: "owner-1",
		RulebookName: "fast_sla", RulebookVersion: &ver, Status: domain.ThreadStatusActive, StartedAt: now,
	}
	threadRepo.put(thOnTime)
	require.NoError(t, steps.Append(ctx, thOnTime.ID, payStep))
	notifSvc.scheduleStepAfterRules(ctx, bundle, thOnTime, "step-pay-3", payStep, now)
	require.NoError(t, steps.Append(ctx, thOnTime.ID, rulebook.Step{Name: "ship", Status: StepStatusSuccess, At: now.Add(20 * time.Millisecond).Format(time.RFC3339Nano)}))

	// Thread 4: starts, then closes before deadline -> cancelled in NATS KV -> no violation.
	thCancelled := &domain.Thread{
		ID: "e2e-cancelled", CompanyID: "co-1", OwnerID: "owner-1",
		RulebookName: "fast_sla", RulebookVersion: &ver, Status: domain.ThreadStatusActive, StartedAt: now,
	}
	threadRepo.put(thCancelled)
	notifSvc.ScheduleThreadStartAfterRules(ctx, thCancelled)
	notifSvc.CancelThreadAfterRules(ctx, thCancelled.ID, "thread completed")
	thCancelled.Status = domain.ThreadStatusCompleted
	threadRepo.put(thCancelled)

	// Wait for real NATS JetStream timers to fire (250ms delay + delivery margin).
	require.Eventually(t, func() bool {
		return len(pub.snapshot()) >= 2
	}, 5*time.Second, 25*time.Millisecond, "expected both live violations to fire from embedded NATS")

	// Give any stray timers another 300ms to confirm thOnTime and thCancelled stay silent.
	time.Sleep(300 * time.Millisecond)

	got := pub.snapshot()
	require.Len(t, got, 2)

	byThread := map[string]domain.ValidationNotification{}
	for _, n := range got {
		byThread[n.ThreadID] = n
	}
	require.Contains(t, byThread, "e2e-missing-ack")
	require.Equal(t, "Ack within 250ms", byThread["e2e-missing-ack"].Details["rule"])
	require.Contains(t, byThread, "e2e-missing-ship")
	require.Equal(t, "Ship within 250ms of pay", byThread["e2e-missing-ship"].Details["rule"])
	require.Equal(t, "critical", byThread["e2e-missing-ship"].Severity)
	require.NotContains(t, byThread, "e2e-on-time")
	require.NotContains(t, byThread, "e2e-cancelled")
}

func TestReplayAfterRulesDeterministicBacktest(t *testing.T) {
	ctx := context.Background()
	compiled, err := rulebook.Compile(slaRulebookJS, rulebook.DefaultLimits)
	require.NoError(t, err)
	bundle := &rulebook.Bundle{
		Root:    rulebook.VersionedRulebook{Version: 1, Rulebook: compiled},
		Members: []rulebook.VersionedRulebook{{Version: 1, Rulebook: compiled}},
	}

	t0 := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)

	t.Run("catches late step that landed after SLA window", func(t *testing.T) {
		ended := t0.Add(1 * time.Hour)
		item := postgres.BacktestThreadData{
			Thread: &domain.Thread{
				ID:          "th-late",
				Status:      domain.ThreadStatusCompleted,
				StartedAt:   t0,
				CompletedAt: &ended,
			},
			Steps: []rulebook.Step{
				// Acknowledged in 2m (passes 5m rule).
				{Name: "order_acknowledged", Status: "success", At: t0.Add(2 * time.Minute).Format(time.RFC3339Nano)},
				// Paid at 10m -> deadline is 40m.
				{Name: "payment_captured", Status: "success", At: t0.Add(10 * time.Minute).Format(time.RFC3339Nano)},
				// Shipped LATE at 45m -> misses 30m window after payment!
				{Name: "order_shipped", Status: "success", At: t0.Add(45 * time.Minute).Format(time.RFC3339Nano)},
			},
		}
		violations, err := replayAfterRules(ctx, bundle, item, nil, t0.Add(2*time.Hour))
		require.NoError(t, err)
		require.Len(t, violations, 1)
		require.Equal(t, "Ship within 30m of payment", violations[0].Rule)
		require.Equal(t, "payment_captured", violations[0].Step)
	})

	t.Run("passes when both steps land within SLA", func(t *testing.T) {
		ended := t0.Add(50 * time.Minute)
		item := postgres.BacktestThreadData{
			Thread: &domain.Thread{
				ID:          "th-on-time",
				Status:      domain.ThreadStatusCompleted,
				StartedAt:   t0,
				CompletedAt: &ended,
			},
			Steps: []rulebook.Step{
				{Name: "order_acknowledged", Status: "success", At: t0.Add(1 * time.Minute).Format(time.RFC3339Nano)},
				{Name: "payment_captured", Status: "success", At: t0.Add(10 * time.Minute).Format(time.RFC3339Nano)},
				{Name: "order_shipped", Status: "success", At: t0.Add(25 * time.Minute).Format(time.RFC3339Nano)},
			},
		}
		violations, err := replayAfterRules(ctx, bundle, item, nil, t0.Add(2*time.Hour))
		require.NoError(t, err)
		require.Empty(t, violations)
	})

	t.Run("skips timer when thread closed before deadline", func(t *testing.T) {
		ended := t0.Add(2 * time.Minute)
		item := postgres.BacktestThreadData{
			Thread: &domain.Thread{
				ID:          "th-cancelled-early",
				Status:      domain.ThreadStatusCancelled,
				StartedAt:   t0,
				CompletedAt: &ended,
			},
			Steps: []rulebook.Step{},
		}
		violations, err := replayAfterRules(ctx, bundle, item, nil, t0.Add(2*time.Hour))
		require.NoError(t, err)
		require.Empty(t, violations)
	})
}

type stubRelationProvider struct {
	resolver rulebook.RelationResolver
}

func (p stubRelationProvider) ForCompany(string) rulebook.RelationResolver { return p.resolver }
func (p stubRelationProvider) RelationResolver(string, time.Time) rulebook.RelationResolver {
	return p.resolver
}

type memRelationResolver struct {
	parents  map[string]*rulebook.Thread
	children map[string][]rulebook.Thread
}

func (m memRelationResolver) Parent(_ context.Context, threadID string, _ map[string]string) (*rulebook.Thread, error) {
	return m.parents[threadID], nil
}

func (m memRelationResolver) Children(_ context.Context, threadID string, _ map[string]string, rulebookRec string) ([]rulebook.Thread, error) {
	var out []rulebook.Thread
	for _, c := range m.children[threadID] {
		if rulebookRec == "" || c.Rulebook == rulebookRec {
			out = append(out, c)
		}
	}
	return out, nil
}

func TestCodeRulebookServiceParentChildLiveAndBacktest(t *testing.T) {
	ctx := context.Background()
	const childRulebook = `
const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("shipment", [
  buildRule("Parent must be approved before ship", {
    before: "ship",
    check({ thread, deny }) {
      const parent = thread.parent();
      if (!parent || !parent.succeeded("approved")) {
        deny("Parent order is not approved");
      }
    },
  }),
  buildRule("Parent approved on ship", {
    on: "ship",
    severity: "critical",
    check({ thread, violate }) {
      const parent = thread.parent();
      if (!parent || !parent.succeeded("approved")) {
        violate("Shipped without approved parent");
      }
    },
  }),
]);
`
	rulebooks := &stubRulebooksForAfter{
		rulebooks: map[string]*domain.StoredRulebook{
			"shipment": {ID: "c-ship", Name: "shipment", CompanyID: "co-1", LatestVersion: 1},
		},
		versions: map[string]*domain.StoredRulebookVersion{
			"c-ship:1": {ID: "v-1", Version: 1, Content: childRulebook, Graph: []byte(`{"format":"code"}`)},
		},
	}
	steps := &stubStepLogForAfter{}
	codeSvc := NewCodeRulebookService(rulebooks, steps, zap.NewNop())

	unapprovedParent := &rulebook.Thread{ID: "th-parent", Rulebook: "order", Status: "active", Steps: []rulebook.Step{}}
	rel := memRelationResolver{parents: map[string]*rulebook.Thread{"th-child": unapprovedParent}}
	codeSvc.SetRelationProvider(stubRelationProvider{resolver: rel})

	ver := 1
	child := &domain.Thread{
		ID: "th-child", CompanyID: "co-1", OwnerID: "owner-1",
		RulebookName: "shipment", RulebookVersion: &ver, Status: domain.ThreadStatusActive,
		Refs: map[string]string{"linkedThread:parent": "th-parent"},
	}
	_, bundle, err := codeSvc.ResolveBundle(ctx, "shipment", 1, "co-1", nil)
	require.NoError(t, err)

	// Before parent is approved, waitFor (`before`) denies.
	res, err := codeSvc.EvaluateBefore(ctx, bundle, child, "ship", "owner-1", nil)
	require.NoError(t, err)
	require.Equal(t, rulebook.DecisionDeny, res.Decision)

	// Once parent approves, `before` allows.
	unapprovedParent.Steps = append(unapprovedParent.Steps, rulebook.Step{Name: "approved", Status: "success"})
	res, err = codeSvc.EvaluateBefore(ctx, bundle, child, "ship", "owner-1", nil)
	require.NoError(t, err)
	require.Equal(t, rulebook.DecisionAllow, res.Decision)

	// Backtest replay passes relation resolver through to `on` rules.
	unapprovedParent.Steps = nil
	violations, err := replayThreadWithRelations(ctx, bundle, postgres.BacktestThreadData{
		Thread: child,
		Steps:  []rulebook.Step{{Name: "ship", Status: "success", At: time.Now().UTC().Format(time.RFC3339Nano)}},
	}, nil, "co-1", stubRelationProvider{resolver: rel})
	require.NoError(t, err)
	require.Len(t, violations, 1)
	require.Equal(t, "Parent approved on ship", violations[0].Rule)
}
