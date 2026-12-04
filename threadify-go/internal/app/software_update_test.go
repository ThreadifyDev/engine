package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	sharedauth "threadify-go/shared/auth"
	"threadify-go/shared/rbac"
)

func TestProxyThreadifySoftwareUpgradeRequiresGenerationImageAndKey(t *testing.T) {
	router := gin.New()
	router.POST("/engine/software-update", proxyThreadifySoftwareUpgrade)
	for _, tc := range []struct{ body, key string }{
		{`{}`, ""},
		{`{"expected_generation":0,"target_image":"image"}`, "a068fb21-ea7d-44c6-bc2d-062e43990d9d"},
		{`{"expected_generation":1,"target_image":""}`, "a068fb21-ea7d-44c6-bc2d-062e43990d9d"},
		{`{"expected_generation":1,"target_image":"image"}`, "bad-key"},
	} {
		request := httptest.NewRequest(http.MethodPost, "/engine/software-update", strings.NewReader(tc.body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Idempotency-Key", tc.key)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != http.StatusBadRequest {
			t.Errorf("body %s: got %d, want 400", tc.body, response.Code)
		}
	}
}

func TestSoftwareUpdatePermissionPolicy(t *testing.T) {
	roles, err := rbac.NewLoader("../../shared/rbac/permissions.json", "../../shared/rbac/roles.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		role, permission string
		want             int
	}{
		{"member", "engine_settings.read", http.StatusOK},
		{"member", "engine_settings.update", http.StatusForbidden},
		{"viewer", "engine_settings.read", http.StatusForbidden},
		{"admin", "engine_settings.update", http.StatusOK},
	} {
		router := gin.New()
		router.GET("/check", func(c *gin.Context) {
			c.Set(sharedauth.CtxRoles, []string{tc.role})
			c.Next()
		}, managementPermission(roles, tc.permission), func(c *gin.Context) { c.Status(http.StatusOK) })
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/check", nil))
		if response.Code != tc.want {
			t.Errorf("role %s permission %s: got %d, want %d", tc.role, tc.permission, response.Code, tc.want)
		}
	}
}
