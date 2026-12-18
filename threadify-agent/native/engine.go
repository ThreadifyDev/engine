package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/usefused/harnest/sdk/go/unit"
)

type object = map[string]any
type hostCall func(string, object, any) error
type engine struct {
	ctx      context.Context
	host     hostCall
	settings connection
	path     string
}
type connection struct {
	Authorization, Engine, MCP, Timeout, MaxBytes string
}
type handler func(*engine, string, object) object

func register[T any](name, doc string, run handler) unit.Registration {
	tool := unit.Tool(func(ctx *unit.Ctx, in T) (any, error) {
		var args object
		if err := decode([]byte(encoded(in)), &args); err != nil {
			return nil, err
		}
		e := &engine{ctx: ctx, host: ctx.Storage("threadify").Call}
		return run(e, name, args), nil
	}).Timeout(30 * time.Minute)
	return unit.Named(name, tool).WithDoc(doc)
}

func (e *engine) connect(audience string) error {
	// Harnest returns only configured overrides and this invocation's credential.
	e.settings = connection{Engine: defaultEngine, Timeout: "30", MaxBytes: "1048576"}
	if e.host("connection", object{"audience": audience, "scope": scopes[audience]}, &e.settings) != nil || e.settings.Authorization == "" {
		return errors.New("Threadify rejected the caller's credentials.")
	}
	if strings.TrimSpace(e.settings.MCP) == "" {
		e.settings.MCP = strings.TrimRight(strings.TrimSpace(e.settings.Engine), "/") + "/mcp"
	}
	return nil
}

func parseURL(raw string) (*url.URL, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") || strings.Contains(raw, "#") || strings.IndexFunc(raw, unicode.IsSpace) >= 0 {
		return nil, false
	}
	if port := u.Port(); port != "" {
		if _, err := strconv.ParseUint(port, 10, 16); err != nil {
			return nil, false
		}
	}
	return u, true
}

func engineOrigin(raw string) (string, error) {
	raw = strings.TrimRight(raw, "/")
	u, valid := parseURL(raw)
	if !valid || u.Path != "" || u.RawQuery != "" || u.ForceQuery {
		return "", errors.New("THREADIFY_ENGINE_URL must be an HTTP(S) origin")
	}
	return raw, nil
}

var errOversize = errors.New("response too large")

// Authenticated requests never follow redirects, use cookies or ambient proxies.
func request(ctx context.Context, method, endpoint, authorization string, payload any, timeout time.Duration, limit int64) (int, []byte, error) {
	status, _, data, err := requestWithHeaders(ctx, method, endpoint, authorization, payload, nil, timeout, limit)
	return status, data, err
}

func requestWithHeaders(ctx context.Context, method, endpoint, authorization string, payload any, extraHeaders map[string]string, timeout time.Duration, limit int64) (int, string, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var body io.Reader
	if payload != nil {
		body = strings.NewReader(encoded(payload))
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return 0, "", nil, err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	applyAuthHeader(req, authorization)
	req.Header.Set("User-Agent", "threadify-harnest-agent/0.1.0")
	httpClient := http.Client{Transport: client.Transport, CheckRedirect: client.CheckRedirect}
	res, err := httpClient.Do(req)
	if err != nil {
		return 0, "", nil, err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if int64(len(data)) > limit {
		err = errOversize
	}
	return res.StatusCode, res.Header.Get("Content-Type"), data, err
}

func applyAuthHeader(req *http.Request, authorization string) {
	if strings.HasPrefix(strings.ToLower(authorization), "bearer ") {
		req.Header.Set("Authorization", authorization)
	} else if authorization != "" {
		req.Header.Set("X-API-Key", authorization)
	}
}

func encoded(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return ""
	}
	return strings.TrimSuffix(buf.String(), "\n")
}

func decode(data []byte, out any) error {
	if !utf8.Valid(data) || !json.Valid(data) {
		return errors.New("invalid JSON")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	return dec.Decode(out)
}

func str(v any) string  { s, _ := v.(string); return s }
func trim(v any) string { return strings.TrimSpace(str(v)) }
func obj(v any) object  { m, _ := v.(object); return m }
func list(v any) []any  { a, _ := v.([]any); return a }
func yes(v any) bool    { b, _ := v.(bool); return b }
func number(v any, def int) int {
	switch n := v.(type) {
	case json.Number:
		if i, err := strconv.Atoi(string(n)); err == nil {
			return i
		}
	case int:
		return n
	}
	return def
}

func size(s string) int { return utf8.RuneCountInString(s) }
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:min(n, len(r))])
}

func bounded(v any) string { return cut(strings.Join(strings.Fields(fmt.Sprint(v)), " "), 500) }
func pick(m object, keys ...string) object {
	r := object{}
	for _, k := range keys {
		r[k] = m[k]
	}
	return r
}
