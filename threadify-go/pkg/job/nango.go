package job

import (
	"context"
	"strings"
)

// NangoAction contains selectors only; credentials are resolved by the host for the job's team.
type NangoAction struct {
	Action  string             `json:"action"`
	Input   any                `json:"input"`
	Options NangoActionOptions `json:"options"`
}

type NangoActionOptions struct {
	ProviderConfigKey string `json:"providerConfigKey"`
	ConnectionID      string `json:"connectionId"`
	TimeoutMs         int    `json:"timeoutMs,omitempty"`
}

type NangoResponse struct {
	OK     bool   `json:"ok"`
	Status int    `json:"status"`
	Data   any    `json:"data"`
	Error  string `json:"error,omitempty"`
}

type MockNangoResponse struct {
	Status int    `json:"status"`
	Data   any    `json:"data"`
	Error  string `json:"error,omitempty"`
}

type NangoCallRecord struct {
	Seq               int    `json:"seq"`
	StepName          string `json:"stepName"`
	Action            string `json:"action"`
	ProviderConfigKey string `json:"providerConfigKey"`
	ConnectionID      string `json:"connectionId"`
	Status            int    `json:"status,omitempty"`
	Mocked            bool   `json:"mocked,omitempty"`
	Simulated         bool   `json:"simulated,omitempty"`
	Error             string `json:"error,omitempty"`
}

type nangoExecRequest struct {
	NangoAction
	Seq      int    `json:"seq"`
	StepName string `json:"stepName"`
}

func executeJobNango(ctx context.Context, in RunInput, deps RunDeps, req nangoExecRequest) (NangoResponse, NangoCallRecord) {
	req.Action = strings.TrimSpace(req.Action)
	req.Options.ProviderConfigKey = strings.TrimSpace(req.Options.ProviderConfigKey)
	req.Options.ConnectionID = strings.TrimSpace(req.Options.ConnectionID)
	rec := NangoCallRecord{Seq: req.Seq, StepName: req.StepName, Action: req.Action,
		ProviderConfigKey: req.Options.ProviderConfigKey, ConnectionID: req.Options.ConnectionID}
	if req.Action == "" || rec.ProviderConfigKey == "" || rec.ConnectionID == "" {
		return failNangoCall(rec, "ctx.nango() requires an action, providerConfigKey, and connectionId")
	}
	if in.DryRun && !in.LiveNango {
		return executeDryRunNango(in, rec)
	}
	if deps.CallNango == nil {
		return failNangoCall(rec, "Nango connector is not configured for this job runtime")
	}
	resp, err := deps.CallNango(ctx, req.NangoAction)
	if err != nil {
		return failNangoCall(rec, err.Error())
	}
	rec.Status, rec.Error = resp.Status, resp.Error
	return resp, rec
}

func failNangoCall(rec NangoCallRecord, message string) (NangoResponse, NangoCallRecord) {
	rec.Error = message
	return NangoResponse{Error: message}, rec
}

func executeDryRunNango(in RunInput, rec NangoCallRecord) (NangoResponse, NangoCallRecord) {
	// Integration-qualified mocks avoid collisions between actions with the same name.
	mock, ok := in.MockNango[rec.ProviderConfigKey+"/"+rec.Action]
	if !ok {
		mock, ok = in.MockNango[rec.Action]
	}
	if !ok {
		rec.Simulated, rec.Status = true, 200
		return NangoResponse{OK: true, Status: 200, Data: map[string]any{"dryRun": true, "action": rec.Action}}, rec
	}
	rec.Mocked = true
	if mock.Error != "" {
		return failNangoCall(rec, mock.Error)
	}
	rec.Status = mock.Status
	if rec.Status == 0 {
		rec.Status = 200
	}
	return NangoResponse{OK: rec.Status >= 200 && rec.Status < 300, Status: rec.Status, Data: mock.Data}, rec
}
