package registry

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/google/uuid"
)

// ThreadifySoftwareState is Registry's account-scoped hosted software rollout state.
type ThreadifySoftwareState struct {
	Available          bool   `json:"available"`
	Hosted             bool   `json:"hosted"`
	CurrentImage       string `json:"current_image,omitempty"`
	DesiredImage       string `json:"desired_image,omitempty"`
	TargetImage        string `json:"target_image,omitempty"`
	DesiredGeneration  int64  `json:"desired_generation,omitempty"`
	ObservedGeneration int64  `json:"observed_generation,omitempty"`
	Status             string `json:"status,omitempty"`
	Message            string `json:"message,omitempty"`
	UpdateAvailable    bool   `json:"update_available"`
	Reason             string `json:"reason"`
}

// ThreadifySoftware reads the installed and operator-approved hosted release.
func (r *Runtime) ThreadifySoftware(ctx context.Context) (*ThreadifySoftwareState, error) {
	if r == nil || strings.TrimSpace(r.cfg.URL) == "" || strings.TrimSpace(r.cfg.LicenseKey) == "" {
		return nil, ErrUnverified
	}
	var out ThreadifySoftwareState
	if err := r.doAccountBillingRequest(ctx, http.MethodGet, "/account/threadify", nil, nil, &out); err != nil {
		// Self-hosted installations and older registries may have no rollout
		// resource. A missing resource alone doesn't establish hosting mode.
		var apiErr *RegistryAPIError
		if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
			return &ThreadifySoftwareState{Reason: "no_rollout"}, nil
		}
		return nil, err
	}
	return &out, nil
}

// UpgradeThreadifySoftware asks Registry to roll out the exact release and
// generation shown to the administrator. The key survives browser retries.
func (r *Runtime) UpgradeThreadifySoftware(ctx context.Context, expectedGeneration int64, targetImage, idempotencyKey string) (*ThreadifySoftwareState, error) {
	if r == nil || strings.TrimSpace(r.cfg.URL) == "" || strings.TrimSpace(r.cfg.LicenseKey) == "" {
		return nil, ErrUnverified
	}
	if expectedGeneration < 1 || strings.TrimSpace(targetImage) == "" {
		return nil, errors.New("expected generation and target image are required")
	}
	if err := uuid.Validate(idempotencyKey); err != nil {
		return nil, errors.New("valid UUID idempotency key required")
	}
	var out ThreadifySoftwareState
	body := map[string]any{"expected_generation": expectedGeneration, "target_image": targetImage}
	headers := map[string]string{"Idempotency-Key": idempotencyKey}
	if err := r.doAccountBillingRequest(ctx, http.MethodPost, "/account/threadify/upgrade", body, headers, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
