package handlers

import (
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	sharedauth "threadify-go/shared/auth"

	"github.com/threadify/engine/internal/service"
)

// ProfileCodeHandler serves the `/v1/profiles` HTTP write endpoints for code-defined
// Entity Profiles (`threadify profile sync` and `threadify profile publish`).
type ProfileCodeHandler struct {
	svc    *service.ProfileCodeService
	logger *zap.Logger
}

// NewProfileCodeHandler creates a ProfileCodeHandler.
func NewProfileCodeHandler(svc *service.ProfileCodeService, logger *zap.Logger) *ProfileCodeHandler {
	return &ProfileCodeHandler{svc: svc, logger: logger}
}

func (h *ProfileCodeHandler) SyncProfile(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	var req service.SyncProfileRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "Invalid JSON payload"})
		return
	}
	actorID := c.GetString(sharedauth.CtxUserID)
	code, resp := h.svc.SyncProfile(sharedauth.ContextFromGin(c), actorID, companyID, req)
	c.JSON(code, resp)
}

func (h *ProfileCodeHandler) TransitionStatus(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	version, err := strconv.Atoi(c.Param("version"))
	if err != nil || version <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"message": "version must be a positive integer"})
		return
	}
	var req service.TransitionProfileStatusRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "Invalid JSON payload"})
		return
	}
	actorID := c.GetString(sharedauth.CtxUserID)
	code, resp := h.svc.TransitionVersionStatus(sharedauth.ContextFromGin(c), actorID, companyID, c.Param("slug"), version, req.Status)
	c.JSON(code, resp)
}
