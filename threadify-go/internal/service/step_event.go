package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/threadify/engine/internal/config"
	"github.com/threadify/engine/internal/domain"
	natsrepo "github.com/threadify/engine/internal/repository/nats"
	"github.com/threadify/engine/internal/repository/postgres"
	"github.com/threadify/engine/pkg/ledger"
	"go.uber.org/zap"
)

type StepEventService struct {
	hashStore     domain.ThreadHashStore
	threadRepo    domain.ThreadRepository
	natsPublisher *natsrepo.ArchivalPublisher
	config        *config.Config
	logger        *zap.Logger
}

// NewStepEventService creates a StepEventService backed by a transactional
// ThreadHashStore (PostgreSQL).
func NewStepEventService(
	hashStore domain.ThreadHashStore,
	threadRepo domain.ThreadRepository,
	natsPublisher *natsrepo.ArchivalPublisher,
	cfg *config.Config,
	logger *zap.Logger,
) *StepEventService {
	return &StepEventService{
		hashStore:     hashStore,
		threadRepo:    threadRepo,
		natsPublisher: natsPublisher,
		config:        cfg,
		logger:        logger,
	}
}

// Start is a no-op for direct write mode.
func (ses *StepEventService) Start() error { return nil }

// Stop is a no-op for direct write mode.
func (ses *StepEventService) Stop() error { return nil }

func (ses *StepEventService) RecordStepEventDirect(ctx context.Context, event domain.StepEvent, ownerID, serviceName string, subSteps []domain.SubStepCmd) error {
	if err := ses.validateStepEvent(event); err != nil {
		return fmt.Errorf("invalid step data: %w", err)
	}

	if event.ContentHash == "" && len(event.Context) > 0 {
		event.ContentHash = ledger.ContentHash(event.ContextJSON())
	}

	if event.IdempotencyKey == "" {
		event.IdempotencyKey = event.StepID
	}
	hashResult, err := ses.commitStepEvent(ctx, event, ownerID, serviceName)
	if err != nil {
		return err
	}

	if ses.natsPublisher != nil {
		natsCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		if err := ses.natsPublisher.PublishActivityLog(natsCtx, ses.createActivityEvent(hashResult, event, ownerID, serviceName)); err != nil {
			ses.logger.Error("nats_publish failed", zap.String("step_id", event.StepID), zap.Error(err))
		}
		cancel()

		if len(subSteps) > 0 {
			if err := ses.processSubSteps(ctx, event.ThreadID, event.StepID, subSteps); err != nil {
				ses.logger.Error("sub-steps processing failed",
					zap.String("thread_id", event.ThreadID),
					zap.String("step_id", event.StepID),
					zap.Error(err),
				)
			}
		}
	}

	return nil
}

func (ses *StepEventService) processSubSteps(ctx context.Context, threadID, stepID string, subSteps []domain.SubStepCmd) error {
	pubCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	events := make([]map[string]interface{}, 0, len(subSteps))
	for _, ss := range subSteps {
		recordedAt, err := time.Parse(time.RFC3339, ss.RecordedAt)
		if err != nil {
			return fmt.Errorf("invalid sub-step recordedAt %q: %w", ss.RecordedAt, err)
		}
		events = append(events, map[string]interface{}{
			"threadId":   threadID,
			"stepId":     stepID,
			"name":       ss.Name,
			"status":     ss.Status,
			"payload":    ss.Payload,
			"recordedAt": recordedAt.Format(time.RFC3339Nano),
		})
	}

	return ses.natsPublisher.PublishActivityLog(pubCtx, map[string]interface{}{
		"type":     "substeps_batch",
		"threadId": threadID,
		"stepId":   stepID,
		"substeps": events,
	})
}

type HashResult struct {
	OldHash  string
	NewHash  string
	ThreadID string
}

func (ses *StepEventService) commitStepEvent(ctx context.Context, event domain.StepEvent, ownerID, serviceName string) (*HashResult, error) {
	if ses.hashStore == nil {
		ses.logger.Error("thread hash store not configured")
		return nil, ErrFailedToProcessStep
	}

	computeFn := func(oldHash string) (string, error) {
		return ledger.StepHash(ledger.StepHashInput{
			PrevHash:     oldHash,
			ThreadID:     event.ThreadID,
			StepUUID:     event.StepID,
			StepName:     event.StepName,
			Status:       event.Status,
			Actor:        ownerID,
			ActorService: serviceName,
			ContentHash:  event.ContentHash,
			RecordedAt:   event.Timestamp,
		}), nil
	}

	oldHash, newHash, err := ses.hashStore.CommitStepEvent(ctx, event, ownerID, ledger.HashVersion, computeFn)
	if err != nil {
		if errors.Is(err, postgres.ErrDuplicateStep) || errors.Is(err, postgres.ErrWaitUnknownInvocation) || errors.Is(err, postgres.ErrWaitInvocationUnavailable) {
			return nil, err
		}
		ses.logger.Error("advance hash failed", zap.String("thread_id", event.ThreadID), zap.Error(err))
		return nil, sanitizeError(err)
	}
	return &HashResult{OldHash: oldHash, NewHash: newHash, ThreadID: event.ThreadID}, nil
}

func (ses *StepEventService) createActivityEvent(hashResult *HashResult, event domain.StepEvent, ownerID, serviceName string) map[string]interface{} {
	activityValues := map[string]interface{}{
		"type":            "step_recorded",
		"threadId":        event.ThreadID,
		"stepId":          fmt.Sprintf("%s:%s", event.StepName, event.IdempotencyKey),
		"step_uuid":       event.StepID,
		"step_name":       event.StepName,
		"idempotency_key": event.IdempotencyKey,
		"contentHash":     event.ContentHash,
		"timestamp":       event.Timestamp.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano),
		"context":         event.ContextJSON(),
		"actor":           ownerID,
		"actorService":    serviceName,
		"status":          event.Status,
		"hash":            hashResult.NewHash,
		"prevHash":        hashResult.OldHash,
		"startedAt":       event.StartedAt,
		"finishedAt":      event.FinishedAt,
	}

	// Add metadata if present (marshal to JSON string)
	if event.Metadata != nil && len(event.Metadata) > 0 {
		if metadataBytes, err := json.Marshal(event.Metadata); err == nil {
			activityValues["metadata"] = string(metadataBytes)
		}
	}

	return activityValues
}

func (ses *StepEventService) validateStepEvent(event domain.StepEvent) error {
	if event.StepID == "" {
		return ErrStepIdRequired
	}
	if event.ThreadID == "" {
		return ErrThreadIdRequired
	}
	if event.Context == nil {
		return ErrContextRequired
	}
	return nil
}
