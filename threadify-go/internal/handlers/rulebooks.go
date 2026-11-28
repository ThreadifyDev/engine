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

func (h *RulebookHandler) ListRulebooks(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	search := c.Query("search")
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "50"))
	offset, _ := strconv.Atoi(c.DefaultQuery("offset", "0"))
	code, resp := h.svc.ListRulebooks(c.Request.Context(), companyID, search, limit, offset)
	c.JSON(code, resp)
}

func (h *RulebookHandler) GetRulebook(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	var version *int
	if raw := c.Query("version"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v <= 0 {
			c.JSON(http.StatusBadRequest, gin.H{"message": "version must be a positive integer"})
			return
		}
		version = &v
	}
	status := c.Query("status")
	code, resp := h.svc.GetRulebook(c.Request.Context(), companyID, c.Param("name"), version, status)
	c.JSON(code, resp)
}

func (h *RulebookHandler) ListVersions(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	code, resp := h.svc.ListVersions(c.Request.Context(), companyID, c.Param("name"))
	c.JSON(code, resp)
}

func (h *RulebookHandler) GetReach(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	code, resp := h.svc.GetReach(c.Request.Context(), companyID, c.Param("name"))
	c.JSON(code, resp)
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
	recordContractMetrics(code)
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

func (h *RulebookHandler) BacktestRulebook(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	var req service.BacktestRulebookRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "Invalid JSON payload"})
		return
	}
	code, resp := h.svc.BacktestRulebook(c.Request.Context(), companyID, req)
	c.JSON(code, resp)
}

// GeneratePaths maps and scores the paths a set of threads took, for drafting a rulebook.
func (h *RulebookHandler) GeneratePaths(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	var req service.GeneratePathsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "Invalid JSON payload"})
		return
	}
	code, resp := h.svc.GeneratePaths(c.Request.Context(), companyID, req)
	c.JSON(code, resp)
}

// GenerateDraft writes a draft rulebook from the paths marked right. It saves
// nothing: the draft is saved through /sync like any other upload.
func (h *RulebookHandler) GenerateDraft(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	var req service.GenerateDraftRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "Invalid JSON payload"})
		return
	}
	code, resp := h.svc.GenerateDraft(c.Request.Context(), companyID, req)
	c.JSON(code, resp)
}
