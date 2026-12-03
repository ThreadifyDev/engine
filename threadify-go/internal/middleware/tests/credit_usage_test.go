package middleware_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/threadify/engine/internal/middleware"
	enginemocks "github.com/threadify/engine/internal/service/mocks/engine"
	"go.uber.org/zap"

	sharedauth "threadify-go/shared/auth"
)

// TestCreditUsageMiddleware verifies Registry license access checks on protected routes.
func TestCreditUsageMiddleware(t *testing.T) {
	gin.SetMode(gin.TestMode)
	logger := zap.NewNop()

	t.Run("MissingCompanyID", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()
		mockPlanSvc := enginemocks.NewMockPlanService(ctrl)

		r := gin.New()
		r.Use(middleware.CreditUsageMiddleware(mockPlanSvc, logger))
		r.GET("/test", func(c *gin.Context) {
			c.Status(http.StatusOK)
		})

		w := httptest.NewRecorder()
		req, _ := http.NewRequest("GET", "/test", nil)
		r.ServeHTTP(w, req)

		assert.Equal(t, http.StatusUnauthorized, w.Code)
		assert.Contains(t, w.Body.String(), "Unauthorized")
	})

	t.Run("LicenseVerificationFailed", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()
		mockPlanSvc := enginemocks.NewMockPlanService(ctrl)

		companyID := "comp-123"
		mockPlanSvc.EXPECT().
			CheckCompany(gomock.Any(), companyID).
			Return(errors.New("license unverified"))

		r := gin.New()
		r.Use(func(c *gin.Context) {
			c.Set(sharedauth.CtxCompanyID, companyID)
			c.Next()
		})
		r.Use(middleware.CreditUsageMiddleware(mockPlanSvc, logger))
		r.GET("/test", func(c *gin.Context) {
			c.Status(http.StatusOK)
		})

		w := httptest.NewRecorder()
		req, _ := http.NewRequest("GET", "/test", nil)
		r.ServeHTTP(w, req)

		assert.Equal(t, http.StatusInternalServerError, w.Code)
		assert.Contains(t, w.Body.String(), "LICENSE_VERIFICATION_FAILED")
	})

	t.Run("Success", func(t *testing.T) {
		ctrl := gomock.NewController(t)
		defer ctrl.Finish()
		mockPlanSvc := enginemocks.NewMockPlanService(ctrl)

		companyID := "comp-123"
		mockPlanSvc.EXPECT().
			CheckCompany(gomock.Any(), companyID).
			Return(nil)

		r := gin.New()
		r.Use(func(c *gin.Context) {
			c.Set(sharedauth.CtxCompanyID, companyID)
			c.Next()
		})
		r.Use(middleware.CreditUsageMiddleware(mockPlanSvc, logger))
		r.GET("/test", func(c *gin.Context) {
			c.Status(http.StatusOK)
		})

		w := httptest.NewRecorder()
		req, _ := http.NewRequest("GET", "/test", nil)
		r.ServeHTTP(w, req)

		assert.Equal(t, http.StatusOK, w.Code)
	})
}
