package handlers

import (
	"net/http"
	"threadify-go/shared/rbac"

	"github.com/gin-gonic/gin"
)

type RoleHandler struct {
	rbacLoader *rbac.Loader
}

func NewRoleHandler(rbacLoader *rbac.Loader) *RoleHandler {
	return &RoleHandler{
		rbacLoader: rbacLoader,
	}
}

// RolesByLevel is the roles GraphQL query, for app_level, api_level or runtime_level.
func (h *RoleHandler) RolesByLevel(level string) (gin.H, error) {
	if level != "app_level" && level != "api_level" && level != "runtime_level" {
		return nil, readError(http.StatusBadRequest, "Invalid level. Must be 'app_level', 'api_level', or 'runtime_level'")
	}
	return gin.H{"level": level, "roles": h.rbacLoader.GetRolesByLevel(level)}, nil
}
