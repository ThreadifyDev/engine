package handlers

import (
	"context"
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	sharedauth "threadify-go/shared/auth"
	"threadify-go/shared/domain"
	serror "threadify-go/shared/errors"
	"threadify-go/shared/rbac"
)

type ProfileViewStore interface {
	Get(context.Context, string, string) (*domain.SavedProfileView, error)
}

type ProfileViewHandler struct {
	store ProfileViewStore
	roles *rbac.Loader
}

func NewProfileViewHandler(store ProfileViewStore, roles *rbac.Loader) *ProfileViewHandler {
	return &ProfileViewHandler{store: store, roles: roles}
}

func (h *ProfileViewHandler) rolesPermit(assigned []string, permission string) bool {
	if h.roles == nil {
		return false
	}
	for _, level := range []string{"app_level", "api_level"} {
		available := h.roles.GetRolesByLevel(level)
		for _, name := range assigned {
			if role, ok := available[name]; ok && h.roles.CheckPermission(role.Permissions, permission) {
				return true
			}
		}
	}
	return false
}

// View is the entityProfileView GraphQL query: a profile type's shared view.
func (h *ProfileViewHandler) View(ctx context.Context, userID, companyID string, roles []string, typeID string) (gin.H, error) {
	if companyID == "" || userID == "" {
		return nil, readError(http.StatusUnauthorized, "unauthorized")
	}
	if !h.rolesPermit(roles, "entity_profile_type.read") {
		return nil, &sharedauth.ReadError{Status: http.StatusForbidden, Fields: map[string]any{"error": "Insufficient permissions", "required": "entity_profile_type.read"}}
	}
	if _, err := uuid.Parse(typeID); err != nil {
		return nil, readError(http.StatusBadRequest, "valid profile type ID required")
	}
	view, err := h.store.Get(ctx, companyID, typeID)
	if err != nil {
		switch {
		case errors.Is(err, serror.ErrEntityProfileTypeNotFound):
			return nil, readError(http.StatusNotFound, "profile type not found")
		case errors.Is(err, domain.ErrProfileMetricBinding):
			return nil, readError(http.StatusBadRequest, "A referenced metric is no longer configured for this profile type. Update the presentation before saving.")
		default:
			return nil, readError(http.StatusInternalServerError, "Could not access the profile view. Please try again.")
		}
	}
	return gin.H{"data": view, "can_manage": h.rolesPermit(roles, "entity_profile_type.update")}, nil
}
