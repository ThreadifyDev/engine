package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/threadify/engine/internal/ruletest"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func runWaitSDKSmoke(t *testing.T, baseURL, apiKey string, request func(string, string, string, int) map[string]any) func() {
	t.Helper()
	rulebook := fmt.Sprintf("wait_smoke_%d", time.Now().UnixNano())
	source := ruletest.Charge(rulebook)
	request("POST", "/v1/rulebooks", source, 200)
	script, err := sdkSmokeScript("live-wait.mjs")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("node", script, baseURL, apiKey, rulebook+":1")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("live Node SDK waits: %v\n%s", err, output)
	}
	t.Logf("live Node SDK waits: %s", output)
	connect := func() *grpcTestClient {
		return connectGRPCTestClient(t, baseURL, apiKey, "processor")
	}
	rpc := connect()
	thread := rpc.MustSend(t, "startThread", map[string]any{"rulebookName": rulebook + ":1", "role": "processor"}, "success")["threadId"].(string)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	rpc.MustSend(t, "recordThreadEvent", map[string]any{"threadId": thread, "stepName": "approval", "status": "success", "startedAt": now, "finishedAt": now, "idempotencyKey": uuid.NewString(), "context": map[string]string{}, "waitFor": true}, "success")
	// In the shared test the proxy puts consecutive connections on different
	// Engines. The second Engine must see the first Engine's live prerequisite.
	peer := connect()
	defer peer.Close()
	peer.MustSend(t, "joinThread", map[string]any{"threadId": thread, "role": "processor"}, "success")
	assertWaitContextCancel(t, peer, thread)
	id := uuid.NewString()
	deadline := time.Now().Add(10 * time.Second)
	for {
		reply := peer.MustSend(t, "can", map[string]any{"threadId": thread, "stepName": "charge", "invocationId": id}, "success")
		if reply["decision"] == "allowed" {
			break
		}
		if reply["decision"] != "pending" || time.Now().After(deadline) {
			t.Fatalf("permission did not become ready: %v", reply)
		}
		time.Sleep(20 * time.Millisecond)
	}
	competing := rpc.MustSend(t, "can", map[string]any{"threadId": thread, "stepName": "charge", "invocationId": uuid.NewString()}, "success")
	if competing["decision"] != "pending" {
		t.Fatalf("another Engine reused the consumed approval: %v", competing)
	}
	rpc.Close()
	return func() {
		rpc := connect()
		defer rpc.Close()
		rpc.MustSend(t, "joinThread", map[string]any{"threadId": thread, "role": "processor"}, "success")
		reply := rpc.MustSend(t, "can", map[string]any{"threadId": thread, "stepName": "charge", "invocationId": uuid.NewString()}, "success")
		if reply["decision"] != "pending" {
			t.Fatalf("outstanding grant was lost across restart: %v", reply)
		}
		reply = rpc.MustSend(t, "can", map[string]any{"threadId": thread, "stepName": "charge", "invocationId": id}, "success")
		if reply["decision"] != "allowed" {
			t.Fatalf("could not recover outstanding grant: %v", reply)
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		reply = rpc.MustSend(t, "recordThreadEvent", map[string]any{"threadId": thread, "stepName": "charge", "invocationId": id, "idempotencyKey": id, "status": "success", "startedAt": now, "finishedAt": now, "context": map[string]string{"amount": "1"}}, "success")
		eventID := reply["stepId"]
		deadline := time.Now().Add(10 * time.Second)
		for {
			reply = rpc.MustSend(t, "waitFor", map[string]any{"threadId": thread, "stepName": "charge", "stepId": eventID}, "success")
			if reply["decision"] == "passed" {
				break
			}
			if reply["decision"] != "pending" || time.Now().After(deadline) {
				t.Fatalf("recovered invocation did not validate: %v", reply)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
}

// Cancelling a pending waitFor RPC cancels only that RPC context and leaves the
// gRPC session usable for subsequent calls.
func assertWaitContextCancel(t *testing.T, client *grpcTestClient, threadID string) {
	t.Helper()
	waitCtx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(30 * time.Millisecond)
		cancel()
	}()
	_, err := client.Call(waitCtx, "waitFor", map[string]any{
		"threadId": threadID, "stepName": "never-recorded", "await": true, "timeoutMs": 5000,
	})
	if err == nil {
		t.Fatal("expected cancelled waitFor RPC to return an error")
	}
	if code := status.Code(err); code != codes.Canceled && code != codes.DeadlineExceeded {
		t.Fatalf("expected Canceled/DeadlineExceeded from cancelled waitFor, got %v (%v)", code, err)
	}
}

// Allows an isolated SDK checkout when the working SDK is being edited.
func sdkSmokeScript(name string) (string, error) {
	root := os.Getenv("THREADIFY_SMOKE_SDK_DIR")
	if root == "" {
		root = "../../../threadify-sdk"
	}
	return filepath.Abs(filepath.Join(root, "tests", name))
}
