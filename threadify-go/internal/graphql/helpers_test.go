package graphql

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGeneratedResolversAvoidNilScalarJSONAssertions(t *testing.T) {
	raw, err := os.ReadFile("generated/generated.go")
	require.NoError(t, err)
	assert.False(t, strings.Contains(string(raw), ".(scalars.JSON)"),
		"generated/generated.go contains .(scalars.JSON) which panics when optional JSON arguments are omitted (nil)")
}
