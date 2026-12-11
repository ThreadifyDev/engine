package job

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

const nangoJob = `const { job } = require("@threadify/jobs");
module.exports = job("nango_action", { async run(ctx) {
 await ctx.step("notify", async () => {
  const res = await ctx.nango("send", { text: "hello" }, { providerConfigKey: "slack", connectionId: "customer-1" });
  if (!res.ok) throw new Error("action failed: " + res.status);
  return res.data;
 });
}});`

func TestNangoJobDryRunLiveAndReplay(t *testing.T) {
	w, err := Compile(nangoJob, DefaultLimits)
	require.NoError(t, err)
	calls := 0
	deps := RunDeps{CallNango: func(_ context.Context, req NangoAction) (NangoResponse, error) {
		calls++
		require.Equal(t, "customer-1", req.Options.ConnectionID)
		require.Equal(t, "slack", req.Options.ProviderConfigKey)
		require.Equal(t, map[string]any{"text": "hello"}, req.Input)
		return NangoResponse{OK: true, Status: 200, Data: map[string]any{"sent": true}}, nil
	}}
	res, err := w.Run(context.Background(), RunInput{RunID: "run-1", DryRun: true}, deps)
	require.NoError(t, err)
	require.Zero(t, calls)
	require.True(t, res.NangoCalls[0].Simulated)
	res, err = w.Run(context.Background(), RunInput{RunID: "run-1", DryRun: true,
		MockNango: map[string]MockNangoResponse{"slack/send": {Data: map[string]any{"mock": true}}}}, deps)
	require.NoError(t, err)
	require.True(t, res.NangoCalls[0].Mocked)
	require.JSONEq(t, `{"mock":true}`, string(res.Steps[0].Result))
	require.Zero(t, calls)
	res, err = w.Run(context.Background(), RunInput{RunID: "run-1", DryRun: true, LiveNango: true}, deps)
	require.NoError(t, err)
	require.Equal(t, 1, calls)
	checkpoint := res.Steps[0].Result
	deps.LoadStep = func(context.Context, int, string, string) (bool, json.RawMessage, error) {
		return true, checkpoint, nil
	}
	res, err = w.Run(context.Background(), RunInput{RunID: "run-1"}, deps)
	require.NoError(t, err)
	require.Empty(t, res.NangoCalls)
	require.Equal(t, 1, calls)
}

func TestNangoJobErrors(t *testing.T) {
	w, err := Compile(nangoJob, DefaultLimits)
	require.NoError(t, err)
	_, err = w.Run(context.Background(), RunInput{}, RunDeps{})
	require.ErrorContains(t, err, "not configured")
	_, err = w.Run(context.Background(), RunInput{DryRun: true, MockNango: map[string]MockNangoResponse{"send": {Status: 429}}}, RunDeps{})
	require.ErrorContains(t, err, "action failed: 429")
	_, err = w.Run(context.Background(), RunInput{}, RunDeps{CallNango: func(context.Context, NangoAction) (NangoResponse, error) {
		return NangoResponse{}, errors.New("connection unavailable")
	}})
	require.ErrorContains(t, err, "connection unavailable")
	w, err = Compile(`const { job } = require("@threadify/jobs"); module.exports = job("outside", {async run(ctx) { await ctx.nango("send", {}, {}); }});`, DefaultLimits)
	require.NoError(t, err)
	_, err = w.Run(context.Background(), RunInput{DryRun: true}, RunDeps{})
	require.ErrorContains(t, err, "inside ctx.step")
	resp, _ := executeJobNango(context.Background(), RunInput{DryRun: true}, RunDeps{}, nangoExecRequest{NangoAction: NangoAction{Action: "send"}})
	require.Contains(t, resp.Error, "providerConfigKey")
}
