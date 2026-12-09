package service

import (
	"context"
	"fmt"
	"time"

	shderrors "threadify-go/shared/errors"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/repository/postgres"
)

// Only engine-created, contract-free telemetry threads participate in automatic
// trace completion. Explicit workflow targets retain
// their existing lifecycle and terminal-write protections.
func isOwnedOTelThread(thread *domain.Thread, companyID, teamID string, defaultTeam bool, traceID string) bool {
	if traceID == "" || thread.CompanyID != companyID || thread.ContractName != "" || (thread.ContractID != nil && *thread.ContractID != "") {
		return false
	}
	// Shared work remains open until the exporter explicitly marks the run complete.
	ref := thread.Refs["threadify.thread_key"]
	if ref != "" {
		return thread.ID == correlatedThreadID(companyID, teamID, defaultTeam, threadKeyCorrelationID(ref))
	}
	return thread.Refs["otel_trace_id"] == traceID && thread.ID == correlatedThreadID(companyID, teamID, defaultTeam, traceID)
}

// CompleteTraceForIngestion records execution completion, not business success.
// The completed root/marked span remains the hashed audit evidence. Publishing
// a full snapshot makes persistence safe even when initial archival is delayed.
// Repeating the snapshot is harmless and repairs interrupted publication/cache
// updates; a terminal cache entry must not suppress a persistence retry.
type repoOTelThreadAndTraceCompleter interface {
	CompleteOTelThreadAndTrace(ctx context.Context, threadID, companyID, scopedTraceKey string, mapTTL time.Duration, timestamp time.Time) error
}

func (s *ThreadService) CompleteTraceForIngestion(ctx context.Context, threadID, ownerID, companyID, traceID string, endedAt time.Time) error {
	return s.completeTraceForIngestionWithThread(ctx, nil, threadID, ownerID, companyID, traceID, endedAt)
}

func (s *ThreadService) completeTraceForIngestionWithThread(ctx context.Context, preloaded *domain.Thread, threadID, ownerID, companyID, traceID string, endedAt time.Time) error {
	thread := preloaded
	if thread == nil {
		var err error
		thread, err = s.repo.Get(ctx, threadID, domain.ThreadReadOptions{WriteBack: true})
		if err != nil {
			return shderrors.ErrThreadNotFound
		}
		if thread.CompanyID != companyID {
			return shderrors.ErrAccessDenied
		}
		hasAccess, err := s.accessService.CheckThreadAccess(ctx, threadID, ownerID, "thread.write.*", thread)
		if err != nil || !hasAccess {
			return shderrors.ErrAccessDenied
		}
	} else if thread.CompanyID != companyID {
		return shderrors.ErrAccessDenied
	}
	teamID, isDefault, err := s.callerTeam(ctx, ownerID)
	if err != nil {
		return err
	}
	if !isOwnedOTelThread(thread, companyID, teamID, isDefault, traceID) ||
		(thread.Status != domain.ThreadStatusActive && thread.Status != domain.ThreadStatusCompleted) {
		return nil
	}
	if s.natsArchivalPublisher == nil {
		return fmt.Errorf("OTEL completion persistence is unavailable")
	}
	if thread.CompletedAt != nil {
		endedAt = *thread.CompletedAt
	}
	if err := s.natsArchivalPublisher.PublishThreadMetadata(ctx, map[string]interface{}{
		"action":   "otel_completed",
		"threadId": threadID, "companyId": companyID, "ownerId": thread.OwnerID,
		"label": thread.Label, "contractVersion": "0", "error": thread.Error,
		"status":      domain.ThreadStatusCompleted.String(),
		"startedAt":   thread.StartedAt.Format(time.RFC3339Nano),
		"completedAt": endedAt.Format(time.RFC3339Nano),
	}); err != nil {
		return fmt.Errorf("persist OTEL completion: %w", err)
	}
	scopedKey := scopedCorrelationKey(teamID, isDefault, traceID)
	if s.otelTrace != nil {
		if _, isPGCorr := s.otelTrace.correlations.(*postgres.LiveOTelTraceRepository); isPGCorr {
			if completer, ok := s.repo.(repoOTelThreadAndTraceCompleter); ok {
				if err := completer.CompleteOTelThreadAndTrace(ctx, threadID, companyID, scopedKey, 24*time.Hour, endedAt); err != nil {
					return err
				}
				s.cacheManager.ClearThreadCache(threadID)
				return nil
			}
		}
	}
	if err := s.repo.UpdateThreadStatus(ctx, threadID, domain.ThreadStatusCompleted, endedAt); err != nil {
		return err
	}
	if s.otelTrace != nil {
		if err := s.otelTrace.correlations.MarkTraceCompleted(ctx, companyID, scopedKey); err != nil {
			return err
		}
	}
	s.cacheManager.ClearThreadCache(threadID)
	return nil
}
