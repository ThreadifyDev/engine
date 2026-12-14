package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/repository/postgres"
	"github.com/threadify/engine/pkg/job"
)

// Runs two actual Node SDK app processes against a compiled engine and disposable
// PostgreSQL. Worker 1 stalls mid-step, worker 2 resumes, then worker 1 wakes late.
func TestStandaloneAppJobFencing(t *testing.T) {
	runStandaloneWorkload(t, false, runAppJobFencing)
}

func runAppJobFencing(t *testing.T, baseURL, apiKey string, pool *pgxpool.Pool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	name := "fencing_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	script, err := filepath.Abs("../../../examples/app-job-fencing/worker.mjs")
	require.NoError(t, err)

	type worker struct {
		cmd    *exec.Cmd
		stdin  io.WriteCloser
		events chan map[string]any
		seen   []map[string]any
	}
	startWorker := func(version string) *worker {
		t.Helper()
		cmd := exec.Command("node", script, baseURL, version, name)
		cmd.Env = append(os.Environ(), "THREADIFY_TEST_API_KEY="+apiKey)
		stdin, err := cmd.StdinPipe()
		require.NoError(t, err)
		stdout, err := cmd.StdoutPipe()
		require.NoError(t, err)
		logs, err := os.CreateTemp(t.TempDir(), "worker-*.log")
		require.NoError(t, err)
		cmd.Stderr = logs
		w := &worker{cmd: cmd, stdin: stdin, events: make(chan map[string]any, 32)}
		require.NoError(t, cmd.Start())
		done := make(chan error, 1)
		go func() {
			scanner := bufio.NewScanner(stdout)
			for scanner.Scan() {
				var event map[string]any
				if json.Unmarshal(scanner.Bytes(), &event) == nil {
					w.events <- event
				}
			}
			close(w.events)
			done <- cmd.Wait()
		}()
		t.Cleanup(func() {
			_ = cmd.Process.Signal(syscall.SIGCONT)
			_ = cmd.Process.Signal(syscall.SIGTERM)
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				_ = cmd.Process.Kill()
				<-done
			}
			stdin.Close()
			logs.Close()
			if t.Failed() {
				data, _ := os.ReadFile(logs.Name())
				t.Logf("worker %s: %s", version, data)
			}
		})
		return w
	}
	waitEvent := func(w *worker, wanted string) map[string]any {
		t.Helper()
		for {
			select {
			case event, ok := <-w.events:
				require.True(t, ok, "worker exited before %s", wanted)
				w.seen = append(w.seen, event)
				if event["event"] == wanted {
					return event
				}
			case <-ctx.Done():
				t.Fatalf("waiting for worker event %s: %v; seen %+v", wanted, ctx.Err(), w.seen)
			}
		}
	}
	first := startWorker("1")
	waitEvent(first, "ready")

	// Trigger through a real rulebook and recorded payment event.
	compiled := fmt.Sprintf(`const {rulebook, buildRule} = require("@threadify/rules");
module.exports = rulebook(%q, [buildRule("fulfill", {on: "payment_received", check(ctx) {
  ctx.triggerStep(%q, {orderId: "ORD-1"});
}})]);`, name, name)
	payload, err := json.Marshal(map[string]any{"source": compiled, "compiled": compiled, "publish": true})
	require.NoError(t, err)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/v1/rulebooks/sync", bytes.NewReader(payload))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-API-Key", apiKey)
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	require.NoError(t, err)
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))

	ws, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(baseURL, "http")+"/threads", nil)
	require.NoError(t, err)
	defer ws.Close()
	referenceSmokeSend(t, ws, "connect", map[string]any{"apiKey": apiKey, "serviceName": "payment-test-app"}, "success")
	threadID := referenceSmokeSend(t, ws, "startThread", map[string]any{
		"rulebookName": name + ":1", "label": "App job fencing", "role": "owner",
	}, "success")["threadId"].(string)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	referenceSmokeSend(t, ws, "recordThreadEvent", map[string]any{
		"threadId": threadID, "stepName": "payment_received", "status": "success",
		"startedAt": now, "finishedAt": now, "idempotencyKey": uuid.NewString(), "context": map[string]string{},
	}, "success")

	blocked := waitEvent(first, "blocked")
	runID := blocked["runId"].(string)
	repo := postgres.NewJobRepository(pool)
	original, err := repo.GetRun(ctx, runID)
	require.NoError(t, err)
	require.Equal(t, domain.JobRunStatusRunning, original.Status)
	step, err := repo.GetRunStep(ctx, runID, 1)
	require.NoError(t, err)
	require.NotNil(t, step, "first worker must checkpoint reservation before stalling")
	pending, err := repo.GetRunStep(ctx, runID, 0)
	require.NoError(t, err)
	require.Nil(t, pending, "the registered step must wait for the callback to finish")

	// SIGSTOP models an event-loop/process stall. Advance the lease in the test DB
	// instead of waiting the production 60 seconds; heartbeat cannot renew it.
	require.NoError(t, first.cmd.Process.Signal(syscall.SIGSTOP))
	_, err = pool.Exec(ctx, `UPDATE job_runs SET lease_until = clock_timestamp() - interval '1 second' WHERE id = $1`, runID)
	require.NoError(t, err)
	second := startWorker("2")
	waitEvent(second, "completed")
	for _, event := range second.seen {
		require.NotEqual(t, "reserve_called", event["event"], "checkpointed reservation must not execute again")
	}

	// A late result from the stalled process must be rejected over the real WS API.
	require.NoError(t, first.cmd.Process.Signal(syscall.SIGCONT))
	_, err = io.WriteString(first.stdin, "continue\n")
	require.NoError(t, err)
	waitEvent(first, "stale_rejected")

	final, err := repo.GetRun(ctx, runID)
	require.NoError(t, err)
	require.Equal(t, domain.JobRunStatusCompleted, final.Status)
	require.Equal(t, 2, final.AttemptCount)
	require.True(t, final.VersionMismatch)
	require.JSONEq(t, `{"tracking":"TRK-2","reservationId":"res-1"}`, string(final.OutputJSON))
	root, err := repo.GetRunStep(ctx, runID, 0)
	require.NoError(t, err)
	require.NotNil(t, root)
	require.Equal(t, name, root.StepName)
	require.JSONEq(t, string(final.OutputJSON), string(root.OutputJSON))
	step, err = repo.GetRunStep(ctx, runID, 2)
	require.NoError(t, err)
	require.NotNil(t, step)
	require.JSONEq(t, `{"tracking":"TRK-2","reservationId":"res-1"}`, string(step.OutputJSON))
	require.Eventually(t, func() bool {
		recorded, _, _, err := repo.LoadStepContextFromLedger(ctx, threadID, name, job.StepIdempotencyKey(runID, 0, name))
		if err != nil || !recorded {
			return false
		}
		found, contextJSON, _, err := repo.LoadStepContextFromLedger(ctx, threadID, "shipment_dispatched", job.StepIdempotencyKey(runID, 2, "shipment_dispatched"))
		return err == nil && found && bytes.Contains(contextJSON, []byte("TRK-2")) && !bytes.Contains(contextJSON, []byte("STALE"))
	}, 10*time.Second, 50*time.Millisecond)
	t.Log("PASS: rule-triggered app job; checkpoint replay; lease takeover; v1→v2 history; stale step rejected; ledger and output preserved")
}
