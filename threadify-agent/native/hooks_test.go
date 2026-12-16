package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/golang-jwt/jwt/v5"
)

func TestJWKSVerification(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Error("caller credential leaked to JWKS")
		}
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{
			{Key: &key.PublicKey, KeyID: "signing", Algorithm: "ES256", Use: "sig"},
		}})
	}))
	defer server.Close()
	t.Setenv("THREADIFY_AUTH_MODE", "jwks")
	t.Setenv("THREADIFY_JWKS_URL", server.URL)
	t.Setenv("THREADIFY_JWKS_AUDIENCE", "authenticated")
	t.Setenv("THREADIFY_JWKS_ISSUER", "issuer")
	for _, name := range []string{"valid", "expired", "missing-exp", "wrong-issuer", "wrong-audience", "wrong-key", "future-iat", "no-subject", "bad-signature"} {
		t.Run(name, func(t *testing.T) {
			claims := jwt.MapClaims{"sub": "subject", "role": []string{" reviewer ", ""}, "exp": time.Now().Add(time.Hour).Unix(), "aud": "authenticated", "iss": "issuer", "metadata": object{"threadify_user_id": "user", "threadify_company_id": "tenant", "unrelated": "secret"}}
			id := "signing"
			switch name {
			case "expired":
				claims["exp"] = time.Now().Add(-time.Minute).Unix()
			case "missing-exp":
				delete(claims, "exp")
			case "wrong-issuer":
				claims["iss"] = "other"
			case "wrong-audience":
				claims["aud"] = "other"
			case "wrong-key":
				id = "invalid"
			case "future-iat":
				claims["iat"] = time.Now().Add(time.Hour).Unix()
			case "no-subject":
				delete(claims, "sub")
			}
			signed := jwt.NewWithClaims(jwt.SigningMethodES256, claims)
			signed.Header["kid"] = id
			signing := key
			if name == "bad-signature" {
				signing, _ = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			}
			raw, err := signed.SignedString(signing)
			if err != nil {
				t.Fatal(err)
			}
			result, err := authenticate("Bearer "+raw, "")
			if err != nil {
				t.Fatal(err)
			}
			if name == "valid" {
				expected := object{"user_id": "user", "claims": object{"auth_user_id": "subject", "threadify_user_id": "user", "company_id": "tenant", "roles": []string{"reviewer"}}}
				if encoded(result) != encoded(expected) {
					t.Fatal("unexpected public identity")
				}
			} else if result != nil {
				t.Fatal("invalid token accepted")
			}
		})
	}
}
func TestCredentialsStayOnEngineOrigin(t *testing.T) {
	for _, s := range []string{"https://a:b@engine", "https://engine/path", "http://engine#fragment", "http://engine?param=x", "https://engine:99999", "//engine"} {
		if _, err := engineOrigin(s); err == nil {
			t.Fatal(s)
		}
	}
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("followed redirect") }))
	defer other.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other.URL, 307) }))
	defer server.Close()
	t.Setenv("THREADIFY_AUTH_MODE", "engine")
	t.Setenv("THREADIFY_ENGINE_URL", server.URL)
	if got, err := authenticate("Bearer caller", ""); got != nil || err != nil {
		t.Fatal(got, err)
	}
}

func TestAPIKeyAuthenticationAndSurface(t *testing.T) {
	var seenAuth, seenKey string
	surfaceResp := ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		seenKey = r.Header.Get("X-API-Key")
		payload := object{"user_id": "u1", "company_id": "c1"}
		if surfaceResp != "" {
			payload["client_surface"] = surfaceResp
		}
		_ = json.NewEncoder(w).Encode(payload)
	}))
	defer server.Close()

	t.Setenv("THREADIFY_AUTH_MODE", "engine")
	t.Setenv("THREADIFY_ENGINE_URL", server.URL)

	// Valid API key sets X-API-Key only and sets client_surface=cli
	res, err := authenticate("", "th_live_abc123")
	if err != nil || res == nil {
		t.Fatalf("expected api key auth to succeed: res=%v err=%v", res, err)
	}
	if seenAuth != "" || seenKey != "th_live_abc123" {
		t.Fatalf("unexpected headers auth=%q key=%q", seenAuth, seenKey)
	}
	expected := object{"user_id": "c1:u1", "claims": object{"threadify_user_id": "u1", "company_id": "c1", "client_surface": "cli"}}
	if encoded(res) != encoded(expected) {
		t.Fatalf("unexpected api key identity: %s", encoded(res))
	}

	// Both Authorization and X-API-Key present -> rejected
	seenAuth, seenKey = "", ""
	if got, err := authenticate("Bearer tok", "th_live_abc123"); got != nil || err != nil {
		t.Fatalf("expected dual auth rejection: got=%v err=%v", got, err)
	}
	if seenAuth != "" || seenKey != "" {
		t.Fatal("dual auth should not contact engine")
	}

	// Invalid API keys (whitespace, control chars, oversize) -> rejected
	for _, bad := range []string{"bad key", "bad\tkey", "bad\nkey", "bad\x00key", "bad\x7fkey", strings.Repeat("a", 8193)} {
		if got, err := authenticate("", bad); got != nil || err != nil {
			t.Fatalf("expected bad key %q to fail: got=%v err=%v", bad, got, err)
		}
	}

	// Bearer with no client_surface keeps claims exact (no client_surface key)
	surfaceResp = ""
	res, err = authenticate("Bearer tok", "")
	if err != nil || res == nil {
		t.Fatalf("expected bearer auth to succeed: res=%v err=%v", res, err)
	}
	if seenAuth != "Bearer tok" || seenKey != "" {
		t.Fatalf("unexpected bearer headers auth=%q key=%q", seenAuth, seenKey)
	}
	expectedBearer := object{"user_id": "c1:u1", "claims": object{"threadify_user_id": "u1", "company_id": "c1"}}
	if encoded(res) != encoded(expectedBearer) {
		t.Fatalf("unexpected bearer identity: %s", encoded(res))
	}

	// Bearer with engine returning client_surface=cli sets client_surface=cli
	surfaceResp = "cli"
	res, err = authenticate("Bearer tok", "")
	if err != nil || res == nil || encoded(res) != encoded(expected) {
		t.Fatalf("expected bearer cli surface identity, got %v err=%v", res, err)
	}

	// API key MUST be rejected in jwks mode
	t.Setenv("THREADIFY_AUTH_MODE", "jwks")
	seenAuth, seenKey = "", ""
	if got, err := authenticate("", "th_live_abc123"); got != nil || err != nil {
		t.Fatalf("expected jwks api key rejection: got=%v err=%v", got, err)
	}
	if seenAuth != "" || seenKey != "" {
		t.Fatal("jwks mode should not contact engine for api key")
	}
}

func TestGatewayCLIModelAndAuth(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "engine.yaml")

	if err := os.WriteFile(path, []byte("ai:\n  gateway:\n    base_url: https://gw.example/v1\n    model: default-m\n    cli_model: cli-m\n"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := gateway(path)
	if err != nil {
		t.Fatal(err)
	}
	if got["cli_model"] != "cli-m" || got["auth"] != "custom" || got["model"] != "default-m" {
		t.Fatalf("unexpected gateway output: %v", got)
	}

	// Invalid cli_model with whitespace rejected
	if err := os.WriteFile(path, []byte("ai:\n  gateway:\n    base_url: https://gw.example/v1\n    model: default-m\n    cli_model: 'bad model'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := gateway(path); err == nil {
		t.Fatal("expected whitespace cli_model to fail")
	}

	// threadify_license reports auth=threadify_license
	t.Setenv("THREADIFY_LICENSE_KEY", "lic-1")
	if err := os.WriteFile(path, []byte("ai:\n  gateway:\n    base_url: https://gw.example/v1\n    model: default-m\n    auth: threadify_license\n"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err = gateway(path)
	if err != nil {
		t.Fatal(err)
	}
	if got["auth"] != "threadify_license" || got["cli_model"] != "" {
		t.Fatalf("unexpected hosted gateway output: %v", got)
	}
}
