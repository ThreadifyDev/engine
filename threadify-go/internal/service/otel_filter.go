package service

import (
	"context"
	"fmt"
	"strings"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	"threadify-go/shared/ingestion"
)

type otelIngestionPolicyKey struct{}

// OTelIngestionPolicy is request-scoped and tracks per-request dropped spans
// for the X-Threadify-Filtered-Spans response header.
type OTelIngestionPolicy struct {
	store   ingestion.Store
	Dropped int
}

func WithOTelIngestionRules(ctx context.Context, store ingestion.Store) (context.Context, *OTelIngestionPolicy) {
	policy := &OTelIngestionPolicy{store: store}
	return context.WithValue(ctx, otelIngestionPolicyKey{}, policy), policy
}

func otelPolicyFromContext(ctx context.Context) *OTelIngestionPolicy {
	if ctx == nil {
		return nil
	}
	policy, _ := ctx.Value(otelIngestionPolicyKey{}).(*OTelIngestionPolicy)
	return policy
}

func (s *OTelTraceService) loadTeamPolicyWithBatch(
	ctx context.Context,
	store ingestion.Store,
	companyID, teamID string,
	bs *otelFlushBatchState,
) (*ingestion.CompiledTeamPolicy, error) {
	if store == nil {
		return nil, nil
	}
	key := [2]string{companyID, teamID}
	if bs != nil {
		if cached, ok := bs.policies[key]; ok {
			return cached, nil
		}
	}
	policy, err := store.LoadPolicy(ctx, companyID, teamID)
	if err != nil {
		return nil, fmt.Errorf("otel team operations unavailable: %w", err)
	}
	if bs != nil && policy != nil {
		bs.policies[key] = policy
	}
	return policy, nil
}

// isMarkedOTelSpan reports whether a span was marked in code: it carries a
// span-level threadify.step_name or threadify.thread_key (what the SDKs' mark()
// helper sets), or another span-level routing directive set on purpose
// (threadify.thread_id / threadify.thread_token to join a known thread,
// threadify.contract to start a contracted one). Resource-level threadify.*
// attributes apply to every span of a service and never mark a span.
func isMarkedOTelSpan(spanAttrs map[string]*commonpb.AnyValue) bool {
	for _, key := range []string{"threadify.step_name", "threadify.thread_key", "threadify.thread_id", "threadify.thread_token", "threadify.contract"} {
		if strings.TrimSpace(attributeString(spanAttrs, key)) != "" {
			return true
		}
	}
	return false
}

// otelSpanOperation extracts service, ID-normalised operation name, default step name,
// marked status, and attribute NAMES (never values) for tallying and row lookup.
// attrs are the span's merged resource and span attributes.
func otelSpanOperation(envelope otelSpanEnvelope, attrs map[string]*commonpb.AnyValue) (serviceName, operation, defaultStep string, marked bool, attrNames []string) {
	serviceName = otelServiceName(attrs, envelope.scope)
	httpRoute := attributeString(attrs, "http.route")
	httpMethod := attributeString(attrs, "http.request.method")
	if httpMethod == "" {
		httpMethod = attributeString(attrs, "http.method")
	}
	operation = ingestion.OperationName(envelope.span.GetName(), httpRoute, httpMethod)
	spanAttrs := keyValueMap(envelope.span.GetAttributes())
	marked = isMarkedOTelSpan(spanAttrs)

	// The step a ticked row records when it isn't renamed: the step name set in
	// code, otherwise the normalised operation shown in the list (never the raw
	// span name, which can carry IDs).
	defaultStep = strings.TrimSpace(attributeString(spanAttrs, "threadify.step_name"))
	if defaultStep == "" {
		defaultStep = operation
	}

	// Collect attribute NAMES only (never values) for key-attribute dropdown suggestions.
	attrNames = make([]string, 0, len(attrs))
	for k := range attrs {
		if k == "" || strings.HasPrefix(k, "threadify.") || strings.HasPrefix(k, "otel.") {
			continue
		}
		if len(k) > ingestion.MaxAttrNameBytes {
			continue
		}
		attrNames = append(attrNames, k)
	}
	return serviceName, operation, defaultStep, marked, attrNames
}
