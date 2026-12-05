package registry

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestThreadifyBillingUpgradeUsesLicenseAndTrustedReturnOrigin(t *testing.T) {
	var upgraded, synced bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Key") != "fk_test_license" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/account/billing/threadify":
			_ = json.NewEncoder(w).Encode(map[string]any{"subscription_plan": "dev", "upgrade": map[string]any{"available": true}})
		case r.Method == http.MethodPost && r.URL.Path == "/account/billing/threadify/upgrade":
			var body struct {
				Plan                   string `json:"plan"`
				AcknowledgeReprovision bool   `json:"acknowledge_reprovision"`
				AcknowledgeNoDowngrade bool   `json:"acknowledge_no_downgrade"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Plan != "scale-up" || !body.AcknowledgeReprovision || !body.AcknowledgeNoDowngrade || r.Header.Get("Idempotency-Key") == "" || r.Header.Get("X-Threadify-Billing-Origin") != "https://acme.run.threadify.dev" {
				t.Errorf("invalid upgrade request: body=%+v err=%v", body, err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			upgraded = true
			_ = json.NewEncoder(w).Encode(map[string]string{"url": "https://checkout.stripe.com/c/pay/cs_upgrade"})
		case r.Method == http.MethodPost && r.URL.Path == "/account/billing/sync":
			synced = true
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "synchronized"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	rt := &Runtime{cfg: Config{URL: srv.URL, LicenseKey: "fk_test_license", BrowserOrigin: "https://acme.run.threadify.dev"}, client: srv.Client()}
	billing, err := rt.ThreadifyBilling(context.Background())
	if err != nil || billing["subscription_plan"] != "dev" {
		t.Fatalf("ThreadifyBilling: %v %v", billing, err)
	}
	url, err := rt.CreateThreadifyUpgrade(context.Background())
	if err != nil || url != "https://checkout.stripe.com/c/pay/cs_upgrade" || !upgraded {
		t.Fatalf("CreateThreadifyUpgrade: url=%q upgraded=%v err=%v", url, upgraded, err)
	}
	if err := rt.SyncThreadifyBilling(context.Background()); err != nil || !synced {
		t.Fatalf("SyncThreadifyBilling: synced=%v err=%v", synced, err)
	}
}

func TestThreadifyUpgradeRejectsUnsafeCheckoutURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"url": "http://checkout.example.test"})
	}))
	defer srv.Close()
	rt := &Runtime{cfg: Config{URL: srv.URL, LicenseKey: "fk_test_license"}, client: srv.Client()}
	if _, err := rt.CreateThreadifyUpgrade(context.Background()); err == nil {
		t.Fatal("non-HTTPS checkout URL accepted")
	}
}

func TestCancelThreadifySubscriptionUsesLicenseAndAcknowledgement(t *testing.T) {
	var canceled bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Key") != "fk_test_license" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/account/billing/threadify/cancel" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var body struct {
			AcknowledgeInstanceDeletion bool `json:"acknowledge_instance_deletion"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !body.AcknowledgeInstanceDeletion || r.Header.Get("Idempotency-Key") == "" || r.Header.Get("X-Threadify-Billing-Origin") != "https://acme.run.threadify.dev" {
			t.Errorf("invalid cancel request: body=%+v err=%v", body, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		canceled = true
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":               "scheduled",
			"effective_at":         "2026-12-31T00:00:00Z",
			"instance_deletion_at": "2027-01-01T00:00:00Z",
			"deletion_grace_days":  1,
		})
	}))
	defer srv.Close()

	rt := &Runtime{cfg: Config{URL: srv.URL, LicenseKey: "fk_test_license", BrowserOrigin: "https://acme.run.threadify.dev"}, client: srv.Client()}
	res, err := rt.CancelThreadifySubscription(context.Background())
	if err != nil || !canceled || res["status"] != "scheduled" || res["instance_deletion_at"] != "2027-01-01T00:00:00Z" {
		t.Fatalf("CancelThreadifySubscription: res=%v canceled=%v err=%v", res, canceled, err)
	}
}
