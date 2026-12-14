package handlers

import (
	"context"
	"net/http"

	sharedauth "threadify-go/shared/auth"
	"threadify-go/shared/management/domain"
	"threadify-go/shared/management/dto"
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

// ProfileTypes is the entityProfileTypeDefinitions GraphQL query.
func (h *EntityProfileTypeHandler) ProfileTypes(ctx context.Context, companyID string) (gin.H, error) {
	if companyID == "" {
		return nil, readError(http.StatusUnauthorized, "unauthorized")
	}
	entityProfileTypes, err := h.entityProfileTypeService.ListEntityProfileTypes(ctx, companyID)
	if err != nil {
		return nil, readError(http.StatusInternalServerError, "An internal error occurred.")
	}

	out := make([]*dto.EntityProfileType, 0, len(entityProfileTypes))
	for _, t := range entityProfileTypes {
		out = append(out, toEntityProfileTypeDTO(t))
	}
	return gin.H{"message": "Entity profile types fetched successfully.", "data": out}, nil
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

func toEntityProfileTypeDTO(t *domain.EntityProfileType) *dto.EntityProfileType {
	if t == nil {
		return nil
	}

	metrics := make([]dto.EntityTypeMetric, 0, len(t.Metrics))
	for _, m := range t.Metrics {
		metrics = append(metrics, dto.EntityTypeMetric{
			ID: m.ID, Key: m.Key, Name: m.Name, Unit: m.Unit, GroupBy: m.GroupBy,
		})
	}

	return &dto.EntityProfileType{
		ID:          t.ID,
		CompanyID:   t.CompanyID,
		TeamID:      t.TeamID,
		Name:        t.Name,
		Slug:        t.Slug,
		Type:        t.Type,
		Description: t.Description,
		ArchivedAt:  t.ArchivedAt,
		CreatedAt:   t.CreatedAt,
		UpdatedAt:   t.UpdatedAt,
		Metrics:     metrics,
	}
}
