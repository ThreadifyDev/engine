package graphql

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/vektah/gqlparser/v2/gqlerror"
)

type stubReadError struct {
	status int
	fields map[string]any
}

func (e *stubReadError) Error() string              { return "stub read error" }
func (e *stubReadError) ReadStatus() int            { return e.status }
func (e *stubReadError) ReadFields() map[string]any { return e.fields }

type stubSettingsReads struct {
	SettingsReads
	result         any
	err            error
	gotNangoTeam   string
	gotMinimal     bool
	gotLevel       string
	gotCodeType    string
	gotProfileType string
}

func (s *stubSettingsReads) NangoConnector(_ context.Context, team string) (any, error) {
	s.gotNangoTeam = team
	return s.result, s.err
}

func (s *stubSettingsReads) EngineSettings(context.Context) (any, error) { return s.result, s.err }
func (s *stubSettingsReads) UserProfile(_ context.Context, minimal bool) (any, error) {
	s.gotMinimal = minimal
	return s.result, s.err
}
func (s *stubSettingsReads) Roles(_ context.Context, level string) (any, error) {
	s.gotLevel = level
	return s.result, s.err
}
func (s *stubSettingsReads) CodeSamples(_ context.Context, codeType string) (any, error) {
	s.gotCodeType = codeType
	return s.result, s.err
}
func (s *stubSettingsReads) EntityProfileView(_ context.Context, typeID string) (any, error) {
	s.gotProfileType = typeID
	return s.result, s.err
}

func TestSettingsReadErrorMappingAndUnavailability(t *testing.T) {
	ctx := context.Background()

	t.Run("unconfigured settings returns unavailable", func(t *testing.T) {
		q := &queryResolver{&Resolver{}}
		_, err := q.EngineSettings(ctx)
		require.Error(t, err)
		require.Contains(t, err.Error(), "isn't available")
	})

	t.Run("success returns document unchanged", func(t *testing.T) {
		r := &Resolver{}
		r.SetSettings(&stubSettingsReads{result: map[string]any{"public_url": "https://engine.test"}})
		q := &queryResolver{r}
		got, err := q.EngineSettings(ctx)
		require.NoError(t, err)
		require.Equal(t, map[string]any{"public_url": "https://engine.test"}, got)
	})

	t.Run("direct readFailure maps status, code, message, and extra fields", func(t *testing.T) {
		r := &Resolver{}
		r.SetSettings(&stubSettingsReads{err: &stubReadError{
			status: http.StatusForbidden,
			fields: map[string]any{
				"error":    "Insufficient permissions",
				"message":  "Role lacks access",
				"required": "apikey.read",
			},
		}})
		q := &queryResolver{r}
		_, err := q.EngineSettings(ctx)
		var gqlErr *gqlerror.Error
		require.ErrorAs(t, err, &gqlErr)
		require.Equal(t, "Role lacks access", gqlErr.Message)
		require.Equal(t, http.StatusForbidden, gqlErr.Extensions["status"])
		require.Equal(t, "Insufficient permissions", gqlErr.Extensions["code"])
		require.Equal(t, "apikey.read", gqlErr.Extensions["required"])
	})

	t.Run("wrapped readFailure is matched via errors.As", func(t *testing.T) {
		r := &Resolver{}
		r.SetSettings(&stubSettingsReads{err: fmt.Errorf("read failed: %w", &stubReadError{
			status: http.StatusUnauthorized,
			fields: map[string]any{"error": "authentication_required"},
		})})
		q := &queryResolver{r}
		_, err := q.EngineSettings(ctx)
		var gqlErr *gqlerror.Error
		require.ErrorAs(t, err, &gqlErr)
		require.Equal(t, "authentication_required", gqlErr.Message)
		require.Equal(t, http.StatusUnauthorized, gqlErr.Extensions["status"])
		require.Equal(t, "authentication_required", gqlErr.Extensions["code"])
	})

	t.Run("empty fields fall back to HTTP status text", func(t *testing.T) {
		r := &Resolver{}
		r.SetSettings(&stubSettingsReads{err: &stubReadError{
			status: http.StatusServiceUnavailable,
			fields: map[string]any{},
		}})
		q := &queryResolver{r}
		_, err := q.EngineSettings(ctx)
		var gqlErr *gqlerror.Error
		require.ErrorAs(t, err, &gqlErr)
		require.Equal(t, http.StatusText(http.StatusServiceUnavailable), gqlErr.Message)
		require.Equal(t, http.StatusServiceUnavailable, gqlErr.Extensions["status"])
		_, hasCode := gqlErr.Extensions["code"]
		require.False(t, hasCode)
	})

	t.Run("unexpected error does not leak internal details", func(t *testing.T) {
		r := &Resolver{}
		r.SetSettings(&stubSettingsReads{err: errors.New("pq: secret connection string")})
		q := &queryResolver{r}
		_, err := q.EngineSettings(ctx)
		var gqlErr *gqlerror.Error
		require.ErrorAs(t, err, &gqlErr)
		require.Equal(t, "An internal error occurred.", gqlErr.Message)
		require.Equal(t, http.StatusInternalServerError, gqlErr.Extensions["status"])
		require.NotContains(t, gqlErr.Message, "secret")
	})
}

func TestSettingsReadResolverArgumentsAndOriginContext(t *testing.T) {
	stub := &stubSettingsReads{result: map[string]any{"ok": true}}
	r := &Resolver{}
	r.SetSettings(stub)
	q := &queryResolver{r}

	ctx := WithRequestOrigin(context.Background(), "https://engine.example.test")
	require.Equal(t, "https://engine.example.test", RequestOriginFrom(ctx))
	require.Equal(t, "", RequestOriginFrom(context.Background()))

	team := "payments"
	_, err := q.NangoConnector(ctx, &team)
	require.NoError(t, err)
	require.Equal(t, team, stub.gotNangoTeam)
	_, err = q.UserProfile(ctx, nil)
	require.NoError(t, err)
	require.False(t, stub.gotMinimal)

	truth := true
	_, err = q.UserProfile(ctx, &truth)
	require.NoError(t, err)
	require.True(t, stub.gotMinimal)

	_, err = q.Roles(ctx, "  app_level  ")
	require.NoError(t, err)
	require.Equal(t, "app_level", stub.gotLevel)

	_, err = q.CodeSamples(ctx, nil)
	require.NoError(t, err)
	require.Equal(t, "", stub.gotCodeType)

	codeType := "  custom_type  "
	_, err = q.CodeSamples(ctx, &codeType)
	require.NoError(t, err)
	require.Equal(t, "custom_type", stub.gotCodeType)

	_, err = q.EntityProfileView(ctx, "  type-123  ")
	require.NoError(t, err)
	require.Equal(t, "type-123", stub.gotProfileType)
}
