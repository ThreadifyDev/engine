package job

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

// MockFusedResponse supplies a deterministic response during `job test` dry runs.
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

// FusedSelector matches the non-secret runtime selector options passed by job code.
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

func executeJobFused(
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
	idempKey := resolveFusedIdempotencyKey(runID, req)
	inferredKind := inferFusedKind(req.Options)

	rec := FusedCallRecord{
		Seq:            req.Seq,
		StepName:       req.StepName,
		CallIdx:        req.CallIdx,
		Operation:      operation,
		Kind:           inferredKind,
		IdempotencyKey: idempKey,
	}

	if err := validateFusedExecOptions(operation, req.Options); err != nil {
		return failFusedCall(rec, err.Error())
	}
	if dryRun && !liveFused {
		return executeDryRunFused(operation, inferredKind, mockFused, rec)
	}

	target, parsedURL, err := resolveFusedEndpoint(ctx, resolveTarget, &rec)
	if err != nil {
		return failFusedCall(rec, err.Error())
	}
	wireBody, err := buildFusedExecutionWireBody(operation, req.Input, req.Options)
	if err != nil {
		return failFusedCall(rec, err.Error())
	}

	httpCfg := effectiveFusedHTTPConfig(target.HTTPConfig, fallbackHTTP)
	statusCode, rawBody, err := sendFusedHTTPRequest(ctx, parsedURL, wireBody, target.ExecutionToken, idempKey, req.Options.TimeoutMs, httpCfg)
	if err != nil {
		return failFusedCall(rec, err.Error())
	}

	unwrapped := unwrapFusedExecutionResponse(statusCode, inferredKind, rawBody)
	rec.Status = unwrapped.Status
	rec.Kind = unwrapped.Kind
	return unwrapped, rec
}

func failFusedCall(rec FusedCallRecord, msg string) (fusedExecResponse, FusedCallRecord) {
	rec.Error = msg
	return fusedExecResponse{Error: msg}, rec
}

func resolveFusedIdempotencyKey(runID string, req fusedExecRequest) string {
	if key := strings.TrimSpace(req.Options.IdempotencyKey); key != "" {
		return key
	}
	return FusedStepIdempotencyKey(runID, req.Seq, req.StepName, req.CallIdx)
}

func inferFusedKind(opts fusedExecOptions) string {
	if len(opts.Targets) > 0 {
		return "unified"
	}
	return "physical"
}

func validateFusedExecOptions(operation string, opts fusedExecOptions) error {
	if operation == "" {
		return errors.New("ctx.fused() requires a non-empty operation name")
	}
	// Validate mutual exclusivity of physical vs Unified options before hitting network or mocks.
	if len(opts.Targets) > 0 {
		if opts.Selector != nil {
			return errors.New("ctx.fused() Unified calls use options.selectors (service-keyed), not options.selector")
		}
		if opts.Pagination != nil {
			return errors.New("ctx.fused() Unified calls use options.targetPagination, not options.pagination")
		}
		return nil
	}
	if len(opts.Selectors) > 0 || len(opts.TargetPagination) > 0 {
		return errors.New("ctx.fused() options.selectors and options.targetPagination require non-empty options.targets")
	}
	return nil
}

func executeDryRunFused(
	operation, inferredKind string,
	mockFused map[string]MockFusedResponse,
	rec FusedCallRecord,
) (fusedExecResponse, FusedCallRecord) {
	mock, ok := matchMockFused(operation, mockFused)
	if !ok {
		rec.Status = http.StatusOK
		rec.Simulated = true
		return fusedExecResponse{
			OK:     true,
			Status: http.StatusOK,
			Kind:   inferredKind,
			Data:   map[string]any{"dryRun": true, "operation": operation},
		}, rec
	}
	rec.Mocked = true
	if strings.TrimSpace(mock.Error) != "" {
		return failFusedCall(rec, mock.Error)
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
	return fusedExecResponse{
		OK:     status >= 200 && status < 300,
		Status: status,
		Kind:   kind,
		Data:   mock.Data,
	}, rec
}

func resolveFusedEndpoint(
	ctx context.Context,
	resolveTarget func(context.Context) (FusedTargetConfig, error),
	rec *FusedCallRecord,
) (FusedTargetConfig, *url.URL, error) {
	if resolveTarget == nil {
		return FusedTargetConfig{}, nil, errors.New("Fused connector is not configured for this job runtime")
	}
	target, err := resolveTarget(ctx)
	if err != nil {
		return FusedTargetConfig{}, nil, err
	}
	rec.AppID = strings.TrimSpace(target.ActiveVersionID)
	if strings.TrimSpace(target.EngineURL) == "" || rec.AppID == "" || strings.TrimSpace(target.ExecutionToken) == "" {
		return FusedTargetConfig{}, nil, errors.New("Fused connection is incomplete (missing engineUrl, activeVersionId, or executionToken)")
	}
	endpointURL := strings.TrimRight(strings.TrimSpace(target.EngineURL), "/") + "/v1/apps/" + url.PathEscape(rec.AppID) + "/executions"
	parsedURL, err := url.Parse(endpointURL)
	if err != nil || !parsedURL.IsAbs() {
		return FusedTargetConfig{}, nil, fmt.Errorf("invalid Fused execution URL %q", endpointURL)
	}
	if err := validateHTTPURL(parsedURL); err != nil {
		return FusedTargetConfig{}, nil, err
	}
	return target, parsedURL, nil
}

func effectiveFusedHTTPConfig(targetCfg, fallback HTTPConfig) HTTPConfig {
	cfg := targetCfg
	if cfg.DefaultTimeout == 0 && cfg.MaxTimeout == 0 && cfg.MaxResponseBytes == 0 && cfg.Transport == nil && cfg.Egress == nil {
		cfg = fallback
	}
	if cfg.DefaultTimeout <= 0 {
		cfg.DefaultTimeout = 20 * time.Second
	}
	if cfg.MaxTimeout <= 0 {
		cfg.MaxTimeout = 60 * time.Second
	}
	if cfg.MaxResponseBytes <= 0 {
		cfg.MaxResponseBytes = MaxFusedResponseBytes
	}
	return cfg
}

func sendFusedHTTPRequest(
	ctx context.Context,
	parsedURL *url.URL,
	wireBody []byte,
	token, idempKey string,
	timeoutMs int,
	httpCfg HTTPConfig,
) (int, []byte, error) {
	if httpCfg.Egress != nil {
		if _, err := httpCfg.Egress.checkHost(parsedURL.Hostname()); err != nil {
			return 0, nil, err
		}
	}
	timeout := resolveJobHTTPTimeout(httpCfg, timeoutMs)
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, parsedURL.String(), bytes.NewReader(wireBody))
	if err != nil {
		return 0, nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+strings.TrimSpace(token))
	httpReq.Header.Set("Idempotency-Key", idempKey)

	transport, err := resolveJobHTTPTransport(reqCtx, httpCfg, parsedURL.Hostname())
	if err != nil {
		return 0, nil, err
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
		return 0, nil, err
	}
	defer resp.Body.Close()

	rawBody, err := readBoundedBody(resp.Body, httpCfg.MaxResponseBytes, "Fused response body")
	if err != nil {
		return 0, nil, err
	}
	return resp.StatusCode, rawBody, nil
}

func buildFusedExecutionWireBody(operation string, input any, opts fusedExecOptions) ([]byte, error) {
	if input == nil {
		input = map[string]any{}
	}
	payload := map[string]any{
		"operation": operation,
		"input":     input,
	}
	if bucketID := strings.TrimSpace(opts.BucketID); bucketID != "" {
		payload["bucket_id"] = bucketID
	}

	var err error
	if len(opts.Targets) > 0 {
		err = populateUnifiedWireOptions(payload, opts)
	} else {
		err = populatePhysicalWireOptions(payload, opts)
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(payload)
}

func populateUnifiedWireOptions(payload map[string]any, opts fusedExecOptions) error {
	targets, err := normalizeFusedTargets(opts.Targets)
	if err != nil {
		return err
	}
	payload["targets"] = targets
	if sels := buildUnifiedWireSelectors(opts.Selectors); len(sels) > 0 {
		payload["selectors"] = sels
	}
	if len(opts.TargetPagination) > 0 {
		tp, err := buildUnifiedTargetPagination(opts.TargetPagination)
		if err != nil {
			return err
		}
		payload["target_pagination"] = tp
	}
	return nil
}

func normalizeFusedTargets(rawTargets []string) ([]string, error) {
	targets := make([]string, 0, len(rawTargets))
	for _, t := range rawTargets {
		trimmed := strings.TrimSpace(t)
		if trimmed == "" {
			return nil, errors.New("ctx.fused() Unified targets must not contain empty strings")
		}
		targets = append(targets, trimmed)
	}
	return targets, nil
}

func buildUnifiedWireSelectors(raw map[string]FusedSelector) map[string]*fusedWireSelector {
	if len(raw) == 0 {
		return nil
	}
	sels := make(map[string]*fusedWireSelector, len(raw))
	for svc, sel := range raw {
		selCopy := sel
		if w := toWireSelector(&selCopy); w != nil {
			sels[svc] = w
		}
	}
	return sels
}

func buildUnifiedTargetPagination(raw map[string]FusedPagination) (map[string]map[string]int, error) {
	tp := make(map[string]map[string]int, len(raw))
	for tgt, p := range raw {
		if p.MaxPages <= 0 {
			return nil, fmt.Errorf("ctx.fused() targetPagination[%q].maxPages must be a positive integer", tgt)
		}
		tp[tgt] = map[string]int{"max_pages": p.MaxPages}
	}
	return tp, nil
}

func populatePhysicalWireOptions(payload map[string]any, opts fusedExecOptions) error {
	if w := toWireSelector(opts.Selector); w != nil {
		payload["selector"] = w
	}
	if opts.Pagination != nil {
		if opts.Pagination.MaxPages <= 0 {
			return errors.New("ctx.fused() pagination.maxPages must be a positive integer")
		}
		payload["pagination"] = map[string]int{"max_pages": opts.Pagination.MaxPages}
	}
	return nil
}

func unwrapFusedExecutionResponse(httpStatus int, inferredKind string, rawBody []byte) fusedExecResponse {
	var parsed any
	if len(bytes.TrimSpace(rawBody)) > 0 {
		if err := json.Unmarshal(rawBody, &parsed); err != nil {
			return fusedExecResponse{
				OK:     isHTTPStatusOK(httpStatus),
				Status: httpStatus,
				Kind:   inferredKind,
				Data:   string(rawBody),
			}
		}
	}

	obj, isObj := parsed.(map[string]any)
	if !isObj {
		return fusedExecResponse{
			OK:     isHTTPStatusOK(httpStatus),
			Status: httpStatus,
			Kind:   inferredKind,
			Data:   parsed,
		}
	}
	if !isHTTPStatusOK(httpStatus) {
		return fusedExecResponse{OK: false, Status: httpStatus, Kind: inferredKind, Data: obj}
	}

	kindStr, _ := obj["kind"].(string)
	switch kindStr {
	case "physical":
		return unwrapPhysicalFusedResponse(httpStatus, obj)
	case "unified":
		return unwrapUnifiedFusedResponse(httpStatus, obj)
	}
	if resp, ok := unwrapUnifiedAppFusedResponse(httpStatus, obj); ok {
		return resp
	}

	kind := kindStr
	if kind == "" {
		kind = inferredKind
	}
	return fusedExecResponse{OK: true, Status: httpStatus, Kind: kind, Data: obj}
}

func isHTTPStatusOK(status int) bool {
	return status >= 200 && status < 300
}

func unwrapPhysicalFusedResponse(httpStatus int, obj map[string]any) fusedExecResponse {
	status := httpStatus
	if sc, ok := numberToInt(obj["status_code"]); ok && sc > 0 {
		status = sc
	}
	return fusedExecResponse{
		OK:     isHTTPStatusOK(status),
		Status: status,
		Kind:   "physical",
		Data:   extractPhysicalFusedData(obj),
	}
}

func extractPhysicalFusedData(obj map[string]any) any {
	if resultsSlice, ok := obj["results"].([]any); ok {
		switch len(resultsSlice) {
		case 0:
			return nil
		case 1:
			return resultsSlice[0]
		default:
			return resultsSlice
		}
	}
	if r, exists := obj["results"]; exists {
		return r
	}
	return obj
}

func unwrapUnifiedFusedResponse(httpStatus int, obj map[string]any) fusedExecResponse {
	// All-settled Unified graph envelope: inspect every target result so partial failures set ok=false.
	allOK := isHTTPStatusOK(httpStatus) && unifiedResultsAllOK(obj["results"])
	return fusedExecResponse{
		OK:     allOK,
		Status: httpStatus,
		Kind:   "unified",
		Data:   obj,
	}
}

func unifiedResultsAllOK(rawResults any) bool {
	resultsSlice, ok := rawResults.([]any)
	if !ok {
		return true
	}
	for _, item := range resultsSlice {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if ec, _ := m["error_code"].(string); strings.TrimSpace(ec) != "" {
			return false
		}
		if st, ok := numberToInt(m["status"]); ok && !isHTTPStatusOK(st) {
			return false
		}
	}
	return true
}

func unwrapUnifiedAppFusedResponse(httpStatus int, obj map[string]any) (fusedExecResponse, bool) {
	// Unified App capability envelope (`executionId` + `status` + `output`) or Unified Operation root output.
	if _, hasExecID := obj["executionId"]; !hasExecID {
		return fusedExecResponse{}, false
	}
	st, ok := obj["status"].(string)
	if !ok {
		return fusedExecResponse{}, false
	}
	if outVal, hasOut := obj["output"]; hasOut && (st == "succeeded" || st == "completed") {
		return fusedExecResponse{
			OK:     true,
			Status: httpStatus,
			Kind:   "unified_app",
			Data:   outVal,
		}, true
	}
	okFlag := st == "succeeded" || st == "completed" || st == "pending" || st == "running"
	return fusedExecResponse{
		OK:     okFlag,
		Status: httpStatus,
		Kind:   "unified_app",
		Data:   obj,
	}, true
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
