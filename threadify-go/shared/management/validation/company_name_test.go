package validation

import (
	"strings"
	"testing"

	"threadify-go/shared/management/dto"
)

func TestCompanyNameIsOptionalTrimmedAndBounded(t *testing.T) {
	for _, name := range []string{"", "Acme", "  Acme Logistics Ltd.  ", "R&D (UK) - North/West"} {
		req := &dto.UpdateProfileRequest{FullName: "Test", JobRole: "Engineer", CompanyName: name}
		if err := ValidateUpdateProfileRequest(req); err != nil {
			t.Fatalf("expected %q to be accepted: %v", name, err)
		}
		if req.CompanyName != strings.TrimSpace(name) {
			t.Fatalf("expected %q to be trimmed, got %q", name, req.CompanyName)
		}
	}
	for _, name := range []string{strings.Repeat("a", 101), "<script>", "-Acme"} {
		req := &dto.UpdateProfileRequest{FullName: "Test", JobRole: "Engineer", CompanyName: name}
		if err := ValidateUpdateProfileRequest(req); err == nil {
			t.Fatalf("expected %q to be rejected", name)
		}
	}
}
