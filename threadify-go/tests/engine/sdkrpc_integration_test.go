package engine

import (
	"context"
	"fmt"
	"testing"
	"time"

	sharedauth "threadify-go/shared/auth"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/internal/repository/postgres"
	"github.com/threadify/engine/internal/sdkpb"
	"github.com/threadify/engine/internal/service"
	"github.com/threadify/engine/tests/internal/enginetest"
	"go.uber.org/zap"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// grpcConnectAndAuth dials the Engine over native gRPC and authenticates an API key session.
func grpcConnectAndAuth(t *testing.T, apiKey string) *enginetest.GRPCClient {
	t.Helper()
	client := httpc.DialGRPC(t)
	client.Connect(t, apiKey)
	return client
}

func TestSDKRPC_Auth_InvalidAPIKey(t *testing.T) {
	client := httpc.DialGRPC(t)

	resp, err := client.CallRaw(t.Context(), map[string]any{
		"action": "connect",
		"apiKey": "tf_invalid_key_" + uuid.NewString(),
	})
	require.NoError(t, err)
	assert.Equal(t, "error", resp["status"])
	assert.NotEmpty(t, resp["message"], "error response must include a message")
}

func TestSDKRPC_Auth_EmptyAPIKey(t *testing.T) {
	client := httpc.DialGRPC(t)

	_, err := client.CallRaw(t.Context(), map[string]any{
		"action": "connect",
		"apiKey": "",
	})
	require.Error(t, err)
	assert.Equal(t, codes.Unauthenticated, status.Code(err))
	assert.NotEmpty(t, status.Convert(err).Message())
}

func TestSDKRPC_Auth_UnauthenticatedAction(t *testing.T) {
	client := httpc.DialGRPC(t)

	_, err := client.CallRaw(t.Context(), map[string]any{
		"action":       "startThread",
		"rulebookName": "any_rulebook",
		"role":         "actor1",
	})
	require.Error(t, err)
	assert.Equal(t, codes.Unauthenticated, status.Code(err))
	assert.Contains(t, err.Error(), "session",
		"unauthenticated RPC must mention missing or expired session")
}

func TestSDKRPC_UnknownMethod(t *testing.T) {
	user := setupTestUser(t)
	client := grpcConnectAndAuth(t, user.ApiKey)

	_, err := client.InvokeRaw(t.Context(), "TotallyUnknownAction", &sdkpb.EmptyRequest{})
	require.Error(t, err)
	assert.Equal(t, codes.Unimplemented, status.Code(err))
}

func TestSDKRPC_MalformedPayload(t *testing.T) {
	client := httpc.DialGRPC(t)

	_, err := client.InvokeRawBytes(t.Context(), "Connect", []byte{0xff, 0xff, 0xff, 0xff})
	require.Error(t, err)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
}

func TestSDKRPC_StartThread_NonexistentRulebook(t *testing.T) {
	user := setupTestUser(t)
	client := grpcConnectAndAuth(t, user.ApiKey)

	resp := client.Call(t, map[string]any{
		"action":       "startThread",
		"rulebookName": "does_not_exist_" + uuid.NewString(),
		"role":         "actor1",
	})
	assert.Equal(t, "error", resp["status"])
	assert.Contains(t, resp["message"], "Failed to load rulebook",
		"nonexistent rulebook must return descriptive error")
}

func TestSDKRPC_StartThread_MissingRole(t *testing.T) {
	user := setupTestUser(t)
	rulebookName := rpcRecordRulebook(t, user, false)
	client := grpcConnectAndAuth(t, user.ApiKey)

	resp := client.Call(t, map[string]any{
		"action":       "startThread",
		"rulebookName": rulebookName,
	})
	assert.Equal(t, "error", resp["status"])
	assert.NotEmpty(t, resp["message"])
}

// Record receipts are synchronous. The code rulebook finalizes the verdict
// asynchronously, so assert both the receipt and its durable live state.
func rpcRecordRulebook(t *testing.T, user *enginetest.TestUser, requireSecondActor bool) string {
	t.Helper()
	name := "rpc_rulebook_" + uuid.NewString()[:8]
	source := fmt.Sprintf(`const {rulebook,buildRule}=require("@threadify/rules");
 module.exports=rulebook("%s",[buildRule("Finish",{
  on:"stepB",severity:"critical",
  check({thread,step,violate,closeThread}){
   if (!thread.succeeded("stepA")) { violate("Out of order"); return; }
   if (%t && step.actor !== "actor2") { violate("Wrong actor"); return; }
   closeThread("Done",{status:"completed"});
  }
 })]);`, name, requireSecondActor)
	return rpcPublishRulebook(t, user, name, source)
}

func rpcTimeoutRulebook(t *testing.T, user *enginetest.TestUser, duration string) string {
	t.Helper()
	name := "rpc_timeout_" + uuid.NewString()[:8]
	source := fmt.Sprintf(`const { rulebook } = require("@threadify/rules");
module.exports = rulebook(%q, [], { maxDuration: %q });`, name, duration)
	return rpcPublishRulebook(t, user, name, source)
}

func rpcPublishRulebook(t *testing.T, user *enginetest.TestUser, name, source string) string {
	t.Helper()
	pool := env.Postgres.Pool
	var teamID string
	require.NoError(t, pool.QueryRow(t.Context(), "SELECT team_id FROM service_accounts WHERE id=$1", user.ServiceAccountID).Scan(&teamID))
	ctx := context.WithValue(t.Context(), sharedauth.CtxTeamID, teamID)
	repo := postgres.NewRulebookRepository(pool)
	logger := zap.NewNop()
	api := service.NewRulebookAPIService(repo, nil, service.NewCodeRulebookService(repo, nil, logger), nil, logger)
	statusCode, body := api.SyncRulebook(ctx, user.ID, user.CompanyID, user.ID, service.SyncRulebookRequest{Source: source, Compiled: source, Publish: true})
	require.Equal(t, 200, statusCode, "%#v", body)
	return name
}

func requireRPCValidation(t *testing.T, threadID string, receipt map[string]any, decision, state, message string) {
	t.Helper()
	require.Equal(t, "success", receipt["status"], "%#v", receipt)
	require.NotEmpty(t, receipt["stepId"])
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		var gotDecision, gotState, payload string
		err := env.Postgres.Pool.QueryRow(t.Context(), `SELECT v.decision, s.status, v.payload::text FROM thread_live_step_states s
 JOIN thread_step_validations v ON v.thread_id=s.thread_id AND v.step_id=s.latest_step_id
 WHERE s.thread_id=$1 AND s.latest_step_id=$2 AND NOT s.validation_pending`, threadID, receipt["stepId"]).Scan(&gotDecision, &gotState, &payload)
		require.NoError(c, err)
		require.Equal(c, decision, gotDecision)
		require.Equal(c, state, gotState)
		if message != "" {
			require.Contains(c, payload, message)
		}
	}, 5*time.Second, 20*time.Millisecond)
}

func TestSDKRPC_RecordEvent_MissingStepName(t *testing.T) {
	user := setupTestUser(t)
	rulebookName := rpcRecordRulebook(t, user, false)
	client := grpcConnectAndAuth(t, user.ApiKey)

	startResp := client.Call(t, map[string]any{
		"action":       "startThread",
		"rulebookName": rulebookName,
		"role":         "actor1",
	})
	require.Equal(t, "success", startResp["status"])
	threadID := startResp["threadId"].(string)

	resp := client.Call(t, map[string]any{
		"action":     "recordThreadEvent",
		"threadId":   threadID,
		"status":     "success",
		"type":       "managed",
		"startedAt":  time.Now().Add(-time.Minute).Format(time.RFC3339),
		"finishedAt": time.Now().Format(time.RFC3339),
		"context":    map[string]string{},
	})
	assert.Equal(t, "error", resp["status"])
	assert.Contains(t, resp["message"], "StepName is required")
}

func TestSDKRPC_RecordEvent_OmittedContextDefaultsToEmptyMap(t *testing.T) {
	user := setupTestUser(t)
	rulebookName := rpcRecordRulebook(t, user, false)
	client := grpcConnectAndAuth(t, user.ApiKey)

	startResp := client.Call(t, map[string]any{
		"action":       "startThread",
		"rulebookName": rulebookName,
		"role":         "actor1",
	})
	require.Equal(t, "success", startResp["status"])
	threadID := startResp["threadId"].(string)

	// Protobuf maps have no field presence: omitting context must be treated as an empty map.
	resp := client.Call(t, map[string]any{
		"action":     "recordThreadEvent",
		"threadId":   threadID,
		"status":     "success",
		"stepName":   "stepA",
		"type":       "managed",
		"startedAt":  time.Now().Add(-time.Minute).Format(time.RFC3339),
		"finishedAt": time.Now().Format(time.RFC3339),
	})
	requireRPCValidation(t, threadID, resp, "passed", "success", "")
}

func TestSDKRPC_RecordEvent_OutOfOrder(t *testing.T) {
	user := setupTestUser(t)
	rulebookName := rpcRecordRulebook(t, user, false)
	client := grpcConnectAndAuth(t, user.ApiKey)

	startResp := client.Call(t, map[string]any{
		"action":       "startThread",
		"rulebookName": rulebookName,
		"role":         "actor1",
	})
	require.Equal(t, "success", startResp["status"])
	threadID := startResp["threadId"].(string)

	// Try to record stepB before stepA
	resp := client.Call(t, map[string]any{
		"action":     "recordThreadEvent",
		"threadId":   threadID,
		"status":     "success",
		"stepName":   "stepB",
		"type":       "managed",
		"startedAt":  time.Now().Add(-time.Minute).Format(time.RFC3339),
		"finishedAt": time.Now().Format(time.RFC3339),
		"context":    map[string]string{},
	})
	requireRPCValidation(t, threadID, resp, "violated", "violated", "Out of order")
}

func TestSDKRPC_RecordEvent_FakeThreadID(t *testing.T) {
	user := setupTestUser(t)
	client := grpcConnectAndAuth(t, user.ApiKey)

	resp := client.Call(t, map[string]any{
		"action":     "recordThreadEvent",
		"threadId":   uuid.NewString(),
		"status":     "success",
		"stepName":   "stepA",
		"type":       "managed",
		"startedAt":  time.Now().Add(-time.Minute).Format(time.RFC3339),
		"finishedAt": time.Now().Format(time.RFC3339),
		"context":    map[string]string{},
	})
	assert.Equal(t, "error", resp["status"])
	assert.Contains(t, resp["message"], "not found")
}

func TestSDKRPC_RecordEvent_WrongRole(t *testing.T) {
	user := setupTestUser(t)
	rulebookName := rpcRecordRulebook(t, user, true)

	// actor1 starts thread
	client := grpcConnectAndAuth(t, user.ApiKey)
	startResp := client.Call(t, map[string]any{
		"action":       "startThread",
		"rulebookName": rulebookName,
		"role":         "actor1",
	})
	require.Equal(t, "success", startResp["status"])
	threadID := startResp["threadId"].(string)

	// Record stepA correctly first
	stepAResp := client.Call(t, map[string]any{
		"action":     "recordThreadEvent",
		"threadId":   threadID,
		"status":     "success",
		"stepName":   "stepA",
		"type":       "managed",
		"startedAt":  time.Now().Add(-time.Minute).Format(time.RFC3339),
		"finishedAt": time.Now().Format(time.RFC3339),
		"context":    map[string]string{},
	})
	requireRPCValidation(t, threadID, stepAResp, "passed", "success", "")

	// actor1 tries to record stepB which belongs to actor2
	resp := client.Call(t, map[string]any{
		"action":     "recordThreadEvent",
		"threadId":   threadID,
		"status":     "success",
		"stepName":   "stepB",
		"type":       "managed",
		"startedAt":  time.Now().Add(-time.Minute).Format(time.RFC3339),
		"finishedAt": time.Now().Format(time.RFC3339),
		"context":    map[string]string{},
	})
	requireRPCValidation(t, threadID, resp, "violated", "violated", "Wrong actor")
}

func TestSDKRPC_RecordEvent_DuplicateStep(t *testing.T) {
	user := setupTestUser(t)
	rulebookName := rpcRecordRulebook(t, user, false)
	client := grpcConnectAndAuth(t, user.ApiKey)

	startResp := client.Call(t, map[string]any{
		"action":       "startThread",
		"rulebookName": rulebookName,
		"role":         "actor1",
	})
	require.Equal(t, "success", startResp["status"])
	threadID := startResp["threadId"].(string)

	recordStepA := map[string]any{
		"action":     "recordThreadEvent",
		"threadId":   threadID,
		"status":     "success",
		"stepName":   "stepA",
		"type":       "managed",
		"startedAt":  time.Now().Add(-time.Minute).Format(time.RFC3339),
		"finishedAt": time.Now().Format(time.RFC3339),
		"context":    map[string]string{},
	}

	firstResp := client.Call(t, recordStepA)
	require.Equal(t, "success", firstResp["status"])

	// Record the same step again
	dupResp := client.Call(t, recordStepA)
	assert.Equal(t, "error", dupResp["status"],
		"duplicate step recording must be rejected")
	assert.NotEmpty(t, dupResp["message"])
}

func TestSDKRPC_InviteParty_OwnerAccess(t *testing.T) {
	user := setupTestUser(t)
	rulebookName := rpcRecordRulebook(t, user, false)
	client := grpcConnectAndAuth(t, user.ApiKey)

	startResp := client.Call(t, map[string]any{
		"action":       "startThread",
		"rulebookName": rulebookName,
		"role":         "actor1",
	})
	require.Equal(t, "success", startResp["status"])
	threadID := startResp["threadId"].(string)

	resp := client.Call(t, map[string]any{
		"action":      "inviteParty",
		"threadId":    threadID,
		"role":        "reviewer",
		"accessLevel": "owner",
	})
	assert.Equal(t, "error", resp["status"],
		"an invitation cannot grant owner access")
	assert.NotEmpty(t, resp["message"])
}

func TestSDKRPC_JoinThread_NonexistentThread(t *testing.T) {
	user := setupTestUser(t)
	client := grpcConnectAndAuth(t, user.ApiKey)

	resp := client.Call(t, map[string]any{
		"action":      "joinThread",
		"threadId":    uuid.NewString(),
		"threadToken": "fake_token",
		"role":        "actor2",
	})
	assert.Equal(t, "error", resp["status"])
	assert.NotEmpty(t, resp["message"])
}

func TestSDKRPC_JoinThread_InvalidToken(t *testing.T) {
	user := setupTestUser(t)
	rulebookName := rpcRecordRulebook(t, user, false)
	client := grpcConnectAndAuth(t, user.ApiKey)

	startResp := client.Call(t, map[string]any{
		"action":       "startThread",
		"rulebookName": rulebookName,
		"role":         "actor1",
	})
	require.Equal(t, "success", startResp["status"])
	threadID := startResp["threadId"].(string)

	resp := client.Call(t, map[string]any{
		"action":      "joinThread",
		"threadId":    threadID,
		"threadToken": "invalid_token_" + uuid.NewString(),
		"role":        "actor2",
	})
	assert.Equal(t, "error", resp["status"])
	assert.NotEmpty(t, resp["message"])
}

func TestSDKRPC_ThreadEnd_MissingThreadID(t *testing.T) {
	user := setupTestUser(t)
	client := grpcConnectAndAuth(t, user.ApiKey)

	resp := client.Call(t, map[string]any{
		"action": "threadEnd",
		"status": "cancelled",
	})
	assert.Equal(t, "error", resp["status"])
	assert.Contains(t, resp["message"], "Thread ID is required")
}

func TestSDKRPC_ThreadEnd_InvalidStatus(t *testing.T) {
	user := setupTestUser(t)
	rulebookName := rpcRecordRulebook(t, user, false)
	client := grpcConnectAndAuth(t, user.ApiKey)

	startResp := client.Call(t, map[string]any{
		"action":       "startThread",
		"rulebookName": rulebookName,
		"role":         "actor1",
	})
	require.Equal(t, "success", startResp["status"])
	threadID := startResp["threadId"].(string)

	resp := client.Call(t, map[string]any{
		"action":   "threadEnd",
		"threadId": threadID,
		"status":   "invalid_status",
	})
	assert.Equal(t, "error", resp["status"])
	assert.Contains(t, resp["message"], "Status must be 'cancelled' or 'completed'")
}

func TestSDKRPC_ThreadEnd_AlreadyEnded(t *testing.T) {
	user := setupTestUser(t)
	rulebookName := rpcRecordRulebook(t, user, false)
	client := grpcConnectAndAuth(t, user.ApiKey)

	startResp := client.Call(t, map[string]any{
		"action":       "startThread",
		"rulebookName": rulebookName,
		"role":         "actor1",
	})
	require.Equal(t, "success", startResp["status"])
	threadID := startResp["threadId"].(string)

	endMsg := map[string]any{
		"action":   "threadEnd",
		"threadId": threadID,
		"status":   "cancelled",
	}

	firstResp := client.Call(t, endMsg)
	require.Equal(t, "success", firstResp["status"])

	// End the same thread again
	secondResp := client.Call(t, endMsg)
	t.Logf("secondResp %v", secondResp)
	assert.Equal(t, "error", secondResp["status"],
		"ending an already-ended thread must be rejected")
	assert.NotEmpty(t, secondResp["message"])
}

func TestSDKRPC_Subscribe_InvalidFormat(t *testing.T) {
	user := setupTestUser(t)
	client := grpcConnectAndAuth(t, user.ApiKey)

	for _, badStep := range []string{"@@", "@", "rulebook@", "@step"} {
		resp := client.Call(t, map[string]any{
			"action":   "subscribe",
			"stepName": badStep,
		})
		assert.Equal(t, "error", resp["status"],
			"invalid subscribe format %q should return error", badStep)
		assert.Contains(t, resp["message"], "Invalid format",
			"error message should describe the format requirement")
	}
}

func TestSDKRPC_Unsubscribe_MissingStepName(t *testing.T) {
	user := setupTestUser(t)
	client := grpcConnectAndAuth(t, user.ApiKey)

	resp := client.Call(t, map[string]any{
		"action":   "unsubscribe",
		"stepName": "",
	})
	assert.Equal(t, "error", resp["status"])
	assert.Contains(t, resp["message"], "Step name is required")
}

func TestSDKRPC_CloseConnection(t *testing.T) {
	user := setupTestUser(t)
	client := grpcConnectAndAuth(t, user.ApiKey)

	resp := client.Call(t, map[string]any{
		"action": "closeConnection",
	})
	assert.Equal(t, "success", resp["status"])
	assert.Equal(t, "closeConnection", resp["action"])
	assert.Contains(t, resp["message"], "closed")

	_, err := client.CallRaw(t.Context(), map[string]any{
		"action": "heartbeat",
	})
	require.Error(t, err, "session should be invalidated after closeConnection")
	assert.Equal(t, codes.Unauthenticated, status.Code(err))
}

func TestSDKRPC_ThreadTimeout_NotificationReceived(t *testing.T) {
	user := setupTestUser(t)

	rulebookName := rpcTimeoutRulebook(t, user, "2s")

	client := grpcConnectAndAuth(t, user.ApiKey)
	client.OpenWatch(t)

	subResp := client.Call(t, map[string]any{
		"action":     "subscribe",
		"stepName":   "global",
		"eventTypes": []string{"rule.violated.timeout"},
	})
	require.Equal(t, "success", subResp["status"], "subscribe should succeed")

	// Allow consumer filter update to propagate. This is sensitive when running
	// the full suite and the timeout event can fire before the subscription is active.
	time.Sleep(4 * time.Second)

	startResp := client.Call(t, map[string]any{
		"action":       "startThread",
		"rulebookName": rulebookName,
		"role":         "actor1",
	})
	require.Equal(t, "success", startResp["status"])
	threadID := startResp["threadId"].(string)
	require.NotEmpty(t, threadID)

	notification := client.ReadPushUntil(t, 30*time.Second, func(msg map[string]any) bool {
		if msg["action"] != "notification" {
			return false
		}
		payload, ok := msg["notification"].(map[string]any)
		if !ok {
			return false
		}
		return payload["threadId"] == threadID &&
			payload["stepName"] == "global" &&
			payload["notificationType"] == "rule.violated.timeout"
	})

	assert.Equal(t, "notification", notification["action"], "action should be 'notification'")
	assert.NotEmpty(t, notification["ackToken"], "ackToken should be present")

	notifPayload, ok := notification["notification"].(map[string]any)
	require.True(t, ok, "notification payload should be a map")

	assert.Equal(t, threadID, notifPayload["threadId"], "notification should be for the correct thread")
	assert.Equal(t, "rule", notifPayload["source"], "source should be 'rule'")
	assert.Equal(t, "rule.violated.timeout", notifPayload["notificationType"], "notificationType should indicate timeout violation")
	assert.Equal(t, "timeout", notifPayload["violationType"], "violationType should be 'timeout'")
	assert.Equal(t, "critical", notifPayload["severity"], "severity should be 'critical'")
	assert.Equal(t, "global", notifPayload["stepName"], "stepName should be 'global' for thread-level timeouts")
	assert.Equal(t, "violated", notifPayload["status"], "status should be 'violated'")
	assert.Contains(t, notifPayload["message"], "max_duration", "message should mention max_duration")

	details, ok := notifPayload["details"].(map[string]any)
	require.True(t, ok, "details should be a map")
	assert.Equal(t, "max_duration", details["timeout_type"], "timeout_type should be 'max_duration'")
	assert.NotEmpty(t, details["timeout"], "timeout value should be present")

	ackToken, _ := notification["ackToken"].(string)
	if ackToken != "" {
		ackResp := client.Call(t, map[string]any{
			"action":   "ack_notification",
			"ackToken": ackToken,
		})
		assert.Equal(t, "success", ackResp["status"], "ack should succeed")
	}
}

func TestSDKRPC_RecordEvent_AfterThreadEnded(t *testing.T) {
	user := setupTestUser(t)
	rulebookName := rpcRecordRulebook(t, user, false)
	client := grpcConnectAndAuth(t, user.ApiKey)

	startResp := client.Call(t, map[string]any{
		"action":       "startThread",
		"rulebookName": rulebookName,
		"role":         "actor1",
	})
	require.Equal(t, "success", startResp["status"])
	threadID := startResp["threadId"].(string)

	// Record stepA — non-terminal, should succeed.
	stepAResp := client.Call(t, map[string]any{
		"action":     "recordThreadEvent",
		"threadId":   threadID,
		"status":     "success",
		"stepName":   "stepA",
		"type":       "managed",
		"startedAt":  time.Now().Add(-time.Minute).Format(time.RFC3339),
		"finishedAt": time.Now().Format(time.RFC3339),
		"context":    map[string]string{},
	})
	requireRPCValidation(t, threadID, stepAResp, "passed", "success", "")

	// Record stepB — the terminal step, should succeed and auto-complete the thread.
	stepBResp := client.Call(t, map[string]any{
		"action":     "recordThreadEvent",
		"threadId":   threadID,
		"status":     "success",
		"stepName":   "stepB",
		"type":       "managed",
		"startedAt":  time.Now().Add(-time.Minute).Format(time.RFC3339),
		"finishedAt": time.Now().Format(time.RFC3339),
		"context":    map[string]string{},
	})
	requireRPCValidation(t, threadID, stepBResp, "passed", "success", "")
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		var threadStatus string
		require.NoError(c, env.Postgres.Pool.QueryRow(t.Context(), "SELECT status FROM threads WHERE id=$1", threadID).Scan(&threadStatus))
		require.Equal(c, "completed", threadStatus)
	}, 5*time.Second, 20*time.Millisecond)

	// Attempt to record stepB again on a now-completed thread — must be rejected.
	resp := client.Call(t, map[string]any{
		"action":     "recordThreadEvent",
		"threadId":   threadID,
		"status":     "success",
		"stepName":   "stepB",
		"type":       "managed",
		"startedAt":  time.Now().Add(-time.Minute).Format(time.RFC3339),
		"finishedAt": time.Now().Format(time.RFC3339),
		"context":    map[string]string{},
	})
	t.Logf("resp %v", resp)
	assert.Equal(t, "error", resp["status"], "recording a step after thread is ended must be rejected")
	assert.NotEmpty(t, resp["message"])
}
