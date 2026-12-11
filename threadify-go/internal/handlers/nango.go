package handlers

import (
	"io"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/threadify/engine/internal/service"
	sharedauth "threadify-go/shared/auth"
)

type NangoHandler struct {
	svc     *service.NangoService
	threads service.WebhookThreadWriter
	browser *sharedauth.BrowserService
}

func NewNangoHandler(svc *service.NangoService, threads service.WebhookThreadWriter, browser *sharedauth.BrowserService) *NangoHandler {
	return &NangoHandler{svc: svc, threads: threads, browser: browser}
}

func (h *NangoHandler) Save(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	var req service.NangoSaveRequest
	if c.ShouldBindJSON(&req) != nil {
		c.JSON(400, gin.H{"error": "invalid_json", "message": "Invalid JSON payload"})
		return
	}
	origin := ""
	if h.browser != nil {
		origin = h.browser.RequestOrigin(c.Request)
	}
	code, body := h.svc.Save(sharedauth.ContextFromGin(c), companyID, c.GetString(sharedauth.CtxUserID), req, origin)
	c.JSON(code, body)
}

func (h *NangoHandler) Test(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	code, body := h.svc.Test(sharedauth.ContextFromGin(c), companyID, c.Query("team"))
	c.JSON(code, body)
}

func (h *NangoHandler) Disconnect(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	code, body := h.svc.Disconnect(sharedauth.ContextFromGin(c), companyID, c.Query("team"))
	c.JSON(code, body)
}

func (h *NangoHandler) Webhook(c *gin.Context) {
	const maxBody = 4 << 20
	raw, err := io.ReadAll(io.LimitReader(c.Request.Body, maxBody+1))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_body"})
		return
	}
	if len(raw) > maxBody {
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "payload_too_large"})
		return
	}
	code, body := h.svc.HandleWebhook(c.Request.Context(), h.threads, c.Param("teamSlug"), c.Request.Header, raw)
	c.JSON(code, body)
}
