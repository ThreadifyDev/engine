package service

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"time"

	"github.com/threadify/engine/internal/config"
	"github.com/threadify/engine/internal/domain"
	natsrepo "github.com/threadify/engine/internal/repository/nats"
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

	hashResult, err := ses.executeAtomicHashScript(ctx, event, ownerID, serviceName)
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

func (ses *StepEventService) executeAtomicHashScript(ctx context.Context, event domain.StepEvent, ownerID, serviceName string) (*HashResult, error) {
	version := ses.config.Security.HashChainCurrentVersion
	if version == "" {
		ses.logger.Error("hash_chain_current_version not configured")
		return nil, ErrFailedToProcessStep
	}

	secret := ses.config.Security.HashChainSecrets[version]
	if secret == "" {
		ses.logger.Error("hash secret mapping missing", zap.String("version", version))
		return nil, ErrFailedToProcessStep
	}

	if ses.hashStore == nil {
		ses.logger.Error("thread hash store not configured")
		return nil, ErrFailedToProcessStep
	}

	recordedAt := event.Timestamp.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
	oldHash, newHash, err := ses.hashStore.AdvanceHash(ctx, event.ThreadID, version, func(oldHash string) (string, error) {
		h := hmac.New(sha256.New, []byte(secret))
		h.Write([]byte(oldHash + ":" + event.ThreadID + ":" + event.StepID + ":" + event.StepName + ":" + event.ContentHash + ":" + recordedAt))
		return fmt.Sprintf("hmac-sha256-%s:%x", version, h.Sum(nil)), nil
	})
	if err != nil {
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
