package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
)

// PartnerService implements a realistic downstream inventory, shipping, billing,
// and finance-alert HTTP service with Idempotency-Key deduplication so Threadify
// Hosted Workflows can be exercised end-to-end and under load.
type PartnerService struct {
	expectedToken string

	reservations      atomic.Int64
	shipments         atomic.Int64
	payoutHolds       atomic.Int64
	financeAlerts     atomic.Int64
	dedupHits         atomic.Int64
	unauthorizedCalls atomic.Int64

	mu       sync.Mutex
	idempLog map[string][]byte
}

func NewPartnerService(expectedToken string) *PartnerService {
	return &PartnerService{
		expectedToken: expectedToken,
		idempLog:      make(map[string][]byte, 1024),
	}
}

func (s *PartnerService) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /partner/inventory/reserve", s.withAuthAndIdemp(s.handleReserveInventory))
	mux.HandleFunc("POST /partner/shipping/dispatch", s.withAuthAndIdemp(s.handleDispatchShipment))
	mux.HandleFunc("POST /partner/billing/hold-payout", s.withAuthAndIdemp(s.handleHoldPayout))
	mux.HandleFunc("POST /partner/alerts/finance", s.withAuthAndIdemp(s.handleFinanceAlert))
	mux.HandleFunc("GET /stats", s.handleStats)
	return mux
}

func (s *PartnerService) withAuthAndIdemp(fn func(body map[string]any) map[string]any) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.expectedToken != "" && r.Header.Get("Authorization") != "Bearer "+s.expectedToken {
			s.unauthorizedCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
			return
		}

		idempKey := r.Header.Get("Idempotency-Key")
		if idempKey != "" {
			s.mu.Lock()
			cached, ok := s.idempLog[idempKey]
			s.mu.Unlock()
			if ok {
				s.dedupHits.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("X-Idempotent-Replay", "true")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(cached)
				return
			}
		}

		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		resp := fn(body)
		raw, _ := json.Marshal(resp)

		if idempKey != "" {
			s.mu.Lock()
			s.idempLog[idempKey] = raw
			s.mu.Unlock()
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(raw)
	}
}

func (s *PartnerService) handleReserveInventory(body map[string]any) map[string]any {
	n := s.reservations.Add(1)
	return map[string]any{
		"reservationId": fmt.Sprintf("rsv_%06d", n),
		"warehouse":     "us-east-1",
		"orderId":       body["orderId"],
		"sku":           body["sku"],
	}
}

func (s *PartnerService) handleDispatchShipment(body map[string]any) map[string]any {
	n := s.shipments.Add(1)
	return map[string]any{
		"trackingNumber": fmt.Sprintf("TRK-%06d", n),
		"carrier":        "ups-priority",
		"reservationId":  body["reservationId"],
		"orderId":        body["orderId"],
	}
}

func (s *PartnerService) handleHoldPayout(body map[string]any) map[string]any {
	n := s.payoutHolds.Add(1)
	return map[string]any{
		"holdId":   fmt.Sprintf("hold_%06d", n),
		"sellerId": body["sellerId"],
		"orderId":  body["orderId"],
		"status":   "paused",
	}
}

func (s *PartnerService) handleFinanceAlert(body map[string]any) map[string]any {
	n := s.financeAlerts.Add(1)
	return map[string]any{
		"alertId": fmt.Sprintf("alrt_%06d", n),
		"holdId":  body["holdId"],
		"channel": "#risk-holds",
	}
}

func (s *PartnerService) handleStats(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]int64{
		"reservations":      s.reservations.Load(),
		"shipments":         s.shipments.Load(),
		"payoutHolds":       s.payoutHolds.Load(),
		"financeAlerts":     s.financeAlerts.Load(),
		"dedupHits":         s.dedupHits.Load(),
		"unauthorizedCalls": s.unauthorizedCalls.Load(),
	})
}

func main() {
	addr := os.Getenv("PARTNER_LISTEN_ADDR")
	if addr == "" {
		addr = "127.0.0.1:9090"
	}
	token := os.Getenv("PARTNER_API_TOKEN")
	if token == "" {
		token = "demo-secret-token"
	}
	svc := NewPartnerService(token)
	log.Printf("Partner service listening on http://%s", addr)
	log.Fatal(http.ListenAndServe(addr, svc.Handler()))
}
