package postgres

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestExpandPermissionWildcards(t *testing.T) {
	require.Empty(t, expandPermissionWildcards(nil))
	require.Empty(t, expandPermissionWildcards([]string{"", "   "}))

	got := expandPermissionWildcards([]string{
		"notification.step.success.*",
		"notification.step.success.own",
	})
	require.Equal(t, []string{
		"notification.step.success.*",
		"notification.step.*",
		"notification.*",
		".*",
		"notification.step.success.own",
	}, got)

	single := expandPermissionWildcards([]string{"thread.read.own"})
	require.Equal(t, []string{
		"thread.read.own",
		"thread.read.*",
		"thread.*",
		".*",
	}, single)
}
