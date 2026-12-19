package handlers

import (
	"net/http"

	sharedauth "threadify-go/shared/auth"
	"threadify-go/shared/management/ports"

	"github.com/gin-gonic/gin"
)

type EntityProfileTypeHandler struct {
	entityProfileTypeService ports.EntityProfileTypeService
}

func NewEntityProfileTypeHandler(entityProfileTypeService ports.EntityProfileTypeService) *EntityProfileTypeHandler {
	return &EntityProfileTypeHandler{
		entityProfileTypeService: entityProfileTypeService,
	}
}

func (h *EntityProfileTypeHandler) ArchiveEntityProfileType(c *gin.Context) {
	companyID, exists := c.Get(sharedauth.CtxCompanyID)
	if !exists {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	compID := companyID.(string)
	profileSlug := c.Param("slug")

	err := h.entityProfileTypeService.ArchiveEntityProfileType(sharedauth.ContextFromGin(c), compID, profileSlug)
	if err != nil {
		statusCode, message := authErrorResponse(err, http.StatusInternalServerError, "An internal error occurred.")
		c.JSON(statusCode, gin.H{"error": message})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"message": "Entity profile type archived safely.",
	})
}
