package auth

import (
	"context"
	"testing"
)

func TestProcessApprovalRequiresVerifiedHumanBrowserContext(t *testing.T) {
	if IsVerifiedBrowserUser(context.Background()) {
		t.Fatal("ordinary API context cannot approve")
	}
	if IsVerifiedBrowserUser(withVerifiedBrowserSession(context.Background(), "test-token", &TokenClaims{PrincipalType: "service_account"})) {
		t.Fatal("service principal cannot approve")
	}
	if !IsVerifiedBrowserUser(withVerifiedBrowserSession(context.Background(), "test-token", &TokenClaims{PrincipalType: "user"})) {
		t.Fatal("verified browser user can approve")
	}
}
