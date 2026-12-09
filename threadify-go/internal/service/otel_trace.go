package service

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	shderrors "threadify-go/shared/errors"
	"threadify-go/shared/ingestion"

	"github.com/google/uuid"
	collecttracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"go.uber.org/zap"

	"github.com/threadify/engine/internal/domain"
)

const (
	otelCorrelationWait          = 2 * time.Second
	defaultOTelBufferMaxTraces   = 64
	defaultOTelBufferMaxSpans    = 512
	defaultOTelBufferFlushPeriod = 15 * time.Millisecond
)

var errOTelCorrelationTimeout = errors.New("timed out waiting for trace correlation")

type permanentOTelError struct {
	err error
}

func (e *permanentOTelError) Error() string { return e.err.Error() }
func (e *permanentOTelError) Unwrap() error { return e.err }

func isPermanentOTelError(err error) bool {
	var permanent *permanentOTelError
	return errors.As(err, &permanent) || errors.Is(err, ErrInviteRequired)
}

type otelTokenValidator interface {
	ValidateInviteToken(token string) (*domain.ThreadInvitationClaims, error)
}

// OTelTraceService translates OTLP traces into the existing Threadify write model,
// buffering incoming trace exports by set size with a fallback flush timer so multiple
// traces coalesce their DB correlation, span-claim, completion, and filter-count queries.
type OTelTraceService struct {
	threads      domain.OTelThreadWriter
	correlations domain.OTelTraceCorrelationRepository
	logger       *zap.Logger

	bufMu           sync.Mutex
	buf             []*otelBufferedRequest
	bufTraces       int
	bufSpans        int
	flushTimer      *time.Timer
	maxBufferTraces int
	maxBufferSpans  int
	flushInterval   time.Duration
	stopped         bool
	flushSem        chan struct{}
	flushWG         sync.WaitGroup
}

type otelBufferedRequest struct {
	ctx              context.Context
	ownerID          string
	companyID        string
	groups           map[string][]otelSpanEnvelope
	rejected         int64
	messages         []string
	policy           *OTelIngestionPolicy
	useWorkflowRunID bool

	resp *collecttracepb.ExportTraceServiceResponse
	err  error
	done chan struct{}
}

type otelSpanEnvelope struct {
	span              *tracepb.Span
	resourceAttrs     map[string]*commonpb.AnyValue
	resourceSchemaURL string
	scope             *commonpb.InstrumentationScope
	scopeSchemaURL    string
	stepOverride      string
	defaultStep       string
	threadKeyAttr     string
}

type otelCompletion struct {
	traceID string
	endedAt uint64
	thread  *domain.Thread
}

type preparedOTelTrace struct {
	reqIdx           int
	ownerID          string
	companyID        string
	teamID           string
	isDefault        bool
	traceID          string
	scopedTraceKey   string
	scopedCorrKey    string
	threadToken      string
	explicitThreadID string
	threadKey        string
	keyFromDirective bool
	ambiguousSplit   bool
	traceStartedAt   uint64
	descriptor       otelSpanEnvelope
	spans            []otelSpanEnvelope
	resolvedThreadID string
	resolvedThread   *domain.Thread
	traceCompleted   bool
	skip             bool
}

type preparedOTelSpan struct {
	traceIdx       int
	spanID         string
	envelope       otelSpanEnvelope
	claimToken     string
	duplicate      bool
	claimedInBatch bool
	traceCompleted bool
}

func NewOTelTraceService(
	threads domain.OTelThreadWriter,
	correlations domain.OTelTraceCorrelationRepository,
	logger *zap.Logger,
) *OTelTraceService {
	if logger == nil {
		logger = zap.NewNop()
	}
	svc := &OTelTraceService{
		threads:         threads,
		correlations:    correlations,
		logger:          logger,
		maxBufferTraces: defaultOTelBufferMaxTraces,
		maxBufferSpans:  defaultOTelBufferMaxSpans,
		flushInterval:   defaultOTelBufferFlushPeriod,
		flushSem:        make(chan struct{}, 4),
	}
	// SDK starts and OTLP ingestion must share the same distributed resolver.
	if writer, ok := threads.(*ThreadService); ok {
		writer.otelTrace = svc
	}
	return svc
}

// SetBufferConfig configures the trace count threshold, span count threshold, and fallback flush timer.
func (s *OTelTraceService) SetBufferConfig(maxTraces, maxSpans int, flushInterval time.Duration) {
	s.bufMu.Lock()
	defer s.bufMu.Unlock()
	if maxTraces > 0 {
		s.maxBufferTraces = maxTraces
	}
	if maxSpans > 0 {
		s.maxBufferSpans = maxSpans
	}
	if flushInterval > 0 {
		s.flushInterval = flushInterval
	}
}

// BufferConfig returns the active trace buffer thresholds and fallback flush interval.
func (s *OTelTraceService) BufferConfig() (maxTraces, maxSpans int, flushInterval time.Duration) {
	s.bufMu.Lock()
	defer s.bufMu.Unlock()
	return s.maxBufferTraces, s.maxBufferSpans, s.flushInterval
}

// Stop flushes any remaining buffered OTLP traces and waits for in-flight batch flushes to finish.
func (s *OTelTraceService) Stop(ctx context.Context) error {
	s.bufMu.Lock()
	s.stopped = true
	if s.flushTimer != nil {
		s.flushTimer.Stop()
		s.flushTimer = nil
	}
	pending := s.buf
	s.buf = nil
	s.bufTraces = 0
	s.bufSpans = 0
	s.bufMu.Unlock()

	if len(pending) > 0 {
		s.flushBatch(pending)
	}

	waitDone := make(chan struct{})
	go func() {
		s.flushWG.Wait()
		close(waitDone)
	}()
	select {
	case <-waitDone:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Ingest accepts a decoded OTLP request, buffers it until the buffer reaches set size
// or the fallback timer fires, and returns the protocol-level response.
// Invalid or rejected spans are reported using OTLP partial-success semantics.
func (s *OTelTraceService) Ingest(
	ctx context.Context,
	req *collecttracepb.ExportTraceServiceRequest,
	ownerID, companyID string,
) (*collecttracepb.ExportTraceServiceResponse, error) {
	groups, rejected, messages := groupOTelSpans(req)
	if len(groups) == 0 {
		resp := &collecttracepb.ExportTraceServiceResponse{}
		if rejected > 0 {
			resp.PartialSuccess = &collecttracepb.ExportTracePartialSuccess{
				RejectedSpans: rejected,
				ErrorMessage:  otelErrorMessage(messages),
			}
		}
		return resp, nil
	}

	spanCount := 0
	for _, sp := range groups {
		spanCount += len(sp)
	}
	policy, _ := ctx.Value(otelIngestionPolicyKey{}).(*OTelIngestionPolicy)
	item := &otelBufferedRequest{
		ctx:              ctx,
		ownerID:          ownerID,
		companyID:        companyID,
		groups:           groups,
		rejected:         rejected,
		messages:         messages,
		policy:           policy,
		useWorkflowRunID: OTelUseWorkflowRunID(ctx),
		done:             make(chan struct{}),
	}

	s.bufMu.Lock()
	if s.stopped || s.maxBufferTraces <= 1 {
		s.bufMu.Unlock()
		s.flushBatch([]*otelBufferedRequest{item})
		return item.resp, item.err
	}

	s.buf = append(s.buf, item)
	s.bufTraces += len(groups)
	s.bufSpans += spanCount

	shouldFlush := len(s.buf) >= s.maxBufferTraces ||
		s.bufTraces >= s.maxBufferTraces ||
		s.bufSpans >= s.maxBufferSpans

	if shouldFlush {
		batch := s.buf
		s.buf = nil
		s.bufTraces = 0
		s.bufSpans = 0
		if s.flushTimer != nil {
			s.flushTimer.Stop()
			s.flushTimer = nil
		}
		s.flushWG.Add(1)
		s.bufMu.Unlock()
		go s.runFlushWorker(batch)
	} else {
		if s.flushTimer == nil {
			s.flushTimer = time.AfterFunc(s.flushInterval, s.onFlushTimer)
		}
		s.bufMu.Unlock()
	}

	select {
	case <-item.done:
		return item.resp, item.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *OTelTraceService) onFlushTimer() {
	s.bufMu.Lock()
	s.flushTimer = nil
	if len(s.buf) == 0 {
		s.bufMu.Unlock()
		return
	}
	batch := s.buf
	s.buf = nil
	s.bufTraces = 0
	s.bufSpans = 0
	s.flushWG.Add(1)
	s.bufMu.Unlock()

	s.runFlushWorker(batch)
}

func (s *OTelTraceService) runFlushWorker(batch []*otelBufferedRequest) {
	defer s.flushWG.Done()
	s.flushSem <- struct{}{}
	defer func() { <-s.flushSem }()
	s.flushBatch(batch)
}

func (s *OTelTraceService) flushBatch(batch []*otelBufferedRequest) {
	if len(batch) == 0 {
		return
	}
	batchCtx, batchCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer batchCancel()

	bs := newOTelFlushBatchState()
	perReqCompletions := make([]map[string]otelCompletion, len(batch))
	prepared := make([]preparedOTelTrace, 0, len(batch))

	// Phase A: Team resolution from API key, per-team row lookup & tallying (dropping unticked spans
	// before thread creation), directive validation, and per-span thread key grouping / ambiguity split.
	type tallyBucketKey struct {
		store     ingestion.Store
		companyID string
		teamID    string
	}
	batchTallies := make(map[tallyBucketKey]map[ingestion.OperationKey]*ingestion.TallyDelta)
	nowUTC := time.Now().UTC()

	corrKeySet := make(map[[2]string]struct{}, len(batch)*2)
	var corrQueryCompanies, corrQueryKeys []string
	addCorrKey := func(cid, key string) {
		if cid == "" || key == "" {
			return
		}
		pair := [2]string{cid, key}
		if _, exists := corrKeySet[pair]; !exists {
			corrKeySet[pair] = struct{}{}
			corrQueryCompanies = append(corrQueryCompanies, cid)
			corrQueryKeys = append(corrQueryKeys, key)
		}
	}

	buildDescriptor := func(groupSpans []otelSpanEnvelope, threadKey string) otelSpanEnvelope {
		desc := groupSpans[0]
		for _, candidate := range groupSpans {
			if len(candidate.span.GetParentSpanId()) == 0 {
				desc = candidate
				break
			}
		}
		attrs := mergedAttributes(desc.resourceAttrs, desc.span.GetAttributes())
		for _, envelope := range groupSpans {
			merged := mergedAttributes(envelope.resourceAttrs, envelope.span.GetAttributes())
			for _, key := range []string{"threadify.thread_id", "threadify.thread_token", "threadify.contract", "threadify.role"} {
				if value := merged[key]; strings.TrimSpace(attributeString(map[string]*commonpb.AnyValue{key: value}, key)) != "" {
					attrs[key] = value
				}
			}
		}
		desc.resourceAttrs = attrs
		if threadKey != "" {
			desc.resourceAttrs["threadify.thread_key"] = &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: threadKey}}
		} else {
			delete(desc.resourceAttrs, "threadify.thread_key")
		}
		return desc
	}

	for reqIdx, item := range batch {
		if err := item.ctx.Err(); err != nil {
			item.err = err
			continue
		}
		perReqCompletions[reqIdx] = make(map[string]otelCompletion)

		teamInfo, hasTeam := bs.teams[item.ownerID]
		if !hasTeam {
			tid, isDef, err := s.callerTeam(item.ctx, item.ownerID)
			if err != nil {
				item.err = err
				continue
			}
			teamInfo = otelResolvedTeam{ownerID: item.ownerID, teamID: tid, isDefault: isDef}
			bs.teams[item.ownerID] = teamInfo
		}
		item.ctx = withOTelCallerTeam(WithOTelWorkflowRunID(item.ctx, item.useWorkflowRunID), item.ownerID, teamInfo.teamID, teamInfo.isDefault)

		var teamPolicy *ingestion.CompiledTeamPolicy
		hasPolicyStore := item.policy != nil && item.policy.store != nil
		if hasPolicyStore {
			var pErr error
			teamPolicy, pErr = s.loadTeamPolicyWithBatch(item.ctx, item.policy.store, item.companyID, teamInfo.teamID, bs)
			if pErr != nil {
				item.err = pErr
				continue
			}
		}

		traceIDs := make([]string, 0, len(item.groups))
		for tid := range item.groups {
			traceIDs = append(traceIDs, tid)
		}
		sort.Strings(traceIDs)

		for _, traceID := range traceIDs {
			rawSpans := item.groups[traceID]
			sort.SliceStable(rawSpans, func(i, j int) bool {
				return rawSpans[i].span.GetStartTimeUnixNano() < rawSpans[j].span.GetStartTimeUnixNano()
			})

			// Step 1: Tally ALL observed spans (unticked and ticked, attribute NAMES only) and drop unticked spans.
			captured := make([]otelSpanEnvelope, 0, len(rawSpans))
			if hasPolicyStore {
				tbk := tallyBucketKey{store: item.policy.store, companyID: item.companyID, teamID: teamInfo.teamID}
				opMap := batchTallies[tbk]
				if opMap == nil {
					opMap = make(map[ingestion.OperationKey]*ingestion.TallyDelta)
					batchTallies[tbk] = opMap
				}
				seenInTrace := make(map[ingestion.OperationKey]struct{})
				for _, env := range rawSpans {
					merged := mergedAttributes(env.resourceAttrs, env.span.GetAttributes())
					svc, op, defStep, marked, attrNames := otelSpanOperation(env, merged)
					opKey := ingestion.OperationKey{Service: svc, Operation: op}
					delta := opMap[opKey]
					if delta == nil {
						delta = &ingestion.TallyDelta{
							Service:         svc,
							Operation:       op,
							DefaultStepName: defStep,
							AttributeCounts: make(map[string]int64, len(attrNames)),
							LastSeenAt:      nowUTC,
						}
						opMap[opKey] = delta
					}
					delta.SpanCount++
					if _, seen := seenInTrace[opKey]; !seen {
						seenInTrace[opKey] = struct{}{}
						delta.TraceCount++
					}
					if marked {
						delta.Marked = true
					}
					if defStep != "" {
						delta.DefaultStepName = defStep
					}
					delta.LastSeenAt = nowUTC
					for _, attrName := range attrNames {
						delta.AttributeCounts[attrName]++
					}

					decision := teamPolicy.Evaluate(svc, op, marked)
					if !decision.Capture {
						item.policy.Dropped++
						continue
					}
					env.stepOverride = decision.StepName
					env.defaultStep = defStep
					env.threadKeyAttr = decision.ThreadKeyAttribute
					captured = append(captured, env)
				}
			} else {
				captured = rawSpans
			}

			if len(captured) == 0 {
				continue
			}

			if err := validateTraceDirectives(captured); err != nil {
				item.rejected += int64(len(captured))
				item.messages = append(item.messages, fmt.Sprintf("trace %s: %v", traceID, err))
				continue
			}

			// Extract trace-level explicit thread targets (token / thread_id).
			var threadToken, explicitThreadID string
			for _, envelope := range captured {
				merged := mergedAttributes(envelope.resourceAttrs, envelope.span.GetAttributes())
				if v := strings.TrimSpace(attributeString(merged, "threadify.thread_token")); v != "" {
					threadToken = v
				}
				if v := strings.TrimSpace(attributeString(merged, "threadify.thread_id")); v != "" {
					explicitThreadID = v
				}
			}

			scopedTraceKey := scopedCorrelationKey(teamInfo.teamID, teamInfo.isDefault, traceID)

			// Explicit thread_token / thread_id keeps single-target trace routing.
			if threadToken != "" || explicitThreadID != "" {
				desc := buildDescriptor(captured, "")
				addCorrKey(item.companyID, scopedTraceKey)
				prepared = append(prepared, preparedOTelTrace{
					reqIdx:           reqIdx,
					ownerID:          item.ownerID,
					companyID:        item.companyID,
					teamID:           teamInfo.teamID,
					isDefault:        teamInfo.isDefault,
					traceID:          traceID,
					scopedTraceKey:   scopedTraceKey,
					scopedCorrKey:    scopedTraceKey,
					threadToken:      threadToken,
					explicitThreadID: explicitThreadID,
					traceStartedAt:   captured[0].span.GetStartTimeUnixNano(),
					descriptor:       desc,
					spans:            captured,
				})
				continue
			}

			// Per-span thread key resolution in spec priority order:
			// 1. threadify.thread_key on the span (marked in code)
			// 2. workflow.run_id (when useWorkflowRunID is enabled)
			// 3. row's thread_key_attribute (e.g. order.id -> order:<value>)
			// 4. otherwise unkeyed (one thread per trace or follows bound trace thread)
			spanKeys := make([]string, len(captured))
			spanKeyFromDir := make([]bool, len(captured))
			distinctKeysSet := make(map[string]struct{})
			invalidKeyErr := error(nil)

			for idx, env := range captured {
				merged := mergedAttributes(env.resourceAttrs, env.span.GetAttributes())
				if rawVal, present := merged["threadify.thread_key"]; present {
					text, ok := rawVal.GetValue().(*commonpb.AnyValue_StringValue)
					if !ok {
						invalidKeyErr = errors.New("threadify.thread_key must be a string")
						break
					}
					tk := strings.TrimSpace(text.StringValue)
					if len(tk) > 1024 {
						invalidKeyErr = errors.New("threadify.thread_key exceeds 1024 bytes")
						break
					}
					if tk == "" {
						invalidKeyErr = errors.New("threadKey must be a non-empty string")
						break
					}
					spanKeys[idx] = tk
					spanKeyFromDir[idx] = true
					distinctKeysSet[tk] = struct{}{}
					continue
				}
				if item.useWorkflowRunID {
					if rawVal, present := merged["workflow.run_id"]; present {
						text, ok := rawVal.GetValue().(*commonpb.AnyValue_StringValue)
						if !ok {
							invalidKeyErr = errors.New("workflow.run_id must be a string")
							break
						}
						tk := strings.TrimSpace(text.StringValue)
						if len(tk) > 1024 {
							invalidKeyErr = errors.New("workflow.run_id exceeds 1024 bytes")
							break
						}
						if tk != "" {
							spanKeys[idx] = tk
							spanKeyFromDir[idx] = true
							distinctKeysSet[tk] = struct{}{}
							continue
						}
					}
				}
				if env.threadKeyAttr != "" {
					if val := strings.TrimSpace(attributeString(merged, env.threadKeyAttr)); val != "" {
						if tk := ingestion.FormatThreadKey(env.threadKeyAttr, val); tk != "" {
							spanKeys[idx] = tk
							distinctKeysSet[tk] = struct{}{}
						}
					}
				}
			}
			if invalidKeyErr != nil {
				item.rejected += int64(len(captured))
				item.messages = append(item.messages, invalidKeyErr.Error())
				continue
			}

			if len(distinctKeysSet) <= 1 {
				// 0 or 1 unique key across the trace: all captured spans share one thread
				// and bind scopedTraceKey so other/later spans without the attribute follow it.
				singleKey := ""
				fromDirective := false
				for k := range distinctKeysSet {
					singleKey = k
				}
				for _, fd := range spanKeyFromDir {
					if fd {
						fromDirective = true
						break
					}
				}
				desc := buildDescriptor(captured, singleKey)
				addCorrKey(item.companyID, scopedTraceKey)
				corrID := traceID
				if singleKey != "" {
					corrID = threadKeyCorrelationID(singleKey)
				}
				scopedCorrKey := scopedCorrelationKey(teamInfo.teamID, teamInfo.isDefault, corrID)
				addCorrKey(item.companyID, scopedCorrKey)
				prepared = append(prepared, preparedOTelTrace{
					reqIdx:           reqIdx,
					ownerID:          item.ownerID,
					companyID:        item.companyID,
					teamID:           teamInfo.teamID,
					isDefault:        teamInfo.isDefault,
					traceID:          traceID,
					scopedTraceKey:   scopedTraceKey,
					scopedCorrKey:    scopedCorrKey,
					threadKey:        singleKey,
					keyFromDirective: fromDirective,
					traceStartedAt:   captured[0].span.GetStartTimeUnixNano(),
					descriptor:       desc,
					spans:            captured,
				})
				continue
			}

			// Multiple different keys in one trace (e.g. a batch job over many orders):
			// Ambiguous — spans with their own key go to their own thread, spans without a key
			// stay on a thread for the trace. Do not bind the trace to any single key.
			byKey := make(map[string][]otelSpanEnvelope, len(distinctKeysSet)+1)
			var unkeyed []otelSpanEnvelope
			for idx, env := range captured {
				if spanKeys[idx] == "" {
					unkeyed = append(unkeyed, env)
				} else {
					byKey[spanKeys[idx]] = append(byKey[spanKeys[idx]], env)
				}
			}
			sortedKeys := make([]string, 0, len(byKey))
			for k := range byKey {
				sortedKeys = append(sortedKeys, k)
			}
			sort.Strings(sortedKeys)

			for _, k := range sortedKeys {
				grp := byKey[k]
				desc := buildDescriptor(grp, k)
				corrID := threadKeyCorrelationID(k)
				scopedCorrKey := scopedCorrelationKey(teamInfo.teamID, teamInfo.isDefault, corrID)
				addCorrKey(item.companyID, scopedCorrKey)
				prepared = append(prepared, preparedOTelTrace{
					reqIdx:         reqIdx,
					ownerID:        item.ownerID,
					companyID:      item.companyID,
					teamID:         teamInfo.teamID,
					isDefault:      teamInfo.isDefault,
					traceID:        traceID,
					scopedTraceKey: scopedTraceKey,
					scopedCorrKey:  scopedCorrKey,
					threadKey:      k,
					ambiguousSplit: true,
					traceStartedAt: grp[0].span.GetStartTimeUnixNano(),
					descriptor:     desc,
					spans:          grp,
				})
			}
			if len(unkeyed) > 0 {
				desc := buildDescriptor(unkeyed, "")
				addCorrKey(item.companyID, scopedTraceKey)
				prepared = append(prepared, preparedOTelTrace{
					reqIdx:         reqIdx,
					ownerID:        item.ownerID,
					companyID:      item.companyID,
					teamID:         teamInfo.teamID,
					isDefault:      teamInfo.isDefault,
					traceID:        traceID,
					scopedTraceKey: scopedTraceKey,
					scopedCorrKey:  scopedTraceKey,
					ambiguousSplit: true,
					traceStartedAt: unkeyed[0].span.GetStartTimeUnixNano(),
					descriptor:     desc,
					spans:          unkeyed,
				})
			}
		}
	}

	// Phase B: Single batched correlation lookup across ALL traces in the flushed buffer.
	if len(corrQueryCompanies) > 0 {
		loadedCorrs, err := s.correlations.GetTraceCorrelationsBatch(batchCtx, corrQueryCompanies, corrQueryKeys)
		if err != nil {
			for _, item := range batch {
				if item.err == nil {
					item.err = err
				}
				close(item.done)
			}
			return
		}
		for i := range corrQueryCompanies {
			pair := [2]string{corrQueryCompanies[i], corrQueryKeys[i]}
			bs.corrs[pair] = loadedCorrs[pair]
			bs.corrsKnown[pair] = true
		}
	}

	// Phase C: Token join, general-trace filtering, and thread resolution/creation (reusing batch-cached corrs & threads).
	for i := range prepared {
		pt := &prepared[i]
		item := batch[pt.reqIdx]
		if item.err != nil {
			pt.skip = true
			continue
		}
		if err := item.ctx.Err(); err != nil {
			item.err = err
			pt.skip = true
			continue
		}

		if pt.threadToken != "" {
			existingBound, _, bindErr := s.batchGetTraceCorrelation(item.ctx, pt.companyID, pt.scopedTraceKey, bs)
			if bindErr != nil {
				item.err = bindErr
				pt.skip = true
				continue
			}
			needJoin := true
			var resolvedThreadID string

			if validator, ok := s.threads.(otelTokenValidator); ok {
				claims, valErr := validator.ValidateInviteToken(pt.threadToken)
				if valErr != nil {
					if existingBound != "" {
						if pt.explicitThreadID != "" && pt.explicitThreadID != existingBound {
							item.rejected += int64(len(pt.spans))
							item.messages = append(item.messages, fmt.Sprintf("trace %s: threadify.thread_token conflicts with threadify.thread_id", pt.traceID))
							pt.skip = true
							continue
						}
						resolvedThreadID = existingBound
						needJoin = false
					} else {
						item.rejected += int64(len(pt.spans))
						item.messages = append(item.messages, fmt.Sprintf("trace %s: %v", pt.traceID, ErrInvalidThreadToken))
						pt.skip = true
						continue
					}
				} else {
					if pt.explicitThreadID != "" && pt.explicitThreadID != claims.ThreadID {
						item.rejected += int64(len(pt.spans))
						item.messages = append(item.messages, fmt.Sprintf("trace %s: threadify.thread_token conflicts with threadify.thread_id", pt.traceID))
						pt.skip = true
						continue
					}
					if claims.AccessLevel == domain.AccessLevelObserver {
						item.rejected += int64(len(pt.spans))
						item.messages = append(item.messages, fmt.Sprintf("trace %s: observer invitation token cannot be used for telemetry ingestion", pt.traceID))
						pt.skip = true
						continue
					}
					if existingBound != "" && existingBound != claims.ThreadID {
						item.rejected += int64(len(pt.spans))
						item.messages = append(item.messages, fmt.Sprintf("trace %s: correlation conflicts with the existing trace binding", pt.traceID))
						pt.skip = true
						continue
					}
				}
			}

			if needJoin {
				var joinErr error
				resolvedThreadID, joinErr = s.threads.JoinThreadForIngestion(item.ctx, pt.threadToken, pt.ownerID, pt.companyID)
				if joinErr != nil {
					if errors.Is(joinErr, ErrInvalidThreadToken) && existingBound != "" {
						if pt.explicitThreadID != "" && pt.explicitThreadID != existingBound {
							item.rejected += int64(len(pt.spans))
							item.messages = append(item.messages, fmt.Sprintf("trace %s: threadify.thread_token conflicts with threadify.thread_id", pt.traceID))
							pt.skip = true
							continue
						}
						resolvedThreadID = existingBound
					} else if isPermanentOTelError(joinErr) {
						item.rejected += int64(len(pt.spans))
						item.messages = append(item.messages, fmt.Sprintf("trace %s: %v", pt.traceID, joinErr))
						pt.skip = true
						continue
					} else {
						item.err = joinErr
						pt.skip = true
						continue
					}
				} else if pt.explicitThreadID != "" && pt.explicitThreadID != resolvedThreadID {
					item.rejected += int64(len(pt.spans))
					item.messages = append(item.messages, fmt.Sprintf("trace %s: threadify.thread_token conflicts with threadify.thread_id", pt.traceID))
					pt.skip = true
					continue
				}
				// Clear any stale pre-join access error cached for this thread.
				delete(bs.threadErrs, [3]string{pt.companyID, pt.ownerID, resolvedThreadID})
			}

			pt.descriptor.resourceAttrs["threadify.thread_id"] = &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: resolvedThreadID}}
			pt.explicitThreadID = resolvedThreadID
		}

		var (
			threadID  string
			thread    *domain.Thread
			completed bool
			rErr      error
		)
		if pt.ambiguousSplit {
			threadID, thread, completed, rErr = s.resolveAmbiguousGroupWithBatch(item.ctx, pt, bs)
		} else {
			threadID, thread, completed, rErr = s.resolveThreadWithBatchOptions(item.ctx, pt.ownerID, pt.companyID, pt.traceID, pt.descriptor, pt.traceStartedAt, pt.keyFromDirective, bs)
		}
		if rErr != nil {
			if isPermanentOTelError(rErr) {
				item.rejected += int64(len(pt.spans))
				item.messages = append(item.messages, fmt.Sprintf("trace %s: %v", pt.traceID, rErr))
			} else {
				item.err = rErr
			}
			pt.skip = true
			continue
		}
		pt.resolvedThreadID = threadID
		pt.resolvedThread = thread
		pt.traceCompleted = completed
	}

	// Phase D: Batch claim all retained spans across the entire flushed buffer in 1 SQL CTE.
	var preparedSpans []preparedOTelSpan
	var batchClaimInputs []domain.OTelSpanClaimInput
	var batchClaimIndices []int
	seenSpanInBatch := make(map[[3]string]bool)

	for tIdx := range prepared {
		pt := &prepared[tIdx]
		if pt.skip || batch[pt.reqIdx].err != nil {
			continue
		}
		for _, env := range pt.spans {
			spanID := hex.EncodeToString(env.span.GetSpanId())
			ps := preparedOTelSpan{
				traceIdx:       tIdx,
				spanID:         spanID,
				envelope:       env,
				traceCompleted: pt.traceCompleted,
			}
			dupKey := [3]string{pt.companyID, pt.scopedTraceKey, spanID}
			if seenSpanInBatch[dupKey] {
				ps.duplicate = true
				preparedSpans = append(preparedSpans, ps)
				continue
			}
			seenSpanInBatch[dupKey] = true

			tok := uuid.NewString()
			ps.claimToken = tok
			spanIdx := len(preparedSpans)
			preparedSpans = append(preparedSpans, ps)
			batchClaimInputs = append(batchClaimInputs, domain.OTelSpanClaimInput{
				CompanyID: pt.companyID,
				TraceID:   pt.scopedTraceKey,
				SpanID:    spanID,
				Token:     tok,
			})
			batchClaimIndices = append(batchClaimIndices, spanIdx)
		}
	}

	if len(batchClaimInputs) > 0 {
		outcomes, err := s.correlations.ClaimSpansBatch(batchCtx, batchClaimInputs)
		if err != nil {
			for _, item := range batch {
				if item.err == nil {
					item.err = err
				}
				close(item.done)
			}
			return
		}
		for i, outcome := range outcomes {
			ps := &preparedSpans[batchClaimIndices[i]]
			if outcome.AlreadyDone {
				ps.duplicate = true
				ps.claimToken = ""
			} else if outcome.Claimed {
				ps.claimedInBatch = true
				ps.traceCompleted = outcome.TraceCompleted
			} else {
				// Another concurrent flusher holds an active claim; fall back to polling for this span.
				ps.claimToken = ""
			}
		}
	}

	// Phase E: Record accepted spans (0 per-span LookupThreadForIngestion or thread_teams queries).
	var spansToComplete []domain.OTelSpanClaimInput
	var spansToRelease []domain.OTelSpanClaimInput
	traceRejectedCounts := make([]int64, len(prepared))

	for i := range preparedSpans {
		ps := &preparedSpans[i]
		pt := &prepared[ps.traceIdx]
		item := batch[pt.reqIdx]

		if item.err != nil {
			if ps.claimedInBatch && ps.claimToken != "" {
				spansToRelease = append(spansToRelease, domain.OTelSpanClaimInput{
					CompanyID: pt.companyID, TraceID: pt.scopedTraceKey, SpanID: ps.spanID, Token: ps.claimToken,
				})
			}
			continue
		}
		if ps.duplicate {
			continue
		}

		claimToken := ps.claimToken
		traceCompleted := ps.traceCompleted
		if !ps.claimedInBatch {
			var dup bool
			var cErr error
			claimToken, dup, traceCompleted, cErr = s.claimSpanAndCheckTrace(item.ctx, pt.companyID, pt.scopedTraceKey, ps.spanID)
			if cErr != nil {
				item.err = cErr
				continue
			}
			if dup {
				continue
			}
		}

		accepted, msg, recErr := s.recordClaimedSpan(item.ctx, pt, ps.spanID, ps.envelope, traceCompleted, bs)
		if recErr != nil {
			item.err = recErr
			spansToRelease = append(spansToRelease, domain.OTelSpanClaimInput{
				CompanyID: pt.companyID, TraceID: pt.scopedTraceKey, SpanID: ps.spanID, Token: claimToken,
			})
			continue
		}
		if !accepted {
			traceRejectedCounts[ps.traceIdx]++
			item.rejected++
			item.messages = append(item.messages, msg)
			spansToRelease = append(spansToRelease, domain.OTelSpanClaimInput{
				CompanyID: pt.companyID, TraceID: pt.scopedTraceKey, SpanID: ps.spanID, Token: claimToken,
			})
			continue
		}

		spansToComplete = append(spansToComplete, domain.OTelSpanClaimInput{
			CompanyID: pt.companyID, TraceID: pt.scopedTraceKey, SpanID: ps.spanID, Token: claimToken,
		})
	}

	// Phase F: Single batched span completion, single batched span release, trace completion, and coalesced filter count writes.
	if len(spansToRelease) > 0 {
		if err := s.correlations.ReleaseSpansBatch(batchCtx, spansToRelease); err != nil {
			s.logger.Warn("failed to batch release OTLP span claims", zap.Error(err))
		}
	}
	if len(spansToComplete) > 0 {
		if err := s.correlations.CompleteSpansBatch(batchCtx, spansToComplete); err != nil {
			for _, item := range batch {
				if item.err == nil {
					item.err = err
				}
			}
		}
	}

	// Compute trace completions per request for unrejected root/marked traces.
	for tIdx := range prepared {
		pt := &prepared[tIdx]
		if pt.skip || traceRejectedCounts[tIdx] > 0 || pt.explicitThreadID != "" || pt.threadToken != "" {
			continue
		}
		item := batch[pt.reqIdx]
		if item.err != nil {
			continue
		}
		var endedAt uint64
		for _, envelope := range pt.spans {
			if (pt.resolvedThreadID == correlatedThreadID(pt.companyID, pt.teamID, pt.isDefault, pt.traceID) && len(envelope.span.GetParentSpanId()) == 0) ||
				attributeString(keyValueMap(envelope.span.GetAttributes()), "threadify.run.complete") == "true" {
				if end := envelope.span.GetEndTimeUnixNano(); end > endedAt {
					endedAt = end
				}
			}
		}
		if endedAt != 0 {
			comps := perReqCompletions[pt.reqIdx]
			if previous := comps[pt.resolvedThreadID]; previous.endedAt < endedAt {
				comps[pt.resolvedThreadID] = otelCompletion{
					traceID: pt.traceID,
					endedAt: endedAt,
					thread:  pt.resolvedThread,
				}
			}
		}
	}

	for reqIdx, item := range batch {
		if item.err == nil && item.rejected == 0 {
			for threadID, completion := range perReqCompletions[reqIdx] {
				endedTime := time.Unix(0, int64(completion.endedAt)).UTC()
				var cErr error
				if ts, ok := s.threads.(*ThreadService); ok && completion.thread != nil {
					cErr = ts.completeTraceForIngestionWithThread(item.ctx, completion.thread, threadID, item.ownerID, item.companyID, completion.traceID, endedTime)
				} else {
					cErr = s.threads.CompleteTraceForIngestion(item.ctx, threadID, item.ownerID, item.companyID, completion.traceID, endedTime)
				}
				if cErr != nil {
					item.err = cErr
					break
				}
			}
		}

		if item.err == nil {
			resp := &collecttracepb.ExportTraceServiceResponse{}
			if item.rejected > 0 {
				resp.PartialSuccess = &collecttracepb.ExportTracePartialSuccess{
					RejectedSpans: item.rejected,
					ErrorMessage:  otelErrorMessage(item.messages),
				}
			}
			item.resp = resp
		}
	}

	// Flush coalesced per-team operation tallies (for BOTH unticked and ticked spans; attribute names only).
	for tbk, opMap := range batchTallies {
		deltas := make([]ingestion.TallyDelta, 0, len(opMap))
		for _, d := range opMap {
			deltas = append(deltas, *d)
		}
		if err := tbk.store.RecordTallies(batchCtx, tbk.companyID, tbk.teamID, deltas); err != nil {
			s.logger.Warn("record batched OTLP operation tallies", zap.Error(err))
		}
	}

	for _, item := range batch {
		close(item.done)
	}
}

func groupOTelSpans(req *collecttracepb.ExportTraceServiceRequest) (map[string][]otelSpanEnvelope, int64, []string) {
	groups := make(map[string][]otelSpanEnvelope)
	var rejected int64
	var messages []string
	if req == nil {
		return groups, 0, nil
	}

	for _, resourceSpans := range req.GetResourceSpans() {
		resourceAttrs := keyValueMap(resourceSpans.GetResource().GetAttributes())
		for _, scopeSpans := range resourceSpans.GetScopeSpans() {
			for _, span := range scopeSpans.GetSpans() {
				if err := validateOTelSpan(span); err != nil {
					rejected++
					messages = append(messages, err.Error())
					continue
				}

				traceID := hex.EncodeToString(span.GetTraceId())
				groups[traceID] = append(groups[traceID], otelSpanEnvelope{
					span:              span,
					resourceAttrs:     resourceAttrs,
					resourceSchemaURL: resourceSpans.GetSchemaUrl(),
					scope:             scopeSpans.GetScope(),
					scopeSchemaURL:    scopeSpans.GetSchemaUrl(),
				})
			}
		}
	}
	return groups, rejected, messages
}

func (s *OTelTraceService) resolveThread(
	ctx context.Context,
	ownerID, companyID, traceID string,
	descriptor otelSpanEnvelope,
	traceStartedAt uint64,
) (string, error) {
	id, _, _, err := s.resolveThreadWithBatch(ctx, ownerID, companyID, traceID, descriptor, traceStartedAt, nil)
	return id, err
}

func (s *OTelTraceService) resolveAmbiguousGroupWithBatch(
	ctx context.Context,
	pt *preparedOTelTrace,
	bs *otelFlushBatchState,
) (string, *domain.Thread, bool, error) {
	attrs := mergedAttributes(pt.descriptor.resourceAttrs, pt.descriptor.span.GetAttributes())
	contractAttr := attributeString(attrs, "threadify.contract")
	correlationID := pt.traceID
	if pt.threadKey != "" {
		correlationID = threadKeyCorrelationID(pt.threadKey)
	}
	id, th, err := s.resolveCorrelationWithBatch(ctx, pt.ownerID, pt.companyID, correlationID, pt.descriptor, pt.traceStartedAt, bs)
	if err != nil {
		return "", nil, false, err
	}
	if th == nil || contractAttr != "" {
		th, err = s.validateCorrelationWithBatch(ctx, id, pt.ownerID, pt.companyID, contractAttr, bs)
		if err != nil {
			return "", nil, false, err
		}
	}
	return id, th, false, nil
}

func (s *OTelTraceService) resolveThreadWithBatch(
	ctx context.Context,
	ownerID, companyID, traceID string,
	descriptor otelSpanEnvelope,
	traceStartedAt uint64,
	bs *otelFlushBatchState,
) (string, *domain.Thread, bool, error) {
	return s.resolveThreadWithBatchOptions(ctx, ownerID, companyID, traceID, descriptor, traceStartedAt, true, bs)
}

func (s *OTelTraceService) resolveThreadWithBatchOptions(
	ctx context.Context,
	ownerID, companyID, traceID string,
	descriptor otelSpanEnvelope,
	traceStartedAt uint64,
	keyFromDirective bool,
	bs *otelFlushBatchState,
) (string, *domain.Thread, bool, error) {
	teamID, isDefault, err := s.callerTeam(ctx, ownerID)
	if err != nil {
		return "", nil, false, err
	}
	scopedTraceKey := scopedCorrelationKey(teamID, isDefault, traceID)
	existing, completed, err := s.batchGetTraceCorrelation(ctx, companyID, scopedTraceKey, bs)
	if err != nil {
		return "", nil, false, err
	}

	attrs := mergedAttributes(descriptor.resourceAttrs, descriptor.span.GetAttributes())
	threadKey := attributeString(descriptor.resourceAttrs, "threadify.thread_key")
	explicitThreadID := strings.TrimSpace(attributeString(descriptor.resourceAttrs, "threadify.thread_id"))
	if explicitThreadID == "" {
		explicitThreadID = strings.TrimSpace(attributeString(attrs, "threadify.thread_id"))
	}
	// Existing internal targets keep precedence over advisory workflow references.
	if explicitThreadID != "" {
		threadKey = ""
	}
	correlationID := traceID
	if threadKey != "" {
		correlationID = threadKeyCorrelationID(threadKey)
	}
	contractAttr := attributeString(attrs, "threadify.contract")

	// A completed trace may resolve its existing binding for idempotent span
	// replays, but it must never create a new thread after correlation expiry.
	if completed && existing == "" {
		return "", nil, true, &permanentOTelError{err: errors.New("Cannot add steps to completed thread")}
	}
	if existing != "" {
		if explicitThreadID != "" && explicitThreadID != existing {
			return "", nil, completed, &permanentOTelError{err: errors.New("correlation conflicts with the existing trace binding")}
		}
		if threadKey != "" && existing != correlatedThreadID(companyID, teamID, isDefault, correlationID) {
			// If a row key attribute resolved to a different key in a later batch of the same trace,
			// treat it as an ambiguous multi-key trace: route this span to its own keyed thread without rebinding.
			if !keyFromDirective {
				id, th, err := s.resolveCorrelationWithBatch(ctx, ownerID, companyID, correlationID, descriptor, traceStartedAt, bs)
				if err != nil {
					return "", nil, false, err
				}
				if th == nil || contractAttr != "" {
					th, err = s.validateCorrelationWithBatch(ctx, id, ownerID, companyID, contractAttr, bs)
					if err != nil {
						return "", nil, false, err
					}
				}
				return id, th, false, nil
			}
			return "", nil, completed, &permanentOTelError{err: errors.New("correlation conflicts with the existing trace binding")}
		}
		th, err := s.validateCorrelationWithBatch(ctx, existing, ownerID, companyID, contractAttr, bs)
		return existing, th, completed, err
	}
	if explicitThreadID != "" {
		th, err := s.validateCorrelationWithBatch(ctx, explicitThreadID, ownerID, companyID, contractAttr, bs)
		if err != nil {
			return "", nil, completed, err
		}
		bound, err := s.bindTrace(ctx, companyID, scopedTraceKey, explicitThreadID)
		if err == nil {
			s.batchRecordBoundCorrelation(companyID, scopedTraceKey, bound, bs)
		}
		return bound, th, completed, err
	}
	// External references use a separate namespace and one creation lock across traces.
	if correlationID != traceID {
		id, th, err := s.resolveCorrelationWithBatch(ctx, ownerID, companyID, correlationID, descriptor, traceStartedAt, bs)
		if err != nil {
			return "", nil, completed, err
		}
		if th == nil || contractAttr != "" {
			th, err = s.validateCorrelationWithBatch(ctx, id, ownerID, companyID, contractAttr, bs)
			if err != nil {
				return "", nil, completed, err
			}
		}
		bound, err := s.bindTrace(ctx, companyID, scopedTraceKey, id)
		if err == nil {
			s.batchRecordBoundCorrelation(companyID, scopedTraceKey, bound, bs)
		}
		return bound, th, completed, err
	}
	id, th, err := s.resolveCorrelationWithBatch(ctx, ownerID, companyID, correlationID, descriptor, traceStartedAt, bs)
	return id, th, completed, err
}

// resolveCorrelation serializes creation across Engine replicas.
func (s *OTelTraceService) resolveCorrelation(ctx context.Context, ownerID, companyID, correlationID string, descriptor otelSpanEnvelope, traceStartedAt uint64) (string, error) {
	id, _, err := s.resolveCorrelationWithBatch(ctx, ownerID, companyID, correlationID, descriptor, traceStartedAt, nil)
	return id, err
}

func (s *OTelTraceService) resolveCorrelationWithBatch(
	ctx context.Context,
	ownerID, companyID, correlationID string,
	descriptor otelSpanEnvelope,
	traceStartedAt uint64,
	bs *otelFlushBatchState,
) (string, *domain.Thread, error) {
	teamID, isDefault, err := s.callerTeam(ctx, ownerID)
	if err != nil {
		return "", nil, err
	}
	scopedKey := scopedCorrelationKey(teamID, isDefault, correlationID)
	existing, _, err := s.batchGetTraceCorrelation(ctx, companyID, scopedKey, bs)
	if err != nil {
		return "", nil, err
	}
	if existing != "" {
		th, err := s.batchLookupThread(ctx, existing, ownerID, companyID, bs)
		if err != nil {
			return "", nil, err
		}
		return existing, th, nil
	}

	deadline := time.NewTimer(otelCorrelationWait)
	defer deadline.Stop()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	token := uuid.NewString()

	for {
		acquired, err := s.correlations.AcquireCreationLock(ctx, companyID, scopedKey, token)
		if err != nil {
			return "", nil, err
		}
		if acquired {
			id, th, err := s.createCorrelatedThreadWithBatch(ctx, ownerID, companyID, correlationID, token, descriptor, traceStartedAt, bs)
			if err == nil && id != "" {
				s.batchRecordBoundCorrelation(companyID, scopedKey, id, bs)
			}
			return id, th, err
		}

		select {
		case <-ctx.Done():
			return "", nil, ctx.Err()
		case <-deadline.C:
			return "", nil, errOTelCorrelationTimeout
		case <-ticker.C:
			existing, err := s.correlations.GetThreadID(ctx, companyID, scopedKey)
			if err != nil {
				return "", nil, err
			}
			if existing != "" {
				s.batchRecordBoundCorrelation(companyID, scopedKey, existing, bs)
				th, lErr := s.batchLookupThread(ctx, existing, ownerID, companyID, bs)
				if lErr != nil {
					return "", nil, lErr
				}
				return existing, th, nil
			}
		}
	}
}

func (s *OTelTraceService) createCorrelatedThreadWithBatch(
	ctx context.Context,
	ownerID, companyID, correlationID, token string,
	descriptor otelSpanEnvelope,
	traceStartedAt uint64,
	bs *otelFlushBatchState,
) (string, *domain.Thread, error) {
	teamID, isDefault, err := s.callerTeam(ctx, ownerID)
	if err != nil {
		return "", nil, err
	}
	scopedKey := scopedCorrelationKey(teamID, isDefault, correlationID)
	defer func() {
		releaseCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := s.correlations.ReleaseCreationLock(releaseCtx, companyID, scopedKey, token); err != nil {
			s.logger.Warn("failed to release OTLP trace creation lock", zap.String("trace_id", correlationID), zap.Error(err))
		}
	}()

	// Recheck under the distributed lock in case another request completed just
	// before this request acquired it.
	existing, err := s.correlations.GetThreadID(ctx, companyID, scopedKey)
	if err != nil {
		return "", nil, err
	}
	if existing != "" {
		s.batchRecordBoundCorrelation(companyID, scopedKey, existing, bs)
		th, lErr := s.batchLookupThread(ctx, existing, ownerID, companyID, bs)
		if lErr != nil {
			return "", nil, lErr
		}
		return existing, th, nil
	}

	attrs := mergedAttributes(descriptor.resourceAttrs, descriptor.span.GetAttributes())
	serviceName := otelServiceName(attrs, descriptor.scope)
	contractName := attributeString(attrs, "threadify.contract")
	role := attributeString(attrs, "threadify.role")
	if contractName != "" && role == "" {
		role = strings.TrimSuffix(serviceName, "-service")
		if role == "" || role == "unknown" {
			role = "participant"
		}
	}
	label := attributeString(attrs, "threadify.label")
	if label == "" {
		label = descriptor.span.GetName()
	}

	refs := otelRefs(attrs)
	refs["otel_trace_id"] = correlationID
	candidateThreadID := correlatedThreadID(companyID, teamID, isDefault, correlationID)
	// Recover the durable identity after correlation-cache expiry without recreating state.
	if strings.HasPrefix(correlationID, "ref:") {
		refs["threadify.thread_key"] = attributeString(descriptor.resourceAttrs, "threadify.thread_key")
		delete(refs, "otel_trace_id")
	}
	recoveredThread, lookupErr := s.validateCorrelationWithBatch(ctx, candidateThreadID, ownerID, companyID, contractName, bs)
	if lookupErr == nil {
		bound, bErr := s.bindTrace(ctx, companyID, scopedKey, candidateThreadID)
		if bErr == nil {
			s.batchRecordBoundCorrelation(companyID, scopedKey, bound, bs)
		}
		return bound, recoveredThread, bErr
	}
	if !errors.Is(lookupErr, shderrors.ErrThreadNotFound) {
		return "", nil, lookupErr
	}
	startedAt := otelTimestamp(traceStartedAt)
	tags := attributeStringSlice(attrs, "threadify.tags")
	resp := s.threads.StartThreadForIngestion(ctx, &domain.StartThreadCmd{
		Action:       ActionStartThread,
		ThreadID:     candidateThreadID,
		Label:        label,
		ContractName: contractName,
		Role:         role,
		ServiceName:  serviceName,
		StartedAt:    startedAt,
		Refs:         refs,
		Tags:         tags,
	}, ownerID, companyID)
	if bs != nil {
		delete(bs.threadErrs, [3]string{companyID, ownerID, candidateThreadID})
	}
	if resp == nil || resp.Status != StepStatusSuccess || resp.ThreadID == "" {
		// A previous process may have created the deterministic thread and exited
		// before publishing the correlation. Recover that thread before rejecting.
		if recTh, err := s.validateCorrelationWithBatch(ctx, candidateThreadID, ownerID, companyID, contractName, bs); err == nil {
			if winning, bindErr := s.correlations.BindOrGetThreadID(ctx, companyID, scopedKey, candidateThreadID); bindErr == nil && winning != "" {
				s.batchRecordBoundCorrelation(companyID, scopedKey, winning, bs)
				if winning != candidateThreadID {
					recTh, _ = s.batchLookupThread(ctx, winning, ownerID, companyID, bs)
				}
				return winning, recTh, nil
			}
		}
		message := "failed to start Threadify thread"
		if resp != nil && resp.Message != "" {
			message = resp.Message
		}
		if isPermanentOTelStartFailure(message) {
			return "", nil, &permanentOTelError{err: errors.New(message)}
		}
		return "", nil, errors.New(message)
	}

	createdTh, _ := s.batchLookupThread(ctx, resp.ThreadID, ownerID, companyID, bs)
	if createdTh != nil {
		s.batchStoreThread(companyID, ownerID, resp.ThreadID, createdTh, bs)
	}

	existing, err = s.correlations.BindOrGetThreadID(ctx, companyID, scopedKey, resp.ThreadID)
	if err != nil {
		return "", nil, err
	}
	if existing == "" {
		return "", nil, errors.New("trace correlation was not available after concurrent creation")
	}
	if existing != resp.ThreadID {
		s.logger.Warn("discarding concurrently-created OTLP thread correlation",
			zap.String("trace_id", correlationID),
			zap.String("created_thread_id", resp.ThreadID),
			zap.String("winning_thread_id", existing),
		)
		createdTh, _ = s.batchLookupThread(ctx, existing, ownerID, companyID, bs)
	}
	s.batchRecordBoundCorrelation(companyID, scopedKey, existing, bs)
	return existing, createdTh, nil
}

func (s *OTelTraceService) recordClaimedSpan(
	ctx context.Context,
	pt *preparedOTelTrace,
	spanID string,
	envelope otelSpanEnvelope,
	traceCompleted bool,
	bs *otelFlushBatchState,
) (bool, string, error) {
	if traceCompleted {
		return false, fmt.Sprintf("span %s: Cannot add steps to completed thread", spanID), nil
	}

	thread := pt.resolvedThread
	if thread == nil {
		var err error
		thread, err = s.batchLookupThread(ctx, pt.resolvedThreadID, pt.ownerID, pt.companyID, bs)
		if err != nil {
			if isPermanentOTelError(err) {
				return false, fmt.Sprintf("span %s: %v", spanID, err), nil
			}
			return false, "", err
		}
		pt.resolvedThread = thread
	}
	if err := writableThread(thread); err != nil {
		return false, fmt.Sprintf("span %s: %v", spanID, err), nil
	}

	span := envelope.span
	attrs := mergedAttributes(envelope.resourceAttrs, span.GetAttributes())
	// A row rename wins, then the default the list shows (code-set step name or
	// normalised operation). Without an operations store, fall back to the span.
	stepName := envelope.stepOverride
	if stepName == "" {
		stepName = envelope.defaultStep
	}
	if stepName == "" {
		stepName = attributeString(keyValueMap(span.GetAttributes()), "threadify.step_name")
	}
	if stepName == "" {
		stepName = span.GetName()
	}

	status := StepStatusSuccess
	if span.GetStatus().GetCode() == tracepb.Status_STATUS_CODE_ERROR {
		status = StepStatusFailed
	}

	refs := otelRefs(attrs)
	refs["otel_trace_id"] = pt.traceID
	if pt.resolvedThreadID != correlatedThreadID(pt.companyID, pt.teamID, pt.isDefault, pt.traceID) {
		delete(refs, "otel_trace_id")
	}
	cmd := &domain.RecordEventCmd{
		InvocationID:   attributeString(keyValueMap(span.GetAttributes()), "threadify.invocation_id"),
		Action:         ActionRecordThreadEvent,
		ThreadID:       pt.resolvedThreadID,
		StepName:       stepName,
		Type:           "otel_span",
		StartedAt:      otelTimestamp(span.GetStartTimeUnixNano()),
		FinishedAt:     otelTimestamp(span.GetEndTimeUnixNano()),
		Context:        otelContext(envelope.resourceAttrs, span.GetAttributes(), pt.traceID, spanID, span.GetParentSpanId()),
		Refs:           refs,
		Status:         status,
		ServiceName:    otelServiceName(attrs, envelope.scope),
		IdempotencyKey: "otel:" + pt.traceID + ":" + spanID,
		ThreadifyMetadata: map[string]interface{}{
			"message": span.GetStatus().GetMessage(),
			"otel": map[string]interface{}{
				"span_name":           span.GetName(),
				"explicit_step_name":  attributeString(keyValueMap(span.GetAttributes()), "threadify.step_name") != "",
				"trace_state":         span.GetTraceState(),
				"span_kind":           span.GetKind().String(),
				"status_description":  span.GetStatus().GetMessage(),
				"scope_name":          envelope.scope.GetName(),
				"scope_version":       envelope.scope.GetVersion(),
				"resource_schema_url": envelope.resourceSchemaURL,
				"scope_schema_url":    envelope.scopeSchemaURL,
			},
		},
		SubSteps: otelSubSteps(span),
	}

	resp := s.threads.RecordEventForIngestion(ctx, cmd, pt.ownerID, pt.companyID)
	if resp != nil && (resp.Status == StepStatusSuccess || resp.IsDuplicate) {
		return true, "", nil
	}
	message := "failed to record span"
	if resp != nil && resp.Message != "" {
		message = resp.Message
	}
	if resp != nil && (resp.Code == "step_not_allowed" || resp.Code == "unexpected_next_step") {
		return false, fmt.Sprintf("span %s: %s", spanID, message), nil
	}
	if !isPermanentOTelRecordFailure(message) {
		return false, "", fmt.Errorf("record span %s: %s", spanID, message)
	}
	return false, fmt.Sprintf("span %s: %s", spanID, message), nil
}

func isPermanentOTelStartFailure(message string) bool {
	return strings.HasPrefix(message, "Invalid request") ||
		strings.HasPrefix(message, "Not authenticated") ||
		strings.HasPrefix(message, "Invalid startedAt") ||
		strings.HasPrefix(message, "Role is required") ||
		strings.HasPrefix(message, "Role '")
}

func isPermanentOTelRecordFailure(message string) bool {
	permanentPrefixes := []string{
		"Invalid request",
		"Not authenticated",
		"Thread ID is required",
		"StepName is required",
		"Status is required",
		"StartedAt is required",
		"FinishedAt is required",
		"Context is required",
		"PAYLOAD_TOO_LARGE",
		"Thread not found",
		"Access denied",
		"invite_required",
		"Cannot add steps to completed thread",
		"Step '",
		"Step \"",
		"Thread must start with one of the entry points",
		"Step validation failed",
		"mapped step is not in this thread's contract version",
	}
	for _, prefix := range permanentPrefixes {
		if strings.HasPrefix(message, prefix) {
			return true
		}
	}
	return false
}

func (s *OTelTraceService) claimSpanAndCheckTrace(ctx context.Context, companyID, traceID, spanID string) (string, bool, bool, error) {
	deadline := time.NewTimer(otelCorrelationWait)
	defer deadline.Stop()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	token := uuid.NewString()

	for {
		alreadyDone, claimed, traceCompleted, err := s.correlations.ClaimSpanWithTraceCheck(ctx, companyID, traceID, spanID, token)
		if err != nil {
			return "", false, false, err
		}
		if alreadyDone {
			return "", true, false, nil
		}
		if claimed {
			return token, false, traceCompleted, nil
		}

		select {
		case <-ctx.Done():
			return "", false, false, ctx.Err()
		case <-deadline.C:
			return "", false, false, errors.New("timed out waiting for concurrent span ingestion")
		case <-ticker.C:
		}
	}
}

func validateOTelSpan(span *tracepb.Span) error {
	if span == nil {
		return errors.New("span is nil")
	}
	if !validOTelID(span.GetTraceId(), 16) {
		return errors.New("span has an invalid trace_id")
	}
	if !validOTelID(span.GetSpanId(), 8) {
		return errors.New("span has an invalid span_id")
	}
	if parent := span.GetParentSpanId(); len(parent) != 0 && !validOTelID(parent, 8) {
		return errors.New("span has an invalid parent_span_id")
	}
	if strings.TrimSpace(span.GetName()) == "" {
		return errors.New("span name is required")
	}
	if span.GetStartTimeUnixNano() == 0 || span.GetEndTimeUnixNano() == 0 || span.GetEndTimeUnixNano() < span.GetStartTimeUnixNano() {
		return errors.New("span has invalid start or end timestamps")
	}
	return nil
}

func validateTraceDirectives(spans []otelSpanEnvelope) error {
	keys := []string{"threadify.thread_id", "threadify.thread_token", "threadify.contract", "threadify.label", "threadify.role"}
	seen := make(map[string]string, len(keys)+1)
	for _, envelope := range spans {
		attrs := mergedAttributes(envelope.resourceAttrs, envelope.span.GetAttributes())
		for _, key := range keys {
			value := strings.TrimSpace(attributeString(attrs, key))
			if value == "" {
				continue
			}
			if previous, exists := seen[key]; exists && previous != value {
				return fmt.Errorf("conflicting %s values within one trace", key)
			}
			seen[key] = value
		}

		tagValue, hasTags := attrs["threadify.tags"]
		if !hasTags {
			continue
		}
		tags, err := parseAttributeStringSlice(tagValue)
		if err != nil {
			return fmt.Errorf("invalid threadify.tags: %w", err)
		}
		if len(tags) > 0 {
			canonicalTags := append([]string(nil), tags...)
			sort.Strings(canonicalTags)
			encoded, _ := json.Marshal(canonicalTags)
			value := string(encoded)
			if previous, exists := seen["threadify.tags"]; exists && previous != value {
				return errors.New("conflicting threadify.tags values within one trace")
			}
			seen["threadify.tags"] = value
		}
	}
	return nil
}

func validOTelID(value []byte, expectedLength int) bool {
	if len(value) != expectedLength {
		return false
	}
	for _, b := range value {
		if b != 0 {
			return true
		}
	}
	return false
}

func keyValueMap(values []*commonpb.KeyValue) map[string]*commonpb.AnyValue {
	result := make(map[string]*commonpb.AnyValue, len(values))
	for _, value := range values {
		if value != nil && value.GetKey() != "" {
			result[value.GetKey()] = value.GetValue()
		}
	}
	return result
}

func mergedAttributes(resource map[string]*commonpb.AnyValue, span []*commonpb.KeyValue) map[string]*commonpb.AnyValue {
	result := make(map[string]*commonpb.AnyValue, len(resource)+len(span))
	for key, value := range resource {
		result[key] = value
	}
	for key, value := range keyValueMap(span) {
		result[key] = value
	}
	return result
}

func attributeString(attrs map[string]*commonpb.AnyValue, key string) string {
	return anyValueString(attrs[key])
}

func attributeStringSlice(attrs map[string]*commonpb.AnyValue, key string) []string {
	result, _ := parseAttributeStringSlice(attrs[key])
	return result
}

func parseAttributeStringSlice(value *commonpb.AnyValue) ([]string, error) {
	if value == nil {
		return nil, errors.New("value must be a string or string array")
	}
	var candidates []string
	if array := value.GetArrayValue(); array != nil {
		result := make([]string, 0, len(array.GetValues()))
		for _, item := range array.GetValues() {
			if _, ok := item.GetValue().(*commonpb.AnyValue_StringValue); !ok {
				return nil, errors.New("array values must be strings")
			}
			if tag := strings.TrimSpace(anyValueString(item)); tag != "" {
				result = append(result, tag)
			}
		}
		candidates = result
	} else if _, ok := value.GetValue().(*commonpb.AnyValue_StringValue); ok {
		if tag := strings.TrimSpace(anyValueString(value)); tag != "" {
			candidates = []string{tag}
		}
	} else {
		return nil, errors.New("value must be a string or string array")
	}

	seen := make(map[string]struct{}, len(candidates))
	result := make([]string, 0, len(candidates))
	for _, tag := range candidates {
		if _, exists := seen[tag]; exists {
			continue
		}
		seen[tag] = struct{}{}
		result = append(result, tag)
	}
	return result, nil
}

func anyValueString(value *commonpb.AnyValue) string {
	if value == nil || value.GetValue() == nil {
		return ""
	}
	switch typed := value.GetValue().(type) {
	case *commonpb.AnyValue_StringValue:
		return typed.StringValue
	case *commonpb.AnyValue_BoolValue:
		return strconv.FormatBool(typed.BoolValue)
	case *commonpb.AnyValue_IntValue:
		return strconv.FormatInt(typed.IntValue, 10)
	case *commonpb.AnyValue_DoubleValue:
		return strconv.FormatFloat(typed.DoubleValue, 'g', -1, 64)
	case *commonpb.AnyValue_BytesValue:
		return base64.StdEncoding.EncodeToString(typed.BytesValue)
	case *commonpb.AnyValue_ArrayValue, *commonpb.AnyValue_KvlistValue:
		encoded, _ := json.Marshal(anyValueNative(value))
		return string(encoded)
	default:
		return ""
	}
}

func anyValueNative(value *commonpb.AnyValue) interface{} {
	if value == nil || value.GetValue() == nil {
		return nil
	}
	switch typed := value.GetValue().(type) {
	case *commonpb.AnyValue_StringValue:
		return typed.StringValue
	case *commonpb.AnyValue_BoolValue:
		return typed.BoolValue
	case *commonpb.AnyValue_IntValue:
		return typed.IntValue
	case *commonpb.AnyValue_DoubleValue:
		return typed.DoubleValue
	case *commonpb.AnyValue_BytesValue:
		return base64.StdEncoding.EncodeToString(typed.BytesValue)
	case *commonpb.AnyValue_ArrayValue:
		result := make([]interface{}, 0, len(typed.ArrayValue.GetValues()))
		for _, item := range typed.ArrayValue.GetValues() {
			result = append(result, anyValueNative(item))
		}
		return result
	case *commonpb.AnyValue_KvlistValue:
		result := make(map[string]interface{}, len(typed.KvlistValue.GetValues()))
		for _, item := range typed.KvlistValue.GetValues() {
			result[item.GetKey()] = anyValueNative(item.GetValue())
		}
		return result
	default:
		return nil
	}
}

func otelRefs(attrs map[string]*commonpb.AnyValue) map[string]string {
	refs := make(map[string]string)
	for key, value := range attrs {
		if strings.HasPrefix(key, "threadify.ref.") {
			refKey := strings.TrimPrefix(key, "threadify.ref.")
			refValue := anyValueString(value)
			if refKey != "" && refKey != "threadify.thread_key" && refValue != "" {
				refs[refKey] = refValue
			}
		}
	}
	return refs
}

func otelContext(resourceAttrs map[string]*commonpb.AnyValue, spanAttrs []*commonpb.KeyValue, traceID, spanID string, parentSpanID []byte) map[string]string {
	spanAttrMap := keyValueMap(spanAttrs)
	contextData := make(map[string]string, len(resourceAttrs)+len(spanAttrMap)+3)
	applyOTelContextLayer(contextData, resourceAttrs)
	applyOTelContextLayer(contextData, spanAttrMap)
	contextData["otel.trace_id"] = traceID
	contextData["otel.span_id"] = spanID
	if len(parentSpanID) > 0 {
		contextData["otel.parent_span_id"] = hex.EncodeToString(parentSpanID)
	}
	return contextData
}

func applyOTelContextLayer(destination map[string]string, attrs map[string]*commonpb.AnyValue) {
	// Ordinary keys are applied first; explicit threadify.context.* aliases win
	// deterministically within each resource/span layer.
	for key, value := range attrs {
		if isThreadifyDirective(key) || strings.HasPrefix(key, "threadify.ref.") || strings.HasPrefix(key, "threadify.context.") {
			continue
		}
		destination[key] = anyValueString(value)
	}
	for key, value := range attrs {
		if !strings.HasPrefix(key, "threadify.context.") {
			continue
		}
		contextKey := strings.TrimPrefix(key, "threadify.context.")
		if contextKey != "" {
			destination[contextKey] = anyValueString(value)
		}
	}
}

func isThreadifyDirective(key string) bool {
	switch key {
	case "threadify.thread_key", "threadify.thread_id", "threadify.thread_token", "threadify.contract", "threadify.label", "threadify.step_name",
		"threadify.role", "threadify.service", "threadify.tags", "threadify.invocation_id":
		return true
	default:
		return false
	}
}

func otelServiceName(attrs map[string]*commonpb.AnyValue, scope *commonpb.InstrumentationScope) string {
	if serviceName := attributeString(attrs, "threadify.service"); serviceName != "" {
		return serviceName
	}
	if serviceName := attributeString(attrs, "service.name"); serviceName != "" {
		return serviceName
	}
	if scope != nil && scope.GetName() != "" {
		return scope.GetName()
	}
	return "unknown"
}

func otelSubSteps(span *tracepb.Span) []domain.SubStepCmd {
	result := make([]domain.SubStepCmd, 0, len(span.GetEvents()))
	for _, event := range span.GetEvents() {
		if event == nil || strings.TrimSpace(event.GetName()) == "" {
			continue
		}
		recordedAt := event.GetTimeUnixNano()
		if recordedAt == 0 {
			recordedAt = span.GetEndTimeUnixNano()
		}
		payload := make(map[string]interface{}, len(event.GetAttributes()))
		for key, value := range keyValueMap(event.GetAttributes()) {
			payload[key] = anyValueNative(value)
		}
		result = append(result, domain.SubStepCmd{
			Name:       event.GetName(),
			Status:     StepStatusSuccess,
			Payload:    payload,
			RecordedAt: otelTimestamp(recordedAt),
		})
	}
	return result
}

func otelTimestamp(nanos uint64) string {
	seconds := nanos / uint64(time.Second)
	remainder := nanos % uint64(time.Second)
	return time.Unix(int64(seconds), int64(remainder)).UTC().Format(time.RFC3339Nano)
}

func otelErrorMessage(messages []string) string {
	if len(messages) == 0 {
		return "one or more spans were rejected"
	}
	seen := make(map[string]struct{}, len(messages))
	unique := make([]string, 0, len(messages))
	for _, message := range messages {
		if _, exists := seen[message]; exists {
			continue
		}
		seen[message] = struct{}{}
		unique = append(unique, message)
	}
	result := strings.Join(unique, "; ")
	if len(result) > 1024 {
		return result[:1021] + "..."
	}
	return result
}
