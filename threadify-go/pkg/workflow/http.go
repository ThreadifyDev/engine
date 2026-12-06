package workflow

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

// MockHTTPResponse supplies a deterministic response during `workflow test` dry runs.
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

func executeWorkflowHTTP(
	ctx context.Context,
	runID string,
	cfg HTTPConfig,
	dryRun bool,
	liveHTTP bool,
	mockHTTP map[string]MockHTTPResponse,
	req httpExecRequest,
) (httpExecResponse, HTTPCallRecord) {
	cfg = effectiveHTTPConfig(cfg)
	method := strings.ToUpper(strings.TrimSpace(req.Options.Method))
	if method == "" {
		method = http.MethodGet
	}

	headers := make(map[string]string, len(req.Options.Headers)+1)
	hasIdemp := false
	for k, v := range req.Options.Headers {
		canon := http.CanonicalHeaderKey(k)
		headers[canon] = v
		if strings.EqualFold(k, "Idempotency-Key") && strings.TrimSpace(v) != "" {
			hasIdemp = true
		}
	}
	idempKey := StepIdempotencyKey(runID, req.Seq, req.StepName)
	if !hasIdemp {
		headers["Idempotency-Key"] = idempKey
	}

	rec := HTTPCallRecord{
		Seq:      req.Seq,
		StepName: req.StepName,
		Method:   method,
		URL:      req.URL,
		Headers:  headers,
	}

	parsedURL, err := url.Parse(strings.TrimSpace(req.URL))
	if err != nil || !parsedURL.IsAbs() {
		msg := fmt.Sprintf("invalid URL %q", req.URL)
		rec.Error = msg
		return httpExecResponse{Error: msg}, rec
	}

	if err := validateHTTPURL(parsedURL); err != nil {
		rec.Error = err.Error()
		return httpExecResponse{Error: err.Error()}, rec
	}
	if cfg.Egress != nil {
		if _, err := cfg.Egress.checkHost(parsedURL.Hostname()); err != nil {
			rec.Error = err.Error()
			return httpExecResponse{Error: err.Error()}, rec
		}
	}

	if dryRun && !liveHTTP {
		if mock, ok := matchMockHTTP(req.URL, mockHTTP); ok {
			status := mock.Status
			if status == 0 {
				status = 200
			}
			var text string
			var data any = mock.Body
			switch b := mock.Body.(type) {
			case nil:
				text = ""
			case string:
				text = b
				var parsed any
				if json.Unmarshal([]byte(b), &parsed) == nil {
					data = parsed
				}
			default:
				raw, _ := json.Marshal(b)
				text = string(raw)
			}
			respHeaders := map[string]string{}
			for k, v := range mock.Headers {
				respHeaders[strings.ToLower(k)] = v
			}
			rec.Status = status
			rec.Mocked = true
			return httpExecResponse{
				OK:      status >= 200 && status < 300,
				Status:  status,
				Headers: respHeaders,
				Data:    data,
				Text:    text,
			}, rec
		}
		rec.Status = 200
		rec.Simulated = true
		simBody := map[string]any{"dryRun": true}
		return httpExecResponse{
			OK:      true,
			Status:  200,
			Headers: map[string]string{"content-type": "application/json"},
			Data:    simBody,
			Text:    `{"dryRun":true}`,
		}, rec
	}

	var bodyReader io.Reader
	if req.Options.Body != nil {
		switch b := req.Options.Body.(type) {
		case string:
			bodyReader = strings.NewReader(b)
		default:
			raw, err := json.Marshal(b)
			if err != nil {
				msg := fmt.Sprintf("marshal request body: %v", err)
				rec.Error = msg
				return httpExecResponse{Error: msg}, rec
			}
			bodyReader = bytes.NewReader(raw)
			if _, ok := headers["Content-Type"]; !ok {
				headers["Content-Type"] = "application/json"
			}
		}
	}

	timeout := cfg.DefaultTimeout
	if req.Options.TimeoutMs > 0 {
		timeout = time.Duration(req.Options.TimeoutMs) * time.Millisecond
		if timeout > cfg.MaxTimeout {
			timeout = cfg.MaxTimeout
		}
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	httpReq, err := http.NewRequestWithContext(reqCtx, method, parsedURL.String(), bodyReader)
	if err != nil {
		rec.Error = err.Error()
		return httpExecResponse{Error: err.Error()}, rec
	}
	for k, v := range headers {
		httpReq.Header.Set(k, v)
	}

	transport := cfg.Transport
	switch {
	case transport != nil && cfg.Egress != nil:
		// Custom transports (tests) bypass the guarded dialer: check addresses up front.
		if err := cfg.Egress.checkResolved(reqCtx, parsedURL.Hostname()); err != nil {
			rec.Error = err.Error()
			return httpExecResponse{Error: err.Error()}, rec
		}
	case transport == nil && cfg.Egress != nil:
		transport = cfg.Egress.transport()
	case transport == nil:
		transport = defaultHTTPTransport
	}

	client := &http.Client{
		Timeout:   timeout,
		Transport: transport,
		CheckRedirect: func(redirectReq *http.Request, via []*http.Request) error {
			if len(via) >= maxHTTPRedirects {
				return errors.New("stopped after too many redirects")
			}
			if err := validateHTTPURL(redirectReq.URL); err != nil {
				return err
			}
			if cfg.Egress != nil {
				if cfg.Transport != nil {
					return cfg.Egress.checkResolved(redirectReq.Context(), redirectReq.URL.Hostname())
				}
				_, err := cfg.Egress.checkHost(redirectReq.URL.Hostname())
				return err
			}
			return nil
		},
	}

	resp, err := client.Do(httpReq)
	if err != nil {
		rec.Error = err.Error()
		return httpExecResponse{Error: err.Error()}, rec
	}
	defer resp.Body.Close()

	rawBody, err := io.ReadAll(io.LimitReader(resp.Body, cfg.MaxResponseBytes+1))
	if err != nil {
		msg := fmt.Sprintf("read response body: %v", err)
		rec.Error = msg
		return httpExecResponse{Error: msg}, rec
	}
	if int64(len(rawBody)) > cfg.MaxResponseBytes {
		msg := fmt.Sprintf("response body exceeds %d bytes limit", cfg.MaxResponseBytes)
		rec.Error = msg
		return httpExecResponse{Error: msg}, rec
	}

	respHeaders := make(map[string]string, len(resp.Header))
	for k, vals := range resp.Header {
		if len(vals) > 0 {
			respHeaders[strings.ToLower(k)] = vals[0]
		}
	}
	text := string(rawBody)
	var data any
	if len(bytes.TrimSpace(rawBody)) > 0 {
		if err := json.Unmarshal(rawBody, &data); err != nil {
			data = nil
		}
	}

	rec.Status = resp.StatusCode
	return httpExecResponse{
		OK:      resp.StatusCode >= 200 && resp.StatusCode < 300,
		Status:  resp.StatusCode,
		Headers: respHeaders,
		Data:    data,
		Text:    text,
	}, rec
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
