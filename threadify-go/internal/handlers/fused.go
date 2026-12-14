package handlers

import (
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	sharedauth "threadify-go/shared/auth"
	"threadify-go/shared/rbac"

	"github.com/threadify/engine/internal/service"
)

const maxFusedWebhookBodyBytes = 4 << 20 // 4 MiB

// FusedHandler serves Fused Connector management routes (`/v1/connectors/fused/*`),
// inbound event mapping sync (`/v1/fused/mappings/*`), and verified webhook ingress (`/v1/webhooks/fused*`).
type FusedHandler struct {
	svc        *service.FusedService
	threads    service.FusedThreadWriter
	rbacLoader *rbac.Loader
	browser    *sharedauth.BrowserService
	logger     *zap.Logger
}

func NewFusedHandler(
	svc *service.FusedService,
	threads service.FusedThreadWriter,
	rbacLoader *rbac.Loader,
	browser *sharedauth.BrowserService,
	logger *zap.Logger,
) *FusedHandler {
	return &FusedHandler{
		svc:        svc,
		threads:    threads,
		rbacLoader: rbacLoader,
		browser:    browser,
		logger:     logger,
	}
}

func (h *FusedHandler) requestOrigin(c *gin.Context) string {
	if h.browser != nil {
		return h.browser.RequestOrigin(c.Request)
	}
	scheme := "http"
	if c.Request.TLS != nil {
		scheme = "https"
	}
	if fwd := strings.TrimSpace(c.GetHeader("X-Forwarded-Proto")); fwd == "https" || fwd == "http" {
		scheme = fwd
	}
	if c.Request.Host != "" {
		return scheme + "://" + c.Request.Host
	}
	return ""
}

func (h *FusedHandler) callerCanManage(c *gin.Context) bool {
	if h.rbacLoader == nil {
		return true
	}
	roles := c.GetStringSlice(sharedauth.CtxRoles)
	return h.rbacLoader.HasPermission(roles, "fused_connector.update")
}

func (h *FusedHandler) GetStatus(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	code, resp := h.svc.GetConnectionStatus(
		sharedauth.ContextFromGin(c),
		companyID,
		c.Query("team"),
		h.callerCanManage(c),
		h.requestOrigin(c),
	)
	c.JSON(code, resp)
}

func (h *FusedHandler) StartOAuth(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	var req service.FusedStartOAuthRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_json", "message": "Invalid JSON payload"})
		return
	}
	actorID := c.GetString(sharedauth.CtxUserID)
	code, resp := h.svc.StartOAuth(sharedauth.ContextFromGin(c), companyID, actorID, req, h.requestOrigin(c))
	c.JSON(code, resp)
}

// OAuthCallbackRedirect handles optional GET `/v1/connectors/fused/oauth/callback?code=...&state=...`
// redirects from Fused Engine by forwarding to `/u/connectors?tab=fused&code=...&state=...`.
func (h *FusedHandler) OAuthCallbackRedirect(c *gin.Context) {
	q := url.Values{}
	q.Set("tab", "fused")
	for _, key := range []string{"code", "state", "error", "error_description"} {
		if v := strings.TrimSpace(c.Query(key)); v != "" {
			q.Set(key, v)
		}
	}
	c.Redirect(http.StatusFound, "/u/connectors?"+q.Encode())
}

func (h *FusedHandler) ExchangeOAuth(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	var req service.FusedExchangeOAuthRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_json", "message": "Invalid JSON payload"})
		return
	}
	actorID := c.GetString(sharedauth.CtxUserID)
	c.Header("Cache-Control", "no-store")
	code, resp := h.svc.ExchangeOAuth(sharedauth.ContextFromGin(c), companyID, actorID, req, h.requestOrigin(c))
	c.JSON(code, resp)
}

func (h *FusedHandler) ListRemoteApps(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	code, resp := h.svc.ListRemoteApps(sharedauth.ContextFromGin(c), companyID, c.Query("team"))
	c.JSON(code, resp)
}

func (h *FusedHandler) ListRemoteVersions(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	code, resp := h.svc.ListRemoteVersions(sharedauth.ContextFromGin(c), companyID, c.Query("team"), c.Query("appFamilyId"))
	c.JSON(code, resp)
}

func (h *FusedHandler) SelectOAuthApp(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	var req service.FusedSelectAppRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_json", "message": "Invalid JSON payload"})
		return
	}
	actorID := c.GetString(sharedauth.CtxUserID)
	code, resp := h.svc.SelectOAuthApp(sharedauth.ContextFromGin(c), companyID, actorID, req, h.requestOrigin(c))
	c.JSON(code, resp)
}

func (h *FusedHandler) SaveDirect(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	var req service.FusedDirectConnectRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_json", "message": "Invalid JSON payload"})
		return
	}
	actorID := c.GetString(sharedauth.CtxUserID)
	code, resp := h.svc.SaveDirectConnection(sharedauth.ContextFromGin(c), companyID, actorID, req, h.requestOrigin(c))
	c.JSON(code, resp)
}

func (h *FusedHandler) SwitchVersion(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	var req service.FusedSwitchVersionRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_json", "message": "Invalid JSON payload"})
		return
	}
	actorID := c.GetString(sharedauth.CtxUserID)
	code, resp := h.svc.SwitchActiveVersion(sharedauth.ContextFromGin(c), companyID, actorID, req, h.requestOrigin(c))
	c.JSON(code, resp)
}

func (h *FusedHandler) TestConnection(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	teamRef := c.Query("team")
	if teamRef == "" {
		var body struct {
			Team string `json:"team"`
		}
		_ = c.ShouldBindJSON(&body)
		teamRef = body.Team
	}
	code, resp := h.svc.TestConnection(sharedauth.ContextFromGin(c), companyID, teamRef, h.callerCanManage(c), h.requestOrigin(c))
	c.JSON(code, resp)
}

func (h *FusedHandler) Disconnect(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	teamRef := c.Query("team")
	if teamRef == "" {
		var body struct {
			Team string `json:"team"`
		}
		_ = c.ShouldBindJSON(&body)
		teamRef = body.Team
	}
	code, resp := h.svc.Disconnect(sharedauth.ContextFromGin(c), companyID, teamRef)
	c.JSON(code, resp)
}

func (h *FusedHandler) GetOpenAPI(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	code, resp := h.svc.GetOpenAPIAndTypes(sharedauth.ContextFromGin(c), companyID, c.Query("team"))
	c.JSON(code, resp)
}

func (h *FusedHandler) ListMappings(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	code, resp := h.svc.ListEventMappings(sharedauth.ContextFromGin(c), companyID, c.Query("team"))
	c.JSON(code, resp)
}

func (h *FusedHandler) SyncMappings(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	var req service.SyncFusedMappingsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_json", "message": "Invalid JSON payload"})
		return
	}
	actorID := c.GetString(sharedauth.CtxUserID)
	code, resp := h.svc.SyncEventMappings(sharedauth.ContextFromGin(c), companyID, actorID, req)
	c.JSON(code, resp)
}

func (h *FusedHandler) DeleteMapping(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	code, resp := h.svc.DeleteEventMapping(sharedauth.ContextFromGin(c), companyID, c.Query("team"), c.Param("id"))
	c.JSON(code, resp)
}

func (h *FusedHandler) HandleWebhook(c *gin.Context) {
	raw, err := io.ReadAll(io.LimitReader(c.Request.Body, maxFusedWebhookBodyBytes+1))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_body", "message": "Failed to read webhook body"})
		return
	}
	if len(raw) > maxFusedWebhookBodyBytes {
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "payload_too_large", "message": "Webhook body exceeds 4 MiB"})
		return
	}
	code, resp := h.svc.HandleHTTPWebhook(c.Request.Context(), h.threads, c.Param("teamSlug"), c.Request.Header, raw)
	c.JSON(code, resp)
}
