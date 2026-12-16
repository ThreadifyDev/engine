package handlers

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"
	promdto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/internal/config"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/metrics"
	"github.com/threadify/engine/internal/sdkpb"
	"go.uber.org/zap"
	sharedauth "threadify-go/shared/auth"
	"threadify-go/shared/registry"
)

type rpcTestPlan struct{ domain.PlanService }

func (rpcTestPlan) CheckCompany(context.Context, string) error { return nil }

type rpcTestService struct {
	domain.ThreadService
	started atomic.Int32
	closed  atomic.Int32
	waits   chan domain.WaitRequest
	records chan *domain.RecordEventCmd
}

func (s *rpcTestService) HandleConnect(_ context.Context, cmd *domain.ConnectCmd) *domain.ConnectResponse {
	if cmd.ApiKey != "service-key" {
		return &domain.ConnectResponse{Action: ActionConnect, Status: StatusError, Message: "invalid credentials"}
	}
	return &domain.ConnectResponse{Action: ActionConnect, Status: StatusSuccess, OwnerID: "owner", CompanyID: "company", TeamID: "team", IsDefaultTeam: true}
}
func (s *rpcTestService) HandleStartThread(_ context.Context, cmd *domain.StartThreadCmd, _, _ string) *domain.StartThreadResponse {
	s.started.Add(1)
	return &domain.StartThreadResponse{Action: cmd.Action, Status: StatusSuccess, ThreadID: "thread-" + cmd.ThreadKey, ThreadKey: cmd.ThreadKey, Label: cmd.Label, Refs: cmd.Refs}
}
func (s *rpcTestService) HandleClose(string) *domain.CloseConnectionResponse {
	s.closed.Add(1)
	return &domain.CloseConnectionResponse{Action: ActionCloseConnection, Status: StatusSuccess}
}
func (s *rpcTestService) HandleRecordEvent(_ context.Context, cmd *domain.RecordEventCmd, _, _ string) *domain.RecordEventResponse {
	s.records <- cmd
	return &domain.RecordEventResponse{Action: ActionRecordThreadEvent, Status: StatusSuccess, StepID: "recorded-step"}
}
func (s *rpcTestService) HandleWait(_ context.Context, req domain.WaitRequest, _, _ string) *domain.WaitResult {
	return &domain.WaitResult{Action: req.Action, Status: StatusSuccess, ThreadID: req.ThreadID, StepName: req.StepName, Decision: "pending"}
}
func (s *rpcTestService) AwaitWait(ctx context.Context, req domain.WaitRequest, _, _ string) *domain.WaitResult {
	select {
	case s.waits <- req:
	case <-ctx.Done():
	}
	<-ctx.Done()
	return &domain.WaitResult{Action: req.Action, Status: StatusSuccess, ThreadID: req.ThreadID, StepName: req.StepName, Decision: "cancelled"}
}

func rpcTestServer(t *testing.T) (*SDKRPCHandler, *rpcTestService, *httptest.Server) {
	t.Helper()
	svc := &rpcTestService{waits: make(chan domain.WaitRequest, 8), records: make(chan *domain.RecordEventCmd, 8)}
	dispatcher := NewSDKDispatcher(svc, nil, nil, nil, nil, rpcTestPlan{}, &config.SDKConfig{ReadDeadlineSeconds: 60}, zap.NewNop())
	rpc := NewSDKRPCHandler(dispatcher)
	server := httptest.NewUnstartedServer(rpc.Wrap(http.NotFoundHandler()))
	server.EnableHTTP2 = true
	server.StartTLS()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		require.NoError(t, rpc.Shutdown(ctx))
		server.Close()
	})
	return rpc, svc, server
}
func rpcClient[T any](server *httptest.Server, method string, opts ...connect.ClientOption) *connect.Client[T, sdkpb.OperationResponse] {
	return connect.NewClient[T, sdkpb.OperationResponse](server.Client(), server.URL+SDKRPCPath+method, opts...)
}
func rpcRequest[T any](message *T, sessionID string) *connect.Request[T] {
	request := connect.NewRequest(message)
	request.Header().Set(rpcSessionHeader, sessionID)
	return request
}
func rpcConnect(t *testing.T, server *httptest.Server, options ...connect.ClientOption) string {
	t.Helper()
	response, err := rpcClient[sdkpb.ConnectRequest](server, "Connect", options...).CallUnary(context.Background(), connect.NewRequest(&sdkpb.ConnectRequest{ApiKey: "service-key"}))
	require.NoError(t, err)
	require.Equal(t, StatusSuccess, response.Msg.Status)
	require.NotEmpty(t, response.Msg.SessionId)
	return response.Msg.SessionId
}

func activeConnectionsGauge(t *testing.T) float64 {
	t.Helper()
	var m promdto.Metric
	require.NoError(t, metrics.ActiveConnections.Write(&m))
	return m.GetGauge().GetValue()
}

func TestSDKRPCNativeAndWebUseSameOperations(t *testing.T) {
	for _, protocol := range []struct {
		name   string
		option connect.ClientOption
	}{{"grpc", connect.WithGRPC()}, {"grpc_web", connect.WithGRPCWeb()}} {
		t.Run(protocol.name, func(t *testing.T) {
			handler, svc, server := rpcTestServer(t)
			activeBefore := activeConnectionsGauge(t)
			session := rpcConnect(t, server, protocol.option)
			require.Equal(t, activeBefore+1, activeConnectionsGauge(t))
			started, err := rpcClient[sdkpb.StartThreadRequest](server, "StartThread", protocol.option).CallUnary(context.Background(), rpcRequest(&sdkpb.StartThreadRequest{
				RequestId: "create", ThreadKey: "order:123", Label: "Order", Refs: map[string]string{"customer": "42"},
			}, session))
			require.NoError(t, err)
			fields := started.Msg.Data.AsMap()
			require.Equal(t, "thread-order:123", fields["threadId"])
			require.Equal(t, "create", fields["requestId"])
			require.Equal(t, map[string]any{"customer": "42"}, fields["refs"])
			require.EqualValues(t, 1, svc.started.Load())
			reported, err := rpcClient[sdkpb.RecordThreadEventRequest](server, "RecordThreadEvent", protocol.option).CallUnary(context.Background(), rpcRequest(&sdkpb.RecordThreadEventRequest{
				ThreadId: "thread-order:123", StepName: "empty-context", Context: map[string]string{}, Status: "success",
			}, session))
			require.NoError(t, err)
			require.Equal(t, StatusSuccess, reported.Msg.Status)
			record := <-svc.records
			require.NotNil(t, record.Context, "an empty protobuf map must remain a valid empty event context")
			require.Empty(t, record.Context)
			heartbeat, err := rpcClient[sdkpb.EmptyRequest](server, "Heartbeat", protocol.option).CallUnary(context.Background(), rpcRequest(&sdkpb.EmptyRequest{}, session))
			require.NoError(t, err)
			require.NotContains(t, heartbeat.Msg.Data.AsMap(), "requestId", "uncorrelated RPC replies must not invent an SDK dispatcher ID")
			_, err = rpcClient[sdkpb.EmptyRequest](server, "Heartbeat", protocol.option).CallUnary(context.Background(), rpcRequest(&sdkpb.EmptyRequest{}, "another-instance-session"))
			require.Equal(t, connect.CodeUnauthenticated, connect.CodeOf(err))
			require.Contains(t, err.Error(), "instance that accepted Connect")
			_, err = rpcClient[sdkpb.EmptyRequest](server, "CloseConnection", protocol.option).CallUnary(context.Background(), rpcRequest(&sdkpb.EmptyRequest{}, session))
			require.NoError(t, err)
			require.Empty(t, handler.snapshot())
			require.Equal(t, activeBefore, activeConnectionsGauge(t))
			require.EqualValues(t, 1, svc.closed.Load())
		})
	}
}

func TestSDKRPCWaitCancellationDoesNotBlockOtherOperations(t *testing.T) {
	handler, svc, server := rpcTestServer(t)
	session := rpcConnect(t, server, connect.WithGRPC())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := rpcClient[sdkpb.WaitRequest](server, "Can", connect.WithGRPC()).CallUnary(ctx, rpcRequest(&sdkpb.WaitRequest{ThreadId: "thread", StepName: "charge", Await: true, TimeoutMs: 300000}, session))
		done <- err
	}()
	select {
	case <-svc.waits:
	case <-time.After(2 * time.Second):
		t.Fatal("wait did not start")
	}
	_, err := rpcClient[sdkpb.EmptyRequest](server, "Heartbeat", connect.WithGRPC()).CallUnary(context.Background(), rpcRequest(&sdkpb.EmptyRequest{}, session))
	require.NoError(t, err, "a pending Can must not serialize unrelated unary calls")
	cancel()
	select {
	case err := <-done:
		require.Equal(t, connect.CodeCanceled, connect.CodeOf(err))
	case <-time.After(2 * time.Second):
		t.Fatal("cancellation did not reach RPC")
	}
	require.Eventually(t, func() bool {
		handler.dispatcher.waitMu.Lock()
		defer handler.dispatcher.waitMu.Unlock()
		return handler.dispatcher.activeWaits == 0
	}, time.Second, time.Millisecond)
	_, err = rpcClient[sdkpb.StartThreadRequest](server, "StartThread", connect.WithGRPC()).CallUnary(context.Background(), rpcRequest(&sdkpb.StartThreadRequest{ThreadKey: "after-cancel"}, session))
	require.NoError(t, err)
}

func TestSDKRPCWatchReadyPushAndDisconnectCleanup(t *testing.T) {
	handler, svc, server := rpcTestServer(t)
	sessionID := rpcConnect(t, server, connect.WithGRPC())
	session, err := handler.findSession(http.Header{rpcSessionHeader: []string{sessionID}})
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream, err := rpcClient[sdkpb.EmptyRequest](server, "Watch", connect.WithGRPC()).CallServerStream(ctx, rpcRequest(&sdkpb.EmptyRequest{}, sessionID))
	require.NoError(t, err)
	require.True(t, stream.Receive())
	require.Equal(t, "ready", stream.Msg().Data.AsMap()["action"])
	require.NoError(t, session.session.SendMessage(map[string]any{"action": "job_run", "runId": "run", "input": map[string]any{"count": 1}}))
	require.True(t, stream.Receive())
	require.Equal(t, "run", stream.Msg().Data.AsMap()["runId"])
	cancel()
	require.False(t, stream.Receive())
	require.Eventually(t, func() bool { return len(handler.snapshot()) == 0 && svc.closed.Load() == 1 }, time.Second, time.Millisecond)
}

func TestSDKRPCBrowserRecordsScopedStepByKey(t *testing.T) {
	handler, svc, server := rpcTestServer(t)
	const origin = "https://app.example"
	handler.originAllowed = func(r *http.Request) bool { return r.Header.Get("Origin") == origin }
	sessionID := rpcConnect(t, server, connect.WithGRPCWeb())
	session := handler.snapshot()[0]
	session.opMu.Lock()
	session.session.browserToken, session.session.browserOrigin = "grant", origin
	session.opMu.Unlock()
	handler.verifyBrowser = func(context.Context, string, string) (*sharedauth.BrowserCapability, error) {
		return &sharedauth.BrowserCapability{
			OwnerID: "owner", CompanyID: "company", TeamID: "team", IsDefaultTeam: true,
			Actions: []string{ActionStartThread, ActionRecordThreadEvent}, ThreadKeys: []string{"cart:123"},
		}, nil
	}
	client := rpcClient[sdkpb.RecordThreadEventRequest](server, "RecordThreadEvent", connect.WithGRPCWeb())
	report := func(key string) (*connect.Response[sdkpb.OperationResponse], error) {
		req := rpcRequest(&sdkpb.RecordThreadEventRequest{
			ThreadKey: key, StepName: "checkout", Status: "success", Context: map[string]string{"region": "eu"},
			StartedAt: "2026-12-01T10:00:00Z", FinishedAt: "2026-12-01T10:00:05Z",
			SubSteps: []*sdkpb.SubStep{{Name: "validate_cart", Status: "success"}},
		}, sessionID)
		req.Header().Set("Origin", origin)
		return client.CallUnary(context.Background(), req)
	}
	_, err := report("cart:456")
	require.Equal(t, connect.CodePermissionDenied, connect.CodeOf(err))
	require.Zero(t, svc.started.Load())
	require.Empty(t, svc.records)
	reply, err := report("cart:123")
	require.NoError(t, err)
	require.Equal(t, StatusSuccess, reply.Msg.Status)
	require.Equal(t, "thread-cart:123", reply.Msg.Data.AsMap()["threadId"])
	require.EqualValues(t, 1, svc.started.Load())
	require.Len(t, svc.records, 1)
	event := <-svc.records
	require.Equal(t, "thread-cart:123", event.ThreadID)
	require.Equal(t, "eu", event.Context["region"])
	require.Equal(t, "2026-12-01T10:00:00Z", event.StartedAt)
	require.Equal(t, "2026-12-01T10:00:05Z", event.FinishedAt)
	require.Len(t, event.SubSteps, 1)
	require.Equal(t, "validate_cart", event.SubSteps[0].Name)
}

func TestSDKRPCBrowserScopeOriginRenewalAndPreflight(t *testing.T) {
	handler, svc, server := rpcTestServer(t)
	handler.originAllowed = func(r *http.Request) bool { return r.Header.Get("Origin") == "https://app.example" }
	sessionID := rpcConnect(t, server, connect.WithGRPCWeb())
	session := handler.snapshot()[0]
	session.opMu.Lock()
	session.session.browserToken, session.session.browserOrigin = "grant", "https://app.example"
	session.opMu.Unlock()
	handler.verifyBrowser = func(_ context.Context, token, origin string) (*sharedauth.BrowserCapability, error) {
		if origin != "https://app.example" {
			return nil, errors.New("origin")
		}
		capability := &sharedauth.BrowserCapability{OwnerID: "owner", CompanyID: "company", TeamID: "team", IsDefaultTeam: true, Actions: []string{ActionStartThread}, ThreadKeys: []string{"allowed"}}
		switch token {
		case "grant", "renewed":
			return capability, nil
		case "wrong-team":
			capability.TeamID = "other"
			return capability, nil
		default:
			return nil, errors.New("expired")
		}
	}
	browserReq := func(message *sdkpb.StartThreadRequest) *connect.Request[sdkpb.StartThreadRequest] {
		req := rpcRequest(message, sessionID)
		req.Header().Set("Origin", "https://app.example")
		return req
	}
	client := rpcClient[sdkpb.StartThreadRequest](server, "StartThread", connect.WithGRPCWeb())
	_, err := client.CallUnary(context.Background(), browserReq(&sdkpb.StartThreadRequest{ThreadKey: "forbidden"}))
	require.Equal(t, connect.CodePermissionDenied, connect.CodeOf(err))
	require.Zero(t, svc.started.Load())
	_, err = client.CallUnary(context.Background(), browserReq(&sdkpb.StartThreadRequest{ThreadKey: "allowed"}))
	require.NoError(t, err)
	wrongOrigin := browserReq(&sdkpb.StartThreadRequest{ThreadKey: "allowed"})
	wrongOrigin.Header().Del("Origin")
	_, err = client.CallUnary(context.Background(), wrongOrigin)
	require.Equal(t, connect.CodePermissionDenied, connect.CodeOf(err))
	renewal := rpcRequest(&sdkpb.RenewBrowserTokenRequest{BrowserToken: "wrong-team"}, sessionID)
	renewal.Header().Set("Origin", "https://app.example")
	_, err = rpcClient[sdkpb.RenewBrowserTokenRequest](server, "RenewBrowserToken", connect.WithGRPCWeb()).CallUnary(context.Background(), renewal)
	require.Equal(t, connect.CodePermissionDenied, connect.CodeOf(err))
	session.opMu.Lock()
	require.Equal(t, "grant", session.session.browserToken)
	session.opMu.Unlock()
	renewal.Msg.BrowserToken = "renewed"
	_, err = rpcClient[sdkpb.RenewBrowserTokenRequest](server, "RenewBrowserToken", connect.WithGRPCWeb()).CallUnary(context.Background(), renewal)
	require.NoError(t, err)
	watchReq := rpcRequest(&sdkpb.EmptyRequest{}, sessionID)
	watchReq.Header().Set("Origin", "https://app.example")
	watch, err := rpcClient[sdkpb.EmptyRequest](server, "Watch", connect.WithGRPCWeb()).CallServerStream(context.Background(), watchReq)
	require.NoError(t, err)
	require.False(t, watch.Receive())
	require.Equal(t, connect.CodePermissionDenied, connect.CodeOf(watch.Err()))
	for _, origin := range []string{"https://app.example", "https://evil.example"} {
		req, err := http.NewRequest(http.MethodOptions, server.URL+SDKRPCPath+"StartThread", nil)
		require.NoError(t, err)
		req.Header.Set("Origin", origin)
		req.Header.Set("Access-Control-Request-Method", "POST")
		req.Header.Set("Access-Control-Request-Headers", "content-type,x-grpc-web,x-threadify-session,grpc-timeout")
		response, err := server.Client().Do(req)
		require.NoError(t, err)
		response.Body.Close()
		if origin == "https://app.example" {
			require.Equal(t, http.StatusNoContent, response.StatusCode)
			require.Equal(t, origin, response.Header.Get("Access-Control-Allow-Origin"))
			require.Empty(t, response.Header.Get("Access-Control-Allow-Credentials"))
		} else {
			require.Equal(t, http.StatusForbidden, response.StatusCode)
		}
	}
}

func TestSDKRPCMeteringAndShutdown(t *testing.T) {
	handler, svc, server := rpcTestServer(t)
	var mu sync.Mutex
	usage := map[string]int64{}
	var denied atomic.Bool
	handler.meter = func(_ context.Context, increments ...registry.Usage) error {
		mu.Lock()
		defer mu.Unlock()
		for _, item := range increments {
			if denied.Load() && item.Metric == registry.InputRequests {
				return registry.ErrLimit
			}
			usage[item.Metric] += item.Count
		}
		return nil
	}
	session := rpcConnect(t, server, connect.WithGRPCWeb())
	mu.Lock()
	require.EqualValues(t, 1, usage[registry.InputRequests])
	require.EqualValues(t, 1, usage[registry.OutputMessages])
	require.Positive(t, usage[registry.InputBytes])
	require.Positive(t, usage[registry.OutputBytes])
	mu.Unlock()
	denied.Store(true)
	_, err := rpcClient[sdkpb.StartThreadRequest](server, "StartThread", connect.WithGRPCWeb()).CallUnary(context.Background(), rpcRequest(&sdkpb.StartThreadRequest{ThreadKey: "denied"}, session))
	require.Equal(t, connect.CodeResourceExhausted, connect.CodeOf(err))
	require.Zero(t, svc.started.Load())
	handler.BeginShutdown()
	_, err = rpcClient[sdkpb.EmptyRequest](server, "Heartbeat", connect.WithGRPCWeb()).CallUnary(context.Background(), rpcRequest(&sdkpb.EmptyRequest{}, session))
	require.Equal(t, connect.CodeUnavailable, connect.CodeOf(err))
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	require.NoError(t, handler.Shutdown(ctx))
	require.EqualValues(t, 1, svc.closed.Load())
}

func TestSDKRPCShutdownInterruptsUnreadWatch(t *testing.T) {
	handler, _, server := rpcTestServer(t)
	sessionID := rpcConnect(t, server, connect.WithGRPC())
	stream, err := rpcClient[sdkpb.EmptyRequest](server, "Watch", connect.WithGRPC()).CallServerStream(context.Background(), rpcRequest(&sdkpb.EmptyRequest{}, sessionID))
	require.NoError(t, err)
	defer stream.Close()
	require.True(t, stream.Receive())
	require.Equal(t, "ready", stream.Msg().Data.AsMap()["action"])
	session := handler.snapshot()[0]
	payload, err := rpcResponse(map[string]any{"action": "notification", "payload": strings.Repeat("x", 1024*1024)}, "")
	require.NoError(t, err)
	// Reusing an immutable message fills HTTP/2's receive window without
	// allocating a copy per delivery. The client intentionally stops reading.
	for range 40 {
		session.pushes <- payload
	}
	require.Eventually(t, func() bool { return len(session.pushes) < 40 }, time.Second, time.Millisecond)
	time.Sleep(50 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	require.NoError(t, handler.Shutdown(ctx), "cancelling the session must interrupt blocked HTTP/2 writes")
}
