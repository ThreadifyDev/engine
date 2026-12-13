package middleware

import (
	"fmt"
	"net/http"
	"strings"
	sharedauth "threadify-go/shared/auth"

	"github.com/gin-gonic/gin"
	"github.com/threadify/engine/internal/domain"
)

func RulebookRBACMiddleware(rbacLoader domain.RBACLoader, permission string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if _, exists := c.Get(sharedauth.CtxUserID); !exists {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "User not authenticated"})
			c.Abort()
			return
		}

		rolesRaw, exists := c.Get(sharedauth.CtxRoles)
		if !exists {
			c.JSON(http.StatusForbidden, gin.H{"error": "No roles assigned"})
			c.Abort()
			return
		}

		roleList, ok := rolesRaw.([]string)
		if !ok {
			c.JSON(http.StatusForbidden, gin.H{"error": "Invalid roles format"})
			c.Abort()
			return
		}

		actualPermission := resolveRulebookPermission(c, permission)
		if !rolesHavePermission(rbacLoader, roleList, actualPermission) {
			c.JSON(http.StatusForbidden, gin.H{
				"error":    "Insufficient permissions",
				"required": permission,
			})
			c.Abort()
			return
		}

		c.Next()
	}
}

func resolveRulebookPermission(c *gin.Context, permission string) string {
	if !strings.HasPrefix(permission, "rulebook.") {
		return permission
	}
	rulebookID := c.Param("id")
	if rulebookID == "" {
		return permission
	}
	return fmt.Sprintf("rulebook.%s.%s", getOperationFromPath(c.Request.Method), rulebookID)
}

func rolesHavePermission(rbacLoader domain.RBACLoader, roleList []string, permission string) bool {
	for _, level := range []string{"app_level", "api_level"} {
		levelRoles := rbacLoader.GetRolesByLevel(level)
		for _, roleName := range roleList {
			role, exists := levelRoles[roleName]
			if exists && rbacLoader.CheckPermission(role.Permissions, permission) {
				return true
			}
		}
	}
	return false
}

func getOperationFromPath(method string) string {
	switch method {
	case "GET":
		return "read"
	case "POST":
		return "create"
	case "PUT", "PATCH":
		return "update"
	case "DELETE":
		return "delete"
	default:
		return "read"
	}
}
