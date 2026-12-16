package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/internal/config"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/sdkpb"
	"go.uber.org/zap"
)

type blockingConnectService struct {
	domain.ThreadService
	entered chan struct{}
	release chan struct{}
}

func (s *blockingConnectService) HandleConnect(context.Context, *domain.ConnectCmd) *domain.ConnectResponse {
	close(s.entered)
	<-s.release
	return &domain.ConnectResponse{Action: ActionConnect, Status: StatusError}
}

func lifecycleRPCServer(t *testing.T, svc domain.ThreadService) (*SDKRPCHandler, *httptest.Server) {
	t.Helper()
	dispatcher := NewSDKDispatcher(svc, nil, nil, nil, nil, rpcTestPlan{},
		&config.SDKConfig{ReadDeadlineSeconds: 60}, zap.NewNop())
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
	return rpc, server
}

func TestSDKRPCShutdownClosesSessionsAndRejectsNewCalls(t *testing.T) {
	rpc, _, server := rpcTestServer(t)
	sessionID := rpcConnect(t, server, connect.WithGRPC())
	stream, err := rpcClient[sdkpb.EmptyRequest](server, "Watch", connect.WithGRPC()).CallServerStream(
		context.Background(), rpcRequest(&sdkpb.EmptyRequest{}, sessionID))
	require.NoError(t, err)
	defer stream.Close()
	require.True(t, stream.Receive())
	require.Equal(t, "ready", stream.Msg().Data.AsMap()["action"])

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	require.NoError(t, rpc.Shutdown(ctx))
	require.False(t, stream.Receive())
	require.Error(t, stream.Err())
	require.NoError(t, rpc.Shutdown(ctx), "shutdown is idempotent")

	_, err = rpcClient[sdkpb.ConnectRequest](server, "Connect", connect.WithGRPC()).CallUnary(
		context.Background(), connect.NewRequest(&sdkpb.ConnectRequest{ApiKey: "service-key"}))
	require.Equal(t, connect.CodeUnavailable, connect.CodeOf(err))
}

func TestSDKRPCShutdownWaitsForInFlightHandler(t *testing.T) {
	svc := &blockingConnectService{entered: make(chan struct{}), release: make(chan struct{})}
	rpc, server := lifecycleRPCServer(t, svc)

	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = rpcClient[sdkpb.ConnectRequest](server, "Connect", connect.WithGRPC()).CallUnary(
			context.Background(), connect.NewRequest(&sdkpb.ConnectRequest{ApiKey: "test"}))
	}()
	select {
	case <-svc.entered:
	case <-time.After(time.Second):
		t.Fatal("connect handler never started")
	}

	shortCtx, shortCancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer shortCancel()
	require.ErrorIs(t, rpc.Shutdown(shortCtx), context.DeadlineExceeded)

	close(svc.release)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	require.NoError(t, rpc.Shutdown(ctx))
	require.Empty(t, rpc.snapshot())
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("connect RPC never returned")
	}
}
