package registry

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
)

// ThreadifyBilling reads the subscription, available plans, and hosted rollout
// status for the account bound to this Engine's license.
func (r *Runtime) ThreadifyBilling(ctx context.Context) (map[string]any, error) {
	if r == nil || strings.TrimSpace(r.cfg.URL) == "" || strings.TrimSpace(r.cfg.LicenseKey) == "" {
		return nil, ErrUnverified
	}
	var out map[string]any
	if err := r.doAccountBillingRequest(ctx, http.MethodGet, "/account/billing/threadify", nil, nil, &out); err != nil {
		return nil, err
	}
	if out == nil {
		return nil, errors.New("registry returned an empty Threadify billing response")
	}
	return out, nil
}

// CreateThreadifyUpgrade requests a reviewed Scale-Up checkout. The Registry
// accepts the account only when its hosted Engine can be reprovisioned.
func (r *Runtime) CreateThreadifyUpgrade(ctx context.Context) (string, error) {
	if r == nil || strings.TrimSpace(r.cfg.URL) == "" || strings.TrimSpace(r.cfg.LicenseKey) == "" {
		return "", ErrUnverified
	}
	headers := map[string]string{"Idempotency-Key": newID()}
	if origin := r.BrowserOrigin(); origin != "" {
		headers["X-Threadify-Billing-Origin"] = origin
	}
	var out struct {
		URL string `json:"url"`
	}
	body := map[string]any{
		"plan":                     "scale-up",
		"acknowledge_reprovision":  true,
		"acknowledge_no_downgrade": true,
	}
	if err := r.doAccountBillingRequest(ctx, http.MethodPost, "/account/billing/threadify/upgrade", body, headers, &out); err != nil {
		return "", err
	}
	parsed, err := url.Parse(out.URL)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil {
		return "", errors.New("registry returned an invalid upgrade checkout URL")
	}
	return out.URL, nil
}

// SyncThreadifyBilling refreshes provider payment state after checkout returns.
// Hosted reprovisioning continues asynchronously and is read via ThreadifyBilling.
func (r *Runtime) SyncThreadifyBilling(ctx context.Context) error {
	if r == nil || strings.TrimSpace(r.cfg.URL) == "" || strings.TrimSpace(r.cfg.LicenseKey) == "" {
		return ErrUnverified
	}
	return r.doAccountBillingRequest(ctx, http.MethodPost, "/account/billing/sync", nil, nil, nil)
}

// CancelThreadifySubscription requests cancellation of the account's hosted
// Threadify plan. Access continues until the end of the current billing period,
// after which Registry schedules hosted instance deletion (within 1 day) and
// reports exact dates via ThreadifyBilling.
func (r *Runtime) CancelThreadifySubscription(ctx context.Context) (map[string]any, error) {
	if r == nil || strings.TrimSpace(r.cfg.URL) == "" || strings.TrimSpace(r.cfg.LicenseKey) == "" {
		return nil, ErrUnverified
	}
	headers := map[string]string{"Idempotency-Key": newID()}
	if origin := r.BrowserOrigin(); origin != "" {
		headers["X-Threadify-Billing-Origin"] = origin
	}
	var out map[string]any
	body := map[string]any{
		"acknowledge_instance_deletion": true,
	}
	if err := r.doAccountBillingRequest(ctx, http.MethodPost, "/account/billing/threadify/cancel", body, headers, &out); err != nil {
		return nil, err
	}
	if out == nil {
		out = map[string]any{"status": "canceling"}
	}
	return out, nil
}
