package handlers

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"connectrpc.com/connect"
	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/internal/sdkpb"
	"threadify-go/shared/registry"
)

// Clients receive bounded gRPC status codes and sanitized messages when the
// Registry denies input or output metering, never leaking internal error text.
func TestRegistryDenialReturnsGRPCQuotaError(t *testing.T) {
	cases := []struct {
		name    string
		err     error
		code    connect.Code
		message string
	}{
		{"allowance", registry.ErrLimit, connect.CodeResourceExhausted, "Registry allowance exceeded"},
		{"license", registry.ErrUnverified, connect.CodePermissionDenied, "Engine license unavailable"},
		{"storage", errors.New("private database error"), connect.CodeUnavailable, "accounting unavailable"},
	}
	for _, phase := range []string{"input", "output"} {
		for _, tc := range cases {
			t.Run(phase+"/"+tc.name, func(t *testing.T) {
				handler, _, server := rpcTestServer(t)
				var deny atomic.Bool
				handler.meter = func(_ context.Context, increments ...registry.Usage) error {
					if !deny.Load() {
						return nil
					}
					for _, item := range increments {
						if phase == "input" && item.Metric == registry.InputRequests {
							return tc.err
						}
						if phase == "output" && item.Metric == registry.OutputMessages {
							return tc.err
						}
					}
					return nil
				}
				session := rpcConnect(t, server, connect.WithGRPC())
				deny.Store(true)
				_, err := rpcClient[sdkpb.StartThreadRequest](server, "StartThread", connect.WithGRPC()).CallUnary(
					context.Background(), rpcRequest(&sdkpb.StartThreadRequest{ThreadKey: "denied"}, session))
				require.Error(t, err)
				require.Equal(t, tc.code, connect.CodeOf(err))
				require.Contains(t, err.Error(), tc.message)
				require.NotContains(t, err.Error(), "private database error")
			})
		}
	}
}
