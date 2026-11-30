package registry

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAICreditsClientRoundTrip(t *testing.T) {
	var seenOrigin, seenIdem string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Key") != "fk_test_license" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/account/billing/credits":
			_ = json.NewEncoder(w).Encode(AICreditsState{Available: true, BalanceMillicents: 2500000, MonthlySpentMillicents: 1000, MaxMonthlyChargeMillicents: 5000000})
		case r.Method == http.MethodPost && r.URL.Path == "/account/billing/credits/topup":
			seenOrigin = r.Header.Get("X-Threadify-Origin")
			seenIdem = r.Header.Get("Idempotency-Key")
			_ = json.NewEncoder(w).Encode(map[string]string{"url": "https://checkout.stripe.com/c/pay/cs_123"})
		case r.Method == http.MethodPost && r.URL.Path == "/account/billing/credits/sync":
			_ = json.NewEncoder(w).Encode(AICreditsSyncResult{Status: "synchronized", AppliedTopups: 1, BalanceMillicents: 4500000})
		case r.Method == http.MethodPut && r.URL.Path == "/account/billing/credits/limit":
			_ = json.NewEncoder(w).Encode(map[string]string{"status": "updated"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	rt := &Runtime{
		cfg:    Config{URL: srv.URL, LicenseKey: "fk_test_license", BrowserOrigin: "https://acme.run.threadify.dev"},
		client: srv.Client(),
	}

	bal, err := rt.GetAICredits(context.Background())
	if err != nil || !bal.Available || bal.BalanceMillicents != 2500000 {
		t.Fatalf("GetAICredits: %+v %v", bal, err)
	}
	url, err := rt.CreateAICreditTopup(context.Background(), 2000000, "")
	if err != nil || url != "https://checkout.stripe.com/c/pay/cs_123" || seenOrigin != "https://acme.run.threadify.dev" || seenIdem == "" {
		t.Fatalf("CreateAICreditTopup: url=%q origin=%q idem=%q err=%v", url, seenOrigin, seenIdem, err)
	}
	syncRes, err := rt.SyncAICredits(context.Background())
	if err != nil || syncRes.AppliedTopups != 1 || syncRes.BalanceMillicents != 4500000 {
		t.Fatalf("SyncAICredits: %+v %v", syncRes, err)
	}
	if err := rt.UpdateAICreditLimit(context.Background(), 7500000); err != nil {
		t.Fatalf("UpdateAICreditLimit: %v", err)
	}
}
