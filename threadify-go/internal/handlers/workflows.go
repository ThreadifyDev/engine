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
	"github.com/threadify/engine/pkg/workflow"
)

// WorkflowHandler serves `/workflows/sdk` and the `/v1/workflows` write/test/retry endpoints.
// Workflow reads and `workflowFlowGraph` are served via GraphQL (`/graphql`).
type WorkflowHandler struct {
	svc    *service.WorkflowService
	logger *zap.Logger
}

func NewWorkflowHandler(svc *service.WorkflowService, logger *zap.Logger) *WorkflowHandler {
	return &WorkflowHandler{svc: svc, logger: logger}
}

// WorkflowsSDK serves the embedded `@threadify/workflows` TypeScript definitions.
func (h *WorkflowHandler) WorkflowsSDK(c *gin.Context) {
	dts := workflow.TypeDefinitions()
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

func (h *WorkflowHandler) SyncWorkflow(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	var req service.SyncWorkflowRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "Invalid JSON payload"})
		return
	}
	actorID := c.GetString(sharedauth.CtxUserID)
	code, resp := h.svc.SyncWorkflow(sharedauth.ContextFromGin(c), actorID, companyID, actorID, req)
	c.JSON(code, resp)
}

func (h *WorkflowHandler) TransitionStatus(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	version, err := strconv.Atoi(c.Param("version"))
	if err != nil || version <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"message": "version must be a positive integer"})
		return
	}
	var req service.TransitionWorkflowStatusRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "Invalid JSON payload"})
		return
	}
	actorID := c.GetString(sharedauth.CtxUserID)
	code, resp := h.svc.TransitionStatus(sharedauth.ContextFromGin(c), companyID, actorID, c.Param("name"), version, req.Status)
	c.JSON(code, resp)
}

func (h *WorkflowHandler) TestWorkflow(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	var req service.TestWorkflowRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "Invalid JSON payload"})
		return
	}
	code, resp := h.svc.TestWorkflow(sharedauth.ContextFromGin(c), companyID, req)
	c.JSON(code, resp)
}

// RetryRun re-queues a failed workflow run (POST /v1/workflows/runs/:id/retry).
// The run continues where it stopped: steps already on the ledger are not repeated.
func (h *WorkflowHandler) RetryRun(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	code, resp := h.svc.RetryRun(sharedauth.ContextFromGin(c), companyID, c.Param("id"))
	c.JSON(code, resp)
}
