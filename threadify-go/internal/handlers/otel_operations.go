package handlers

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"

	sharedauth "threadify-go/shared/auth"

	"github.com/threadify/engine/internal/service"
)

// OTelOperationsHandler serves per-team OTel operation writes and previews.
// Reads are served exclusively via the GraphQL `otelOperations(team: String)` query.
type OTelOperationsHandler struct {
	svc *service.OTelOperationsService
}

func NewOTelOperationsHandler(svc *service.OTelOperationsService) *OTelOperationsHandler {
	return &OTelOperationsHandler{svc: svc}
}

func (h *OTelOperationsHandler) SaveOperations(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	var req service.SaveOTelOperationsRequest
	if !decodeStrictJSON(c.Writer, c.Request, &req) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_json", "message": "Invalid JSON payload"})
		return
	}
	code, resp := h.svc.SaveOperations(sharedauth.ContextFromGin(c), companyID, req)
	c.JSON(code, resp)
}

func (h *OTelOperationsHandler) PreviewOperations(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	var req service.PreviewOTelOperationsRequest
	if !decodeStrictJSON(c.Writer, c.Request, &req) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_json", "message": "Invalid JSON payload"})
		return
	}
	code, resp := h.svc.PreviewOperations(sharedauth.ContextFromGin(c), companyID, req)
	c.JSON(code, resp)
}

func decodeStrictJSON(w http.ResponseWriter, r *http.Request, out any) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 512<<10))
	d.DisallowUnknownFields()
	return d.Decode(out) == nil && errors.Is(d.Decode(&struct{}{}), io.EOF)
}
