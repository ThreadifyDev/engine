package middleware

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/threadify/engine/internal/domain"
	"go.uber.org/zap"

	sharedauth "threadify-go/shared/auth"
)

// CreditUsageMiddleware verifies that the authenticated company is authorized by the active Registry license.
func CreditUsageMiddleware(planSvc domain.PlanService, logger *zap.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		path := c.Request.URL.Path
		// Health and metrics probes bypass license enforcement so orchestrators can monitor liveness.
		if path == "/health" || path == "/metrics" {
			c.Next()
			return
		}

		companyIDRaw, exists := c.Get(sharedauth.CtxCompanyID)
		if !exists {
			c.JSON(http.StatusUnauthorized, gin.H{
				"error":   "Unauthorized",
				"message": "You are not authorized to perform this action",
			})
			c.Abort()
			return
		}

		companyID, ok := companyIDRaw.(string)
		if !ok || companyID == "" {
			c.JSON(http.StatusUnauthorized, gin.H{
				"error":   "Unauthorized",
				"message": "You are not authorized to perform this action",
			})
			c.Abort()
			return
		}

		// Reject requests when the Registry license is unverified, suspended, or scoped to another company.
		if err := planSvc.CheckCompany(c.Request.Context(), companyID); err != nil {
			logger.Warn("license check rejected request", zap.String("company_id", companyID), zap.Error(err))
			c.JSON(http.StatusInternalServerError, gin.H{
				"error":   "LICENSE_VERIFICATION_FAILED",
				"message": "Unable to verify Threadify license. Please try again.",
			})
			c.Abort()
			return
		}

		c.Next()
	}
}
