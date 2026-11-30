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

	// Viewer can use AI and read threads/contracts/profiles/members,
	// but has no settings, connectors, API keys, service accounts, or write permissions.
	assert.True(t, loader.HasPermission([]string{"viewer"}, "agent.use"))
	assert.True(t, loader.HasPermission([]string{"viewer"}, "contract.read.any-id"))
	assert.True(t, loader.HasPermission([]string{"viewer"}, "entity_profile_type.read"))
	assert.True(t, loader.HasPermission([]string{"viewer"}, "member.view"))
	assert.False(t, loader.HasPermission([]string{"viewer"}, "engine_settings.read"))
	assert.False(t, loader.HasPermission([]string{"viewer"}, "ai_settings.read"))
	assert.False(t, loader.HasPermission([]string{"viewer"}, "ingestion_rules.read"))
	assert.False(t, loader.HasPermission([]string{"viewer"}, "action_mappings.read"))
	assert.False(t, loader.HasPermission([]string{"viewer"}, "apikey.read"))
	assert.False(t, loader.HasPermission([]string{"viewer"}, "serviceaccount.read"))
	assert.False(t, loader.HasPermission([]string{"viewer"}, "thread.write"))

	// Member cannot delete contracts, edit company/admin settings, or read AI config.
	assert.True(t, loader.HasPermission([]string{"member"}, "contract.update.any-id"))
	assert.False(t, loader.HasPermission([]string{"member"}, "contract.delete.any-id"))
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
}
