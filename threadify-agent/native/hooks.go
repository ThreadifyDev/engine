package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/golang-jwt/jwt/v5"
)

// Harnest invokes these lifecycle callbacks over private stdin/stdout. They are
// deliberately separate from the model-visible tool registry.
var scopes = map[string]string{
	"threadify-graphql":    "graphql:query",
	"threadify-process":    "process:design",
	"threadify-management": "rulebooks:read",
}

func runHook() {
	var in object
	if json.NewDecoder(io.LimitReader(os.Stdin, 1<<20)).Decode(&in) != nil {
		return
	}
	result, err := hook(in)
	if err != nil {
		result = object{"error": err.Error()}
	}
	_ = json.NewEncoder(os.Stdout).Encode(result)
}

func hook(in object) (any, error) {
	switch in["op"] {
	case "instructions", "skill_catalog", "skill_document", "skill_resource":
		return readGuidance(in)
	case "authenticate":
		return authenticate(str(in["authorization"]))
	case "gateway":
		return gateway(str(in["path"]))
	case "scopes":
		return scopes, nil
	case "integrations":
		origin, err := engineOrigin(env("THREADIFY_ENGINE_URL", defaultEngine))
		if err != nil {
			return nil, err
		}
		e := &engine{
			ctx:      context.Background(),
			settings: connection{Authorization: str(in["authorization"]), Engine: origin},
		}
		result, err := e.get("/v1/connectors/fused/openapi")
		if err != nil {
			return object{"available": false, "reason": err.Error()}, nil
		}
		if size(encoded(result)) > 60000 {
			return object{
				"available": false,
				"reason":    "Connected operation schema is too large for this task. Ask the user to identify the required operation and provide its schema.",
			}, nil
		}
		return object{"available": true, "reference": result}, nil
	}
	return nil, errors.New("Unknown lifecycle operation")
}

const defaultEngine = "http://127.0.0.1:8081"

func env(k, def string) string {
	if v, ok := os.LookupEnv(k); ok {
		return strings.TrimSpace(v)
	}
	return def
}

func authenticate(header string) (object, error) {
	parts := strings.Fields(header)
	if len(header) > 8192 || len(parts) != 2 || !strings.EqualFold(parts[0], "bearer") || strings.IndexFunc(header, func(r rune) bool { return r < 32 || r == 127 }) >= 0 {
		return nil, nil
	}
	switch env("THREADIFY_AUTH_MODE", "engine") {
	case "jwks":
		return authenticateJWT(parts[1])
	case "engine":
		return engineIdentity(header)

	default:
		return nil, errors.New("THREADIFY_AUTH_MODE must be engine or jwks")
	}
}

func authenticateJWT(raw string) (object, error) {
	endpoint := env("THREADIFY_JWKS_URL", "")
	if endpoint == "" {
		endpoint = env("JWKS_URL", "")
	}
	if _, ok := parseURL(endpoint); !ok {
		return nil, errors.New("THREADIFY_JWKS_URL or JWKS_URL must be configured")
	}
	options := []jwt.ParserOption{jwt.WithValidMethods([]string{"RS256", "ES256"}), jwt.WithExpirationRequired(), jwt.WithIssuedAt()}
	if audience := env("THREADIFY_JWKS_AUDIENCE", "authenticated"); audience != "" {
		options = append(options, jwt.WithAudience(audience))
	}
	issuer := env("THREADIFY_JWKS_ISSUER", "")
	if issuer == "" {
		issuer = env("JWKS_ISSUER", "")
	}
	if issuer != "" {
		options = append(options, jwt.WithIssuer(issuer))
	}
	token, err := jwt.Parse(raw, signingKey(endpoint), options...)
	if err != nil || !token.Valid {
		return nil, nil
	}
	return publicIdentity(token.Claims.(jwt.MapClaims))
}

func publicIdentity(c jwt.MapClaims) (object, error) {
	subject := trim(c["sub"])
	if subject == "" {
		return nil, nil
	}
	claims := object{"auth_user_id": subject}
	user := subject
	for _, name := range []string{"user_metadata", "app_metadata", "metadata"} {
		if m := obj(c[name]); m != nil {
			if id := trim(m["threadify_user_id"]); id != "" {
				user = id
				claims["threadify_user_id"] = id
			}
			if company := trim(m["threadify_company_id"]); company != "" {
				claims["company_id"] = company
			}
			break
		}
	}
	values := list(c["role"])
	if values == nil {
		values = []any{c["role"]}
	}
	var roles []string
	for _, v := range values {
		if role := trim(v); role != "" {
			roles = append(roles, role)
		}
	}
	if len(roles) > 0 {
		claims["roles"] = roles
	}
	return object{"user_id": user, "claims": claims}, nil
}

func engineIdentity(header string) (object, error) {
	origin, err := engineOrigin(env("THREADIFY_ENGINE_URL", defaultEngine))
	if err != nil {
		return nil, nil
	}
	status, body, err := request(context.Background(), "GET", origin+"/v1/agent/identity", header, nil, 10*time.Second, 16384)
	var data object
	if err != nil || status != 200 || decode(body, &data) != nil {
		return nil, nil
	}
	user, company := trim(data["user_id"]), trim(data["company_id"])
	if user == "" || company == "" {
		return nil, nil
	}
	return object{"user_id": company + ":" + user, "claims": object{"threadify_user_id": user, "company_id": company}}, nil
}

func signingKey(endpoint string) jwt.Keyfunc {
	return func(t *jwt.Token) (any, error) {
		kid := str(t.Header["kid"])
		if kid == "" {
			return nil, errors.New("missing key ID")
		}
		status, body, err := request(context.Background(), "GET", endpoint, "", nil, 10*time.Second, 1<<20)
		var keys jose.JSONWebKeySet
		if err == nil && status == 200 && json.Unmarshal(body, &keys) == nil {
			for _, key := range keys.Key(kid) {
				if signingKeyMatches(key, t.Method.Alg()) {
					return key.Key, nil
				}
			}
		}
		return nil, errors.New("unknown signing key")
	}
}

func signingKeyMatches(key jose.JSONWebKey, algorithm string) bool {
	return key.IsPublic() && (key.Use == "" || key.Use == "sig") && (key.Algorithm == "" || key.Algorithm == algorithm)
}
