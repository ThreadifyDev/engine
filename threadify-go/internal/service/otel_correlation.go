package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/threadify/engine/internal/domain"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	sharedauth "threadify-go/shared/auth"
	shderrors "threadify-go/shared/errors"
	"threadify-go/shared/teams"
)

type otelWorkflowOption struct{}

// WithOTelWorkflowRunID controls only the workflow fallback, never explicit references.
func WithOTelWorkflowRunID(ctx context.Context, enabled bool) context.Context {
	return context.WithValue(ctx, otelWorkflowOption{}, enabled)
}

// OTelUseWorkflowRunID defaults to enabled for existing exporter configurations.
func OTelUseWorkflowRunID(ctx context.Context) bool {
	enabled, ok := ctx.Value(otelWorkflowOption{}).(bool)
	return !ok || enabled
}

// threadKeyCorrelationID keeps arbitrary caller references out of trace-ID and correlation key namespaces.
func threadKeyCorrelationID(ref string) string {
	sum := sha256.Sum256([]byte(ref))
	return "ref:" + hex.EncodeToString(sum[:])
}

// Default team keeps the legacy input so existing keyed threads and trace IDs don't move.
// Tombstoned-keyed-thread handling (plans/thread-delete.md) hooks in next to this derivation.
func correlatedThreadID(companyID, teamID string, defaultTeam bool, correlationID string) string {
	input := companyID + ":" + correlationID
	if !defaultTeam && teamID != "" {
		input = companyID + ":team:" + teamID + ":" + correlationID
	}
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte(input)).String()
}

// scopedCorrelationKey namespaces otel_trace_correlations and otel_span_states rows per team
// while keeping Default team's legacy key format for zero-downtime upgrades.
func scopedCorrelationKey(teamID string, defaultTeam bool, correlationID string) string {
	if defaultTeam || teamID == "" {
		return correlationID
	}
	return "team:" + teamID + ":" + correlationID
}

// callerTeamWithQuerier resolves the caller's active team from auth context or
// DB lookup. Legacy callers and unit tests without team context default to
// Default team when no team row exists (teams.ErrNotFound), while unexpected DB
// errors are propagated rather than failing open.
func callerTeamWithQuerier(ctx context.Context, q teams.Querier, ownerID string) (teamID string, isDefault bool, err error) {
	if tid := sharedauth.CallerTeamID(ctx); tid != "" {
		isDef, _ := ctx.Value(sharedauth.CtxIsDefaultTeam).(bool)
		return tid, isDef, nil
	}
	if ownerID != "" {
		var (
			tid   string
			isDef bool
		)
		if q != nil {
			tid, isDef, err = teams.PrincipalTeam(ctx, q, ownerID)
		} else {
			tid, isDef, err = sharedauth.PrincipalTeam(ctx, ownerID)
		}
		if err == nil && tid != "" {
			return tid, isDef, nil
		}
		if err != nil && !errors.Is(err, teams.ErrNotFound) {
			return "", false, err
		}
	}
	return "", true, nil
}

func (s *OTelTraceService) callerTeam(ctx context.Context, ownerID string) (string, bool, error) {
	var q teams.Querier
	if ts, ok := s.threads.(*ThreadService); ok && ts.dbPool != nil {
		q = ts.dbPool
	}
	return callerTeamWithQuerier(ctx, q, ownerID)
}

// threadKeyForTrace resolves a single authoritative reference before any writes.
func threadKeyForTrace(spans []otelSpanEnvelope, useWorkflow bool) (string, error) {
	keys := []string{"threadify.thread_key"}
	if useWorkflow {
		keys = append(keys, "workflow.run_id")
	}
	for _, key := range keys {
		selected := ""
		for _, envelope := range spans {
			attrs := mergedAttributes(envelope.resourceAttrs, envelope.span.GetAttributes())
			value, exists := attrs[key]
			if !exists {
				continue
			}
			text, ok := value.GetValue().(*commonpb.AnyValue_StringValue)
			if !ok {
				return "", fmt.Errorf("%s must be a string", key)
			}
			ref := strings.TrimSpace(text.StringValue)
			if len(ref) > 1024 {
				return "", fmt.Errorf("%s exceeds 1024 bytes", key)
			}
			if ref == "" {
				if key == "threadify.thread_key" {
					return "", errors.New("threadKey must be a non-empty string")
				}
				continue
			}
			if selected != "" && selected != ref {
				return "", fmt.Errorf("conflicting %s values within one trace", key)
			}
			selected = ref
		}
		if selected != "" {
			return selected, nil
		}
	}
	return "", nil
}

// bindTrace never silently moves an already accepted trace to another thread.
func (s *OTelTraceService) bindTrace(ctx context.Context, companyID, scopedKey, threadID string) (string, error) {
	set, err := s.correlations.SetThreadIDIfAbsent(ctx, companyID, scopedKey, threadID)
	if err != nil {
		return "", err
	}
	if !set {
		existing, err := s.correlations.GetThreadID(ctx, companyID, scopedKey)
		if err != nil {
			return "", err
		}
		if existing != threadID {
			return "", &permanentOTelError{err: errors.New("correlation conflicts with the existing trace binding")}
		}
	}
	return threadID, nil
}

// validateCorrelation checks authorization and the persisted contract, including after restarts.
// Writability is enforced by the write paths (recordEvent, HandleAddRefs) so that
// idempotent span replays can still be recognized on terminal threads.
func (s *OTelTraceService) validateCorrelation(ctx context.Context, id, owner, company, contract string) error {
	thread, err := s.threads.LookupThreadForIngestion(ctx, id, owner, company)
	if err != nil {
		return err
	}
	if contract != "" {
		name, version := parseContractIdentifier(contract)
		if thread.ContractName != name || (version > 0 && (thread.ContractVersion == nil || *thread.ContractVersion != version)) {
			return &permanentOTelError{err: errors.New("contract conflicts with the existing thread binding")}
		}
	}
	return nil
}

// Terminal threads retain their key permanently and never accept further steps.
func writableThread(thread *domain.Thread) error {
	switch thread.Status {
	case domain.ThreadStatusCompleted, domain.ThreadStatusCancelled, domain.ThreadStatusClosed, domain.ThreadStatusFailed:
		return fmt.Errorf("Cannot add steps to %s thread", thread.Status)
	default:
		return nil
	}
}

func validateThreadKeyRefs(thread *domain.Thread, refs map[string]string) error {
	if key, supplied := refs["threadify.thread_key"]; supplied && key != thread.Refs["threadify.thread_key"] {
		return errors.New("threadKey cannot be changed through refs")
	}
	return nil
}

// hasExistingThreadAccessRow checks raw thread_access presence INCLUDING revoked
// rows so auto-grant can never escalate an observer or resurrect a revoked principal.
func (s *ThreadService) hasExistingThreadAccessRow(ctx context.Context, threadID, userID string) (bool, error) {
	if s.dbPool != nil {
		var exists bool
		err := s.dbPool.QueryRow(ctx,
			`SELECT EXISTS(SELECT 1 FROM thread_access WHERE thread_id = $1 AND user_id = $2)`,
			threadID, userID,
		).Scan(&exists)
		return exists, err
	}
	if s.accessRepo != nil {
		all, err := s.accessRepo.GetAllAccess(ctx, threadID)
		if err != nil {
			return false, err
		}
		if _, exists := all[userID]; exists {
			return true, nil
		}
	}
	return false, nil
}

// LookupThreadForIngestion preserves storage failures instead of treating outages as permission to recreate.
func (s *ThreadService) LookupThreadForIngestion(ctx context.Context, id, owner, company string) (*domain.Thread, error) {
	thread, err := s.repo.Get(ctx, id)
	if err != nil {
		if errors.Is(err, domain.ErrThreadTerminal) {
			return nil, &permanentOTelError{err: errors.New("Cannot add steps to completed thread")}
		}
		return nil, err
	}
	if thread == nil {
		return nil, shderrors.ErrThreadNotFound
	}
	if thread.CompanyID != company {
		return nil, &permanentOTelError{err: shderrors.ErrAccessDenied}
	}
	allowed, err := s.accessService.CheckThreadAccess(ctx, id, owner, "thread.write.*", thread)
	if err != nil {
		return nil, err
	}
	if allowed {
		inTeam, checked, teamErr := s.threadHasCallerTeam(ctx, id, owner)
		if teamErr != nil {
			return nil, teamErr
		}
		if checked && !inTeam {
			return nil, &permanentOTelError{err: ErrInviteRequired}
		}
		return thread, nil
	}

	// Never escalate an existing grant (e.g. observer) or resurrect a revoked principal.
	hasAccessRow, accErr := s.hasExistingThreadAccessRow(ctx, id, owner)
	if accErr != nil {
		return nil, accErr
	}
	if hasAccessRow {
		return nil, &permanentOTelError{err: shderrors.ErrAccessDenied}
	}

	// Only write-eligible teams (excluding joined_observer/joined_external) may auto-grant peers.
	inWriteTeam, checked, teamErr := s.threadHasCallerWriteTeam(ctx, id, owner)
	if teamErr != nil {
		return nil, teamErr
	}
	if checked && !inWriteTeam {
		return nil, &permanentOTelError{err: ErrInviteRequired}
	}
	if checked && inWriteTeam {
		if err := writableThread(thread); err != nil {
			return nil, &permanentOTelError{err: err}
		}
		if err := s.autoGrantTeamParticipant(ctx, id, owner, company); err != nil {
			return nil, err
		}
		return thread, nil
	}
	return nil, &permanentOTelError{err: shderrors.ErrAccessDenied}
}

// autoGrantTeamParticipant grants participant write access to a peer principal
// in the same team so service accounts in one team seamlessly share keyed and
// OTel threads. Falls back to an owner-suffixed role when "participant" is
// already claimed in thread_role_assignments.
func (s *ThreadService) autoGrantTeamParticipant(ctx context.Context, threadID, owner, company string) error {
	grant := func(role string) error {
		if s.scopeResolver != nil && s.activityRepo != nil && s.connectionMgr != nil {
			participant := domain.AccessLevelParticipant
			return s.GrantOrUpdateThreadAccess(threadID, owner, role, company, false, &participant)
		}
		return s.accessService.GrantOrUpdateAccess(ctx, threadID, owner, []string{role}, domain.AccessLevelParticipant, company)
	}
	err := grant(domain.AccessLevelParticipant)
	if err != nil && strings.Contains(err.Error(), "ROLE_ALREADY_ASSIGNED") {
		err = grant(domain.AccessLevelParticipant + ":" + owner)
	}
	return err
}

// startSDKThread adapts the reserved SDK reference to the same atomic OTLP resolver.
func (s *OTelTraceService) startSDKThread(ctx context.Context, req *domain.StartThreadCmd, owner, company string) *domain.StartThreadResponse {
	fail := func(err error) *domain.StartThreadResponse {
		resp := &domain.StartThreadResponse{Action: ActionStartThread, Status: StepStatusError, Message: err.Error()}
		if errors.Is(err, ErrInviteRequired) {
			resp.Code = "invite_required"
		}
		return resp
	}
	attrs := map[string]*commonpb.AnyValue{}
	serviceName := req.ServiceName
	if serviceName == "" {
		serviceName = req.Refs["serviceName"]
	}
	for key, value := range map[string]string{"threadify.contract": req.ContractName, "threadify.role": req.Role, "threadify.label": StartThreadLabel(req), "threadify.service": serviceName} {
		attrs[key] = &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: value}}
	}
	key := req.ThreadKey
	if key == "" {
		key = req.Refs["threadify.thread_key"]
	}
	if key != "" || req.Action == "thread" {
		attrs["threadify.thread_key"] = &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: key}}
	}
	if len(req.Tags) > 0 {
		values := make([]*commonpb.AnyValue, 0, len(req.Tags))
		for _, tag := range req.Tags {
			values = append(values, &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: tag}})
		}
		attrs["threadify.tags"] = &commonpb.AnyValue{Value: &commonpb.AnyValue_ArrayValue{ArrayValue: &commonpb.ArrayValue{Values: values}}}
	}
	envelope := otelSpanEnvelope{resourceAttrs: attrs, span: &tracepb.Span{Name: StartThreadLabel(req)}}
	ref, err := threadKeyForTrace([]otelSpanEnvelope{envelope}, true)
	if err != nil {
		return fail(err)
	}
	if ref != "" {
		attrs["threadify.thread_key"] = &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: ref}}
	}
	for key, value := range req.Refs {
		if key != "threadify.thread_key" && key != "otel_trace_id" {
			attrs["threadify.ref."+key] = &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: value}}
		}
	}
	teamID, isDefault, err := s.callerTeam(ctx, owner)
	if err != nil {
		return fail(err)
	}
	traceID := req.Refs["otel_trace_id"]
	var id string
	if traceID == "" && ref != "" {
		id, err = s.resolveCorrelation(ctx, owner, company, threadKeyCorrelationID(ref), envelope, uint64(time.Now().UnixNano()))
	} else {
		raw, decodeErr := hex.DecodeString(traceID)
		if decodeErr != nil || !validOTelID(raw, 16) {
			return fail(errors.New("correlated SDK start requires a threadKey or valid otel_trace_id"))
		}
		id, err = s.resolveThread(ctx, owner, company, traceID, envelope, uint64(time.Now().UnixNano()))
	}
	if err != nil {
		return fail(err)
	}
	if traceID != "" {
		completed, err := s.correlations.IsTraceCompleted(ctx, company, scopedCorrelationKey(teamID, isDefault, traceID))
		if err != nil {
			return fail(err)
		}
		if completed {
			return fail(errors.New("Cannot add steps to completed thread"))
		}
	}
	if err := s.validateCorrelation(ctx, id, owner, company, req.ContractName); err != nil {
		return fail(err)
	}
	thread, err := s.threads.LookupThreadForIngestion(ctx, id, owner, company)
	if err != nil {
		return fail(err)
	}
	if err := writableThread(thread); err != nil {
		return fail(err)
	}
	if ref == "" {
		ref = thread.Refs["threadify.thread_key"]
	}
	return &domain.StartThreadResponse{
		Action: ActionStartThread, Status: StepStatusSuccess, ThreadID: id, ThreadKey: ref,
		Label: thread.Label, ContractID: thread.ContractID, ContractName: thread.ContractName,
		ContractVersion: thread.ContractVersion, Refs: thread.Refs, Tags: thread.Tags,
	}
}
