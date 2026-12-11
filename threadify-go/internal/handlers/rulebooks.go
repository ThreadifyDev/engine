package handlers

import (
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	sharedauth "threadify-go/shared/auth"

	"github.com/threadify/engine/internal/service"
)

// RulebookHandler serves the `/v1/rulebooks` HTTP endpoints for the CLI and dashboard.
type RulebookHandler struct {
	svc    *service.RulebookAPIService
	logger *zap.Logger
}

// NewRulebookHandler creates a RulebookHandler.
func NewRulebookHandler(svc *service.RulebookAPIService, logger *zap.Logger) *RulebookHandler {
	return &RulebookHandler{svc: svc, logger: logger}
}

func (h *RulebookHandler) SyncRulebook(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	var req service.SyncRulebookRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "Invalid JSON payload"})
		return
	}
	actorID := c.GetString(sharedauth.CtxUserID)
	code, resp := h.svc.SyncRulebook(c.Request.Context(), actorID, companyID, actorID, req)
	recordRulebookMetrics(code)
	c.JSON(code, resp)
}

func (h *RulebookHandler) TransitionStatus(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	version, err := strconv.Atoi(c.Param("version"))
	if err != nil || version <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"message": "version must be a positive integer"})
		return
	}
	var req service.TransitionStatusRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "Invalid JSON payload"})
		return
	}
	actorID := c.GetString(sharedauth.CtxUserID)
	code, resp := h.svc.TransitionStatus(c.Request.Context(), companyID, actorID, c.Param("name"), version, req.Status)
	c.JSON(code, resp)
}

func (h *RulebookHandler) UpdateSharing(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	var req service.UpdateRulebookSharingRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "Invalid JSON payload"})
		return
	}
	actorID := c.GetString(sharedauth.CtxUserID)
	code, resp := h.svc.UpdateSharing(c.Request.Context(), companyID, actorID, c.Param("name"), req)
	c.JSON(code, resp)
}

func (h *RulebookHandler) SetDeprecation(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	var req service.SetRulebookDeprecationRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "Invalid JSON payload"})
		return
	}
	actorID := c.GetString(sharedauth.CtxUserID)
	code, resp := h.svc.SetDeprecation(c.Request.Context(), companyID, actorID, c.Param("name"), req)
	c.JSON(code, resp)
}

func (h *RulebookHandler) ClearDeprecation(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	code, resp := h.svc.ClearDeprecation(c.Request.Context(), companyID, c.Param("name"))
	c.JSON(code, resp)
}
