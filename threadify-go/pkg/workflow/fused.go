package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	MaxFusedResponseBytes = 17 << 20 // 17 MiB matching Fused Unified aggregate ceiling
)

// FusedTargetConfig supplies the resolved Fused Engine runtime endpoint and credentials for a team.
type FusedTargetConfig struct {
	EngineURL       string
	ActiveVersionID string
	ExecutionToken  string
	HTTPConfig      HTTPConfig
}

// MockFusedResponse supplies a deterministic response during `workflow test` dry runs.
type MockFusedResponse struct {
	Status int    `json:"status"`
	Kind   string `json:"kind,omitempty"`
	Data   any    `json:"data,omitempty"`
	Error  string `json:"error,omitempty"`
}

// FusedCallRecord describes one outbound ctx.fused(...) call made or planned during execution.
type FusedCallRecord struct {
	Seq            int    `json:"seq"`
	StepName       string `json:"stepName"`
	CallIdx        int    `json:"callIdx,omitempty"`
	Operation      string `json:"operation"`
	Kind           string `json:"kind,omitempty"`
	AppID          string `json:"appId,omitempty"`
	IdempotencyKey string `json:"idempotencyKey"`
	Status         int    `json:"status,omitempty"`
	Mocked         bool   `json:"mocked,omitempty"`
	Simulated      bool   `json:"simulated,omitempty"`
	Error          string `json:"error,omitempty"`
}

// FusedSelector matches the non-secret runtime selector options passed by workflow code.
type FusedSelector struct {
	EndUserRef  string `json:"endUserRef,omitempty"`
	AuthType    string `json:"authType,omitempty"`
	AuthName    string `json:"authName,omitempty"`
	ResourceID  string `json:"resourceId,omitempty"`
	Environment string `json:"environment,omitempty"`
}

type fusedWireSelector struct {
	Environment string `json:"environment,omitempty"`
	EndUserRef  string `json:"end_user_ref,omitempty"`
	AuthType    string `json:"auth_type,omitempty"`
	AuthName    string `json:"auth_name,omitempty"`
	ResourceID  string `json:"resource_id,omitempty"`
}

func toWireSelector(sel *FusedSelector) *fusedWireSelector {
	if sel == nil {
		return nil
	}
	w := &fusedWireSelector{
		Environment: strings.TrimSpace(sel.Environment),
		EndUserRef:  strings.TrimSpace(sel.EndUserRef),
		AuthType:    strings.TrimSpace(sel.AuthType),
		AuthName:    strings.TrimSpace(sel.AuthName),
		ResourceID:  strings.TrimSpace(sel.ResourceID),
	}
	if w.Environment == "" && w.EndUserRef == "" && w.AuthType == "" && w.AuthName == "" && w.ResourceID == "" {
		return nil
	}
	return w
}

type FusedPagination struct {
	MaxPages int `json:"maxPages"`
}

type fusedExecOptions struct {
	Selector         *FusedSelector             `json:"selector,omitempty"`
	BucketID         string                     `json:"bucketId,omitempty"`
	Pagination       *FusedPagination           `json:"pagination,omitempty"`
	Targets          []string                   `json:"targets,omitempty"`
	Selectors        map[string]FusedSelector   `json:"selectors,omitempty"`
	TargetPagination map[string]FusedPagination `json:"targetPagination,omitempty"`
	TimeoutMs        int                        `json:"timeoutMs,omitempty"`
	IdempotencyKey   string                     `json:"idempotencyKey,omitempty"`
}

type fusedExecRequest struct {
	Seq       int              `json:"seq"`
	StepName  string           `json:"stepName"`
	CallIdx   int              `json:"callIdx"`
	Operation string           `json:"operation"`
	Input     any              `json:"input"`
	Options   fusedExecOptions `json:"options"`
}

type fusedExecResponse struct {
	OK     bool   `json:"ok"`
	Status int    `json:"status"`
	Kind   string `json:"kind,omitempty"`
	Data   any    `json:"data"`
	Error  string `json:"error,omitempty"`
}

// FusedStepIdempotencyKey computes the deterministic idempotency key for a `ctx.fused(...)` call.
func FusedStepIdempotencyKey(runID string, seq int, stepName string, callIdx int) string {
	if callIdx <= 0 {
		return StepIdempotencyKey(runID, seq, stepName)
	}
	return fmt.Sprintf("wf:%s:%d:%s:%d", runID, seq, stepName, callIdx)
}

func executeWorkflowFused(
	ctx context.Context,
	runID string,
	resolveTarget func(context.Context) (FusedTargetConfig, error),
	fallbackHTTP HTTPConfig,
	dryRun bool,
	liveFused bool,
	mockFused map[string]MockFusedResponse,
	req fusedExecRequest,
) (fusedExecResponse, FusedCallRecord) {
	operation := strings.TrimSpace(req.Operation)
	idempKey := strings.TrimSpace(req.Options.IdempotencyKey)
	if idempKey == "" {
		idempKey = FusedStepIdempotencyKey(runID, req.Seq, req.StepName, req.CallIdx)
	}
	inferredKind := "physical"
	if len(req.Options.Targets) > 0 {
		inferredKind = "unified"
	}

	rec := FusedCallRecord{
		Seq:            req.Seq,
		StepName:       req.StepName,
		CallIdx:        req.CallIdx,
		Operation:      operation,
		Kind:           inferredKind,
		IdempotencyKey: idempKey,
	}

	if operation == "" {
		msg := "ctx.fused() requires a non-empty operation name"
		rec.Error = msg
		return fusedExecResponse{Error: msg}, rec
	}

	// Validate mutual exclusivity of physical vs Unified options before hitting network or mocks.
	if len(req.Options.Targets) > 0 {
		if req.Options.Selector != nil {
			msg := "ctx.fused() Unified calls use options.selectors (service-keyed), not options.selector"
			rec.Error = msg
			return fusedExecResponse{Error: msg}, rec
		}
		if req.Options.Pagination != nil {
			msg := "ctx.fused() Unified calls use options.targetPagination, not options.pagination"
			rec.Error = msg
			return fusedExecResponse{Error: msg}, rec
		}
	} else {
		if len(req.Options.Selectors) > 0 || len(req.Options.TargetPagination) > 0 {
			msg := "ctx.fused() options.selectors and options.targetPagination require non-empty options.targets"
			rec.Error = msg
			return fusedExecResponse{Error: msg}, rec
		}
	}

	if dryRun && !liveFused {
		if mock, ok := matchMockFused(operation, mockFused); ok {
			if strings.TrimSpace(mock.Error) != "" {
				rec.Mocked = true
				rec.Error = mock.Error
				return fusedExecResponse{Error: mock.Error}, rec
			}
			status := mock.Status
			if status == 0 {
				status = http.StatusOK
			}
			kind := strings.TrimSpace(mock.Kind)
			if kind == "" {
				kind = inferredKind
			}
			rec.Status = status
			rec.Kind = kind
			rec.Mocked = true
			return fusedExecResponse{
				OK:     status >= 200 && status < 300,
				Status: status,
				Kind:   kind,
				Data:   mock.Data,
			}, rec
		}
		rec.Status = http.StatusOK
		rec.Simulated = true
		return fusedExecResponse{
			OK:     true,
			Status: http.StatusOK,
			Kind:   inferredKind,
			Data:   map[string]any{"dryRun": true, "operation": operation},
		}, rec
	}

	if resolveTarget == nil {
		msg := "Fused connector is not configured for this workflow runtime"
		rec.Error = msg
		return fusedExecResponse{Error: msg}, rec
	}
	target, err := resolveTarget(ctx)
	if err != nil {
		rec.Error = err.Error()
		return fusedExecResponse{Error: err.Error()}, rec
	}
	rec.AppID = strings.TrimSpace(target.ActiveVersionID)
	if strings.TrimSpace(target.EngineURL) == "" || rec.AppID == "" || strings.TrimSpace(target.ExecutionToken) == "" {
		msg := "Fused connection is incomplete (missing engineUrl, activeVersionId, or executionToken)"
		rec.Error = msg
		return fusedExecResponse{Error: msg}, rec
	}

	endpointURL := strings.TrimRight(strings.TrimSpace(target.EngineURL), "/") + "/v1/apps/" + url.PathEscape(rec.AppID) + "/executions"
	parsedURL, err := url.Parse(endpointURL)
	if err != nil || !parsedURL.IsAbs() {
		msg := fmt.Sprintf("invalid Fused execution URL %q", endpointURL)
		rec.Error = msg
		return fusedExecResponse{Error: msg}, rec
	}
	if err := validateHTTPURL(parsedURL); err != nil {
		rec.Error = err.Error()
		return fusedExecResponse{Error: err.Error()}, rec
	}

	wireBody, err := buildFusedExecutionWireBody(operation, req.Input, req.Options)
	if err != nil {
		rec.Error = err.Error()
		return fusedExecResponse{Error: err.Error()}, rec
	}

	httpCfg := target.HTTPConfig
	if httpCfg.DefaultTimeout == 0 && httpCfg.MaxTimeout == 0 && httpCfg.MaxResponseBytes == 0 && httpCfg.Transport == nil && httpCfg.Egress == nil {
		httpCfg = fallbackHTTP
	}
	if httpCfg.DefaultTimeout <= 0 {
		httpCfg.DefaultTimeout = 20 * time.Second
	}
	if httpCfg.MaxTimeout <= 0 {
		httpCfg.MaxTimeout = 60 * time.Second
	}
	if httpCfg.MaxResponseBytes <= 0 {
		httpCfg.MaxResponseBytes = MaxFusedResponseBytes
	}

	if httpCfg.Egress != nil {
		if _, err := httpCfg.Egress.checkHost(parsedURL.Hostname()); err != nil {
			rec.Error = err.Error()
			return fusedExecResponse{Error: err.Error()}, rec
		}
	}

	timeout := httpCfg.DefaultTimeout
	if req.Options.TimeoutMs > 0 {
		timeout = time.Duration(req.Options.TimeoutMs) * time.Millisecond
		if timeout > httpCfg.MaxTimeout {
			timeout = httpCfg.MaxTimeout
		}
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, parsedURL.String(), bytes.NewReader(wireBody))
	if err != nil {
		rec.Error = err.Error()
		return fusedExecResponse{Error: err.Error()}, rec
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+strings.TrimSpace(target.ExecutionToken))
	httpReq.Header.Set("Idempotency-Key", idempKey)

	transport := httpCfg.Transport
	switch {
	case transport != nil && httpCfg.Egress != nil:
		if err := httpCfg.Egress.checkResolved(reqCtx, parsedURL.Hostname()); err != nil {
			rec.Error = err.Error()
			return fusedExecResponse{Error: err.Error()}, rec
		}
	case transport == nil && httpCfg.Egress != nil:
		transport = httpCfg.Egress.transport()
	case transport == nil:
		transport = defaultHTTPTransport
	}

	client := &http.Client{
		Timeout:   timeout,
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			// Fused execution REST never redirects; refuse redirects so Bearer token never leaves origin.
			return http.ErrUseLastResponse
		},
	}

	resp, err := client.Do(httpReq)
	if err != nil {
		rec.Error = err.Error()
		return fusedExecResponse{Error: err.Error()}, rec
	}
	defer resp.Body.Close()

	rawBody, err := io.ReadAll(io.LimitReader(resp.Body, httpCfg.MaxResponseBytes+1))
	if err != nil {
		msg := fmt.Sprintf("read Fused response body: %v", err)
		rec.Error = msg
		return fusedExecResponse{Error: msg}, rec
	}
	if int64(len(rawBody)) > httpCfg.MaxResponseBytes {
		msg := fmt.Sprintf("Fused response body exceeds %d bytes limit", httpCfg.MaxResponseBytes)
		rec.Error = msg
		return fusedExecResponse{Error: msg}, rec
	}

	unwrapped := unwrapFusedExecutionResponse(resp.StatusCode, inferredKind, rawBody)
	rec.Status = unwrapped.Status
	rec.Kind = unwrapped.Kind
	return unwrapped, rec
}

func buildFusedExecutionWireBody(operation string, input any, opts fusedExecOptions) ([]byte, error) {
	if input == nil {
		input = map[string]any{}
	}
	payload := map[string]any{
		"operation": operation,
		"input":     input,
	}
	if strings.TrimSpace(opts.BucketID) != "" {
		payload["bucket_id"] = strings.TrimSpace(opts.BucketID)
	}

	if len(opts.Targets) > 0 {
		targets := make([]string, 0, len(opts.Targets))
		for _, t := range opts.Targets {
			trimmed := strings.TrimSpace(t)
			if trimmed == "" {
				return nil, errors.New("ctx.fused() Unified targets must not contain empty strings")
			}
			targets = append(targets, trimmed)
		}
		payload["targets"] = targets
		if len(opts.Selectors) > 0 {
			sels := make(map[string]*fusedWireSelector, len(opts.Selectors))
			for svc, sel := range opts.Selectors {
				selCopy := sel
				if w := toWireSelector(&selCopy); w != nil {
					sels[svc] = w
				}
			}
			if len(sels) > 0 {
				payload["selectors"] = sels
			}
		}
		if len(opts.TargetPagination) > 0 {
			tp := make(map[string]map[string]int, len(opts.TargetPagination))
			for tgt, p := range opts.TargetPagination {
				if p.MaxPages <= 0 {
					return nil, fmt.Errorf("ctx.fused() targetPagination[%q].maxPages must be a positive integer", tgt)
				}
				tp[tgt] = map[string]int{"max_pages": p.MaxPages}
			}
			payload["target_pagination"] = tp
		}
	} else {
		if w := toWireSelector(opts.Selector); w != nil {
			payload["selector"] = w
		}
		if opts.Pagination != nil {
			if opts.Pagination.MaxPages <= 0 {
				return nil, errors.New("ctx.fused() pagination.maxPages must be a positive integer")
			}
			payload["pagination"] = map[string]int{"max_pages": opts.Pagination.MaxPages}
		}
	}
	return json.Marshal(payload)
}

func unwrapFusedExecutionResponse(httpStatus int, inferredKind string, rawBody []byte) fusedExecResponse {
	var parsed any
	if len(bytes.TrimSpace(rawBody)) > 0 {
		if err := json.Unmarshal(rawBody, &parsed); err != nil {
			return fusedExecResponse{
				OK:     httpStatus >= 200 && httpStatus < 300,
				Status: httpStatus,
				Kind:   inferredKind,
				Data:   string(rawBody),
			}
		}
	}

	obj, isObj := parsed.(map[string]any)
	if !isObj {
		return fusedExecResponse{
			OK:     httpStatus >= 200 && httpStatus < 300,
			Status: httpStatus,
			Kind:   inferredKind,
			Data:   parsed,
		}
	}

	if httpStatus < 200 || httpStatus >= 300 {
		return fusedExecResponse{
			OK:     false,
			Status: httpStatus,
			Kind:   inferredKind,
			Data:   obj,
		}
	}

	kindStr, _ := obj["kind"].(string)
	switch kindStr {
	case "physical":
		status := httpStatus
		if sc, ok := numberToInt(obj["status_code"]); ok && sc > 0 {
			status = sc
		}
		var data any
		if resultsSlice, ok := obj["results"].([]any); ok {
			switch len(resultsSlice) {
			case 0:
				data = nil
			case 1:
				data = resultsSlice[0]
			default:
				data = resultsSlice
			}
		} else if r, exists := obj["results"]; exists {
			data = r
		} else {
			data = obj
		}
		return fusedExecResponse{
			OK:     status >= 200 && status < 300,
			Status: status,
			Kind:   "physical",
			Data:   data,
		}

	case "unified":
		// All-settled Unified graph envelope: inspect every target result so partial failures set ok=false.
		allOK := httpStatus >= 200 && httpStatus < 300
		if resultsSlice, ok := obj["results"].([]any); ok {
			for _, item := range resultsSlice {
				if m, ok := item.(map[string]any); ok {
					if ec, _ := m["error_code"].(string); strings.TrimSpace(ec) != "" {
						allOK = false
						break
					}
					if st, ok := numberToInt(m["status"]); ok && (st < 200 || st >= 300) {
						allOK = false
						break
					}
				}
			}
		}
		return fusedExecResponse{
			OK:     allOK,
			Status: httpStatus,
			Kind:   "unified",
			Data:   obj,
		}
	}

	// Unified App capability envelope (`executionId` + `status` + `output`) or Unified Operation root output.
	if _, hasExecID := obj["executionId"]; hasExecID {
		if st, ok := obj["status"].(string); ok {
			if outVal, hasOut := obj["output"]; hasOut && (st == "succeeded" || st == "completed") {
				return fusedExecResponse{
					OK:     true,
					Status: httpStatus,
					Kind:   "unified_app",
					Data:   outVal,
				}
			}
			okFlag := st == "succeeded" || st == "completed" || st == "pending" || st == "running"
			if st == "failed" || st == "error" {
				okFlag = false
			}
			return fusedExecResponse{
				OK:     okFlag,
				Status: httpStatus,
				Kind:   "unified_app",
				Data:   obj,
			}
		}
	}

	kind := kindStr
	if kind == "" {
		kind = inferredKind
	}
	return fusedExecResponse{
		OK:     httpStatus >= 200 && httpStatus < 300,
		Status: httpStatus,
		Kind:   kind,
		Data:   obj,
	}
}

func numberToInt(v any) (int, bool) {
	switch n := v.(type) {
	case float64:
		return int(n), true
	case int:
		return n, true
	case int64:
		return int(n), true
	case json.Number:
		i, err := n.Int64()
		if err == nil {
			return int(i), true
		}
	}
	return 0, false
}

func matchMockFused(operation string, mocks map[string]MockFusedResponse) (MockFusedResponse, bool) {
	if len(mocks) == 0 {
		return MockFusedResponse{}, false
	}
	if m, ok := mocks[operation]; ok {
		return m, true
	}
	for pattern, m := range mocks {
		if pattern == "*" {
			return m, true
		}
		if strings.HasSuffix(pattern, "*") {
			prefix := strings.TrimSuffix(pattern, "*")
			if strings.HasPrefix(operation, prefix) {
				return m, true
			}
		}
	}
	return MockFusedResponse{}, false
}
