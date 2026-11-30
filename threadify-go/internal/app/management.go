package app

import (
	"context"
	_ "embed"
	"net/http"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	sharedauth "threadify-go/shared/auth"
	mh "threadify-go/shared/management/handlers"
	mr "threadify-go/shared/management/repository"
	ms "threadify-go/shared/management/service"
	"threadify-go/shared/rbac"
	sharedrepo "threadify-go/shared/repository"
)

//go:embed code_samples.json
var managementCodeSamples []byte

// managementHandlers are the management services, on the Engine's PostgreSQL
// pool. Their writes are REST routes; their reads are GraphQL queries.
type managementHandlers struct {
	profileView *mh.ProfileViewHandler
	profile     *mh.EntityProfileTypeHandler
	user        *mh.UserHandler
	account     *mh.ServiceAccountHandler
	key         *mh.APIKeyHandler
	role        *mh.RoleHandler
}

func newManagementHandlers(inf *infra, repos *repositories, roles *rbac.Loader, logger *zap.Logger) *managementHandlers {
	users := mr.NewUserRepository(inf.db.Pool)
	companies := mr.NewCompanyRepository(inf.db.Pool)
	userRoles := mr.NewUserRoleRepository(inf.db.Pool)
	accounts := mr.NewServiceAccountRepository(inf.db.Pool)
	keys := mr.NewAPIKeyRepository(inf.db.Pool)
	return &managementHandlers{
		profileView: mh.NewProfileViewHandler(sharedrepo.NewProfileViewRepository(inf.db.Pool), roles),
		profile:     mh.NewEntityProfileTypeHandler(ms.NewEntityProfileTypeService(repos.entityProfileType, logger)),
		user:        mh.NewUserHandler(ms.NewUserService(users, companies, userRoles, nil, nil, nil, logger)),
		account:     mh.NewServiceAccountHandler(ms.NewServiceAccountService(logger, accounts, userRoles), roles),
		key:         mh.NewAPIKeyHandler(ms.NewAPIKeyService(keys, accounts, userRoles, managementRoleNames{roles}, logger)),
		role:        mh.NewRoleHandler(roles),
	}
}

// Mount the management writes. Authentication, license binding, CSRF and
// egress are supplied by the parent router.
func mountManagementRoutes(v1 *gin.RouterGroup, mgmt *managementHandlers, inf *infra, roles *rbac.Loader) {
	guard := func(permission string) gin.HandlerFunc { return managementPermission(roles, permission) }
	v1.PUT("/entity-profile-views/:id", mgmt.profileView.Save)
	v1.PUT("/entity-profile-types/:slug", guard("entity_profile_type.update"), mgmt.profile.ApplyEntityProfileType)
	v1.POST("/entity-profile-types/:slug/rename", guard("entity_profile_type.update"), mgmt.profile.RenameEntityProfileType)
	v1.DELETE("/entity-profile-types/:slug", guard("entity_profile_type.delete"), mgmt.profile.ArchiveEntityProfileType)
	v1.POST("/api-keys", guard("apikey.create"), mgmt.key.CreateAPIKey)
	v1.DELETE("/api-keys/:id", guard("apikey.delete"), mgmt.key.RevokeAPIKey)
	v1.POST("/service-accounts", guard("serviceaccount.create"), mgmt.account.CreateServiceAccount)
	v1.PUT("/service-accounts/:id", guard("serviceaccount.update"), mgmt.account.UpdateServiceAccount)
	v1.DELETE("/service-accounts/:id", guard("serviceaccount.delete"), mgmt.account.DeleteServiceAccount)
	// Only a human principal can edit a personal/company profile.
	human := func(c *gin.Context) {
		if err := humanPrincipal(c.Request.Context(), inf, c.GetString(sharedauth.CtxUserID), c.GetString(sharedauth.CtxCompanyID)); err != nil {
			c.AbortWithStatusJSON(err.Status, err.Fields)
			return
		}
		c.Next()
	}
	v1.POST("/user/profile", human, mgmt.user.UpdateProfile)
	v1.POST("/user/mark-instrumentation-done", human, mgmt.user.MarkInstrumentationDone)
}

// humanPrincipal checks the caller is a person, who has a profile to read or edit.
func humanPrincipal(ctx context.Context, inf *infra, userID, companyID string) *sharedauth.ReadError {
	var exists bool
	err := inf.db.Pool.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM users WHERE id=$1 AND company_id=$2)", userID, companyID).Scan(&exists)
	if err != nil {
		return sharedauth.NewReadError(500, "profile_unavailable")
	}
	if !exists {
		return sharedauth.NewReadError(403, "human_profile_required")
	}
	return nil
}

func managementPermission(loader *rbac.Loader, permission string) gin.HandlerFunc {
	return func(c *gin.Context) {
		names, _ := c.Get(sharedauth.CtxRoles)
		assigned, _ := names.([]string)
		if err := requirePermission(loader, assigned, permission); err != nil {
			c.AbortWithStatusJSON(err.Status, err.Fields)
			return
		}
		c.Next()
	}
}

// requirePermission checks one of the caller's app_level or api_level roles grants permission.
func requirePermission(loader *rbac.Loader, assigned []string, permission string) *sharedauth.ReadError {
	for _, level := range []string{"app_level", "api_level"} {
		roles := loader.GetRolesByLevel(level)
		for _, name := range assigned {
			if role, ok := roles[name]; ok && loader.CheckPermission(role.Permissions, permission) {
				return nil
			}
		}
	}
	return &sharedauth.ReadError{Status: http.StatusForbidden, Fields: map[string]any{"error": "Insufficient permissions", "required": permission}}
}

// Key creation accepts role names only; permission checks retain full definitions.
type managementRoleNames struct{ loader *rbac.Loader }

func (r managementRoleNames) GetRolesByLevel(level string) map[string]struct{} {
	names := make(map[string]struct{})
	for name := range r.loader.GetRolesByLevel(level) {
		names[name] = struct{}{}
	}
	return names
}
