package registry

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestThreadifySoftwareUsesAccountLicenseAndRetainedUpgradeKey(t *testing.T) {
	const key = "a068fb21-ea7d-44c6-bc2d-062e43990d9d"
	const image = "registry.example/threadify@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	var reads, upgrades int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Key") != "fk_test_license" {
			t.Errorf("account license missing")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/account/threadify":
			reads++
			_ = json.NewEncoder(w).Encode(ThreadifySoftwareState{Available: true, Hosted: true, TargetImage: image, DesiredGeneration: 4, ObservedGeneration: 4, Status: "ready", UpdateAvailable: true})
		case r.Method == http.MethodPost && r.URL.Path == "/account/threadify/upgrade":
			var body struct {
				ExpectedGeneration int64  `json:"expected_generation"`
				TargetImage        string `json:"target_image"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.ExpectedGeneration != 4 || body.TargetImage != image || r.Header.Get("Idempotency-Key") != key {
				t.Errorf("unexpected upgrade body, header or error: %+v %v", body, err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			upgrades++
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(ThreadifySoftwareState{Available: true, Hosted: true, DesiredImage: image, TargetImage: image, DesiredGeneration: 5, ObservedGeneration: 4, Status: "upgrading", Reason: "update_in_progress"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	rt := &Runtime{cfg: Config{URL: srv.URL, LicenseKey: "fk_test_license"}, client: srv.Client()}
	state, err := rt.ThreadifySoftware(context.Background())
	if err != nil || state.TargetImage != image || reads != 1 {
		t.Fatalf("read state=%+v reads=%d err=%v", state, reads, err)
	}
	for i := 0; i < 2; i++ {
		state, err = rt.UpgradeThreadifySoftware(context.Background(), 4, image, key)
		if err != nil || state.Status != "upgrading" {
			t.Fatalf("upgrade state=%+v err=%v", state, err)
		}
	}
	if upgrades != 2 {
		t.Fatalf("expected both retry requests, got %d", upgrades)
	}
}

func TestThreadifySoftwareMissingRollout(t *testing.T) {
	for _, code := range []int{404, 403, 503} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(code)
		}))
		rt := &Runtime{cfg: Config{URL: srv.URL, LicenseKey: "test"}, client: srv.Client()}
		state, err := rt.ThreadifySoftware(context.Background())
		srv.Close()
		var apiErr *RegistryAPIError
		if code == 404 {
			if err != nil || state == nil || state.Hosted || state.UpdateAvailable || state.Reason != "no_rollout" {
				t.Fatalf("unexpected missing rollout: %+v, %v", state, err)
			}
		} else if !errors.As(err, &apiErr) || apiErr.Status != code {
			t.Fatalf("expected status %d, got %v", code, err)
		}
	}
}

func TestThreadifySoftwareRejectsInvalidUpgradeIdentity(t *testing.T) {
	rt := &Runtime{cfg: Config{URL: "https://registry.example", LicenseKey: "fk_test_license"}}
	for _, input := range []struct {
		generation int64
		image, key string
	}{
		{0, "image", "a068fb21-ea7d-44c6-bc2d-062e43990d9d"},
		{1, "", "a068fb21-ea7d-44c6-bc2d-062e43990d9d"},
		{1, "image", "bad-key"},
	} {
		if _, err := rt.UpgradeThreadifySoftware(context.Background(), input.generation, input.image, input.key); err == nil {
			t.Errorf("accepted invalid input: %+v", input)
		}
	}
}
