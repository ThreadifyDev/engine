package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/threadify/engine/internal/sdkpb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"
	"google.golang.org/protobuf/types/known/structpb"
)

const (
	grpcTestService       = "threadify.v1.ThreadifyService"
	grpcTestMethodConnect = "Connect"
	grpcTestSessionHeader = "x-threadify-session"
	grpcTestMaxMsgSize    = 2 * 1024 * 1024
	grpcTestDefaultWait   = 15 * time.Second
)

var grpcTestMethods = map[string]string{
	"connect":           grpcTestMethodConnect,
	"closeConnection":   "CloseConnection",
	"heartbeat":         "Heartbeat",
	"renewBrowserToken": "RenewBrowserToken",
	"thread":            "StartThread",
	"startThread":       "StartThread",
	"recordThreadEvent": "RecordThreadEvent",
	"can":               "Can",
	"waitFor":           "WaitFor",
	"addRefs":           "AddRefs",
	"closeThread":       "CloseThread",
	"threadEnd":         "CloseThread",
	"inviteParty":       "InviteParty",
	"joinThread":        "JoinThread",
	"subscribe":         "Subscribe",
	"unsubscribe":       "Unsubscribe",
	"ack_notification":  "AcknowledgeNotification",
	"register_jobs":     "RegisterJobs",
	"job_heartbeat":     "JobHeartbeat",
	"job_step_load":     "JobStepLoad",
	"job_step_save":     "JobStepSave",
	"job_complete":      "JobComplete",
	"job_fail":          "JobFail",
	"job_release":       "JobRelease",
}

// grpcTestClient speaks native h2c gRPC against threadify.v1.ThreadifyService
// using typed protobuf messages via dynamicpb + protojson.
type grpcTestClient struct {
	channel   *grpc.ClientConn
	prefix    string
	ctx       context.Context
	cancel    context.CancelFunc
	mu        sync.Mutex
	sessionID string
	closeOnce sync.Once
	sentBytes atomic.Int64
	recvBytes atomic.Int64
}

func dialGRPCTestClient(baseURL string) (*grpcTestClient, error) {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil {
		return nil, fmt.Errorf("parse Engine URL %q: %w", baseURL, err)
	}
	port := u.Port()
	if port == "" {
		port = "80"
	}
	channel, err := grpc.NewClient(
		"dns:///"+net.JoinHostPort(u.Hostname(), port),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDisableRetry(),
		grpc.WithDefaultCallOptions(
			grpc.MaxCallRecvMsgSize(grpcTestMaxMsgSize),
			grpc.MaxCallSendMsgSize(grpcTestMaxMsgSize),
		),
	)
	if err != nil {
		return nil, fmt.Errorf("create gRPC client for %q: %w", baseURL, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &grpcTestClient{
		channel: channel,
		prefix:  strings.TrimRight(u.EscapedPath(), "/"),
		ctx:     ctx,
		cancel:  cancel,
	}, nil
}

func newGRPCTestClient(t testing.TB, baseURL string) *grpcTestClient {
	t.Helper()
	client, err := dialGRPCTestClient(baseURL)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func connectGRPCTestClient(t testing.TB, baseURL, apiKey, serviceName string) *grpcTestClient {
	t.Helper()
	client := newGRPCTestClient(t, baseURL)
	resp, err := client.Send("connect", map[string]any{
		"apiKey":      apiKey,
		"serviceName": serviceName,
	})
	if err != nil || resp["status"] != "success" {
		client.Close()
		t.Fatalf("gRPC connect %s failed: err=%v resp=%v", baseURL, err, resp)
	}
	return client
}

func (c *grpcTestClient) path(method string) string {
	return c.prefix + "/" + grpcTestService + "/" + method
}

func (c *grpcTestClient) SessionID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sessionID
}

func (c *grpcTestClient) setSessionID(id string) {
	c.mu.Lock()
	c.sessionID = id
	c.mu.Unlock()
}

func (c *grpcTestClient) SentBytes() int64 { return c.sentBytes.Load() }
func (c *grpcTestClient) RecvBytes() int64 { return c.recvBytes.Load() }

func buildGRPCRequest(action string, payload map[string]any) (string, *dynamicpb.Message, error) {
	method := grpcTestMethods[action]
	if method == "" {
		return "", nil, fmt.Errorf("unsupported gRPC operation %q", action)
	}
	service := (&sdkpb.OperationResponse{}).ProtoReflect().Descriptor().ParentFile().Services().ByName("ThreadifyService")
	descriptor := service.Methods().ByName(protoreflect.Name(method))
	req := dynamicpb.NewMessage(descriptor.Input())
	fields := make(map[string]any, len(payload))
	for key, value := range payload {
		if key == "action" {
			continue
		}
		if method == "AcknowledgeNotification" && key == "ackToken" {
			key = "ack_token"
		}
		fields[key] = value
	}
	raw, err := json.Marshal(fields)
	if err == nil {
		err = protojson.Unmarshal(raw, req)
	}
	if err != nil {
		return "", nil, fmt.Errorf("encode %s: %w", method, err)
	}
	return method, req, nil
}

func decodeGRPCResponse(resp *sdkpb.OperationResponse, action, requestID string) map[string]any {
	result := resp.GetData().AsMap()
	if result == nil {
		result = map[string]any{}
	}
	if _, ok := result["action"]; !ok && action != "" {
		result["action"] = action
	}
	setNonEmptyField(result, "status", resp.GetStatus())
	setNonEmptyField(result, "code", resp.GetCode())
	setNonEmptyField(result, "message", resp.GetMessage())
	setNonEmptyField(result, "sessionId", resp.GetSessionId())
	if requestID != "" {
		result["requestId"] = requestID
	} else {
		delete(result, "requestId")
	}
	return result
}

func setNonEmptyField(dst map[string]any, key, value string) {
	if value != "" {
		dst[key] = value
	}
}

func (c *grpcTestClient) Call(ctx context.Context, action string, payload map[string]any) (map[string]any, error) {
	method, req, err := buildGRPCRequest(action, payload)
	if err != nil {
		return nil, err
	}
	callCtx, cancel := c.prepareCallContext(ctx, method)
	defer cancel()
	resp := &sdkpb.OperationResponse{}
	if err := c.channel.Invoke(callCtx, c.path(method), req, resp); err != nil {
		return nil, err
	}
	c.sentBytes.Add(int64(proto.Size(req) + 5))
	c.recvBytes.Add(int64(proto.Size(resp) + 5))
	reqID, _ := payload["requestId"].(string)
	result := decodeGRPCResponse(resp, action, reqID)
	if method == grpcTestMethodConnect && result["status"] == "success" {
		if resp.GetSessionId() == "" {
			return nil, errors.New("engine returned no gRPC session ID")
		}
		c.setSessionID(resp.GetSessionId())
	}
	return result, nil
}

func (c *grpcTestClient) prepareCallContext(ctx context.Context, method string) (context.Context, func()) {
	timeoutCancel := func() {}
	if _, bounded := ctx.Deadline(); !bounded {
		ctx, timeoutCancel = context.WithTimeout(ctx, grpcTestDefaultWait)
	}
	callCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(c.ctx, cancel)
	if sessionID := c.SessionID(); method != grpcTestMethodConnect && sessionID != "" {
		callCtx = metadata.AppendToOutgoingContext(callCtx, grpcTestSessionHeader, sessionID)
	}
	return callCtx, func() {
		stop()
		cancel()
		timeoutCancel()
	}
}

func (c *grpcTestClient) Send(action string, payload map[string]any) (map[string]any, error) {
	return c.Call(context.Background(), action, payload)
}

func (c *grpcTestClient) MustSend(t testing.TB, action string, payload map[string]any, wantStatus string) map[string]any {
	t.Helper()
	resp, err := c.Send(action, payload)
	if err != nil {
		t.Fatalf("%s RPC failed: %v", action, err)
	}
	if wantStatus != "" && resp["status"] != wantStatus {
		t.Fatalf("%s: wanted status %q, got %v", action, wantStatus, resp)
	}
	return resp
}

func (c *grpcTestClient) StartWatch(ctx context.Context) (<-chan map[string]any, <-chan error, error) {
	sessionID := c.SessionID()
	if sessionID == "" {
		return nil, nil, errors.New("gRPC session is not connected")
	}
	watchCtx, watchCancel := context.WithCancel(c.ctx)
	watchCtx = metadata.AppendToOutgoingContext(watchCtx, grpcTestSessionHeader, sessionID)
	stream, err := c.channel.NewStream(watchCtx, &grpc.StreamDesc{ServerStreams: true}, c.path("Watch"))
	if err != nil {
		watchCancel()
		return nil, nil, err
	}
	empty := &sdkpb.EmptyRequest{}
	if err := stream.SendMsg(empty); err != nil {
		watchCancel()
		return nil, nil, err
	}
	if err := stream.CloseSend(); err != nil {
		watchCancel()
		return nil, nil, err
	}
	c.sentBytes.Add(int64(proto.Size(empty) + 5))
	if err := c.awaitWatchReady(ctx, stream); err != nil {
		watchCancel()
		return nil, nil, err
	}
	pushes := make(chan map[string]any, 64)
	watchErr := make(chan error, 1)
	go c.readWatch(stream, watchCancel, pushes, watchErr)
	return pushes, watchErr, nil
}

func (c *grpcTestClient) awaitWatchReady(ctx context.Context, stream grpc.ClientStream) error {
	if _, bounded := ctx.Deadline(); !bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, grpcTestDefaultWait)
		defer cancel()
	}
	ready := make(chan error, 1)
	go func() {
		resp := &sdkpb.OperationResponse{}
		err := stream.RecvMsg(resp)
		if err == nil {
			c.recvBytes.Add(int64(proto.Size(resp) + 5))
			msg := decodeGRPCResponse(resp, "", "")
			if msg["action"] != "ready" || msg["status"] != "success" {
				err = fmt.Errorf("unexpected Watch ready message: %v", msg)
			}
		}
		ready <- err
	}()
	select {
	case err := <-ready:
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-c.ctx.Done():
		return c.ctx.Err()
	}
}

func (c *grpcTestClient) readWatch(stream grpc.ClientStream, watchCancel context.CancelFunc, pushes chan<- map[string]any, watchErr chan<- error) {
	defer watchCancel()
	defer close(pushes)
	for {
		resp := &sdkpb.OperationResponse{}
		if err := stream.RecvMsg(resp); err != nil {
			watchErr <- err
			return
		}
		c.recvBytes.Add(int64(proto.Size(resp) + 5))
		msg := decodeGRPCResponse(resp, "", "")
		if msg["action"] == "ready" {
			continue
		}
		select {
		case pushes <- msg:
		case <-c.ctx.Done():
			watchErr <- c.ctx.Err()
			return
		}
	}
}

func (c *grpcTestClient) OpenWatch(t testing.TB) (<-chan map[string]any, <-chan error) {
	t.Helper()
	pushes, watchErr, err := c.StartWatch(context.Background())
	if err != nil {
		t.Fatalf("open gRPC Watch stream: %v", err)
	}
	return pushes, watchErr
}

func (c *grpcTestClient) Close() {
	c.closeOnce.Do(func() {
		if sessionID := c.SessionID(); sessionID != "" && c.ctx.Err() == nil {
			closeCtx, cancel := context.WithTimeout(context.Background(), time.Second)
			closeCtx = metadata.AppendToOutgoingContext(closeCtx, grpcTestSessionHeader, sessionID)
			_ = c.channel.Invoke(closeCtx, c.path("CloseConnection"), &sdkpb.EmptyRequest{}, &sdkpb.OperationResponse{})
			cancel()
		}
		c.cancel()
		_ = c.channel.Close()
	})
}

func startMockH2CRPCServer(t *testing.T, label, prefix string, watchStop <-chan struct{}) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	sessionID := "sess-" + label
	mux.Handle("/"+grpcTestService+"/Connect", connect.NewUnaryHandler(
		"/"+grpcTestService+"/Connect",
		func(_ context.Context, _ *connect.Request[sdkpb.ConnectRequest]) (*connect.Response[sdkpb.OperationResponse], error) {
			data, _ := structpb.NewStruct(map[string]any{"action": "connect", "status": "success", "backend": label})
			return connect.NewResponse(&sdkpb.OperationResponse{Status: "success", SessionId: sessionID, Data: data}), nil
		},
	))
	mux.Handle("/"+grpcTestService+"/StartThread", connect.NewUnaryHandler(
		"/"+grpcTestService+"/StartThread",
		func(_ context.Context, req *connect.Request[sdkpb.StartThreadRequest]) (*connect.Response[sdkpb.OperationResponse], error) {
			if req.Header().Get("X-Threadify-Session") != sessionID {
				return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("wrong backend session"))
			}
			data, _ := structpb.NewStruct(map[string]any{"action": "startThread", "status": "success", "threadId": "thr-" + label})
			return connect.NewResponse(&sdkpb.OperationResponse{Status: "success", Data: data}), nil
		},
	))
	mux.Handle("/"+grpcTestService+"/CloseConnection", connect.NewUnaryHandler(
		"/"+grpcTestService+"/CloseConnection",
		func(_ context.Context, _ *connect.Request[sdkpb.EmptyRequest]) (*connect.Response[sdkpb.OperationResponse], error) {
			return connect.NewResponse(&sdkpb.OperationResponse{Status: "success"}), nil
		},
	))
	mux.Handle("/"+grpcTestService+"/Watch", connect.NewServerStreamHandler(
		"/"+grpcTestService+"/Watch",
		func(ctx context.Context, req *connect.Request[sdkpb.EmptyRequest], stream *connect.ServerStream[sdkpb.OperationResponse]) error {
			if req.Header().Get("X-Threadify-Session") != sessionID {
				return connect.NewError(connect.CodeUnauthenticated, errors.New("wrong backend session"))
			}
			ready, _ := structpb.NewStruct(map[string]any{"action": "ready", "status": "success"})
			if err := stream.Send(&sdkpb.OperationResponse{Status: "success", Data: ready}); err != nil {
				return err
			}
			push, _ := structpb.NewStruct(map[string]any{"action": "job_run", "status": "success", "runId": "run-1"})
			if err := stream.Send(&sdkpb.OperationResponse{Status: "success", Data: push}); err != nil {
				return err
			}
			select {
			case <-ctx.Done():
				return connect.NewError(connect.CodeCanceled, ctx.Err())
			case <-watchStop:
				return connect.NewError(connect.CodeUnavailable, errors.New("shutting down"))
			}
		},
	))
	var handler http.Handler = mux
	if prefix != "" {
		handler = http.StripPrefix(prefix, mux)
	}
	srv := httptest.NewUnstartedServer(handler)
	srv.Config.Protocols = new(http.Protocols)
	srv.Config.Protocols.SetHTTP1(true)
	srv.Config.Protocols.SetUnencryptedHTTP2(true)
	srv.Start()
	t.Cleanup(srv.Close)
	return srv
}

func TestGRPCTestClientPrefixAndWatch(t *testing.T) {
	stopA := make(chan struct{})
	srvA := startMockH2CRPCServer(t, "a", "/proxy/prefix", stopA)
	client := connectGRPCTestClient(t, srvA.URL+"/proxy/prefix", "tf_test", "unit")
	defer client.Close()
	pushes, watchErr := client.OpenWatch(t)
	started := client.MustSend(t, "startThread", map[string]any{"label": "ok", "role": "owner"}, "success")
	if started["threadId"] != "thr-a" {
		t.Fatalf("unexpected threadId: %v", started)
	}
	if client.SentBytes() <= 0 || client.RecvBytes() <= 0 {
		t.Fatalf("expected positive byte counts, got sent=%d recv=%d", client.SentBytes(), client.RecvBytes())
	}
	select {
	case msg := <-pushes:
		if msg["action"] != "job_run" || msg["runId"] != "run-1" {
			t.Fatalf("unexpected Watch push: %v", msg)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Watch push")
	}
	close(stopA)
	assertWatchClosedOnShutdown(t, watchErr)
}

func TestGRPCTestClientSharedProxyAndErrors(t *testing.T) {
	stopB := make(chan struct{})
	defer close(stopB)
	srv1 := startMockH2CRPCServer(t, "1", "", stopB)
	srv2 := startMockH2CRPCServer(t, "2", "", stopB)
	proxyURL := startSharedProxy(t, srv1.URL, srv2.URL)
	c1 := connectGRPCTestClient(t, proxyURL, "tf_test", "peer-1")
	defer c1.Close()
	c2 := connectGRPCTestClient(t, proxyURL, "tf_test", "peer-2")
	defer c2.Close()
	t1 := c1.MustSend(t, "startThread", map[string]any{"label": "p1"}, "success")["threadId"].(string)
	t2 := c2.MustSend(t, "startThread", map[string]any{"label": "p2"}, "success")["threadId"].(string)
	if t1 == t2 {
		t.Fatalf("expected consecutive gRPC clients to hit distinct backends, both hit %s", t1)
	}
	unauth := newGRPCTestClient(t, srv1.URL)
	defer unauth.Close()
	if _, err := unauth.Send("startThread", map[string]any{"label": "denied"}); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("expected Unauthenticated gRPC error, got %v", err)
	}
}
