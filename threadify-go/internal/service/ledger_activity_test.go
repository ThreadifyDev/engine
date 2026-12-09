package service

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/pkg/ledger"
)

type stubLedgerHashStore struct {
	lastHash string
	count    int
}

func (s *stubLedgerHashStore) AdvanceLedgerHash(_ context.Context, _ string, _ string, compute func(oldHash string) (string, error)) (string, string, error) {
	old := s.lastHash
	next, err := compute(old)
	if err != nil {
		return "", "", err
	}
	s.lastHash = next
	s.count++
	return old, next, nil
}

type stubActivityLogPublisher struct {
	events []map[string]interface{}
}

func (p *stubActivityLogPublisher) PublishActivityLog(_ context.Context, event map[string]interface{}) error {
	p.events = append(p.events, event)
	return nil
}

func TestPublishHashedActivityChainsViolationsAndDenials(t *testing.T) {
	store := &stubLedgerHashStore{}
	pub := &stubActivityLogPublisher{}
	t0 := time.Date(2026, 12, 9, 19, 35, 0, 123456789, time.UTC)

	err := publishHashedActivity(context.Background(), store, pub, ledgerActivityInput{
		ThreadID:     "thread-9",
		ActivityType: ActivityTypeStepDenied,
		StepID:       "refund",
		Status:       "denied",
		Actor:        "svc-a",
		ActorService: ActorServiceRuleEngine,
		RecordedAt:   t0,
		Payload: map[string]string{
			"step_name": "refund",
			"rule":      "approval_required",
			"message":   "Missing approval",
			"code":      "rule_denied",
		},
	})
	require.NoError(t, err)

	err = publishHashedActivity(context.Background(), store, pub, ledgerActivityInput{
		ThreadID:     "thread-9",
		ActivityType: ActivityTypeValidationResult,
		StepID:       "charge:k1",
		Status:       ValidationStatusViolated,
		Actor:        "svc-a",
		ActorService: ActorServiceRuleEngine,
		RecordedAt:   t0.Add(time.Second),
		Payload: map[string]string{
			"notificationId":     "n-1",
			"notificationStepId": "s-1",
			"source":             "rule",
			"notificationType":   "rule.violated",
			"stepStatus":         "success",
			"violationType":      "rule_violated",
			"severity":           "critical",
			"message":            "Amount out of range",
			"details":            `{"rule":"max_amount"}`,
		},
	})
	require.NoError(t, err)

	require.Equal(t, 2, store.count)
	require.Len(t, pub.events, 2)

	e0 := pub.events[0]
	e1 := pub.events[1]
	require.Equal(t, "", e0["prevHash"])
	require.True(t, ledger.IsValidStepHashFormat(e0["hash"].(string)))
	require.Equal(t, e0["hash"], e1["prevHash"])
	require.Equal(t, store.lastHash, e1["hash"])

	// Recompute contentHash from non-top-level payload fields exactly as PostgresWriter stores them.
	topLevel := map[string]bool{
		"threadId": true, "type": true, "stepId": true,
		"actor": true, "actorService": true, "hash": true,
		"prevHash": true, "status": true, "contentHash": true,
		"timestamp": true, "startedAt": true, "finishedAt": true,
		"metadata": true,
	}
	for _, ev := range pub.events {
		storedPayload := map[string]string{}
		for k, v := range ev {
			if !topLevel[k] {
				storedPayload[k] = v.(string)
			}
		}
		raw, marshalErr := json.Marshal(storedPayload)
		require.NoError(t, marshalErr)
		require.Equal(t, ledger.ContentHash(string(raw)), ev["contentHash"])
		ts, parseErr := time.Parse(time.RFC3339Nano, ev["timestamp"].(string))
		require.NoError(t, parseErr)
		expected := ledger.ActivityHash(ledger.ActivityHashInput{
			PrevHash:     ev["prevHash"].(string),
			ThreadID:     ev["threadId"].(string),
			ActivityType: ev["type"].(string),
			StepID:       ev["stepId"].(string),
			Status:       ev["status"].(string),
			Actor:        ev["actor"].(string),
			ActorService: ev["actorService"].(string),
			ContentHash:  ev["contentHash"].(string),
			RecordedAt:   ts,
		})
		require.Equal(t, expected, ev["hash"])
	}
}
