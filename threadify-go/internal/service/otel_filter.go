package service

import (
	"context"
	"errors"
	"fmt"

	shderrors "threadify-go/shared/errors"
	"threadify-go/shared/ingestion"

	"go.uber.org/zap"
)

type otelIngestionPolicyKey struct{}

type cachedIngestionMatcherLoader interface {
	LoadMatcher(ctx context.Context, company string) (*ingestion.Matcher, error)
}

// OTelIngestionPolicy is request-scoped. Settings apply only to general threads;
// contract inputs are governed by the thread's contract version instead.
type OTelIngestionPolicy struct {
	store     ingestion.Store
	matcher   *ingestion.Matcher
	evaluated int
	Dropped   int
}

func WithOTelIngestionRules(ctx context.Context, store ingestion.Store) (context.Context, *OTelIngestionPolicy) {
	policy := &OTelIngestionPolicy{store: store}
	return context.WithValue(ctx, otelIngestionPolicyKey{}, policy), policy
}

func (s *OTelTraceService) filterGeneralTraceWithBatch(
	ctx context.Context,
	owner, company, traceID, threadKey string,
	descriptor otelSpanEnvelope,
	spans []otelSpanEnvelope,
	policy *OTelIngestionPolicy,
	bs *otelFlushBatchState,
) ([]otelSpanEnvelope, error) {
	if policy == nil {
		policy, _ = ctx.Value(otelIngestionPolicyKey{}).(*OTelIngestionPolicy)
	}
	if policy == nil || policy.store == nil {
		return spans, nil
	}
	attrs := descriptor.resourceAttrs
	if attributeString(attrs, "threadify.contract") != "" {
		return spans, nil
	}

	// Inspect the existing binding without creating a thread. This covers explicit
	// IDs, later batches without directives, workflow references, and cache expiry.
	teamID, isDefault, err := s.callerTeam(ctx, owner)
	if err != nil {
		return nil, err
	}
	scopedTraceKey := scopedCorrelationKey(teamID, isDefault, traceID)
	id := attributeString(attrs, "threadify.thread_id")
	if id == "" {
		var err error
		id, _, err = s.batchGetTraceCorrelation(ctx, company, scopedTraceKey, bs)
		if err != nil {
			return nil, err
		}
		if id == "" {
			correlationID := traceID
			if threadKey != "" {
				correlationID = threadKeyCorrelationID(threadKey)
			}
			id = correlatedThreadID(company, teamID, isDefault, correlationID)
		}
	}
	thread, err := s.batchLookupThread(ctx, id, owner, company, bs)
	if err != nil && !errors.Is(err, shderrors.ErrThreadNotFound) {
		return nil, err
	}
	if thread != nil && thread.ContractName != "" {
		return spans, nil
	}

	if policy.matcher == nil {
		if bs != nil {
			if m, ok := bs.matchers[company]; ok {
				policy.matcher = m
			}
		}
		if policy.matcher == nil {
			if loader, ok := policy.store.(cachedIngestionMatcherLoader); ok {
				m, err := loader.LoadMatcher(ctx, company)
				if err != nil {
					return nil, fmt.Errorf("trace ingestion rules unavailable: %w", err)
				}
				policy.matcher = m
			} else {
				settings, err := policy.store.Load(ctx, company)
				if err != nil {
					return nil, fmt.Errorf("trace ingestion rules unavailable: %w", err)
				}
				policy.matcher, err = ingestion.Compile(settings)
				if err != nil {
					return nil, fmt.Errorf("invalid trace ingestion rules: %w", err)
				}
			}
			if bs != nil && policy.matcher != nil {
				bs.matchers[company] = policy.matcher
			}
		}
	}
	kept := make([]otelSpanEnvelope, 0, len(spans))
	for _, span := range spans {
		policy.evaluated++
		if policy.matcher.Evaluate(span.span.GetName()).Drop {
			policy.Dropped++
		} else {
			kept = append(kept, span)
		}
	}
	return kept, nil
}

func (s *OTelTraceService) recordFilterCounts(ctx context.Context, company string) {
	policy, _ := ctx.Value(otelIngestionPolicyKey{}).(*OTelIngestionPolicy)
	if policy == nil || policy.store == nil || policy.evaluated == 0 {
		return
	}
	if err := policy.store.Record(ctx, company, policy.evaluated, policy.Dropped); err != nil {
		s.logger.Warn("record OTLP filter counts", zap.Error(err))
	}
}
