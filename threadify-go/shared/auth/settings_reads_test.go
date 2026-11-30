package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

// readAs runs a settings read the way the GraphQL resolvers do: the caller's
// claims are authenticated first and passed into the read helper.
func readAs(t *testing.T, s *BrowserService, token, key string, read func(*TokenClaims) (any, error)) (int, []byte) {
	t.Helper()
	ctx := context.Background()
	var (
		actor *TokenClaims
		err   error
	)
	switch {
	case key != "":
		actor, err = s.AuthenticateAPIKey(ctx, key)
	case token != "":
		actor, err = s.Authenticate(ctx, token)
	default:
		err = authenticationRequired()
	}
	if err != nil && !errors.As(err, new(*ReadError)) {
		err = authenticationRequired()
	}
	var value any
	if err == nil {
		value, err = read(actor)
	}
	var refused *ReadError
	if errors.As(err, &refused) {
		body, _ := json.Marshal(refused.Fields)
		return refused.Status, body
	}
	require.NoError(t, err)
	body, err := json.Marshal(value)
	require.NoError(t, err)
	return http.StatusOK, body
}

func TestSettingsWriteHandlersPassThroughReadsAs404(t *testing.T) {
	s := &BrowserService{}
	h := s.ActionMappingsHandler(nil, nil,
		s.IngestionRulesHandler(nil,
			s.AISettingsHandler(AIGatewayDefaults{}, nil,
				s.EngineSettingsHandler("",
					s.UserManagement(http.NotFoundHandler())))))

	paths := []string{
		"/v1/engine/settings",
		"/v1/engine/settings/retention",
		"/v1/engine/settings/ai",
		"/v1/engine/settings/ai/test",
		"/v1/engine/ingestion-rules",
		"/v1/engine/ingestion-rules/preview",
		"/v1/engine/browser-action-mappings",
		"/v1/engine/browser-action-mappings/observed",
		"/v1/users",
		"/v1/users/user-123",
	}
	for _, path := range paths {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(method, path, nil)
			h.ServeHTTP(rec, req)
			require.Equal(t, http.StatusNotFound, rec.Code, "%s %s", method, path)
		}
	}
}
