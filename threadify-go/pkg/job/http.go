package job

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	DefaultHTTPTimeout   = 10 * time.Second
	MaxHTTPTimeout       = 30 * time.Second
	MaxHTTPResponseBytes = 1 << 20 // 1 MiB
	maxHTTPRedirects     = 10
)

var defaultHTTPTransport = &http.Transport{
	DialContext: (&net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}).DialContext,
	ForceAttemptHTTP2:     true,
	MaxIdleConns:          512,
	MaxIdleConnsPerHost:   128,
	IdleConnTimeout:       90 * time.Second,
	TLSHandshakeTimeout:   10 * time.Second,
	ExpectContinueTimeout: 1 * time.Second,
}

// HTTPConfig controls outbound HTTP timeouts and response bounds for ctx.http(...).
type HTTPConfig struct {
	DefaultTimeout   time.Duration
	MaxTimeout       time.Duration
	MaxResponseBytes int64
	// Transport is optional and intended for tests; when nil a default net.Dialer transport is used.
	Transport *http.Transport
	// Egress restricts which hosts and addresses ctx.http(...) may reach. Nil
	// means unrestricted; the Engine always sets a policy for hosted runs.
	Egress *EgressPolicy
}

func effectiveHTTPConfig(cfg HTTPConfig) HTTPConfig {
	if cfg.DefaultTimeout <= 0 {
		cfg.DefaultTimeout = DefaultHTTPTimeout
	}
	if cfg.MaxTimeout <= 0 {
		cfg.MaxTimeout = MaxHTTPTimeout
	}
	if cfg.MaxResponseBytes <= 0 {
		cfg.MaxResponseBytes = MaxHTTPResponseBytes
	}
	return cfg
}

// MockHTTPResponse supplies a deterministic response during `job test` dry runs.
type MockHTTPResponse struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    any               `json:"body,omitempty"`
}

// HTTPCallRecord describes one outbound ctx.http(...) call made or planned during execution.
type HTTPCallRecord struct {
	Seq       int               `json:"seq"`
	StepName  string            `json:"stepName"`
	Method    string            `json:"method"`
	URL       string            `json:"url"`
	Headers   map[string]string `json:"headers,omitempty"`
	Status    int               `json:"status,omitempty"`
	Mocked    bool              `json:"mocked,omitempty"`
	Simulated bool              `json:"simulated,omitempty"`
	Error     string            `json:"error,omitempty"`
}

func validateHTTPURL(targetURL *url.URL) error {
	if targetURL == nil {
		return errors.New("url is required")
	}
	scheme := strings.ToLower(targetURL.Scheme)
	if scheme != "https" && scheme != "http" {
		return fmt.Errorf("unsupported URL scheme %q: only http and https are allowed", targetURL.Scheme)
	}
	if strings.TrimSpace(targetURL.Hostname()) == "" {
		return errors.New("url must include a host")
	}
	return nil
}

type httpExecRequest struct {
	Seq      int    `json:"seq"`
	StepName string `json:"stepName"`
	URL      string `json:"url"`
	Options  struct {
		Method    string            `json:"method"`
		Headers   map[string]string `json:"headers"`
		Body      any               `json:"body"`
		TimeoutMs int               `json:"timeoutMs"`
	} `json:"options"`
}

type httpExecResponse struct {
	OK      bool              `json:"ok"`
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
	Data    any               `json:"data"`
	Text    string            `json:"text"`
	Error   string            `json:"error,omitempty"`
}

func executeJobHTTP(
	ctx context.Context,
	runID string,
	cfg HTTPConfig,
	dryRun bool,
	liveHTTP bool,
	mockHTTP map[string]MockHTTPResponse,
	req httpExecRequest,
) (httpExecResponse, HTTPCallRecord) {
	cfg = effectiveHTTPConfig(cfg)
	method := normalizeHTTPMethod(req.Options.Method)
	headers := buildJobHTTPHeaders(req.Options.Headers, runID, req.Seq, req.StepName)
	rec := HTTPCallRecord{Seq: req.Seq, StepName: req.StepName, Method: method, URL: req.URL, Headers: headers}

	parsedURL, err := parseAndCheckJobHTTPURL(req.URL, cfg.Egress)
	if err != nil {
		return failHTTPCall(rec, err.Error())
	}
	if dryRun && !liveHTTP {
		return executeDryRunHTTP(req.URL, mockHTTP, rec)
	}
	bodyReader, err := encodeJobHTTPBody(req.Options.Body, headers)
	if err != nil {
		return failHTTPCall(rec, err.Error())
	}
	resp, err := performJobHTTPRequest(ctx, cfg, method, parsedURL, headers, bodyReader, req.Options.TimeoutMs)
	if err != nil {
		return failHTTPCall(rec, err.Error())
	}
	rec.Status = resp.Status
	return resp, rec
}

func failHTTPCall(rec HTTPCallRecord, msg string) (httpExecResponse, HTTPCallRecord) {
	rec.Error = msg
	return httpExecResponse{Error: msg}, rec
}

func normalizeHTTPMethod(raw string) string {
	method := strings.ToUpper(strings.TrimSpace(raw))
	if method == "" {
		return http.MethodGet
	}
	return method
}

func buildJobHTTPHeaders(raw map[string]string, runID string, seq int, stepName string) map[string]string {
	headers := make(map[string]string, len(raw)+1)
	hasIdemp := false
	for k, v := range raw {
		canon := http.CanonicalHeaderKey(k)
		headers[canon] = v
		if strings.EqualFold(k, "Idempotency-Key") && strings.TrimSpace(v) != "" {
			hasIdemp = true
		}
	}
	if !hasIdemp {
		headers["Idempotency-Key"] = StepIdempotencyKey(runID, seq, stepName)
	}
	return headers
}

func parseAndCheckJobHTTPURL(rawURL string, egress *EgressPolicy) (*url.URL, error) {
	parsedURL, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || !parsedURL.IsAbs() {
		return nil, fmt.Errorf("invalid URL %q", rawURL)
	}
	if err := validateHTTPURL(parsedURL); err != nil {
		return nil, err
	}
	if egress != nil {
		if _, err := egress.checkHost(parsedURL.Hostname()); err != nil {
			return nil, err
		}
	}
	return parsedURL, nil
}

func executeDryRunHTTP(reqURL string, mockHTTP map[string]MockHTTPResponse, rec HTTPCallRecord) (httpExecResponse, HTTPCallRecord) {
	mock, ok := matchMockHTTP(reqURL, mockHTTP)
	if !ok {
		rec.Status = 200
		rec.Simulated = true
		return httpExecResponse{
			OK:      true,
			Status:  200,
			Headers: map[string]string{"content-type": "application/json"},
			Data:    map[string]any{"dryRun": true},
			Text:    `{"dryRun":true}`,
		}, rec
	}
	status := mock.Status
	if status == 0 {
		status = 200
	}
	data, text := decodeMockHTTPBody(mock.Body)
	respHeaders := make(map[string]string, len(mock.Headers))
	for k, v := range mock.Headers {
		respHeaders[strings.ToLower(k)] = v
	}
	rec.Status = status
	rec.Mocked = true
	return httpExecResponse{
		OK:      isHTTPStatusOK(status),
		Status:  status,
		Headers: respHeaders,
		Data:    data,
		Text:    text,
	}, rec
}

func decodeMockHTTPBody(body any) (any, string) {
	switch b := body.(type) {
	case nil:
		return nil, ""
	case string:
		var parsed any
		if json.Unmarshal([]byte(b), &parsed) == nil {
			return parsed, b
		}
		return b, b
	default:
		raw, _ := json.Marshal(b)
		return body, string(raw)
	}
}

func encodeJobHTTPBody(body any, headers map[string]string) (io.Reader, error) {
	if body == nil {
		return nil, nil
	}
	if s, ok := body.(string); ok {
		return strings.NewReader(s), nil
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("marshal request body: %v", err)
	}
	if _, ok := headers["Content-Type"]; !ok {
		headers["Content-Type"] = "application/json"
	}
	return bytes.NewReader(raw), nil
}

func resolveJobHTTPTimeout(cfg HTTPConfig, timeoutMs int) time.Duration {
	timeout := cfg.DefaultTimeout
	if timeoutMs > 0 {
		timeout = time.Duration(timeoutMs) * time.Millisecond
		if timeout > cfg.MaxTimeout {
			timeout = cfg.MaxTimeout
		}
	}
	return timeout
}

func resolveJobHTTPTransport(ctx context.Context, cfg HTTPConfig, hostname string) (*http.Transport, error) {
	transport := cfg.Transport
	switch {
	case transport != nil && cfg.Egress != nil:
		// Custom transports (tests) bypass the guarded dialer: check addresses up front.
		if err := cfg.Egress.checkResolved(ctx, hostname); err != nil {
			return nil, err
		}
	case transport == nil && cfg.Egress != nil:
		transport = cfg.Egress.Transport()
	case transport == nil:
		transport = defaultHTTPTransport
	}
	return transport, nil
}

func performJobHTTPRequest(
	ctx context.Context,
	cfg HTTPConfig,
	method string,
	parsedURL *url.URL,
	headers map[string]string,
	bodyReader io.Reader,
	timeoutMs int,
) (httpExecResponse, error) {
	timeout := resolveJobHTTPTimeout(cfg, timeoutMs)
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	httpReq, err := http.NewRequestWithContext(reqCtx, method, parsedURL.String(), bodyReader)
	if err != nil {
		return httpExecResponse{}, err
	}
	for k, v := range headers {
		httpReq.Header.Set(k, v)
	}

	transport, err := resolveJobHTTPTransport(reqCtx, cfg, parsedURL.Hostname())
	if err != nil {
		return httpExecResponse{}, err
	}
	client := &http.Client{
		Timeout:   timeout,
		Transport: transport,
		CheckRedirect: func(redirectReq *http.Request, via []*http.Request) error {
			return checkJobHTTPRedirect(cfg, redirectReq, via)
		},
	}

	resp, err := client.Do(httpReq)
	if err != nil {
		return httpExecResponse{}, err
	}
	defer resp.Body.Close()

	return decodeJobHTTPResponse(resp, cfg.MaxResponseBytes)
}

func checkJobHTTPRedirect(cfg HTTPConfig, redirectReq *http.Request, via []*http.Request) error {
	if len(via) >= maxHTTPRedirects {
		return errors.New("stopped after too many redirects")
	}
	if err := validateHTTPURL(redirectReq.URL); err != nil {
		return err
	}
	if cfg.Egress == nil {
		return nil
	}
	if cfg.Transport != nil {
		return cfg.Egress.checkResolved(redirectReq.Context(), redirectReq.URL.Hostname())
	}
	_, err := cfg.Egress.checkHost(redirectReq.URL.Hostname())
	return err
}

func readBoundedBody(body io.Reader, maxBytes int64, label string) ([]byte, error) {
	rawBody, err := io.ReadAll(io.LimitReader(body, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %v", label, err)
	}
	if int64(len(rawBody)) > maxBytes {
		return nil, fmt.Errorf("%s exceeds %d bytes limit", label, maxBytes)
	}
	return rawBody, nil
}

func decodeJobHTTPResponse(resp *http.Response, maxBytes int64) (httpExecResponse, error) {
	rawBody, err := readBoundedBody(resp.Body, maxBytes, "response body")
	if err != nil {
		return httpExecResponse{}, err
	}
	respHeaders := make(map[string]string, len(resp.Header))
	for k, vals := range resp.Header {
		if len(vals) > 0 {
			respHeaders[strings.ToLower(k)] = vals[0]
		}
	}
	var data any
	if len(bytes.TrimSpace(rawBody)) > 0 {
		if err := json.Unmarshal(rawBody, &data); err != nil {
			data = nil
		}
	}
	return httpExecResponse{
		OK:      isHTTPStatusOK(resp.StatusCode),
		Status:  resp.StatusCode,
		Headers: respHeaders,
		Data:    data,
		Text:    string(rawBody),
	}, nil
}

func matchMockHTTP(target string, mocks map[string]MockHTTPResponse) (MockHTTPResponse, bool) {
	if len(mocks) == 0 {
		return MockHTTPResponse{}, false
	}
	if m, ok := mocks[target]; ok {
		return m, true
	}
	for pattern, m := range mocks {
		if strings.HasSuffix(pattern, "*") {
			prefix := strings.TrimSuffix(pattern, "*")
			if strings.HasPrefix(target, prefix) {
				return m, true
			}
		} else if strings.Contains(target, pattern) {
			return m, true
		}
	}
	return MockHTTPResponse{}, false
}
