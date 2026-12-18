package openapi_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/internal/openapi"
)

func TestOpenAPISpecUpToDate(t *testing.T) {
	wd, err := os.Getwd()
	require.NoError(t, err)
	engineRoot := filepath.Clean(filepath.Join(wd, "..", ".."))
	specPath := filepath.Clean(filepath.Join(engineRoot, "..", "openapi.yml"))

	generated, err := openapi.Generate(engineRoot)
	require.NoError(t, err)

	existing, err := os.ReadFile(specPath)
	require.NoError(t, err, "openapi.yml must exist; run `go generate ./internal/openapi` from threadify-go/")
	require.Equal(t, string(generated), string(existing), "openapi.yml is out of date; run `go generate ./internal/openapi` from threadify-go/")

	// Spot-check key current Engine endpoints are discovered.
	spec := string(generated)
	for _, want := range []string{
		"/v1/agent/attachments:",
		"/v1/profiles/sync:",
		"/v1/rulebooks/sync:",
		"/v1/jobs/sync:",
		"/v1/webhooks/sync:",
		"/v1/browser-tokens:",
		"/graphql:",
		"/mcp:",
		`"405":`,
		"/.well-known/threadify-keys.json:",
	} {
		require.Contains(t, spec, want)
	}
	require.NotContains(t, spec, "\n  /threads:")
}
