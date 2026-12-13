package service

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/pkg/ledger"
	"github.com/threadify/engine/pkg/rulebook"
	"go.uber.org/zap"
)

type activityLogPublisher interface {
	PublishActivityLog(ctx context.Context, event map[string]interface{}) error
}

// ledgerActivityInput describes a non-step activity event (validation_result or
// step_denied) to append to the thread's SHA3-256 + Ed25519 + ML-DSA-65 ledger
// and archive into thread_activities.
type ledgerActivityInput struct {
	ThreadID     string
	ActivityType string
	StepID       string
	Status       string
	Actor        string
	ActorService string
	RecordedAt   time.Time
	Payload      map[string]string
}

func publishHashedActivity(
	ctx context.Context,
	hashStore domain.LedgerHashStore,
	publisher activityLogPublisher,
	in ledgerActivityInput,
) error {
	if publisher == nil {
		return nil
	}
	recordedAt := in.RecordedAt
	if recordedAt.IsZero() {
		recordedAt = time.Now().UTC()
	}
	recordedAt = recordedAt.UTC().Truncate(time.Microsecond)

	payload := in.Payload
	if payload == nil {
		payload = map[string]string{}
	}
	payloadJSON, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal ledger activity payload: %w", err)
	}
	contentHash := ledger.ContentHash(string(payloadJSON))

	var oldHash, newHash string
	if hashStore != nil {
		oldHash, newHash, err = hashStore.AdvanceLedgerHash(ctx, in.ThreadID, ledger.HashVersion, func(prev string) (string, error) {
			return ledger.ActivityHash(ledger.ActivityHashInput{
				PrevHash:     prev,
				ThreadID:     in.ThreadID,
				ActivityType: in.ActivityType,
				StepID:       in.StepID,
				Status:       in.Status,
				Actor:        in.Actor,
				ActorService: in.ActorService,
				ContentHash:  contentHash,
				RecordedAt:   recordedAt,
			}), nil
		})
		if err != nil {
			return fmt.Errorf("advance ledger hash for %s: %w", in.ActivityType, err)
		}
	}

	event := make(map[string]interface{}, len(payload)+10)
	for k, v := range payload {
		event[k] = v
	}
	event["threadId"] = in.ThreadID
	event["type"] = in.ActivityType
	event["stepId"] = in.StepID
	event["actor"] = in.Actor
	event["actorService"] = in.ActorService
	event["timestamp"] = recordedAt.Format(time.RFC3339Nano)
	event["status"] = in.Status
	if newHash != "" {
		event["hash"] = newHash
		event["prevHash"] = oldHash
		event["contentHash"] = contentHash
	}

	return publisher.PublishActivityLog(ctx, event)
}

// recordAndSealDenial persists the coalesced denial to thread_denials and, when
// a new denial row is created, chains and PQ-seals an immutable step_denied
// entry into thread_activities so denials are part of VerifyThreadIntegrity.
func (s *ThreadService) recordAndSealDenial(ctx context.Context, threadID string, denial rulebook.StepDenial, code string) {
	if s == nil || s.codeRulebooks == nil || threadID == "" {
		return
	}
	isNew, err := s.codeRulebooks.RecordDenial(ctx, threadID, denial)
	if err != nil {
		s.logger.Warn("failed to record step denial",
			zap.String("thread_id", threadID),
			zap.String("step", denial.Step),
			zap.String("rule", denial.Rule),
			zap.String("code", code),
			zap.Error(err),
		)
		return
	}
	if !isNew || s.natsArchivalPublisher == nil {
		return
	}
	s.sealDenialActivity(ctx, threadID, denial, code)
}

func (s *ThreadService) sealDenialActivity(ctx context.Context, threadID string, denial rulebook.StepDenial, code string) {
	var ledgerStore domain.LedgerHashStore
	if s.repo != nil {
		ledgerStore, _ = s.repo.(domain.LedgerHashStore)
	}
	err := publishHashedActivity(ctx, ledgerStore, s.natsArchivalPublisher, ledgerActivityInput{
		ThreadID:     threadID,
		ActivityType: ActivityTypeStepDenied,
		StepID:       denial.Step,
		Status:       "denied",
		Actor:        denial.Actor,
		ActorService: ActorServiceRuleEngine,
		RecordedAt:   ledgerActDenialTimestamp(denial),
		Payload: map[string]string{
			"step_name": denial.Step,
			"rule":      denial.Rule,
			"message":   denial.Message,
			"code":      code,
		},
	})
	if err != nil {
		s.logger.Warn("failed to seal step_denied activity into ledger",
			zap.String("thread_id", threadID),
			zap.String("step", denial.Step),
			zap.String("code", code),
			zap.Error(err),
		)
	}
}

func ledgerActDenialTimestamp(denial rulebook.StepDenial) time.Time {
	raw := denial.LastAt
	if raw == "" {
		raw = denial.FirstAt
	}
	if raw != "" {
		if parsed, err := time.Parse(time.RFC3339Nano, raw); err == nil {
			return parsed.UTC()
		}
	}
	return time.Now().UTC()
}
