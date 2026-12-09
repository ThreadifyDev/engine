package postgres

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/pkg/ledger"
)

func TestVerifyActivityRowCoversStepsViolationsAndDenials(t *testing.T) {
	t0 := time.Date(2026, 12, 9, 19, 30, 0, 123456000, time.UTC)

	// 1. Genesis step_recorded event.
	ctxJSON := `{"amount":"42","currency":"USD"}`
	stepContentHash := ledger.ContentHash(ctxJSON)
	stepHash := ledger.StepHash(ledger.StepHashInput{
		PrevHash:     "",
		ThreadID:     "thread-1",
		StepUUID:     "step-uuid-1",
		StepName:     "charge",
		Status:       "success",
		Actor:        "user-1",
		ActorService: "billing",
		ContentHash:  stepContentHash,
		RecordedAt:   t0,
	})
	stepRow := &activityRow{
		activityType: "step_recorded",
		stepID:       "charge:idem-1",
		hash:         stepHash,
		prevHash:     "",
		threadID:     "thread-1",
		stepUUID:     "step-uuid-1",
		stepName:     "charge",
		status:       "success",
		actor:        "user-1",
		actorService: "billing",
		contentHash:  stepContentHash,
		contextJSON:  ctxJSON,
		recordedAt:   t0,
	}
	require.Empty(t, verifyActivityRow("", stepRow))

	// 2. Chained validation_result (rule violation) event.
	violPayloadMap := map[string]string{
		"notificationId":     "notif-1",
		"notificationStepId": "step-uuid-1",
		"source":             "rule",
		"notificationType":   "rule.violated",
		"stepStatus":         "success",
		"violationType":      "rule_violated",
		"severity":           "critical",
		"message":            "Refund exceeds limit",
		"details":            `{"rule":"refund_limit"}`,
	}
	violPayloadBytes, err := json.Marshal(violPayloadMap)
	require.NoError(t, err)
	violContentHash := ledger.ContentHash(string(violPayloadBytes))
	t1 := t0.Add(2 * time.Millisecond)
	violHash := ledger.ActivityHash(ledger.ActivityHashInput{
		PrevHash:     stepHash,
		ThreadID:     "thread-1",
		ActivityType: "validation_result",
		StepID:       "charge:idem-1",
		Status:       "violated",
		Actor:        "user-1",
		ActorService: "rule_engine",
		ContentHash:  violContentHash,
		RecordedAt:   t1,
	})
	violRow := &activityRow{
		activityType: "validation_result",
		stepID:       "charge:idem-1",
		hash:         violHash,
		prevHash:     stepHash,
		threadID:     "thread-1",
		status:       "violated",
		actor:        "user-1",
		actorService: "rule_engine",
		contentHash:  violContentHash,
		payloadJSON:  string(violPayloadBytes),
		recordedAt:   t1,
	}
	require.Empty(t, verifyActivityRow(stepHash, violRow))

	// Tampering violation message/severity breaks payload content hash.
	tamperedViol := *violRow
	tamperedViol.payloadJSON = `{"details":"{\"rule\":\"refund_limit\"}","message":"Looks fine","notificationId":"notif-1","notificationStepId":"step-uuid-1","notificationType":"rule.violated","severity":"info","source":"rule","stepStatus":"success","violationType":"rule_violated"}`
	require.Contains(t, verifyActivityRow(stepHash, &tamperedViol), "payload tampering")

	// Tampering violation status breaks activity hash.
	tamperedViolStatus := *violRow
	tamperedViolStatus.status = "passed"
	require.Contains(t, verifyActivityRow(stepHash, &tamperedViolStatus), "hash tampering")

	// 3. Chained step_denied event.
	denyPayloadMap := map[string]string{
		"step_name": "refund",
		"rule":      "require_approval",
		"message":   "Manager approval required",
		"code":      "rule_denied",
	}
	denyPayloadBytes, err := json.Marshal(denyPayloadMap)
	require.NoError(t, err)
	denyContentHash := ledger.ContentHash(string(denyPayloadBytes))
	t2 := t1.Add(3 * time.Millisecond)
	denyHash := ledger.ActivityHash(ledger.ActivityHashInput{
		PrevHash:     violHash,
		ThreadID:     "thread-1",
		ActivityType: "step_denied",
		StepID:       "refund",
		Status:       "denied",
		Actor:        "agent-1",
		ActorService: "rule_engine",
		ContentHash:  denyContentHash,
		RecordedAt:   t2,
	})
	denyRow := &activityRow{
		activityType: "step_denied",
		stepID:       "refund",
		hash:         denyHash,
		prevHash:     violHash,
		threadID:     "thread-1",
		status:       "denied",
		actor:        "agent-1",
		actorService: "rule_engine",
		contentHash:  denyContentHash,
		payloadJSON:  string(denyPayloadBytes),
		recordedAt:   t2,
	}
	require.Empty(t, verifyActivityRow(violHash, denyRow))

	// Tampering denial rule or breaking prev_hash link fails verification.
	tamperedDeny := *denyRow
	tamperedDeny.payloadJSON = `{"code":"rule_denied","message":"Manager approval required","rule":"other_rule","step_name":"refund"}`
	require.Contains(t, verifyActivityRow(violHash, &tamperedDeny), "payload tampering")
	require.Contains(t, verifyActivityRow(stepHash, denyRow), "hash tampering")
}
