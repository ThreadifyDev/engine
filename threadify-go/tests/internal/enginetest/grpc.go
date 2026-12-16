package enginetest

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/internal/sdkpb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"
)

const (
	grpcServiceName    = "threadify.v1.ThreadifyService"
	grpcSessionHeader  = "x-threadify-session"
	grpcMaxMessageSize = 2 * 1024 * 1024
	grpcDefaultTimeout = 20 * time.Second
)

var grpcActionMethods = map[string]string{
	"connect":           "Connect",
	"closeConnection":   "CloseConnection",
	"heartbeat":         "Heartbeat",
	"renewBrowserToken": "RenewBrowserToken",
	"startThread":       "StartThread",
	"thread":            "StartThread",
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

// GRPCClient is a native HTTP/2 (h2c / TLS) gRPC test client for threadify.v1.ThreadifyService.
type GRPCClient struct {
	channel *grpc.ClientConn
	prefix  string
	ctx     context.Context
	cancel  context.CancelFunc

	mu            sync.Mutex
	sessionID     string
	sessionClosed bool
	watchStarted  bool
	pushes        chan map[string]any
	watchErr      error
	closing       bool

	closeOnce sync.Once
	closeErr  error
}

// NewGRPCClient creates a native gRPC client targeting baseURL (preserving any path prefix).
func NewGRPCClient(baseURL string) (*GRPCClient, error) {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil {
		return nil, fmt.Errorf("parse base URL: %w", err)
	}
	if u.Hostname() == "" {
		return nil, fmt.Errorf("invalid base URL %q: missing host", baseURL)
	}

	port := u.Port()
	var creds credentials.TransportCredentials
	switch u.Scheme {
	case "https":
		creds = credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS12})
		if port == "" {
			port = "443"
		}
	case "http":
		creds = insecure.NewCredentials()
		if port == "" {
			port = "80"
		}
	default:
		return nil, fmt.Errorf("unsupported URL scheme %q in %q", u.Scheme, baseURL)
	}

	channel, err := grpc.NewClient(
		"dns:///"+net.JoinHostPort(u.Hostname(), port),
		grpc.WithTransportCredentials(creds),
		grpc.WithDisableRetry(),
		grpc.WithDefaultCallOptions(
			grpc.MaxCallRecvMsgSize(grpcMaxMessageSize),
			grpc.MaxCallSendMsgSize(grpcMaxMessageSize),
		),
	)
	if err != nil {
		return nil, fmt.Errorf("dial gRPC %q: %w", baseURL, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	return &GRPCClient{
		channel: channel,
		prefix:  strings.TrimRight(u.EscapedPath(), "/"),
		ctx:     ctx,
		cancel:  cancel,
		pushes:  make(chan map[string]any, 256),
	}, nil
}

// DialGRPC creates a GRPCClient for baseURL and registers automatic cleanup on t.
func DialGRPC(t testing.TB, baseURL string) *GRPCClient {
	t.Helper()
	client, err := NewGRPCClient(baseURL)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func (c *GRPCClient) methodPath(method string) string {
	return c.prefix + "/" + grpcServiceName + "/" + method
}

// SessionID returns the session ID captured from Connect, if any.
func (c *GRPCClient) SessionID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sessionID
}

// Connect authenticates a service API key session and requires status == "success".
func (c *GRPCClient) Connect(t testing.TB, apiKey string, serviceName ...string) map[string]any {
	t.Helper()
	payload := map[string]any{
		"action": "connect",
		"apiKey": apiKey,
	}
	if len(serviceName) > 0 && serviceName[0] != "" {
		payload["serviceName"] = serviceName[0]
	}
	resp := c.Call(t, payload)
	require.Equal(t, "success", resp["status"], "gRPC Connect failed: %v", resp)
	return resp
}

// Call executes a unary RPC for payload["action"] and requires no gRPC transport error.
func (c *GRPCClient) Call(t testing.TB, payload map[string]any) map[string]any {
	t.Helper()
	resp, err := c.CallRaw(context.Background(), payload)
	require.NoError(t, err, "gRPC call %q failed", payload["action"])
	return resp
}

// CallRaw encodes payload["action"] to the matching typed protobuf message, invokes the unary RPC,
// captures sessionId on Connect, and returns the decoded response map.
func (c *GRPCClient) CallRaw(ctx context.Context, payload map[string]any) (map[string]any, error) {
	action, _ := payload["action"].(string)
	requestID, _ := payload["requestId"].(string)
	method, reqMsg, err := encodeGRPCRequest(payload)
	if err != nil {
		return nil, err
	}

	callCtx, cancel := c.prepareCallContext(ctx, method)
	defer cancel()

	resp := &sdkpb.OperationResponse{}
	if err := c.channel.Invoke(callCtx, c.methodPath(method), reqMsg, resp); err != nil {
		return nil, err
	}

	result := decodeGRPCResponse(resp, action, requestID)
	c.updateSessionState(method, result)
	return result, nil
}

func (c *GRPCClient) prepareCallContext(ctx context.Context, method string) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	callCtx, cancel := withDefaultTimeout(ctx, grpcDefaultTimeout)
	if method != "Connect" {
		if sid := c.SessionID(); sid != "" {
			callCtx = metadata.AppendToOutgoingContext(callCtx, grpcSessionHeader, sid)
		}
	}
	return callCtx, cancel
}

func (c *GRPCClient) updateSessionState(method string, result map[string]any) {
	if result["status"] != "success" {
		return
	}
	switch method {
	case "Connect":
		if sid, _ := result["sessionId"].(string); sid != "" {
			c.mu.Lock()
			c.sessionID = sid
			c.sessionClosed = false
			c.mu.Unlock()
		}
	case "CloseConnection":
		c.mu.Lock()
		c.sessionClosed = true
		c.mu.Unlock()
	}
}

// InvokeRaw invokes an arbitrary method name under threadify.v1.ThreadifyService using the
// current session metadata (if connected). Useful for negative protocol tests.
func (c *GRPCClient) InvokeRaw(ctx context.Context, method string, req proto.Message, opts ...grpc.CallOption) (*sdkpb.OperationResponse, error) {
	callCtx, cancel := c.prepareCallContext(ctx, method)
	defer cancel()
	resp := &sdkpb.OperationResponse{}
	if err := c.channel.Invoke(callCtx, c.methodPath(method), req, resp, opts...); err != nil {
		return nil, err
	}
	return resp, nil
}

type rawProtoCodec struct{}

func (rawProtoCodec) Name() string { return "proto" }

func (rawProtoCodec) Marshal(v any) ([]byte, error) {
	b, ok := v.([]byte)
	if !ok {
		return nil, fmt.Errorf("rawProtoCodec: expected []byte, got %T", v)
	}
	return b, nil
}

func (rawProtoCodec) Unmarshal(data []byte, v any) error {
	if msg, ok := v.(proto.Message); ok {
		return proto.Unmarshal(data, msg)
	}
	return nil
}

// InvokeRawBytes sends raw protobuf wire bytes to method. Useful for malformed-payload tests.
func (c *GRPCClient) InvokeRawBytes(ctx context.Context, method string, raw []byte) (*sdkpb.OperationResponse, error) {
	callCtx, cancel := c.prepareCallContext(ctx, method)
	defer cancel()
	resp := &sdkpb.OperationResponse{}
	//nolint:staticcheck // ForceCodec is the simplest test helper for sending invalid wire bytes.
	if err := c.channel.Invoke(callCtx, c.methodPath(method), raw, resp, grpc.ForceCodec(rawProtoCodec{})); err != nil {
		return nil, err
	}
	return resp, nil
}

// OpenWatch opens the Watch server stream for server-pushed notifications and job runs,
// waits for the initial ready acknowledgement, and fails t if opening Watch fails.
func (c *GRPCClient) OpenWatch(t testing.TB) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	require.NoError(t, c.OpenWatchContext(ctx))
}

// OpenWatchContext opens the Watch server stream and waits for the initial ready frame.
func (c *GRPCClient) OpenWatchContext(ctx context.Context) error {
	sessionID, err := c.claimWatchSession()
	if err != nil {
		return err
	}

	stream, err := c.openWatchStream(sessionID)
	if err != nil {
		c.resetWatchStarted()
		return err
	}

	if err := c.awaitWatchReady(ctx, stream); err != nil {
		return err
	}

	go c.watchLoop(stream)
	return nil
}

func (c *GRPCClient) claimWatchSession() (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.watchStarted {
		return "", errors.New("Watch already open on this GRPCClient")
	}
	if c.sessionID == "" {
		return "", errors.New("cannot open Watch before Connect")
	}
	c.watchStarted = true
	return c.sessionID, nil
}

func (c *GRPCClient) resetWatchStarted() {
	c.mu.Lock()
	c.watchStarted = false
	c.mu.Unlock()
}

func (c *GRPCClient) openWatchStream(sessionID string) (grpc.ClientStream, error) {
	streamCtx := metadata.AppendToOutgoingContext(c.ctx, grpcSessionHeader, sessionID)
	stream, err := c.channel.NewStream(streamCtx, &grpc.StreamDesc{ServerStreams: true}, c.methodPath("Watch"))
	if err != nil {
		return nil, fmt.Errorf("open Watch stream: %w", err)
	}
	if err := stream.SendMsg(&sdkpb.EmptyRequest{}); err != nil {
		return nil, fmt.Errorf("send Watch request: %w", err)
	}
	if err := stream.CloseSend(); err != nil {
		return nil, fmt.Errorf("close Watch send side: %w", err)
	}
	return stream, nil
}

func (c *GRPCClient) awaitWatchReady(ctx context.Context, stream grpc.ClientStream) error {
	ready := make(chan error, 1)
	go func() {
		ready <- recvWatchReady(stream)
	}()

	select {
	case err := <-ready:
		if err != nil {
			c.resetWatchStarted()
			return fmt.Errorf("Watch ready handshake: %w", err)
		}
		return nil
	case <-ctx.Done():
		c.cancel()
		return fmt.Errorf("Watch ready timeout: %w", ctx.Err())
	case <-c.ctx.Done():
		return errors.New("gRPC client closed while opening Watch")
	}
}

func recvWatchReady(stream grpc.ClientStream) error {
	resp := &sdkpb.OperationResponse{}
	if err := stream.RecvMsg(resp); err != nil {
		return err
	}
	msg := decodeGRPCResponse(resp, "", "")
	if msg["action"] != "ready" || msg["status"] != "success" {
		return fmt.Errorf("unexpected Watch handshake message: %v", msg)
	}
	return nil
}

func (c *GRPCClient) watchLoop(stream grpc.ClientStream) {
	defer close(c.pushes)
	for {
		resp := &sdkpb.OperationResponse{}
		if err := stream.RecvMsg(resp); err != nil {
			c.mu.Lock()
			if c.watchErr == nil {
				if c.closing {
					c.watchErr = io.EOF
				} else {
					c.watchErr = err
				}
			}
			c.mu.Unlock()
			return
		}
		msg := decodeGRPCResponse(resp, "", "")
		if msg["action"] == "ready" {
			continue
		}
		select {
		case c.pushes <- msg:
		case <-c.ctx.Done():
			return
		}
	}
}

// ReadPushRaw reads the next server-pushed message from the Watch stream within timeout.
func (c *GRPCClient) ReadPushRaw(timeout time.Duration) (map[string]any, error) {
	if timeout <= 0 {
		return nil, errors.New("gRPC watch push timeout")
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case msg, ok := <-c.pushes:
		if !ok {
			c.mu.Lock()
			err := c.watchErr
			c.mu.Unlock()
			if err == nil {
				err = io.EOF
			}
			return nil, fmt.Errorf("gRPC Watch stream closed: %w", err)
		}
		return msg, nil
	case <-timer.C:
		return nil, fmt.Errorf("gRPC watch push timeout after %s", timeout)
	}
}

// ReadPush reads the next server-pushed message from Watch within timeout, failing t on error.
func (c *GRPCClient) ReadPush(t testing.TB, timeout time.Duration) map[string]any {
	t.Helper()
	msg, err := c.ReadPushRaw(timeout)
	require.NoError(t, err)
	return msg
}

// ReadPushUntilRaw reads from Watch until predicate returns true or timeout elapses.
func (c *GRPCClient) ReadPushUntilRaw(timeout time.Duration, predicate func(map[string]any) bool) (map[string]any, error) {
	deadline := time.Now().Add(timeout)
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil, fmt.Errorf("gRPC watch push timeout after %s", timeout)
		}
		msg, err := c.ReadPushRaw(remaining)
		if err != nil {
			return nil, err
		}
		if predicate == nil || predicate(msg) {
			return msg, nil
		}
	}
}

// ReadPushUntil reads from Watch until predicate returns true, failing t on timeout or stream error.
func (c *GRPCClient) ReadPushUntil(t testing.TB, timeout time.Duration, predicate func(map[string]any) bool) map[string]any {
	t.Helper()
	msg, err := c.ReadPushUntilRaw(timeout, predicate)
	require.NoError(t, err)
	return msg
}

// Close gracefully closes the Engine session (if active) and tears down the gRPC channel.
func (c *GRPCClient) Close() error {
	c.closeOnce.Do(func() {
		c.mu.Lock()
		sessionID := c.sessionID
		alreadyClosed := c.sessionClosed
		c.closing = true
		c.mu.Unlock()

		if sessionID != "" && !alreadyClosed && c.ctx.Err() == nil {
			closeCtx, cancel := context.WithTimeout(context.Background(), time.Second)
			closeCtx = metadata.AppendToOutgoingContext(closeCtx, grpcSessionHeader, sessionID)
			_ = c.channel.Invoke(closeCtx, c.methodPath("CloseConnection"), &sdkpb.EmptyRequest{}, &sdkpb.OperationResponse{})
			cancel()
		}
		c.cancel()
		c.closeErr = c.channel.Close()
	})
	return c.closeErr
}

func withDefaultTimeout(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, timeout)
}

var ackNotificationFieldAliases = map[string]string{
	"ackToken":       "ack_token",
	"notificationId": "notification_id",
	"threadId":       "thread_id",
}

func grpcRequestFields(method string, payload map[string]any) map[string]any {
	fields := make(map[string]any, len(payload))
	for k, v := range payload {
		if k == "action" {
			continue
		}
		if method == "AcknowledgeNotification" {
			if mapped, ok := ackNotificationFieldAliases[k]; ok {
				k = mapped
			}
		}
		fields[k] = v
	}
	return fields
}

func encodeGRPCRequest(payload map[string]any) (string, *dynamicpb.Message, error) {
	action, _ := payload["action"].(string)
	method := grpcActionMethods[action]
	if method == "" {
		return "", nil, fmt.Errorf("unsupported gRPC action %q", action)
	}
	service := (&sdkpb.OperationResponse{}).ProtoReflect().Descriptor().ParentFile().Services().ByName("ThreadifyService")
	if service == nil {
		return "", nil, errors.New("ThreadifyService descriptor not found")
	}
	desc := service.Methods().ByName(protoreflect.Name(method))
	if desc == nil {
		return "", nil, fmt.Errorf("gRPC method descriptor %q not found", method)
	}

	req := dynamicpb.NewMessage(desc.Input())
	raw, err := json.Marshal(grpcRequestFields(method, payload))
	if err != nil {
		return "", nil, fmt.Errorf("marshal %s JSON: %w", method, err)
	}
	if err := protojson.Unmarshal(raw, req); err != nil {
		return "", nil, fmt.Errorf("encode %s protobuf: %w", method, err)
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
	if resp.GetStatus() != "" {
		result["status"] = resp.GetStatus()
	}
	if resp.GetCode() != "" {
		result["code"] = resp.GetCode()
	}
	if resp.GetMessage() != "" {
		result["message"] = resp.GetMessage()
	}
	if resp.GetSessionId() != "" {
		result["sessionId"] = resp.GetSessionId()
	}
	if requestID != "" {
		result["requestId"] = requestID
	}
	return result
}
