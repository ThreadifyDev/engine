package rbac

import (
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoaderResolvesAPILevelServiceAccountRoles(t *testing.T) {
	config := fstest.MapFS{
		"permissions.json": {Data: []byte(`{"app_level":[],"runtime_level":[]}`)},
		"roles.json": {Data: []byte(`{
			"app_level": {"member": {"permissions":["entity_profile_type.read"]}},
			"api_level": {"standard_service": {"permissions":["entity_profile_type.update"]}},
			"runtime_level": {"owner": {"permissions":["thread.write.*"]}}
		}`)},
	}
	loader, err := NewLoaderFromFS(config, "permissions.json", "roles.json")
	require.NoError(t, err)

	assert.Equal(t, []string{"entity_profile_type.update"}, loader.GetPermissionsForRoles([]string{"standard_service"}, "api_level"))
	assert.Empty(t, loader.GetPermissionsForRoles([]string{"standard_service"}, "app_level"))
}

func TestEmbeddedObserverIsReadOnly(t *testing.T) {
	loader, err := NewEmbeddedLoader()
	require.NoError(t, err)

	observer := loader.GetPermissionsForRoles([]string{"observer"}, "runtime_level")
	assert.True(t, loader.CheckPermission(observer, "thread.read.*"))
	assert.False(t, loader.CheckPermission(observer, "thread.write.*"), "observers must not report steps")
	assert.False(t, loader.CheckPermission(observer, "thread.end"))

	participant := loader.GetPermissionsForRoles([]string{"participant"}, "runtime_level")
	assert.True(t, loader.CheckPermission(participant, "thread.write.*"))
}

func TestEmbeddedEffectivePermissionsAndRoleSeparation(t *testing.T) {
	loader, err := NewEmbeddedLoader()
	require.NoError(t, err)

	// Viewer can use AI and read threads/rulebooks/profiles/members,
	// but has no settings, connectors, API keys, service accounts, or write permissions.
	assert.True(t, loader.HasPermission([]string{"viewer"}, "agent.use"))
	assert.True(t, loader.HasPermission([]string{"viewer"}, "rulebook.read.any-id"))
	assert.True(t, loader.HasPermission([]string{"viewer"}, "entity_profile_type.read"))
	assert.True(t, loader.HasPermission([]string{"viewer"}, "member.view"))
	assert.False(t, loader.HasPermission([]string{"viewer"}, "engine_settings.read"))
	assert.False(t, loader.HasPermission([]string{"viewer"}, "ai_settings.read"))
	assert.False(t, loader.HasPermission([]string{"viewer"}, "fused_connector.read"))
	assert.True(t, loader.HasPermission([]string{"member"}, "fused_connector.read"))
	assert.False(t, loader.HasPermission([]string{"member"}, "fused_connector.update"))
	assert.True(t, loader.HasPermission([]string{"admin"}, "fused_connector.update"))
	assert.False(t, loader.HasPermission([]string{"viewer"}, "nango_connector.read"))
	assert.True(t, loader.HasPermission([]string{"member"}, "nango_connector.read"))
	assert.False(t, loader.HasPermission([]string{"member"}, "nango_connector.update"))
	assert.True(t, loader.HasPermission([]string{"admin"}, "nango_connector.update"))
	assert.False(t, loader.HasPermission([]string{"viewer"}, "apikey.read"))
	assert.False(t, loader.HasPermission([]string{"viewer"}, "serviceaccount.read"))
	assert.False(t, loader.HasPermission([]string{"viewer"}, "thread.write"))

	// Member cannot delete rulebooks, edit company/admin settings, or read AI config.
	assert.True(t, loader.HasPermission([]string{"member"}, "rulebook.update.any-id"))
	assert.False(t, loader.HasPermission([]string{"member"}, "rulebook.delete.any-id"))
	assert.True(t, loader.HasPermission([]string{"member"}, "engine_settings.read"))
	assert.False(t, loader.HasPermission([]string{"member"}, "engine_settings.update"))
	assert.False(t, loader.HasPermission([]string{"member"}, "ai_settings.read"))
	assert.False(t, loader.HasPermission([]string{"member"}, "company.update"))

	// Reader service account is strictly read-only.
	assert.True(t, loader.HasPermission([]string{"reader"}, "thread.read"))
	assert.False(t, loader.HasPermission([]string{"reader"}, "thread.write"))
	assert.True(t, loader.HasPermission([]string{"standard_service"}, "thread.write"))
	assert.True(t, loader.HasPermission([]string{"standard_service"}, "entity_profile_type.create"))

	assert.Equal(t, []string{"admin"}, loader.RolesWithPermission("ai_settings.update"))
	assert.Equal(t, []string{"admin"}, loader.RolesWithPermission("company.update"))
	assert.Contains(t, loader.EffectivePermissions([]string{"viewer"}), "agent.use")

	// Thread delete/end permissions are opt-in and independent.
	assert.False(t, loader.HasPermission([]string{"member"}, "thread.delete"))
	assert.False(t, loader.HasPermission([]string{"member"}, "thread.delete.running"))
	assert.False(t, loader.HasPermission([]string{"member"}, "thread.end"))

	// thread.delete does NOT imply thread.delete.running.
	assert.True(t, loader.HasPermission([]string{"thread_cleaner"}, "thread.delete"))
	assert.False(t, loader.HasPermission([]string{"thread_cleaner"}, "thread.delete.running"))
	assert.False(t, loader.HasPermission([]string{"thread_cleaner"}, "thread.end"))

	assert.True(t, loader.HasPermission([]string{"thread_operator"}, "thread.end"))
	assert.False(t, loader.HasPermission([]string{"thread_operator"}, "thread.delete"))

	// Multi-role union grants combined capabilities without widening to admin.
	combo := []string{"member", "thread_cleaner"}
	assert.True(t, loader.HasPermission(combo, "rulebook.update.any-id"))
	assert.True(t, loader.HasPermission(combo, "thread.delete"))
	assert.False(t, loader.HasPermission(combo, "thread.delete.running"))
	assert.False(t, loader.HasPermission(combo, "thread.end"))

	assert.True(t, loader.HasPermission([]string{"thread_manager"}, "thread.delete"))
	assert.True(t, loader.HasPermission([]string{"thread_manager"}, "thread.delete.running"))
	assert.True(t, loader.HasPermission([]string{"thread_manager"}, "thread.end"))
	assert.True(t, loader.HasPermission([]string{"admin"}, "thread.delete"))
	assert.True(t, loader.HasPermission([]string{"admin"}, "thread.delete.running"))
	assert.True(t, loader.HasPermission([]string{"admin"}, "thread.end"))

	// Default service account stays restricted; opt-in api_level roles exist.
	assert.False(t, loader.HasPermission([]string{"standard_service"}, "thread.delete"))
	assert.False(t, loader.HasPermission([]string{"standard_service"}, "thread.delete.running"))
	assert.False(t, loader.HasPermission([]string{"standard_service"}, "thread.end"))
	assert.NotEmpty(t, loader.GetPermissionsForRoles([]string{"thread_manager"}, "api_level"))

	assert.True(t, loader.HasPermission([]string{"ci_deployer"}, "rulebook.read.*"))
	assert.True(t, loader.HasPermission([]string{"ci_deployer"}, "rulebook.update.*"))
	assert.True(t, loader.HasPermission([]string{"ci_deployer"}, "entity_profile_type.read"))
	assert.True(t, loader.HasPermission([]string{"ci_deployer"}, "entity_profile_type.update"))
	assert.True(t, loader.HasPermission([]string{"ci_deployer"}, "thread.read"))
	assert.False(t, loader.HasPermission([]string{"ci_deployer"}, "thread.delete"))
	assert.False(t, loader.HasPermission([]string{"ci_deployer"}, "company.update"))
	assert.NotEmpty(t, loader.GetPermissionsForRoles([]string{"ci_deployer"}, "api_level"))

	// Team permissions: team.read for standard app/api roles; management/assignment for admin only.
	for _, role := range []string{"admin", "member", "viewer", "standard_service", "reader"} {
		assert.True(t, loader.HasPermission([]string{role}, "team.read"), "role %s should have team.read", role)
	}
	for _, perm := range []string{"team.create", "team.update", "team.delete", "team.assign"} {
		assert.Equal(t, []string{"admin"}, loader.RolesWithPermission(perm), "only admin should have %s", perm)
		for _, role := range []string{"member", "viewer", "standard_service", "reader"} {
			assert.False(t, loader.HasPermission([]string{role}, perm), "role %s must not have %s", role, perm)
		}
	}
}
