package service

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	collecttracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"go.uber.org/zap"
	sharedauth "threadify-go/shared/auth"
	shderrors "threadify-go/shared/errors"
	"threadify-go/shared/ingestion"

	"github.com/threadify/engine/internal/domain"
)

type fakeOTelThreadWriter struct {
	mu                     sync.Mutex
	starts                 []*domain.StartThreadCmd
	records                []*domain.RecordEventCmd
	threads                map[string]struct{}
	completions            []time.Time
	completionRecordCounts []int
	completionErr          error
	lookupErr              error
	lookupFn               func(ctx context.Context, id, owner, company string) (*domain.Thread, error)
	joinTokens             map[string]string
	joinCalls              []string
	joinErr                error
	joinFn                 func(ctx context.Context, token, owner, company string) (string, error)
	statuses               map[string]domain.ThreadStatus
	startResponse          *domain.StartThreadResponse
	recordResponse         *domain.RecordEventResponse
}

func newFakeOTelThreadWriter() *fakeOTelThreadWriter {
	return &fakeOTelThreadWriter{
		threads:    make(map[string]struct{}),
		statuses:   make(map[string]domain.ThreadStatus),
		joinTokens: make(map[string]string),
	}
}

func (f *fakeOTelThreadWriter) JoinThreadForIngestion(ctx context.Context, token, owner, company string) (string, error) {
	f.mu.Lock()
	f.joinCalls = append(f.joinCalls, token)
	fn := f.joinFn
	joinErr := f.joinErr
	threadID := f.joinTokens[token]
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, token, owner, company)
	}
	if joinErr != nil {
		return "", joinErr
	}
	if threadID == "" {
		return "", &permanentOTelError{err: ErrInvalidThreadToken}
	}
	return threadID, nil
}

func (f *fakeOTelThreadWriter) CompleteTraceForIngestion(_ context.Context, _, _, _, _ string, endedAt time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.completionErr != nil {
		return f.completionErr
	}
	f.completions = append(f.completions, endedAt)
	f.completionRecordCounts = append(f.completionRecordCounts, len(f.records))
	return nil
}

func (f *fakeOTelThreadWriter) StartThreadForIngestion(_ context.Context, req *domain.StartThreadCmd, _, _ string) *domain.StartThreadResponse {
	f.mu.Lock()
	defer f.mu.Unlock()
	copyReq := *req
	f.starts = append(f.starts, &copyReq)
	if f.startResponse != nil {
		return f.startResponse
	}
	f.threads[req.ThreadID] = struct{}{}
	return &domain.StartThreadResponse{Status: StepStatusSuccess, ThreadID: req.ThreadID}
}

func (f *fakeOTelThreadWriter) RecordEventForIngestion(_ context.Context, req *domain.RecordEventCmd, _, _ string) *domain.RecordEventResponse {
	f.mu.Lock()
	defer f.mu.Unlock()
	copyReq := *req
	f.records = append(f.records, &copyReq)
	if f.recordResponse != nil {
		return f.recordResponse
	}
	return &domain.RecordEventResponse{Status: StepStatusSuccess, ThreadID: req.ThreadID, StepID: "step-id"}
}

func (f *fakeOTelThreadWriter) ValidateThreadForIngestion(_ context.Context, threadID, _, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, exists := f.threads[threadID]; !exists {
		return errors.New("thread not found")
	}
	return nil
}

// LookupThreadForIngestion models the persisted contract used by correlation recovery.
func (f *fakeOTelThreadWriter) LookupThreadForIngestion(ctx context.Context, id, owner, company string) (*domain.Thread, error) {
	f.mu.Lock()
	fn := f.lookupFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, id, owner, company)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.lookupErr != nil {
		return nil, f.lookupErr
	}
	if _, ok := f.threads[id]; !ok {
		return nil, shderrors.ErrThreadNotFound
	}
	t := &domain.Thread{ID: id, CompanyID: company, Status: domain.ThreadStatusActive}
	if status, ok := f.statuses[id]; ok {
		t.Status = status
	}
	for _, start := range f.starts {
		if start.ThreadID == id {
			t.Label, t.Refs, t.Tags = start.Label, start.Refs, start.Tags
			name, version := parseContractIdentifier(start.ContractName)
			t.ContractName = name
			if version > 0 {
				t.ContractVersion = &version
			}
			break
		}
	}
	return t, nil
}

type fakeOTelCorrelationRepository struct {
	mu                 sync.Mutex
	threads            map[string]string
	createLocks        map[string]string
	completed          map[string]bool
	spans              map[string]string
	err                error
	batchGetCalls      int
	batchClaimCalls    int
	batchCompleteCalls int
	batchReleaseCalls  int
}

func newFakeOTelCorrelationRepository() *fakeOTelCorrelationRepository {
	return &fakeOTelCorrelationRepository{
		threads:     make(map[string]string),
		completed:   make(map[string]bool),
		createLocks: make(map[string]string),
		spans:       make(map[string]string),
	}
}

func (f *fakeOTelCorrelationRepository) traceKey(companyID, traceID string) string {
	return companyID + ":" + traceID
}

func (f *fakeOTelCorrelationRepository) spanKey(companyID, traceID, spanID string) string {
	return companyID + ":" + traceID + ":" + spanID
}

func (f *fakeOTelCorrelationRepository) GetThreadID(_ context.Context, companyID, traceID string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return "", f.err
	}
	return f.threads[f.traceKey(companyID, traceID)], nil
}

func (f *fakeOTelCorrelationRepository) GetTraceCorrelation(_ context.Context, companyID, traceID string) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return "", false, f.err
	}
	k := f.traceKey(companyID, traceID)
	return f.threads[k], f.completed[k], nil
}

func (f *fakeOTelCorrelationRepository) GetTraceCorrelationsBatch(_ context.Context, companyIDs, traceIDs []string) (map[[2]string]domain.OTelCorrelationState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.batchGetCalls++
	if f.err != nil {
		return nil, f.err
	}
	res := make(map[[2]string]domain.OTelCorrelationState, len(companyIDs))
	for i := range companyIDs {
		k := f.traceKey(companyIDs[i], traceIDs[i])
		res[[2]string{companyIDs[i], traceIDs[i]}] = domain.OTelCorrelationState{
			ThreadID:  f.threads[k],
			Completed: f.completed[k],
		}
	}
	return res, nil
}

func (f *fakeOTelCorrelationRepository) BindOrGetThreadID(_ context.Context, companyID, traceID, threadID string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return "", f.err
	}
	key := f.traceKey(companyID, traceID)
	if existing, exists := f.threads[key]; exists && existing != "" {
		return existing, nil
	}
	f.threads[key] = threadID
	return threadID, nil
}

func (f *fakeOTelCorrelationRepository) MarkTraceCompleted(_ context.Context, companyID, traceID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.completed[f.traceKey(companyID, traceID)] = true
	return nil
}

func (f *fakeOTelCorrelationRepository) AcquireCreationLock(_ context.Context, companyID, traceID, token string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return false, f.err
	}
	key := f.traceKey(companyID, traceID)
	if _, exists := f.createLocks[key]; exists {
		return false, nil
	}
	f.createLocks[key] = token
	return true, nil
}

func (f *fakeOTelCorrelationRepository) ReleaseCreationLock(_ context.Context, companyID, traceID, token string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := f.traceKey(companyID, traceID)
	if f.createLocks[key] == token {
		delete(f.createLocks, key)
	}
	return nil
}

func (f *fakeOTelCorrelationRepository) ClaimSpanWithTraceCheck(_ context.Context, companyID, traceID, spanID, token string) (bool, bool, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return false, false, false, f.err
	}
	tk := f.traceKey(companyID, traceID)
	sk := f.spanKey(companyID, traceID, spanID)
	switch f.spans[sk] {
	case "done":
		return true, false, f.completed[tk], nil
	case "":
		f.spans[sk] = token
		return false, true, f.completed[tk], nil
	default:
		return false, false, f.completed[tk], nil
	}
}

func (f *fakeOTelCorrelationRepository) ClaimSpansBatch(_ context.Context, claims []domain.OTelSpanClaimInput) ([]domain.OTelSpanClaimOutcome, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.batchClaimCalls++
	if f.err != nil {
		return nil, f.err
	}
	outcomes := make([]domain.OTelSpanClaimOutcome, len(claims))
	for i, c := range claims {
		tk := f.traceKey(c.CompanyID, c.TraceID)
		sk := f.spanKey(c.CompanyID, c.TraceID, c.SpanID)
		switch f.spans[sk] {
		case "":
			f.spans[sk] = c.Token
			outcomes[i] = domain.OTelSpanClaimOutcome{Claimed: true, TraceCompleted: f.completed[tk]}
		case "done":
			outcomes[i] = domain.OTelSpanClaimOutcome{AlreadyDone: true, TraceCompleted: f.completed[tk]}
		default:
			outcomes[i] = domain.OTelSpanClaimOutcome{TraceCompleted: f.completed[tk]}
		}
	}
	return outcomes, nil
}

func (f *fakeOTelCorrelationRepository) CompleteSpansBatch(_ context.Context, claims []domain.OTelSpanClaimInput) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.batchCompleteCalls++
	if f.err != nil {
		return f.err
	}
	for _, c := range claims {
		sk := f.spanKey(c.CompanyID, c.TraceID, c.SpanID)
		if f.spans[sk] != c.Token {
			return errors.New("claim lost")
		}
		f.spans[sk] = "done"
	}
	return nil
}

func (f *fakeOTelCorrelationRepository) ReleaseSpansBatch(_ context.Context, claims []domain.OTelSpanClaimInput) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.batchReleaseCalls++
	for _, c := range claims {
		sk := f.spanKey(c.CompanyID, c.TraceID, c.SpanID)
		if f.spans[sk] == c.Token {
			delete(f.spans, sk)
		}
	}
	return nil
}

func TestOTelTraceServiceMapsThreadifyAttributes(t *testing.T) {
	writer := newFakeOTelThreadWriter()
	correlations := newFakeOTelCorrelationRepository()
	svc := NewOTelTraceService(writer, correlations, zap.NewNop())

	span := validOTelSpan()
	span.Status = &tracepb.Status{Code: tracepb.Status_STATUS_CODE_ERROR, Message: "payment failed"}
	span.Attributes = []*commonpb.KeyValue{
		otelKV("threadify.step_name", otelString("charge_card")),
		otelKV("threadify.invocation_id", otelString("test-invocation")),
		otelKV("threadify.ref.order_id", otelString("ORD-123")),
		otelKV("threadify.context.region", otelString("eu-west-2")),
		otelKV("attempt", otelInt(2)),
	}
	span.Events = []*tracepb.Span_Event{{
		Name:         "provider_response",
		TimeUnixNano: uint64(time.Date(2026, 8, 27, 12, 0, 1, 123, time.UTC).UnixNano()),
		Attributes:   []*commonpb.KeyValue{otelKV("code", otelString("declined"))},
	}}
	req := otelRequest(span, []*commonpb.KeyValue{
		otelKV("service.name", otelString("checkout-service")),
		otelKV("threadify.tags", otelStringArray("production", " checkout ", "production", "")),
		otelKV("threadify.label", otelString("Checkout trace")),
	})

	resp, err := svc.Ingest(context.Background(), req, "owner-1", "company-1")
	require.NoError(t, err)
	require.Nil(t, resp.GetPartialSuccess())
	require.Len(t, writer.starts, 1)
	require.Equal(t, "Checkout trace", writer.starts[0].Label)
	require.Equal(t, "checkout-service", writer.starts[0].ServiceName)
	require.Equal(t, otelTimestamp(span.GetStartTimeUnixNano()), writer.starts[0].StartedAt)
	require.Equal(t, []string{"production", "checkout"}, writer.starts[0].Tags)
	require.Equal(t, "0102030405060708090a0b0c0d0e0f10", writer.starts[0].Refs["otel_trace_id"])

	require.Len(t, writer.records, 1)
	record := writer.records[0]
	require.Equal(t, "charge_card", record.StepName)
	require.Equal(t, "test-invocation", record.InvocationID)
	require.NotContains(t, record.Context, "threadify.invocation_id")
	require.Equal(t, StepStatusFailed, record.Status)
	require.Equal(t, "checkout-service", record.ServiceName)
	require.Equal(t, "ORD-123", record.Refs["order_id"])
	require.Equal(t, "eu-west-2", record.Context["region"])
	require.Equal(t, "2", record.Context["attempt"])
	require.Equal(t, "0203040506070809", record.Context["otel.span_id"])
	require.Equal(t, "payment failed", record.ThreadifyMetadata["message"])
	require.Equal(t, otelTimestamp(span.GetStartTimeUnixNano()), record.StartedAt)
	require.Equal(t, otelTimestamp(span.GetEndTimeUnixNano()), record.FinishedAt)
	require.Len(t, record.SubSteps, 1)
	require.Equal(t, "provider_response", record.SubSteps[0].Name)
	require.Equal(t, "declined", record.SubSteps[0].Payload["code"])
}

func TestOTelTraceServiceUsesEarliestSpanTimeForThreadStart(t *testing.T) {
	writer := newFakeOTelThreadWriter()
	svc := NewOTelTraceService(writer, newFakeOTelCorrelationRepository(), zap.NewNop())

	root := validOTelSpan()
	root.StartTimeUnixNano = uint64(time.Date(2026, 8, 27, 12, 0, 2, 0, time.UTC).UnixNano())
	root.EndTimeUnixNano = uint64(time.Date(2026, 8, 27, 12, 0, 3, 0, time.UTC).UnixNano())
	child := validOTelSpan()
	child.SpanId = []byte{3, 4, 5, 6, 7, 8, 9, 10}
	child.ParentSpanId = root.SpanId
	child.StartTimeUnixNano = uint64(time.Date(2026, 8, 27, 12, 0, 0, 0, time.UTC).UnixNano())
	child.EndTimeUnixNano = uint64(time.Date(2026, 8, 27, 12, 0, 1, 0, time.UTC).UnixNano())
	req := otelRequest(root, nil)
	req.ResourceSpans[0].ScopeSpans[0].Spans = append(req.ResourceSpans[0].ScopeSpans[0].Spans, child)

	resp, err := svc.Ingest(context.Background(), req, "owner-1", "company-1")
	require.NoError(t, err)
	require.Nil(t, resp.GetPartialSuccess())
	require.Len(t, writer.starts, 1)
	require.Equal(t, otelTimestamp(child.GetStartTimeUnixNano()), writer.starts[0].StartedAt)
}

func TestRecordEventTimestampUsesProducerFinishedAt(t *testing.T) {
	want := time.Date(2026, 8, 27, 12, 0, 1, 123456789, time.UTC)
	req := &domain.RecordEventCmd{FinishedAt: want.Format(time.RFC3339Nano)}

	require.Equal(t, want, recordEventTimestamp(req))
	require.Equal(t, want, buildStepStateSnapshot(
		"step-1", "thread-1", "pay", "attempt-1", StepStatusSuccess, "owner-1",
		req, 0, "", "",
	).LastUpdatedAt)
}

func TestOTelTraceServiceReplayIsAcceptedWithoutDuplicateWrites(t *testing.T) {
	writer := newFakeOTelThreadWriter()
	correlations := newFakeOTelCorrelationRepository()
	svc := NewOTelTraceService(writer, correlations, zap.NewNop())
	req := otelRequest(validOTelSpan(), nil)

	for range 2 {
		resp, err := svc.Ingest(context.Background(), req, "owner-1", "company-1")
		require.NoError(t, err)
		require.Nil(t, resp.GetPartialSuccess())
	}
	require.Len(t, writer.starts, 1)
	require.Len(t, writer.records, 1)
}

func TestOTelTraceServiceConcurrentReplayWritesOnce(t *testing.T) {
	writer := newFakeOTelThreadWriter()
	correlations := newFakeOTelCorrelationRepository()
	svc := NewOTelTraceService(writer, correlations, zap.NewNop())
	req := otelRequest(validOTelSpan(), nil)

	const requests = 8
	var wg sync.WaitGroup
	errs := make(chan error, requests)
	for range requests {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := svc.Ingest(context.Background(), req, "owner-1", "company-1")
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}

	require.Len(t, writer.starts, 1)
	require.Len(t, writer.records, 1)
}

func TestOTelTraceServiceTreatsTagOrderAsEquivalent(t *testing.T) {
	writer := newFakeOTelThreadWriter()
	svc := NewOTelTraceService(writer, newFakeOTelCorrelationRepository(), zap.NewNop())
	first := validOTelSpan()
	second := validOTelSpan()
	second.SpanId = []byte{3, 4, 5, 6, 7, 8, 9, 10}
	second.Attributes = []*commonpb.KeyValue{otelKV("threadify.tags", otelStringArray("beta", "alpha"))}
	req := otelRequest(first, []*commonpb.KeyValue{otelKV("threadify.tags", otelStringArray("alpha", "beta"))})
	req.ResourceSpans[0].ScopeSpans[0].Spans = append(req.ResourceSpans[0].ScopeSpans[0].Spans, second)

	resp, err := svc.Ingest(context.Background(), req, "owner-1", "company-1")
	require.NoError(t, err)
	require.Nil(t, resp.GetPartialSuccess())
	require.Len(t, writer.records, 2)
}

func TestOTelTraceServiceRejectsInvalidTagType(t *testing.T) {
	writer := newFakeOTelThreadWriter()
	svc := NewOTelTraceService(writer, newFakeOTelCorrelationRepository(), zap.NewNop())
	req := otelRequest(validOTelSpan(), []*commonpb.KeyValue{otelKV("threadify.tags", otelInt(1))})

	resp, err := svc.Ingest(context.Background(), req, "owner-1", "company-1")
	require.NoError(t, err)
	require.Equal(t, int64(1), resp.GetPartialSuccess().GetRejectedSpans())
	require.Contains(t, resp.GetPartialSuccess().GetErrorMessage(), "threadify.tags")
	require.Empty(t, writer.starts)
}

func TestOTelTraceServiceReturnsPartialSuccessForInvalidSpan(t *testing.T) {
	writer := newFakeOTelThreadWriter()
	svc := NewOTelTraceService(writer, newFakeOTelCorrelationRepository(), zap.NewNop())
	invalid := validOTelSpan()
	invalid.SpanId = make([]byte, 8)
	req := otelRequest(validOTelSpan(), nil)
	req.ResourceSpans[0].ScopeSpans[0].Spans = append(req.ResourceSpans[0].ScopeSpans[0].Spans, invalid)

	resp, err := svc.Ingest(context.Background(), req, "owner-1", "company-1")
	require.NoError(t, err)
	require.Equal(t, int64(1), resp.GetPartialSuccess().GetRejectedSpans())
	require.Contains(t, resp.GetPartialSuccess().GetErrorMessage(), "invalid span_id")
	require.Len(t, writer.records, 1)
}

func TestOTelTraceServiceReturnsRetryableErrorForCorrelationFailure(t *testing.T) {
	correlations := newFakeOTelCorrelationRepository()
	correlations.err = errors.New("live store unavailable")
	svc := NewOTelTraceService(newFakeOTelThreadWriter(), correlations, zap.NewNop())

	resp, err := svc.Ingest(context.Background(), otelRequest(validOTelSpan(), nil), "owner-1", "company-1")
	require.ErrorContains(t, err, "live store unavailable")
	require.Nil(t, resp)
}

func TestOTelTraceServiceReturnsRetryableErrorForBackendWriteFailure(t *testing.T) {
	writer := newFakeOTelThreadWriter()
	writer.recordResponse = &domain.RecordEventResponse{Status: StepStatusError, Message: "failed to process step event"}
	svc := NewOTelTraceService(writer, newFakeOTelCorrelationRepository(), zap.NewNop())

	resp, err := svc.Ingest(context.Background(), otelRequest(validOTelSpan(), nil), "owner-1", "company-1")
	require.ErrorContains(t, err, "failed to process step event")
	require.Nil(t, resp)
}

func TestOTelTraceServiceReturnsPartialSuccessForPermanentWriteRejection(t *testing.T) {
	writer := newFakeOTelThreadWriter()
	writer.recordResponse = &domain.RecordEventResponse{Status: StepStatusError, Message: "Step 'pay' not found in contract 'checkout'"}
	svc := NewOTelTraceService(writer, newFakeOTelCorrelationRepository(), zap.NewNop())

	resp, err := svc.Ingest(context.Background(), otelRequest(validOTelSpan(), nil), "owner-1", "company-1")
	require.NoError(t, err)
	require.Equal(t, int64(1), resp.GetPartialSuccess().GetRejectedSpans())
	require.Contains(t, resp.GetPartialSuccess().GetErrorMessage(), "not found in contract")
}

func TestOTelTraceServiceScopesCorrelationByCompany(t *testing.T) {
	writer := newFakeOTelThreadWriter()
	svc := NewOTelTraceService(writer, newFakeOTelCorrelationRepository(), zap.NewNop())
	req := otelRequest(validOTelSpan(), nil)

	_, err := svc.Ingest(context.Background(), req, "owner-1", "company-1")
	require.NoError(t, err)
	_, err = svc.Ingest(context.Background(), req, "owner-2", "company-2")
	require.NoError(t, err)
	require.Len(t, writer.starts, 2)
	require.NotEqual(t, writer.starts[0].ThreadID, writer.starts[1].ThreadID)
}

func validOTelSpan() *tracepb.Span {
	start := time.Date(2026, 8, 27, 12, 0, 0, 123, time.UTC)
	return &tracepb.Span{
		TraceId:           []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16},
		SpanId:            []byte{2, 3, 4, 5, 6, 7, 8, 9},
		Name:              "process_payment",
		StartTimeUnixNano: uint64(start.UnixNano()),
		EndTimeUnixNano:   uint64(start.Add(time.Second).UnixNano()),
	}
}

func otelRequest(span *tracepb.Span, resourceAttrs []*commonpb.KeyValue) *collecttracepb.ExportTraceServiceRequest {
	return &collecttracepb.ExportTraceServiceRequest{ResourceSpans: []*tracepb.ResourceSpans{{
		Resource: &resourcepb.Resource{Attributes: resourceAttrs},
		ScopeSpans: []*tracepb.ScopeSpans{{
			Scope: &commonpb.InstrumentationScope{Name: "test-instrumentation", Version: "1.0.0"},
			Spans: []*tracepb.Span{span},
		}},
	}}}
}

func otelKV(key string, value *commonpb.AnyValue) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: key, Value: value}
}

func otelString(value string) *commonpb.AnyValue {
	return &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: value}}
}

func otelInt(value int64) *commonpb.AnyValue {
	return &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: value}}
}

func otelStringArray(values ...string) *commonpb.AnyValue {
	items := make([]*commonpb.AnyValue, 0, len(values))
	for _, value := range values {
		items = append(items, otelString(value))
	}
	return &commonpb.AnyValue{Value: &commonpb.AnyValue_ArrayValue{ArrayValue: &commonpb.ArrayValue{Values: items}}}
}

func TestOTelCompletionWaitsForRootAndRetriesAfterSpanDedup(t *testing.T) {
	writer := newFakeOTelThreadWriter()
	svc := NewOTelTraceService(writer, newFakeOTelCorrelationRepository(), zap.NewNop())
	root := validOTelSpan()
	child := validOTelSpan()
	child.SpanId = []byte{9, 8, 7, 6, 5, 4, 3, 2}
	child.ParentSpanId = root.SpanId
	_, err := svc.Ingest(context.Background(), otelRequest(child, nil), "owner", "company")
	require.NoError(t, err)
	require.Empty(t, writer.completions)
	writer.completionErr = errors.New("publication interrupted")
	_, err = svc.Ingest(context.Background(), otelRequest(root, nil), "owner", "company")
	require.ErrorContains(t, err, "publication interrupted")
	require.Len(t, writer.records, 2)
	writer.completionErr = nil
	_, err = svc.Ingest(context.Background(), otelRequest(root, nil), "owner", "company")
	require.NoError(t, err)
	require.Len(t, writer.records, 2, "root retry must not write the hashed step again")
	require.Equal(t, []time.Time{time.Unix(0, int64(root.EndTimeUnixNano)).UTC()}, writer.completions)
}

func TestOTelMarkedInvocationCanCompleteWithUpstreamParent(t *testing.T) {
	writer := newFakeOTelThreadWriter()
	svc := NewOTelTraceService(writer, newFakeOTelCorrelationRepository(), zap.NewNop())
	span := validOTelSpan()
	span.ParentSpanId = []byte{9, 8, 7, 6, 5, 4, 3, 2}
	span.Attributes = []*commonpb.KeyValue{otelKV("threadify.run.complete", &commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{BoolValue: true}})}
	span.Status = &tracepb.Status{Code: tracepb.Status_STATUS_CODE_ERROR}
	_, err := svc.Ingest(context.Background(), otelRequest(span, nil), "owner", "company")
	require.NoError(t, err)
	require.Len(t, writer.completions, 1, "a failed execution still ends; its span preserves failure")
	require.Equal(t, StepStatusFailed, writer.records[0].Status)
}

func TestOTelRejectedRootDoesNotComplete(t *testing.T) {
	writer := newFakeOTelThreadWriter()
	writer.recordResponse = &domain.RecordEventResponse{Status: StepStatusError, Message: "Access denied"}
	svc := NewOTelTraceService(writer, newFakeOTelCorrelationRepository(), zap.NewNop())
	response, err := svc.Ingest(context.Background(), otelRequest(validOTelSpan(), nil), "owner", "company")
	require.NoError(t, err)
	require.EqualValues(t, 1, response.GetPartialSuccess().GetRejectedSpans())
	require.Empty(t, writer.completions)
}

func TestOTelResourceMarkerCannotCompleteEveryChild(t *testing.T) {
	writer := newFakeOTelThreadWriter()
	svc := NewOTelTraceService(writer, newFakeOTelCorrelationRepository(), zap.NewNop())
	child := validOTelSpan()
	child.ParentSpanId = []byte{9, 8, 7, 6, 5, 4, 3, 2}
	_, err := svc.Ingest(context.Background(), otelRequest(child, []*commonpb.KeyValue{otelKV("threadify.run.complete", otelString("true"))}), "owner", "company")
	require.NoError(t, err)
	require.Empty(t, writer.completions)
}

func withTeamCtx(teamID string, isDefault bool) context.Context {
	ctx := context.WithValue(context.Background(), sharedauth.CtxTeamID, teamID)
	return context.WithValue(ctx, sharedauth.CtxIsDefaultTeam, isDefault)
}

func TestOTelTraceServiceScopesCorrelationByTeam(t *testing.T) {
	writer := newFakeOTelThreadWriter()
	correlations := newFakeOTelCorrelationRepository()
	svc := NewOTelTraceService(writer, correlations, zap.NewNop())
	req := otelRequest(validOTelSpan(), nil)
	traceID := "0102030405060708090a0b0c0d0e0f10"

	// Default team keeps legacy correlation key and thread ID.
	resp, err := svc.Ingest(withTeamCtx("team-default", true), req, "owner-def", "company-1")
	require.NoError(t, err)
	require.Nil(t, resp.GetPartialSuccess())

	// Non-default teams derive distinct thread IDs and scoped correlation/span keys for the same traceID.
	resp, err = svc.Ingest(withTeamCtx("team-a", false), req, "owner-a", "company-1")
	require.NoError(t, err)
	require.Nil(t, resp.GetPartialSuccess())

	resp, err = svc.Ingest(withTeamCtx("team-b", false), req, "owner-b", "company-1")
	require.NoError(t, err)
	require.Nil(t, resp.GetPartialSuccess())

	require.Len(t, writer.starts, 3)
	require.Len(t, writer.records, 3)
	require.Equal(t, correlatedThreadID("company-1", "team-default", true, traceID), writer.starts[0].ThreadID)
	require.Equal(t, correlatedThreadID("company-1", "team-a", false, traceID), writer.starts[1].ThreadID)
	require.Equal(t, correlatedThreadID("company-1", "team-b", false, traceID), writer.starts[2].ThreadID)
	require.NotEqual(t, writer.starts[0].ThreadID, writer.starts[1].ThreadID)
	require.NotEqual(t, writer.starts[1].ThreadID, writer.starts[2].ThreadID)

	// Verify underlying correlation keys: legacy for Default team, team-prefixed for non-Default teams.
	require.Contains(t, correlations.threads, "company-1:"+traceID)
	require.Contains(t, correlations.threads, "company-1:team:team-a:"+traceID)
	require.Contains(t, correlations.threads, "company-1:team:team-b:"+traceID)
}

func TestOTelThreadTokenRedeemedBeforeFilterStrippedAndSkipsAutoComplete(t *testing.T) {
	writer := newFakeOTelThreadWriter()
	correlations := newFakeOTelCorrelationRepository()
	svc := NewOTelTraceService(writer, correlations, zap.NewNop())

	targetThreadID := "thread-team-a-contract"
	joined := false
	var callOrder []string

	writer.joinFn = func(_ context.Context, token, owner, company string) (string, error) {
		require.Equal(t, "signed-invite-jwt", token)
		require.Equal(t, "owner-b", owner)
		require.Equal(t, "company-1", company)
		callOrder = append(callOrder, "join")
		joined = true
		writer.threads[targetThreadID] = struct{}{}
		writer.starts = append(writer.starts, &domain.StartThreadCmd{ThreadID: targetThreadID, ContractName: "orders:1"})
		return targetThreadID, nil
	}
	writer.lookupFn = func(_ context.Context, id, _, company string) (*domain.Thread, error) {
		callOrder = append(callOrder, "lookup")
		if !joined {
			return nil, &permanentOTelError{err: ErrInviteRequired}
		}
		require.Equal(t, targetThreadID, id)
		return &domain.Thread{ID: id, CompanyID: company, ContractName: "orders", Status: domain.ThreadStatusActive}, nil
	}

	span := validOTelSpan()
	// Include invalid thread_key type (int) to verify threadKeyForTrace is NOT run when thread_token is present,
	// plus threadify.run.complete=true to verify auto-completion is skipped.
	span.Attributes = []*commonpb.KeyValue{
		otelKV("threadify.thread_token", otelString("signed-invite-jwt")),
		otelKV("threadify.thread_key", otelInt(999)),
		otelKV("threadify.run.complete", otelString("true")),
		otelKV("custom.attr", otelString("keep-me")),
	}
	store := &traceFilterStore{settings: ingestion.Settings{Mode: ingestion.ModeInclude}}
	ctx, policy := WithOTelIngestionRules(withTeamCtx("team-b", false), store)

	resp, err := svc.Ingest(ctx, otelRequest(span, nil), "owner-b", "company-1")
	require.NoError(t, err)
	require.Nil(t, resp.GetPartialSuccess())
	require.GreaterOrEqual(t, len(callOrder), 2)
	require.Equal(t, "join", callOrder[0], "threadify.thread_token must be redeemed BEFORE filterGeneralTrace lookup")
	require.Equal(t, "lookup", callOrder[1])
	require.Zero(t, store.loads, "joined contract thread must bypass general ingestion filters")
	require.Zero(t, policy.Dropped)
	require.Len(t, writer.records, 1)
	require.Equal(t, targetThreadID, writer.records[0].ThreadID)
	require.Equal(t, "keep-me", writer.records[0].Context["custom.attr"])
	require.NotContains(t, writer.records[0].Context, "threadify.thread_token", "JWT must never leak into step.Context")
	require.Empty(t, writer.completions, "threadify.thread_token traces must skip auto-completion")
}

func TestOTelThreadTokenDisagreeingWithThreadIDRejectedPermanently(t *testing.T) {
	writer := newFakeOTelThreadWriter()
	writer.joinTokens["tok-for-a"] = "thread-a"
	svc := NewOTelTraceService(writer, newFakeOTelCorrelationRepository(), zap.NewNop())

	span := validOTelSpan()
	span.Attributes = []*commonpb.KeyValue{
		otelKV("threadify.thread_token", otelString("tok-for-a")),
		otelKV("threadify.thread_id", otelString("thread-b")),
	}
	resp, err := svc.Ingest(withTeamCtx("team-b", false), otelRequest(span, nil), "owner-b", "company-1")
	require.NoError(t, err)
	require.EqualValues(t, 1, resp.GetPartialSuccess().GetRejectedSpans())
	require.Contains(t, resp.GetPartialSuccess().GetErrorMessage(), "conflicts with threadify.thread_id")
	require.Empty(t, writer.records)
}

func TestOTelExplicitThreadIDWithoutTokenAcrossTeamsRejectedWithInviteRequired(t *testing.T) {
	writer := newFakeOTelThreadWriter()
	writer.lookupErr = &permanentOTelError{err: ErrInviteRequired}
	svc := NewOTelTraceService(writer, newFakeOTelCorrelationRepository(), zap.NewNop())

	span := validOTelSpan()
	span.Attributes = []*commonpb.KeyValue{
		otelKV("threadify.thread_id", otelString("thread-owned-by-team-a")),
	}
	resp, err := svc.Ingest(withTeamCtx("team-b", false), otelRequest(span, nil), "owner-b", "company-1")
	require.NoError(t, err)
	require.EqualValues(t, 1, resp.GetPartialSuccess().GetRejectedSpans())
	require.Contains(t, resp.GetPartialSuccess().GetErrorMessage(), "invite_required")
	require.Empty(t, writer.records)
}

type validatingOTelThreadWriter struct {
	*fakeOTelThreadWriter
	validateFn func(token string) (*domain.ThreadInvitationClaims, error)
}

func (v *validatingOTelThreadWriter) ValidateInviteToken(token string) (*domain.ThreadInvitationClaims, error) {
	return v.validateFn(token)
}

func TestOTelThreadTokenPreValidationAndExpiredTokenContinuation(t *testing.T) {
	t.Run("thread_id conflict rejected before JoinThreadForIngestion", func(t *testing.T) {
		base := newFakeOTelThreadWriter()
		writer := &validatingOTelThreadWriter{
			fakeOTelThreadWriter: base,
			validateFn: func(string) (*domain.ThreadInvitationClaims, error) {
				return &domain.ThreadInvitationClaims{ThreadID: "thread-a", AccessLevel: domain.AccessLevelParticipant}, nil
			},
		}
		svc := NewOTelTraceService(writer, newFakeOTelCorrelationRepository(), zap.NewNop())
		span := validOTelSpan()
		span.Attributes = []*commonpb.KeyValue{
			otelKV("threadify.thread_token", otelString("tok-a")),
			otelKV("threadify.thread_id", otelString("thread-b")),
		}
		resp, err := svc.Ingest(withTeamCtx("team-b", false), otelRequest(span, nil), "owner-b", "company-1")
		require.NoError(t, err)
		require.EqualValues(t, 1, resp.GetPartialSuccess().GetRejectedSpans())
		require.Contains(t, resp.GetPartialSuccess().GetErrorMessage(), "conflicts with threadify.thread_id")
		require.Empty(t, base.joinCalls, "must reject conflict BEFORE calling JoinThreadForIngestion")
	})

	t.Run("observer token rejected before JoinThreadForIngestion", func(t *testing.T) {
		base := newFakeOTelThreadWriter()
		writer := &validatingOTelThreadWriter{
			fakeOTelThreadWriter: base,
			validateFn: func(string) (*domain.ThreadInvitationClaims, error) {
				return &domain.ThreadInvitationClaims{ThreadID: "thread-a", AccessLevel: domain.AccessLevelObserver}, nil
			},
		}
		svc := NewOTelTraceService(writer, newFakeOTelCorrelationRepository(), zap.NewNop())
		span := validOTelSpan()
		span.Attributes = []*commonpb.KeyValue{
			otelKV("threadify.thread_token", otelString("tok-obs")),
		}
		resp, err := svc.Ingest(withTeamCtx("team-b", false), otelRequest(span, nil), "owner-b", "company-1")
		require.NoError(t, err)
		require.EqualValues(t, 1, resp.GetPartialSuccess().GetRejectedSpans())
		require.Contains(t, resp.GetPartialSuccess().GetErrorMessage(), "observer")
		require.Empty(t, base.joinCalls, "must reject observer token BEFORE calling JoinThreadForIngestion")
	})

	t.Run("multi-batch span continuation succeeds after invite token expires", func(t *testing.T) {
		base := newFakeOTelThreadWriter()
		base.threads["thread-a"] = struct{}{}
		base.joinTokens["tok-a"] = "thread-a"
		tokenValid := true
		writer := &validatingOTelThreadWriter{
			fakeOTelThreadWriter: base,
			validateFn: func(string) (*domain.ThreadInvitationClaims, error) {
				if !tokenValid {
					return nil, ErrInvalidToken
				}
				return &domain.ThreadInvitationClaims{ThreadID: "thread-a", AccessLevel: domain.AccessLevelParticipant}, nil
			},
		}
		correlations := newFakeOTelCorrelationRepository()
		svc := NewOTelTraceService(writer, correlations, zap.NewNop())

		// Batch 1: valid token joins and establishes the trace binding.
		span1 := validOTelSpan()
		span1.Attributes = []*commonpb.KeyValue{otelKV("threadify.thread_token", otelString("tok-a"))}
		resp1, err := svc.Ingest(withTeamCtx("team-b", false), otelRequest(span1, nil), "owner-b", "company-1")
		require.NoError(t, err)
		require.Nil(t, resp1.GetPartialSuccess())
		require.Len(t, base.joinCalls, 1)
		require.Len(t, base.records, 1)

		// Batch 2 on same trace after token expires: continues seamlessly without re-joining.
		tokenValid = false
		span2 := validOTelSpan()
		span2.SpanId = []byte{9, 8, 7, 6, 5, 4, 3, 2}
		span2.Attributes = []*commonpb.KeyValue{otelKV("threadify.thread_token", otelString("tok-a"))}
		resp2, err := svc.Ingest(withTeamCtx("team-b", false), otelRequest(span2, nil), "owner-b", "company-1")
		require.NoError(t, err)
		require.Nil(t, resp2.GetPartialSuccess())
		require.Len(t, base.joinCalls, 1, "expired token continuation must not call JoinThreadForIngestion")
		require.Len(t, base.records, 2)
		require.Equal(t, "thread-a", base.records[1].ThreadID)

		// A fresh (unbound) trace with the same expired token is still rejected.
		span3 := validOTelSpan()
		span3.TraceId[0] = 99
		span3.SpanId = []byte{7, 6, 5, 4, 3, 2, 1, 9}
		span3.Attributes = []*commonpb.KeyValue{otelKV("threadify.thread_token", otelString("tok-a"))}
		resp3, err := svc.Ingest(withTeamCtx("team-b", false), otelRequest(span3, nil), "owner-b", "company-1")
		require.NoError(t, err)
		require.EqualValues(t, 1, resp3.GetPartialSuccess().GetRejectedSpans())
		require.Len(t, base.records, 2)
	})
}

func TestOTelTraceBufferFlushesOnSizeAndTimeFallback(t *testing.T) {
	t.Run("size threshold flushes immediately and coalesces DB queries", func(t *testing.T) {
		writer := newFakeOTelThreadWriter()
		correlations := newFakeOTelCorrelationRepository()
		svc := NewOTelTraceService(writer, correlations, zap.NewNop())
		svc.SetBufferConfig(4, 100, 5*time.Second)

		start := time.Now()
		var wg sync.WaitGroup
		errs := make(chan error, 4)
		for i := 0; i < 4; i++ {
			idx := byte(i + 10)
			wg.Add(1)
			go func() {
				defer wg.Done()
				sp := validOTelSpan()
				sp.TraceId = append([]byte(nil), sp.TraceId...)
				sp.TraceId[0] = idx
				sp.SpanId = []byte{idx, 2, 3, 4, 5, 6, 7, 8}
				resp, err := svc.Ingest(context.Background(), otelRequest(sp, nil), "owner-1", "company-1")
				if err == nil && resp.GetPartialSuccess() != nil {
					err = errors.New(resp.GetPartialSuccess().GetErrorMessage())
				}
				errs <- err
			}()
		}
		wg.Wait()
		close(errs)
		elapsed := time.Since(start)
		for err := range errs {
			require.NoError(t, err)
		}

		require.Less(t, elapsed, time.Second, "buffer reaching set size must flush immediately without waiting for fallback timer")
		require.Len(t, writer.starts, 4)
		require.Len(t, writer.records, 4)
		require.Equal(t, 1, correlations.batchGetCalls, "all 4 traces must share 1 batched correlation query")
		require.Equal(t, 1, correlations.batchClaimCalls, "all 4 spans must share 1 batched span claim query")
		require.Equal(t, 1, correlations.batchCompleteCalls, "all 4 spans must share 1 batched span completion query")
	})

	t.Run("time fallback flushes unfilled buffer and Stop drains pending traces", func(t *testing.T) {
		writer := newFakeOTelThreadWriter()
		correlations := newFakeOTelCorrelationRepository()
		svc := NewOTelTraceService(writer, correlations, zap.NewNop())
		svc.SetBufferConfig(64, 512, 20*time.Millisecond)

		start := time.Now()
		resp, err := svc.Ingest(context.Background(), otelRequest(validOTelSpan(), nil), "owner-1", "company-1")
		elapsed := time.Since(start)
		require.NoError(t, err)
		require.Nil(t, resp.GetPartialSuccess())
		require.GreaterOrEqual(t, elapsed, 10*time.Millisecond)
		require.Less(t, elapsed, time.Second)
		require.Equal(t, 1, correlations.batchGetCalls)
		require.Equal(t, 1, correlations.batchClaimCalls)
		require.Equal(t, 1, correlations.batchCompleteCalls)

		// Queue another trace with a long timer and confirm Stop drains it immediately.
		svc.SetBufferConfig(64, 512, 5*time.Second)
		sp2 := validOTelSpan()
		sp2.TraceId = append([]byte(nil), sp2.TraceId...)
		sp2.TraceId[0] = 77
		sp2.SpanId = []byte{77, 2, 3, 4, 5, 6, 7, 8}

		done := make(chan error, 1)
		go func() {
			_, ingestErr := svc.Ingest(context.Background(), otelRequest(sp2, nil), "owner-1", "company-1")
			done <- ingestErr
		}()
		require.Eventually(t, func() bool {
			svc.bufMu.Lock()
			defer svc.bufMu.Unlock()
			return len(svc.buf) == 1
		}, time.Second, 2*time.Millisecond)

		stopStart := time.Now()
		require.NoError(t, svc.Stop(context.Background()))
		require.NoError(t, <-done)
		require.Less(t, time.Since(stopStart), time.Second)
		require.Len(t, writer.records, 2)
	})
}
