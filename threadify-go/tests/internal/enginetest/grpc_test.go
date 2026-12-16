package enginetest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/internal/config"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/handlers"
	"github.com/threadify/engine/internal/sdkpb"
	"go.uber.org/zap"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type stubPlanService struct{ domain.PlanService }

func (stubPlanService) CheckCompany(context.Context, string) error { return nil }

type stubNotificationRouter struct {
	mu     sync.Mutex
	conns  map[string]domain.SDKConnection
	acked  []string
}

func newStubNotificationRouter() *stubNotificationRouter {
	return &stubNotificationRouter{conns: make(map[string]domain.SDKConnection)}
}

func (r *stubNotificationRouter) HandleConnect(_, ownerID string, _ int, conn domain.SDKConnection, _ domain.SDKMutex) error {
	r.mu.Lock()
	r.conns[ownerID] = conn
	r.mu.Unlock()
	return nil
}

func (r *stubNotificationRouter) HandleDisconnect(string) error                              { return nil }
func (r *stubNotificationRouter) HandleSubscribe(string, string, string, []string) error     { return nil }
func (r *stubNotificationRouter) HandleUnsubscribe(string, string, string) error             { return nil }
func (r *stubNotificationRouter) HandleAck(ackToken string) error {
	r.mu.Lock()
	r.acked = append(r.acked, ackToken)
	r.mu.Unlock()
	return nil
}

func (r *stubNotificationRouter) push(ownerID string, msg any) error {
	r.mu.Lock()
	conn := r.conns[ownerID]
	r.mu.Unlock()
	return conn.WriteJSON(msg)
}

type stubThreadService struct {
	domain.ThreadService
}

func (stubThreadService) HandleConnect(_ context.Context, cmd *domain.ConnectCmd) *domain.ConnectResponse {
	if cmd.ApiKey != "valid-key" {
		return &domain.ConnectResponse{Action: "connect", Status: "error", Message: "invalid api key"}
	}
	return &domain.ConnectResponse{
		Action:        "connect",
		Status:        "success",
		OwnerID:       "owner-1",
		CompanyID:     "company-1",
		TeamID:        "team-1",
		IsDefaultTeam: true,
	}
}

func (stubThreadService) HandleStartThread(_ context.Context, cmd *domain.StartThreadCmd, _, _ string) *domain.StartThreadResponse {
	return &domain.StartThreadResponse{
		Action:    cmd.Action,
		Status:    "success",
		ThreadID:  "tid-" + cmd.Label,
		ThreadKey: cmd.ThreadKey,
		Label:     cmd.Label,
	}
}

func (stubThreadService) HandleRecordEvent(_ context.Context, cmd *domain.RecordEventCmd, _, _ string) *domain.RecordEventResponse {
	if cmd.StepName == "" {
		return &domain.RecordEventResponse{Action: "recordThreadEvent", Status: "error", Message: "StepName is required"}
	}
	if cmd.Context == nil {
		return &domain.RecordEventResponse{Action: "recordThreadEvent", Status: "error", Message: "Context is required"}
	}
	return &domain.RecordEventResponse{Action: "recordThreadEvent", Status: "success", StepID: "step-1"}
}

func (stubThreadService) HandleClose(string) *domain.CloseConnectionResponse {
	return &domain.CloseConnectionResponse{Action: "closeConnection", Status: "success", Message: "Connection closed"}
}

func startH2CTestServer(t *testing.T, prefix string) (*stubNotificationRouter, *httptest.Server) {
	t.Helper()
	router := newStubNotificationRouter()
	dispatcher := handlers.NewSDKDispatcher(stubThreadService{}, nil, nil, nil, router, stubPlanService{}, &config.SDKConfig{ReadDeadlineSeconds: 60}, zap.NewNop())
	rpc := handlers.NewSDKRPCHandler(dispatcher)
	var h http.Handler = rpc.Wrap(http.NotFoundHandler())
	if prefix != "" {
		h = http.StripPrefix(prefix, h)
	}
	srv := httptest.NewUnstartedServer(h)
	srv.Config.Protocols = new(http.Protocols)
	srv.Config.Protocols.SetHTTP1(true)
	srv.Config.Protocols.SetHTTP2(true)
	srv.Config.Protocols.SetUnencryptedHTTP2(true)
	srv.Start()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = rpc.Shutdown(ctx)
		srv.Close()
	})
	return router, srv
}

func TestGRPCClient_H2C_EndToEnd(t *testing.T) {
	router, srv := startH2CTestServer(t, "")
	client := DialGRPC(t, srv.URL)

	// Empty API key -> gRPC Unauthenticated
	_, err := client.CallRaw(t.Context(), map[string]any{"action": "connect", "apiKey": ""})
	require.Error(t, err)
	assert.Equal(t, codes.Unauthenticated, status.Code(err))

	// Invalid API key -> OperationResponse status=error
	badResp, err := client.CallRaw(t.Context(), map[string]any{"action": "connect", "apiKey": "wrong"})
	require.NoError(t, err)
	assert.Equal(t, "error", badResp["status"])
	assert.Empty(t, client.SessionID())

	// Unauthenticated action -> gRPC Unauthenticated
	_, err = client.CallRaw(t.Context(), map[string]any{"action": "startThread", "label": "nope"})
	require.Error(t, err)
	assert.Equal(t, codes.Unauthenticated, status.Code(err))

	// Malformed protobuf bytes -> gRPC InvalidArgument
	_, err = client.InvokeRawBytes(t.Context(), "Connect", []byte{0xff, 0xff, 0xff, 0xff})
	require.Error(t, err)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))

	// Valid connect
	connResp := client.Connect(t, "valid-key", "unit-test")
	assert.Equal(t, "success", connResp["status"])
	assert.NotEmpty(t, client.SessionID())

	// Unknown method -> gRPC Unimplemented
	_, err = client.InvokeRaw(t.Context(), "TotallyUnknownAction", &sdkpb.EmptyRequest{})
	require.Error(t, err)
	assert.Equal(t, codes.Unimplemented, status.Code(err))

	// Unary operations
	started := client.Call(t, map[string]any{"action": "startThread", "label": "hello"})
	assert.Equal(t, "success", started["status"])
	assert.Equal(t, "tid-hello", started["threadId"])

	// Omitted context defaults to empty map
	rec := client.Call(t, map[string]any{"action": "recordThreadEvent", "threadId": "tid-hello", "stepName": "s1", "status": "success"})
	assert.Equal(t, "success", rec["status"])

	// Missing stepName returns error response
	recErr := client.Call(t, map[string]any{"action": "recordThreadEvent", "threadId": "tid-hello", "status": "success"})
	assert.Equal(t, "error", recErr["status"])
	assert.Contains(t, recErr["message"], "StepName is required")

	// Watch stream receives server-pushed messages + ack_notification maps ackToken -> ack_token
	client.OpenWatch(t)
	require.NoError(t, router.push("owner-1", map[string]any{
		"action":       "notification",
		"ackToken":     "tok-1",
		"notification": map[string]any{"threadId": "tid-hello"},
	}))
	pushed := client.ReadPushUntil(t, 5*time.Second, func(msg map[string]any) bool {
		return msg["action"] == "notification" && msg["ackToken"] == "tok-1"
	})
	assert.Equal(t, "tok-1", pushed["ackToken"])

	ackResp := client.Call(t, map[string]any{"action": "ack_notification", "ackToken": "tok-1"})
	assert.Equal(t, "success", ackResp["status"])
	router.mu.Lock()
	assert.Equal(t, []string{"tok-1"}, router.acked)
	router.mu.Unlock()

	// CloseConnection invalidates session on server
	closed := client.Call(t, map[string]any{"action": "closeConnection"})
	assert.Equal(t, "success", closed["status"])

	_, err = client.CallRaw(t.Context(), map[string]any{"action": "heartbeat"})
	require.Error(t, err)
	assert.Equal(t, codes.Unauthenticated, status.Code(err))
}

func TestGRPCClient_PathPrefix(t *testing.T) {
	_, srv := startH2CTestServer(t, "/proxy/threadify")
	client := DialGRPC(t, srv.URL+"/proxy/threadify")
	client.Connect(t, "valid-key")
	started := client.Call(t, map[string]any{"action": "startThread", "label": "prefixed"})
	assert.Equal(t, "success", started["status"])
	assert.Equal(t, "tid-prefixed", started["threadId"])
}

func TestEncodeGRPCRequest_AllActions(t *testing.T) {
	for action := range grpcActionMethods {
		payload := map[string]any{"action": action}
		if action == "ack_notification" {
			payload["ackToken"] = "tok-123"
			payload["notificationId"] = "notif-1"
			payload["threadId"] = "tid-1"
		}
		method, msg, err := encodeGRPCRequest(payload)
		require.NoError(t, err, "action %q", action)
		require.NotEmpty(t, method)
		require.NotNil(t, msg)
	}
}
