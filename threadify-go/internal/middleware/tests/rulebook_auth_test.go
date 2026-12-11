package middleware_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/threadify/engine/internal/middleware"
	enginemocks "github.com/threadify/engine/internal/service/mocks/engine"

	sharedauth "threadify-go/shared/auth"
	"threadify-go/shared/rbac"
)

func TestRulebookRBACMiddleware(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("PermissionAllowed", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()
		mockRBAC := enginemocks.NewMockRBACLoader(ctrl)

		roles := []string{"admin"}
		permission := "rulebook.read"

		mockRBAC.EXPECT().
			GetRolesByLevel("app_level").
			Return(map[string]rbac.Role{
				"admin": {
					Name:        "admin",
					Permissions: []string{"rulebook.read"},
				},
			})
		mockRBAC.EXPECT().
			CheckPermission([]string{"rulebook.read"}, permission).
			Return(true)

		r := gin.New()
		r.Use(func(c *gin.Context) {
			c.Set(sharedauth.CtxUserID, "user-123")
			c.Set(sharedauth.CtxRoles, roles)
			c.Next()
		})
		r.Use(middleware.RulebookRBACMiddleware(mockRBAC, permission))
		r.GET("/test", func(c *gin.Context) {
			c.Status(http.StatusOK)
		})

		w := httptest.NewRecorder()
		req, _ := http.NewRequest("GET", "/test", nil)
		r.ServeHTTP(w, req)

		assert.Equal(t, http.StatusOK, w.Code)
	})

	t.Run("PermissionDenied", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()
		mockRBAC := enginemocks.NewMockRBACLoader(ctrl)

		roles := []string{"user"}
		permission := "rulebook.delete"

		mockRBAC.EXPECT().
			GetRolesByLevel("app_level").
			Return(map[string]rbac.Role{
				"user": {
					Name:        "user",
					Permissions: []string{"rulebook.read"},
				},
			})
		mockRBAC.EXPECT().
			CheckPermission([]string{"rulebook.read"}, "rulebook.delete").
			Return(false)
		mockRBAC.EXPECT().
			GetRolesByLevel("api_level").
			Return(map[string]rbac.Role{})

		r := gin.New()
		r.Use(func(c *gin.Context) {
			c.Set(sharedauth.CtxUserID, "user-123")
			c.Set(sharedauth.CtxRoles, roles)
			c.Next()
		})
		r.Use(middleware.RulebookRBACMiddleware(mockRBAC, permission))
		r.DELETE("/test", func(c *gin.Context) {
			c.Status(http.StatusOK)
		})

		w := httptest.NewRecorder()
		req, _ := http.NewRequest("DELETE", "/test", nil)
		r.ServeHTTP(w, req)

		assert.Equal(t, http.StatusForbidden, w.Code)
		assert.Contains(t, w.Body.String(), "Insufficient permissions")
	})
}
