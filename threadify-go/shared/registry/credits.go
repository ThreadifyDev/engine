package registry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// AICreditsState mirrors Registry's GET /account/billing/credits response.
type AICreditsState struct {
	Available                  bool  `json:"available"`
	BalanceMillicents          int64 `json:"balance_millicents"`
	MonthlySpentMillicents     int64 `json:"monthly_spent_millicents"`
	MaxMonthlyChargeMillicents int64 `json:"max_monthly_charge_millicents"`
}

// AICreditsSyncResult mirrors Registry's POST /account/billing/credits/sync response.
type AICreditsSyncResult struct {
	Status            string `json:"status"`
	AppliedTopups     int    `json:"applied_topups"`
	BalanceMillicents int64  `json:"balance_millicents"`
}

// RegistryAPIError carries an HTTP status code and user-safe error message returned by Registry.
type RegistryAPIError struct {
	Status  int
	Message string
}

func (e *RegistryAPIError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return http.StatusText(e.Status)
}

// GetAICredits fetches the account's prepaid AI credit balance from Registry.
func (r *Runtime) GetAICredits(ctx context.Context) (*AICreditsState, error) {
	if r == nil || strings.TrimSpace(r.cfg.URL) == "" || strings.TrimSpace(r.cfg.LicenseKey) == "" {
		return nil, ErrUnverified
	}
	var out AICreditsState
	if err := r.doAccountBillingRequest(ctx, http.MethodGet, "/account/billing/credits", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CreateAICreditTopup opens a one-time Stripe Checkout session through Registry's Fused Unified App.
func (r *Runtime) CreateAICreditTopup(ctx context.Context, amountMillicents int64, origin string) (string, error) {
	if r == nil || strings.TrimSpace(r.cfg.URL) == "" || strings.TrimSpace(r.cfg.LicenseKey) == "" {
		return "", ErrUnverified
	}
	headers := map[string]string{
		"Idempotency-Key": newID(),
	}
	if trimmed := strings.TrimSpace(origin); trimmed != "" {
		headers["X-Threadify-Origin"] = trimmed
	} else if fallback := r.BrowserOrigin(); fallback != "" {
		headers["X-Threadify-Origin"] = fallback
	}
	var out struct {
		URL string `json:"url"`
	}
	body := map[string]any{
		"amount_millicents": amountMillicents,
		"return_to":         "threadify",
	}
	if err := r.doAccountBillingRequest(ctx, http.MethodPost, "/account/billing/credits/topup", body, headers, &out); err != nil {
		return "", err
	}
	if strings.TrimSpace(out.URL) == "" {
		return "", errors.New("registry returned an empty checkout URL")
	}
	return out.URL, nil
}

// SyncAICredits asks Registry to reconcile completed Stripe top-up checkouts via Unified App.
func (r *Runtime) SyncAICredits(ctx context.Context) (*AICreditsSyncResult, error) {
	if r == nil || strings.TrimSpace(r.cfg.URL) == "" || strings.TrimSpace(r.cfg.LicenseKey) == "" {
		return nil, ErrUnverified
	}
	var out AICreditsSyncResult
	if err := r.doAccountBillingRequest(ctx, http.MethodPost, "/account/billing/credits/sync", nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// UpdateAICreditLimit updates the account's optional monthly AI credit spending limit in Registry.
func (r *Runtime) UpdateAICreditLimit(ctx context.Context, maxMonthlyMillicents int64) error {
	if r == nil || strings.TrimSpace(r.cfg.URL) == "" || strings.TrimSpace(r.cfg.LicenseKey) == "" {
		return ErrUnverified
	}
	body := map[string]any{"max_monthly_charge_millicents": maxMonthlyMillicents}
	return r.doAccountBillingRequest(ctx, http.MethodPut, "/account/billing/credits/limit", body, nil, nil)
}

func (r *Runtime) doAccountBillingRequest(ctx context.Context, method, path string, payload any, extraHeaders map[string]string, out any) error {
	req, err := r.buildAccountBillingRequest(ctx, method, path, payload, extraHeaders)
	if err != nil {
		return err
	}
	client := r.client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return &RegistryAPIError{Status: http.StatusServiceUnavailable, Message: "billing service is temporarily unavailable"}
	}
	defer resp.Body.Close()
	return decodeAccountBillingResponse(resp, out)
}

func (r *Runtime) buildAccountBillingRequest(ctx context.Context, method, path string, payload any, extraHeaders map[string]string) (*http.Request, error) {
	var bodyReader io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		bodyReader = bytes.NewReader(raw)
	}
	endpoint := strings.TrimRight(r.cfg.URL, "/") + path
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bodyReader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-API-Key", r.cfg.LicenseKey)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	return req, nil
}

func decodeAccountBillingResponse(resp *http.Response, out any) error {
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return &RegistryAPIError{Status: http.StatusBadGateway, Message: "failed to read billing response"}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := extractRegistryErrorMessage(raw)
		if msg == "" {
			msg = fmt.Sprintf("billing request failed (%d)", resp.StatusCode)
		}
		return &RegistryAPIError{Status: resp.StatusCode, Message: msg}
	}
	if out != nil && len(raw) > 0 {
		return json.Unmarshal(raw, out)
	}
	return nil
}

func extractRegistryErrorMessage(raw []byte) string {
	var wrapped struct {
		Error any    `json:"error"`
		Msg   string `json:"message"`
	}
	if json.Unmarshal(raw, &wrapped) != nil {
		return ""
	}
	switch v := wrapped.Error.(type) {
	case string:
		return strings.TrimSpace(v)
	case map[string]any:
		if s, ok := v["message"].(string); ok {
			return strings.TrimSpace(s)
		}
	}
	return strings.TrimSpace(wrapped.Msg)
}
