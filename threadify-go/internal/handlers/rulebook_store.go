package handlers

import (
	"fmt"
	"io"
	"net/http"
	"strconv"

	"go.uber.org/zap"

	sharedauth "threadify-go/shared/auth"

	"github.com/gin-gonic/gin"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/middleware"
)

type RulebookStoreHandler struct {
	rulebookService domain.RulebookService
	logger          *zap.Logger
}

func NewRulebookStoreHandler(rulebookService domain.RulebookService, logger *zap.Logger) *RulebookStoreHandler {
	return &RulebookStoreHandler{rulebookService: rulebookService, logger: logger}
}

// claimsCompanyID scopes rulebook management to the authenticated company.
// Returns ("", false) and writes a JSON error if extraction fails.
func claimsCompanyID(c *gin.Context) (string, bool) {
	if c.GetString(sharedauth.CtxUserID) == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "User not authenticated"})
		return "", false
	}
	companyID, err := companyIDFromContext(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return "", false
	}
	return companyID, true
}

// companyIDFromContext resolves company ID from authenticated context.
func companyIDFromContext(c *gin.Context) (string, error) {
	var contextID string
	if companyID, exists := c.Get(sharedauth.CtxCompanyID); exists {
		if id, ok := companyID.(string); ok {
			contextID = id
		}
	}

	if contextID == "" {
		return "", fmt.Errorf("company id missing from authentication context")
	}

	return contextID, nil
}

// recordRulebookMetrics records Prometheus metrics based on the service response code.
func recordRulebookMetrics(statusCode int) {
	if statusCode == http.StatusOK {
		middleware.RecordRulebookValidation(true)
		middleware.RecordRulebookVersionCreated()
	} else {
		middleware.RecordRulebookValidation(false)
	}
}

func (h *RulebookStoreHandler) CreateRulebook(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}

	sourceBytes, err := io.ReadAll(c.Request.Body)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Failed to read request body"})
		return
	}

	statusCode, response := h.rulebookService.CreateRulebook(
		c.Request.Context(), c.GetString(sharedauth.CtxUserID), companyID,
		c.GetString(sharedauth.CtxUserID), string(sourceBytes),
	)
	recordRulebookMetrics(statusCode)
	c.JSON(statusCode, response)
}

func (h *RulebookStoreHandler) UpdateRulebook(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}

	source, err := io.ReadAll(c.Request.Body)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Failed to read request body"})
		return
	}

	statusCode, response := h.rulebookService.UpdateRulebook(
		c.Request.Context(), c.Param("id"), companyID,
		c.GetString(sharedauth.CtxUserID), string(source),
	)
	recordRulebookMetrics(statusCode)
	c.JSON(statusCode, response)
}

func (h *RulebookStoreHandler) DeleteRulebook(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	statusCode, response := h.rulebookService.DeleteRulebook(c.Request.Context(), c.Param("id"), companyID)
	c.JSON(statusCode, response)
}

func (h *RulebookStoreHandler) DeleteRulebookVersion(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}

	version, err := strconv.Atoi(c.Param("version"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Valid version number is required"})
		return
	}

	statusCode, response := h.rulebookService.DeleteRulebookVersion(c.Request.Context(), c.Param("id"), version, companyID)
	c.JSON(statusCode, response)
}
