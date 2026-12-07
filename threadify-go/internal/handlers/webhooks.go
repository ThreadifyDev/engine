package handlers

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	sharedauth "threadify-go/shared/auth"

	"github.com/threadify/engine/internal/service"
	"github.com/threadify/engine/pkg/webhook"
)

// WebhookHandler serves `/webhooks/sdk` and `/v1/webhooks/*` for `@threadify/webhooks`.
type WebhookHandler struct {
	svc    *service.WebhookService
	logger *zap.Logger
}

func NewWebhookHandler(svc *service.WebhookService, logger *zap.Logger) *WebhookHandler {
	return &WebhookHandler{
		svc:    svc,
		logger: logger,
	}
}

// WebhooksSDK serves the embedded `@threadify/webhooks` TypeScript definitions.
func (h *WebhookHandler) WebhooksSDK(c *gin.Context) {
	dts := webhook.TypeDefinitions()
	sum := sha256.Sum256([]byte(dts))
	etag := `"` + hex.EncodeToString(sum[:8]) + `"`
	c.Header("ETag", etag)
	c.Header("Cache-Control", "public, max-age=300")
	if strings.TrimSpace(c.GetHeader("If-None-Match")) == etag {
		c.Status(http.StatusNotModified)
		return
	}
	c.Data(http.StatusOK, "text/plain; charset=utf-8", []byte(dts))
}

func (h *WebhookHandler) ListWebhooks(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	code, resp := h.svc.ListWebhooks(sharedauth.ContextFromGin(c), companyID, c.Query("team"))
	c.JSON(code, resp)
}

func (h *WebhookHandler) GetWebhookTypes(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	code, resp := h.svc.GetWebhookTypes(sharedauth.ContextFromGin(c), companyID, c.Query("team"))
	c.JSON(code, resp)
}

func (h *WebhookHandler) GetWebhook(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	ver := 0
	if raw := strings.TrimSpace(c.Query("version")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed <= 0 {
			c.JSON(http.StatusBadRequest, gin.H{"message": "version must be a positive integer"})
			return
		}
		ver = parsed
	}
	wantLive := strings.EqualFold(strings.TrimSpace(c.Query("status")), "live")
	code, resp := h.svc.GetWebhook(sharedauth.ContextFromGin(c), companyID, c.Param("name"), ver, wantLive)
	c.JSON(code, resp)
}

func (h *WebhookHandler) ListVersions(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	code, resp := h.svc.ListVersions(sharedauth.ContextFromGin(c), companyID, c.Param("name"))
	c.JSON(code, resp)
}

func (h *WebhookHandler) SyncWebhook(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	var req service.SyncWebhookRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "Invalid JSON payload"})
		return
	}
	actorID := c.GetString(sharedauth.CtxUserID)
	code, resp := h.svc.SyncWebhook(sharedauth.ContextFromGin(c), companyID, actorID, req)
	c.JSON(code, resp)
}

func (h *WebhookHandler) TransitionStatus(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	version, err := strconv.Atoi(c.Param("version"))
	if err != nil || version <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"message": "version must be a positive integer"})
		return
	}
	var req service.TransitionWebhookStatusRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "Invalid JSON payload"})
		return
	}
	actorID := c.GetString(sharedauth.CtxUserID)
	code, resp := h.svc.TransitionStatus(sharedauth.ContextFromGin(c), companyID, actorID, c.Param("name"), version, req.Status)
	c.JSON(code, resp)
}

func (h *WebhookHandler) SetEnabled(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	var req service.SetWebhookEnabledRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "Invalid JSON payload"})
		return
	}
	actorID := c.GetString(sharedauth.CtxUserID)
	code, resp := h.svc.SetEnabled(sharedauth.ContextFromGin(c), companyID, actorID, c.Param("name"), req)
	c.JSON(code, resp)
}

func (h *WebhookHandler) TestWebhook(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	var req service.TestWebhookRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "Invalid JSON payload"})
		return
	}
	code, resp := h.svc.TestWebhook(sharedauth.ContextFromGin(c), companyID, req)
	c.JSON(code, resp)
}
