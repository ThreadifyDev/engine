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
	"github.com/threadify/engine/pkg/job"
)

// JobHandler serves `/jobs/sdk` and the `/v1/jobs` write/test/retry endpoints.
// Job reads and `jobFlowGraph` are served via GraphQL (`/graphql`).
type JobHandler struct {
	svc    *service.JobService
	logger *zap.Logger
}

func NewJobHandler(svc *service.JobService, logger *zap.Logger) *JobHandler {
	return &JobHandler{svc: svc, logger: logger}
}

// JobsSDK serves the embedded `@threadify/jobs` TypeScript definitions.
func (h *JobHandler) JobsSDK(c *gin.Context) {
	dts := job.TypeDefinitions()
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

func (h *JobHandler) SyncJob(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	var req service.SyncJobRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "Invalid JSON payload"})
		return
	}
	actorID := c.GetString(sharedauth.CtxUserID)
	code, resp := h.svc.SyncJob(sharedauth.ContextFromGin(c), actorID, companyID, actorID, req)
	c.JSON(code, resp)
}

func (h *JobHandler) TransitionStatus(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	version, err := strconv.Atoi(c.Param("version"))
	if err != nil || version <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"message": "version must be a positive integer"})
		return
	}
	var req service.TransitionJobStatusRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "Invalid JSON payload"})
		return
	}
	actorID := c.GetString(sharedauth.CtxUserID)
	code, resp := h.svc.TransitionStatus(sharedauth.ContextFromGin(c), companyID, actorID, c.Param("name"), version, req.Status)
	c.JSON(code, resp)
}

func (h *JobHandler) TestJob(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	var req service.TestJobRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "Invalid JSON payload"})
		return
	}
	code, resp := h.svc.TestJob(sharedauth.ContextFromGin(c), companyID, req)
	c.JSON(code, resp)
}

// RetryRun re-queues a failed job run (POST /v1/jobs/runs/:id/retry).
// The run continues where it stopped: steps already on the ledger are not repeated.
func (h *JobHandler) RetryRun(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	code, resp := h.svc.RetryRun(sharedauth.ContextFromGin(c), companyID, c.Param("id"))
	c.JSON(code, resp)
}
