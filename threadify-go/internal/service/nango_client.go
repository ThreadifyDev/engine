package service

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

	"github.com/threadify/engine/pkg/job"
)

const defaultNangoURL = "https://api.nango.dev"

type NangoClient struct{}

func normalizeNangoURL(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return defaultNangoURL, nil
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("baseUrl must be an http or https URL without credentials, query parameters, or fragments")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// request uses the job runtime's guarded dialer and never follows redirects with credentials.
func (c *NangoClient) request(ctx context.Context, baseURL, key, method, path string, headers http.Header, body any, timeoutMs int) (job.NangoResponse, error) {
	u, err := url.Parse(baseURL)
	if err != nil || u.Hostname() == "" {
		return job.NangoResponse{}, errors.New("invalid Nango URL")
	}
	var payload io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return job.NangoResponse{}, errors.New("invalid Nango request input")
		}
		payload = bytes.NewReader(raw)
	}
	timeout := 20 * time.Second
	if timeoutMs > 0 {
		timeout = time.Duration(min(timeoutMs, 60000)) * time.Millisecond
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, baseURL+path, payload)
	if err != nil {
		return job.NangoResponse{}, errors.New("invalid Nango request")
	}
	req.Header = headers.Clone()
	if req.Header == nil {
		req.Header = make(http.Header)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	policy := &job.EgressPolicy{AllowedHosts: []string{u.Hostname()}}
	client := &http.Client{Transport: policy.Transport(), Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return job.NangoResponse{}, errors.New("Nango request failed or timed out")
	}
	defer resp.Body.Close()
	const maxResponse = 4 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil || len(raw) > maxResponse {
		return job.NangoResponse{}, errors.New("Nango response could not be read or exceeds 4 MiB")
	}
	var data any
	if err = json.Unmarshal(raw, &data); err != nil {
		return job.NangoResponse{}, fmt.Errorf("Nango returned invalid JSON (HTTP %d)", resp.StatusCode)
	}
	return job.NangoResponse{OK: resp.StatusCode >= 200 && resp.StatusCode < 300, Status: resp.StatusCode, Data: data}, nil
}

func (c *NangoClient) Test(ctx context.Context, baseURL, key string) error {
	resp, err := c.request(ctx, baseURL, key, http.MethodGet, "/integrations", nil, nil, 0)
	if err != nil {
		return err
	}
	if !resp.OK {
		return fmt.Errorf("Nango connection check failed (HTTP %d)", resp.Status)
	}
	data, ok := resp.Data.(map[string]any)
	if !ok {
		return errors.New("Nango returned an invalid integrations response")
	}
	if _, ok := data["data"].([]any); !ok {
		return errors.New("Nango returned an invalid integrations response")
	}
	return nil
}

func (c *NangoClient) Action(ctx context.Context, baseURL, key string, req job.NangoAction) (job.NangoResponse, error) {
	// Nango's tool-call endpoint supports both tools and existing deployed actions.
	path := "/connections/" + url.PathEscape(req.Options.ConnectionID) + "/tools/" + url.PathEscape(req.Action) + "/calls"
	return c.request(ctx, baseURL, key, http.MethodPost, path, http.Header{
		"Provider-Config-Key": []string{req.Options.ProviderConfigKey},
	}, map[string]any{"input": req.Input}, req.Options.TimeoutMs)
}
