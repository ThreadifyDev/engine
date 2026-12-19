package handlers

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	sharedauth "threadify-go/shared/auth"

	"github.com/threadify/engine/internal/service"
)

// ProfileCodeHandler serves the `/v1/profiles` HTTP endpoints for code-defined
// Entity Profiles (sync, publish, and sectioned entity data reads / ETL exports).
type ProfileCodeHandler struct {
	svc    *service.ProfileCodeService
	logger *zap.Logger
}

// NewProfileCodeHandler creates a ProfileCodeHandler.
func NewProfileCodeHandler(svc *service.ProfileCodeService, logger *zap.Logger) *ProfileCodeHandler {
	return &ProfileCodeHandler{svc: svc, logger: logger}
}

func parseOptionalVersionQuery(c *gin.Context) (*int, bool) {
	raw := strings.TrimSpace(c.Query("version"))
	if raw == "" {
		return nil, true
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"message": "version must be a positive integer"})
		return nil, false
	}
	return &v, true
}

func parseSectionsQuery(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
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

// GetProfileEntityData serves GET /v1/profiles/:slug/entities/:refValue.
func (h *ProfileCodeHandler) GetProfileEntityData(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	version, ok := parseOptionalVersionQuery(c)
	if !ok {
		return
	}
	code, resp := h.svc.GetProfileData(sharedauth.ContextFromGin(c), companyID, service.ProfileDataRequest{
		Slug:     c.Param("slug"),
		RefValue: c.Param("refValue"),
		Sections: parseSectionsQuery(c.Query("sections")),
		Range:    c.Query("range"),
		Version:  version,
	})
	c.JSON(code, resp)
}

// GetProfileEntitySectionData serves GET /v1/profiles/:slug/entities/:refValue/sections/:section.
func (h *ProfileCodeHandler) GetProfileEntitySectionData(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	version, ok := parseOptionalVersionQuery(c)
	if !ok {
		return
	}
	code, resp := h.svc.GetProfileSectionData(
		sharedauth.ContextFromGin(c),
		companyID,
		c.Param("slug"),
		c.Param("refValue"),
		c.Param("section"),
		c.Query("range"),
		version,
	)
	c.JSON(code, resp)
}

// ListProfileEntitiesData serves GET /v1/profiles/:slug/entities for ETL & bulk consumers.
func (h *ProfileCodeHandler) ListProfileEntitiesData(c *gin.Context) {
	companyID, ok := claimsCompanyID(c)
	if !ok {
		return
	}
	version, ok := parseOptionalVersionQuery(c)
	if !ok {
		return
	}
	var updatedSince *time.Time
	if rawSince := strings.TrimSpace(c.Query("updated_since")); rawSince != "" {
		parsed, err := time.Parse(time.RFC3339, rawSince)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"message": "updated_since must be an RFC3339 timestamp"})
			return
		}
		updatedSince = &parsed
	}
	limit, _ := strconv.Atoi(strings.TrimSpace(c.Query("limit")))
	offset, _ := strconv.Atoi(strings.TrimSpace(c.Query("offset")))
	includeData := strings.ToLower(strings.TrimSpace(c.Query("include_data"))) != "false"

	code, resp := h.svc.ListProfileEntitiesData(sharedauth.ContextFromGin(c), companyID, service.ProfileEntitiesExportRequest{
		Slug:         c.Param("slug"),
		Sections:     parseSectionsQuery(c.Query("sections")),
		Range:        c.Query("range"),
		Version:      version,
		UpdatedSince: updatedSince,
		Limit:        limit,
		Offset:       offset,
		IncludeData:  includeData,
	})
	c.JSON(code, resp)
}
