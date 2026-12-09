package service

import (
	"context"
	"encoding/hex"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	collecttracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"go.uber.org/zap"

	"github.com/threadify/engine/internal/domain"
	"threadify-go/shared/ingestion"
)

type memoryOTelOpsStore struct {
	mu      sync.Mutex
	configs map[[2]string]ingestion.TeamConfig
	tallies map[[2]string]map[ingestion.OperationKey]*ingestion.ObservedOperation
	loadErr error
}

func newMemoryOTelOpsStore() *memoryOTelOpsStore {
	return &memoryOTelOpsStore{
		configs: make(map[[2]string]ingestion.TeamConfig),
		tallies: make(map[[2]string]map[ingestion.OperationKey]*ingestion.ObservedOperation),
	}
}

func (m *memoryOTelOpsStore) SetTeamConfig(companyID, teamID string, cfg ingestion.TeamConfig) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cfg.TeamID = teamID
	m.configs[[2]string{companyID, teamID}] = cfg
}

func (m *memoryOTelOpsStore) LoadConfig(_ context.Context, companyID, teamID string) (ingestion.TeamConfig, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.loadErr != nil {
		return ingestion.TeamConfig{}, m.loadErr
	}
	if cfg, ok := m.configs[[2]string{companyID, teamID}]; ok {
		return cfg, nil
	}
	return ingestion.TeamConfig{TeamID: teamID, Rows: []ingestion.OperationRule{}}, nil
}

func (m *memoryOTelOpsStore) LoadPolicy(ctx context.Context, companyID, teamID string) (*ingestion.CompiledTeamPolicy, error) {
	cfg, err := m.LoadConfig(ctx, companyID, teamID)
	if err != nil {
		return nil, err
	}
	return ingestion.CompileTeamPolicy(cfg)
}

func (m *memoryOTelOpsStore) SaveConfig(_ context.Context, companyID, teamID, revision string, rows []ingestion.OperationRule, adv ingestion.AdvancedPatterns) (ingestion.TeamConfig, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := [2]string{companyID, teamID}
	cur := m.configs[key]
	if cur.Revision != revision {
		return ingestion.TeamConfig{}, ingestion.ErrConflict
	}
	now := time.Now().UTC()
	next := ingestion.TeamConfig{
		TeamID:    teamID,
		Revision:  "rev-" + now.Format("150405.000000000"),
		Rows:      rows,
		Advanced:  adv,
		UpdatedAt: &now,
	}
	m.configs[key] = next
	return next, nil
}

func (m *memoryOTelOpsStore) RecordTallies(_ context.Context, companyID, teamID string, deltas []ingestion.TallyDelta) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := [2]string{companyID, teamID}
	opMap := m.tallies[key]
	if opMap == nil {
		opMap = make(map[ingestion.OperationKey]*ingestion.ObservedOperation)
		m.tallies[key] = opMap
	}
	for _, d := range deltas {
		opKey := ingestion.OperationKey{Service: d.Service, Operation: d.Operation}
		obs := opMap[opKey]
		if obs == nil {
			t := d.LastSeenAt
			obs = &ingestion.ObservedOperation{
				Service:         d.Service,
				Operation:       d.Operation,
				DefaultStepName: d.DefaultStepName,
				AttributeCounts: make(map[string]int64),
				FirstSeenAt:     &t,
				LastSeenAt:      &t,
			}
			opMap[opKey] = obs
		}
		obs.SpanCount += d.SpanCount
		obs.TraceCount += d.TraceCount
		if d.Marked {
			obs.Marked = true
		}
		if d.DefaultStepName != "" {
			obs.DefaultStepName = d.DefaultStepName
		}
		t := d.LastSeenAt
		obs.LastSeenAt = &t
		for ak, av := range d.AttributeCounts {
			obs.AttributeCounts[ak] += av
		}
	}
	return nil
}

func (m *memoryOTelOpsStore) LoadTallies(_ context.Context, companyID, teamID string, _ int) ([]ingestion.ObservedOperation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	opMap := m.tallies[[2]string{companyID, teamID}]
	out := make([]ingestion.ObservedOperation, 0, len(opMap))
	for _, obs := range opMap {
		cp := *obs
		cp.AttributeCounts = make(map[string]int64, len(obs.AttributeCounts))
		for k, v := range obs.AttributeCounts {
			cp.AttributeCounts[k] = v
		}
		out = append(out, cp)
	}
	return out, nil
}

func makeServiceSpan(traceByte, spanByte byte, name string, attrs ...*commonpb.KeyValue) *tracepb.Span {
	tid := make([]byte, 16)
	tid[15] = traceByte
	sid := make([]byte, 8)
	sid[7] = spanByte
	return &tracepb.Span{
		TraceId:           tid,
		SpanId:            sid,
		Name:              name,
		StartTimeUnixNano: uint64(time.Date(2026, 12, 7, 10, 0, int(spanByte), 0, time.UTC).UnixNano()),
		EndTimeUnixNano:   uint64(time.Date(2026, 12, 7, 10, 0, int(spanByte)+1, 0, time.UTC).UnixNano()),
		Attributes:        attrs,
	}
}

func makeServiceRequest(serviceName string, spans ...*tracepb.Span) *collecttracepb.ExportTraceServiceRequest {
	return &collecttracepb.ExportTraceServiceRequest{
		ResourceSpans: []*tracepb.ResourceSpans{{
			Resource: &resourcepb.Resource{
				Attributes: []*commonpb.KeyValue{otelKV("service.name", otelString(serviceName))},
			},
			ScopeSpans: []*tracepb.ScopeSpans{{Spans: spans}},
		}},
	}
}

func TestOTelNewTeamStartsEmptyTalliesUntickedAndDrops(t *testing.T) {
	writer := newFakeOTelThreadWriter()
	svc := NewOTelTraceService(writer, newFakeOTelCorrelationRepository(), zap.NewNop())
	store := newMemoryOTelOpsStore()

	span1 := makeServiceSpan(1, 1, "GET",
		otelKV("http.request.method", otelString("GET")),
		otelKV("http.route", otelString("/orders/{id}")),
		otelKV("order.id", otelString("secret-pii-order-99")),
	)
	span2 := makeServiceSpan(1, 2, "POST /users/12345/profile",
		otelKV("customer.email", otelString("alice@example.com")),
	)

	ctx, policy := WithOTelIngestionRules(withTeamCtx("team-a", false), store)
	resp, err := svc.Ingest(ctx, makeServiceRequest("checkout", span1, span2), "owner-a", "company-1")
	require.NoError(t, err)
	require.Nil(t, resp.GetPartialSuccess())
	require.Equal(t, 2, policy.Dropped)
	require.Empty(t, writer.starts, "unticked spans must never create threads")
	require.Empty(t, writer.records, "unticked spans must never record steps")

	tallies, err := store.LoadTallies(context.Background(), "company-1", "team-a", 24)
	require.NoError(t, err)
	require.Len(t, tallies, 2)

	byOp := map[string]ingestion.ObservedOperation{}
	for _, obs := range tallies {
		require.Equal(t, "checkout", obs.Service)
		byOp[obs.Operation] = obs
	}
	require.Contains(t, byOp, "GET /orders/{id}")
	require.Contains(t, byOp, "POST /users/:id/profile")
	require.Equal(t, int64(1), byOp["GET /orders/{id}"].AttributeCounts["order.id"])
	// Verify attribute VALUES are never stored in the registry (keys only).
	for k := range byOp["GET /orders/{id}"].AttributeCounts {
		require.NotContains(t, k, "secret-pii-order-99")
	}
	for k := range byOp["POST /users/:id/profile"].AttributeCounts {
		require.NotContains(t, k, "alice@example.com")
	}
}

func TestOTelServiceScopedRowsAndStepMapping(t *testing.T) {
	writer := newFakeOTelThreadWriter()
	svc := NewOTelTraceService(writer, newFakeOTelCorrelationRepository(), zap.NewNop())
	store := newMemoryOTelOpsStore()
	store.SetTeamConfig("company-1", "team-a", ingestion.TeamConfig{
		Rows: []ingestion.OperationRule{
			{Service: "checkout", Operation: "POST /orders", Ticked: true, StepName: "order_placed"},
			{Service: "billing", Operation: "POST /orders", Ticked: false},
		},
	})

	req := &collecttracepb.ExportTraceServiceRequest{
		ResourceSpans: []*tracepb.ResourceSpans{
			{
				Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{otelKV("service.name", otelString("checkout"))}},
				ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{
					makeServiceSpan(2, 1, "POST /orders"),
				}}},
			},
			{
				Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{otelKV("service.name", otelString("billing"))}},
				ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{
					makeServiceSpan(3, 2, "POST /orders"),
				}}},
			},
		},
	}

	ctx, policy := WithOTelIngestionRules(withTeamCtx("team-a", false), store)
	_, err := svc.Ingest(ctx, req, "owner-a", "company-1")
	require.NoError(t, err)
	require.Equal(t, 1, policy.Dropped)
	require.Len(t, writer.starts, 1)
	require.Len(t, writer.records, 1)
	require.Equal(t, "order_placed", writer.records[0].StepName)
	require.Equal(t, "checkout", writer.records[0].ServiceName)
}

func TestOTelMarkedSpansTickedByDefaultAndCanBeUnticked(t *testing.T) {
	writer := newFakeOTelThreadWriter()
	svc := NewOTelTraceService(writer, newFakeOTelCorrelationRepository(), zap.NewNop())
	store := newMemoryOTelOpsStore()

	// Empty config: marked span is captured by default.
	markedSpan := makeServiceSpan(4, 1, "lib.charge",
		otelKV("threadify.step_name", otelString("charge_card")),
	)
	ctx, policy := WithOTelIngestionRules(withTeamCtx("team-a", false), store)
	_, err := svc.Ingest(ctx, makeServiceRequest("payments", markedSpan), "owner-a", "company-1")
	require.NoError(t, err)
	require.Zero(t, policy.Dropped)
	require.Len(t, writer.records, 1)
	require.Equal(t, "charge_card", writer.records[0].StepName)

	// Explicitly unticking the marked span row drops future occurrences.
	store.SetTeamConfig("company-1", "team-a", ingestion.TeamConfig{
		Rows: []ingestion.OperationRule{
			{Service: "payments", Operation: "lib.charge", Ticked: false},
		},
	})
	markedSpan2 := makeServiceSpan(5, 2, "lib.charge",
		otelKV("threadify.step_name", otelString("charge_card")),
	)
	ctx2, policy2 := WithOTelIngestionRules(withTeamCtx("team-a", false), store)
	_, err = svc.Ingest(ctx2, makeServiceRequest("payments", markedSpan2), "owner-a", "company-1")
	require.NoError(t, err)
	require.Equal(t, 1, policy2.Dropped)
	require.Len(t, writer.records, 1, "explicitly unticked marked span must be dropped")
}

func TestOTelRowKeyAttributeAndTraceBindingAcrossTracesAndServices(t *testing.T) {
	writer := newFakeOTelThreadWriter()
	svc := NewOTelTraceService(writer, newFakeOTelCorrelationRepository(), zap.NewNop())
	store := newMemoryOTelOpsStore()
	store.SetTeamConfig("company-1", "team-a", ingestion.TeamConfig{
		Rows: []ingestion.OperationRule{
			{Service: "checkout", Operation: "POST /orders", Ticked: true, StepName: "order_created", ThreadKeyAttribute: "order.id"},
			{Service: "checkout", Operation: "validate_cart", Ticked: true},
			{Service: "shipping", Operation: "dispatch_parcel", Ticked: true, ThreadKeyAttribute: "order.id"},
		},
	})

	// Trace 1 has one span with order.id=ord-42 and another span WITHOUT order.id.
	// Once any span in the trace resolves to order:ord-42, the whole trace binds to that thread!
	s1 := makeServiceSpan(10, 1, "POST /orders", otelKV("order.id", otelString("ord-42")))
	s2 := makeServiceSpan(10, 2, "validate_cart")
	s2.ParentSpanId = s1.SpanId

	ctx, _ := WithOTelIngestionRules(withTeamCtx("team-a", false), store)
	_, err := svc.Ingest(ctx, makeServiceRequest("checkout", s1, s2), "owner-a", "company-1")
	require.NoError(t, err)
	require.Len(t, writer.starts, 1)
	require.Len(t, writer.records, 2)
	orderThreadID := writer.records[0].ThreadID
	require.Equal(t, orderThreadID, writer.records[1].ThreadID, "unkeyed sibling span in same trace must follow bound keyed thread")

	// Later batch in Trace 1 with an unkeyed span also follows the bound thread!
	s3 := makeServiceSpan(10, 3, "validate_cart")
	s3.ParentSpanId = s1.SpanId
	ctxLate, _ := WithOTelIngestionRules(withTeamCtx("team-a", false), store)
	_, err = svc.Ingest(ctxLate, makeServiceRequest("checkout", s3), "owner-a", "company-1")
	require.NoError(t, err)
	require.Len(t, writer.records, 3)
	require.Equal(t, orderThreadID, writer.records[2].ThreadID, "later unkeyed span in bound trace must follow bound thread")

	// Trace 2 from a DIFFERENT service with order.id=ord-42 lands on the EXACT SAME thread!
	s4 := makeServiceSpan(11, 4, "dispatch_parcel", otelKV("order.id", otelString("ord-42")))
	ctxShip, _ := WithOTelIngestionRules(withTeamCtx("team-a", false), store)
	_, err = svc.Ingest(ctxShip, makeServiceRequest("shipping", s4), "owner-a", "company-1")
	require.NoError(t, err)
	require.Len(t, writer.starts, 1, "cross-service trace with same key must reuse thread")
	require.Len(t, writer.records, 4)
	require.Equal(t, orderThreadID, writer.records[3].ThreadID)
}

func TestOTelAmbiguousMultiKeyTraceRoutesIndependentlyWithoutGuessing(t *testing.T) {
	writer := newFakeOTelThreadWriter()
	svc := NewOTelTraceService(writer, newFakeOTelCorrelationRepository(), zap.NewNop())
	store := newMemoryOTelOpsStore()
	store.SetTeamConfig("company-1", "team-a", ingestion.TeamConfig{
		Rows: []ingestion.OperationRule{
			{Service: "batch", Operation: "run_batch", Ticked: true},
			{Service: "batch", Operation: "process_order", Ticked: true, ThreadKeyAttribute: "order.id"},
		},
	})

	// Single trace carrying two different order.id values plus an unkeyed parent span.
	parent := makeServiceSpan(20, 1, "run_batch")
	child1 := makeServiceSpan(20, 2, "process_order", otelKV("order.id", otelString("101")))
	child1.ParentSpanId = parent.SpanId
	child2 := makeServiceSpan(20, 3, "process_order", otelKV("order.id", otelString("202")))
	child2.ParentSpanId = parent.SpanId

	ctx, _ := WithOTelIngestionRules(withTeamCtx("team-a", false), store)
	resp, err := svc.Ingest(ctx, makeServiceRequest("batch", parent, child1, child2), "owner-a", "company-1")
	require.NoError(t, err)
	require.Nil(t, resp.GetPartialSuccess())
	require.Len(t, writer.records, 3)

	threadByStep := map[string]string{}
	for _, rec := range writer.records {
		if rec.StepName == "run_batch" {
			threadByStep["run_batch"] = rec.ThreadID
		} else {
			threadByStep["order:"+rec.Context["order.id"]] = rec.ThreadID
		}
	}
	expectedOrder101 := correlatedThreadID("company-1", "team-a", false, threadKeyCorrelationID("order:101"))
	expectedOrder202 := correlatedThreadID("company-1", "team-a", false, threadKeyCorrelationID("order:202"))
	expectedTrace := correlatedThreadID("company-1", "team-a", false, hex.EncodeToString(parent.TraceId))

	require.Equal(t, expectedOrder101, threadByStep["order:101"])
	require.Equal(t, expectedOrder202, threadByStep["order:202"])
	require.Equal(t, expectedTrace, threadByStep["run_batch"], "unkeyed span in ambiguous multi-key trace must stay on the trace thread")
}

func TestOTelThreadKeyPrecedenceOverRowAttribute(t *testing.T) {
	writer := newFakeOTelThreadWriter()
	svc := NewOTelTraceService(writer, newFakeOTelCorrelationRepository(), zap.NewNop())
	store := newMemoryOTelOpsStore()
	store.SetTeamConfig("company-1", "team-a", ingestion.TeamConfig{
		Rows: []ingestion.OperationRule{
			{Service: "checkout", Operation: "POST /orders", Ticked: true, ThreadKeyAttribute: "order.id"},
		},
	})

	span := makeServiceSpan(30, 1, "POST /orders",
		otelKV("threadify.thread_key", otelString("custom:override")),
		otelKV("order.id", otelString("999")),
	)
	ctx, _ := WithOTelIngestionRules(withTeamCtx("team-a", false), store)
	_, err := svc.Ingest(ctx, makeServiceRequest("checkout", span), "owner-a", "company-1")
	require.NoError(t, err)
	require.Len(t, writer.records, 1)
	expected := correlatedThreadID("company-1", "team-a", false, threadKeyCorrelationID("custom:override"))
	require.Equal(t, expected, writer.records[0].ThreadID, "threadify.thread_key must take precedence over row key attribute")
}

func TestOTelAdvancedPatternsPerTeamIsolation(t *testing.T) {
	writer := newFakeOTelThreadWriter()
	svc := NewOTelTraceService(writer, newFakeOTelCorrelationRepository(), zap.NewNop())
	store := newMemoryOTelOpsStore()
	store.SetTeamConfig("company-1", "team-a", ingestion.TeamConfig{
		Advanced: ingestion.AdvancedPatterns{
			Include: []string{`regex:^POST /api/`},
			Exclude: []string{`regex:health`},
		},
	})
	// team-b has no config -> drops everything unmarked!

	ctxA, polA := WithOTelIngestionRules(withTeamCtx("team-a", false), store)
	_, err := svc.Ingest(ctxA, makeServiceRequest("gw",
		makeServiceSpan(40, 1, "POST /api/orders"),
		makeServiceSpan(40, 2, "POST /api/health"),
	), "owner-a", "company-1")
	require.NoError(t, err)
	require.Equal(t, 1, polA.Dropped)
	require.Len(t, writer.records, 1)
	require.Equal(t, "POST /api/orders", writer.records[0].StepName)

	ctxB, polB := WithOTelIngestionRules(withTeamCtx("team-b", false), store)
	_, err = svc.Ingest(ctxB, makeServiceRequest("gw",
		makeServiceSpan(41, 1, "POST /api/orders"),
	), "owner-b", "company-1")
	require.NoError(t, err)
	require.Equal(t, 1, polB.Dropped)
	require.Len(t, writer.records, 1, "team-a patterns must not apply to team-b")
}

func TestOTelCrossTeamThreadIDRequiresThreadTokenEndToEnd(t *testing.T) {
	// Simulates real cross-team enforcement on the OTel path:
	// Team A owns thread-a. Team B sends threadify.thread_id=thread-a WITHOUT thread_token -> rejected (invite_required).
	// Then Team B sends threadify.thread_id=thread-a WITH a valid threadify.thread_token -> joins and records!
	writer := newFakeOTelThreadWriter()
	teamThreads := map[string]map[string]bool{
		"thread-a": {"team-a": true},
	}
	writer.threads["thread-a"] = struct{}{}
	writer.joinFn = func(ctx context.Context, token, _, _ string) (string, error) {
		if token != "valid-token-for-thread-a" {
			return "", &permanentOTelError{err: ErrInvalidThreadToken}
		}
		// Redemption adds caller's team to thread_teams (same rule as join).
		teamID, _, _ := (&OTelTraceService{}).callerTeam(ctx, "owner-b")
		teamThreads["thread-a"][teamID] = true
		return "thread-a", nil
	}
	writer.lookupFn = func(ctx context.Context, id, owner, company string) (*domain.Thread, error) {
		teamID, _, _ := (&OTelTraceService{}).callerTeam(ctx, owner)
		if !teamThreads[id][teamID] {
			return nil, &permanentOTelError{err: ErrInviteRequired}
		}
		return &domain.Thread{ID: id, CompanyID: company, Status: domain.ThreadStatusActive}, nil
	}

	svc := NewOTelTraceService(writer, newFakeOTelCorrelationRepository(), zap.NewNop())
	store := newMemoryOTelOpsStore()

	// 1. Cross-team thread_id WITHOUT thread_token -> rejected with invite_required.
	spanNoToken := makeServiceSpan(50, 1, "cross_team_step",
		otelKV("threadify.thread_id", otelString("thread-a")),
	)
	ctxNoTok, _ := WithOTelIngestionRules(withTeamCtx("team-b", false), store)
	resp, err := svc.Ingest(ctxNoTok, makeServiceRequest("svc-b", spanNoToken), "owner-b", "company-1")
	require.NoError(t, err)
	require.EqualValues(t, 1, resp.GetPartialSuccess().GetRejectedSpans())
	require.Contains(t, resp.GetPartialSuccess().GetErrorMessage(), "invite_required")
	require.Empty(t, writer.records)

	// 2. Cross-team thread_id WITH valid thread_token -> joins and records the step on thread-a.
	spanWithToken := makeServiceSpan(51, 2, "cross_team_step",
		otelKV("threadify.thread_id", otelString("thread-a")),
		otelKV("threadify.thread_token", otelString("valid-token-for-thread-a")),
	)
	ctxWithTok, _ := WithOTelIngestionRules(withTeamCtx("team-b", false), store)
	resp, err = svc.Ingest(ctxWithTok, makeServiceRequest("svc-b", spanWithToken), "owner-b", "company-1")
	require.NoError(t, err)
	require.Nil(t, resp.GetPartialSuccess())
	require.Len(t, writer.records, 1)
	require.Equal(t, "thread-a", writer.records[0].ThreadID)
}

func TestOTelTickedRowRecordsNormalisedOperationAsDefaultStep(t *testing.T) {
	writer := newFakeOTelThreadWriter()
	svc := NewOTelTraceService(writer, newFakeOTelCorrelationRepository(), zap.NewNop())
	store := newMemoryOTelOpsStore()
	store.SetTeamConfig("company-1", "team-a", ingestion.TeamConfig{
		Rows: []ingestion.OperationRule{
			{Service: "checkout", Operation: "GET /orders/:id", Ticked: true},
			{Service: "checkout", Operation: "POST /refunds/:id", Ticked: true, StepName: "issue_refund"},
			{Service: "checkout", Operation: "capture", Ticked: true},
		},
	})

	ctx, _ := WithOTelIngestionRules(withTeamCtx("team-a", false), store)
	_, err := svc.Ingest(ctx, makeServiceRequest("checkout",
		makeServiceSpan(60, 1, "GET /orders/123"),
		makeServiceSpan(61, 2, "GET /orders/456"),
		// A row rename wins over the step name set in code.
		makeServiceSpan(62, 3, "POST /refunds/789", otelKV("threadify.step_name", otelString("refund_from_code"))),
		// Without a rename, the step name set in code is kept.
		makeServiceSpan(63, 4, "capture", otelKV("threadify.step_name", otelString("charge_captured"))),
	), "owner-a", "company-1")
	require.NoError(t, err)

	steps := map[string]bool{}
	for _, record := range writer.records {
		steps[record.StepName] = true
	}
	require.Equal(t, map[string]bool{"GET /orders/:id": true, "issue_refund": true, "charge_captured": true}, steps,
		"unrenamed rows record the normalised operation, never the raw span name with its ID")

	tallies, err := store.LoadTallies(context.Background(), "company-1", "team-a", 24)
	require.NoError(t, err)
	for _, obs := range tallies {
		if obs.Operation == "GET /orders/:id" {
			require.Equal(t, "GET /orders/:id", obs.DefaultStepName)
		}
	}
}

func TestOTelResourceLevelThreadifyAttributesDoNotMarkSpans(t *testing.T) {
	writer := newFakeOTelThreadWriter()
	svc := NewOTelTraceService(writer, newFakeOTelCorrelationRepository(), zap.NewNop())
	store := newMemoryOTelOpsStore()

	req := &collecttracepb.ExportTraceServiceRequest{
		ResourceSpans: []*tracepb.ResourceSpans{{
			Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{
				otelKV("service.name", otelString("checkout")),
				otelKV("threadify.contract", otelString("refunds")),
				otelKV("threadify.role", otelString("seller")),
			}},
			ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{
				makeServiceSpan(70, 1, "GET /health"),
				makeServiceSpan(71, 2, "POST /orders"),
			}}},
		}},
	}
	ctx, policy := WithOTelIngestionRules(withTeamCtx("team-a", false), store)
	_, err := svc.Ingest(ctx, req, "owner-a", "company-1")
	require.NoError(t, err)
	require.Equal(t, 2, policy.Dropped, "resource-level threadify.* must not auto-capture every span")
	require.Empty(t, writer.records)

	tallies, err := store.LoadTallies(context.Background(), "company-1", "team-a", 24)
	require.NoError(t, err)
	for _, obs := range tallies {
		require.False(t, obs.Marked, "resource-level attributes must not mark %s", obs.Operation)
	}

	// The same directive on the span itself is set on purpose and does mark it.
	writer2 := newFakeOTelThreadWriter()
	svc2 := NewOTelTraceService(writer2, newFakeOTelCorrelationRepository(), zap.NewNop())
	ctx2, policy2 := WithOTelIngestionRules(withTeamCtx("team-a", false), newMemoryOTelOpsStore())
	_, err = svc2.Ingest(ctx2, makeServiceRequest("checkout",
		makeServiceSpan(72, 3, "refund.requested", otelKV("threadify.contract", otelString("refunds"))),
	), "owner-a", "company-1")
	require.NoError(t, err)
	require.Equal(t, 0, policy2.Dropped, "a span-level threadify.contract marks the span")
}
