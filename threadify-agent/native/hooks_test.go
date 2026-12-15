package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
			result, err := authenticate("Bearer " + raw)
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
	if got, err := authenticate("Bearer caller"); got != nil || err != nil {
		t.Fatal(got, err)
	}
}
