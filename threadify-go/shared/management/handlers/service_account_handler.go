package handlers

import (
	"context"
	"net/http"
	sharedauth "threadify-go/shared/auth"
	serror "threadify-go/shared/errors"
	"threadify-go/shared/management/domain"
	"threadify-go/shared/management/dto"
	"threadify-go/shared/management/ports"
	"threadify-go/shared/rbac"
	"threadify-go/shared/teams"

	"github.com/gin-gonic/gin"
)

type ServiceAccountHandler struct {
	serviceAccountService ports.ServiceAccountService
	rbacLoader            *rbac.Loader
}

func NewServiceAccountHandler(serviceAccountService ports.ServiceAccountService, rbacLoader *rbac.Loader) *ServiceAccountHandler {
	return &ServiceAccountHandler{
		serviceAccountService: serviceAccountService,
		rbacLoader:            rbacLoader,
	}
}

// CreateServiceAccount - POST /api/service-accounts
func (h *ServiceAccountHandler) CreateServiceAccount(c *gin.Context) {
	companyID := c.GetString("companyID")
	userID := c.GetString("userID")

	var req dto.CreateServiceAccountRequest
	if !bindJSON(c, &req) {
		return
	}

	sa, err := h.serviceAccountService.CreateServiceAccount(sharedauth.ContextFromGin(c), companyID, userID, &domain.CreateServiceAccountCmd{
		Name:        req.Name,
		Description: req.Description,
		Role:        req.Role,
		TeamID:      req.TeamID,
	})
	if err != nil {
		if de := serror.GetDomainError(err); de != nil {
			c.JSON(de.Code, gin.H{"error": de.Message})
			return
		}
		if code, ok := teams.HTTPStatus(err); ok {
			c.JSON(code, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "An internal error occurred."})
		return
	}

	c.JSON(http.StatusCreated, gin.H{
		"service_account": mapServiceAccountToDTO(sa),
		"message":         "Service account created successfully",
	})
}

// ServiceAccounts is the serviceAccounts GraphQL query.
func (h *ServiceAccountHandler) ServiceAccounts(ctx context.Context, companyID string) (gin.H, error) {
	sas, err := h.serviceAccountService.ListServiceAccounts(ctx, companyID)
	if err != nil {
		return nil, readError(http.StatusInternalServerError, "An internal error occurred.")
	}

	dtos := make([]*dto.ServiceAccount, len(sas))
	for i, sa := range sas {
		dtos[i] = mapServiceAccountToDTO(sa)
	}
	return gin.H{"service_accounts": dtos}, nil
}

// UpdateServiceAccount - PUT /api/service-accounts/:id
func (h *ServiceAccountHandler) UpdateServiceAccount(c *gin.Context) {
	companyID := c.GetString("companyID")
	id := c.Param("id")

	var req dto.UpdateServiceAccountRequest
	if !bindJSON(c, &req) {
		return
	}
	if err := req.Validate(); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request"})
		return
	}

	sa, err := h.serviceAccountService.UpdateServiceAccount(sharedauth.ContextFromGin(c), id, companyID, &domain.UpdateServiceAccountCmd{
		Name:        req.Name,
		Description: req.Description,
		IsActive:    req.IsActive,
		TeamID:      req.TeamID,
	})
	if err != nil {
		if de := serror.GetDomainError(err); de != nil {
			c.JSON(de.Code, gin.H{"error": de.Message})
			return
		}
		if code, ok := teams.HTTPStatus(err); ok {
			c.JSON(code, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "An internal error occurred."})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"service_account": mapServiceAccountToDTO(sa),
		"message":         "Service account updated successfully",
	})
}

// DeleteServiceAccount - DELETE /api/service-accounts/:id
func (h *ServiceAccountHandler) DeleteServiceAccount(c *gin.Context) {
	companyID := c.GetString("companyID")
	id := c.Param("id")

	if err := h.serviceAccountService.DeleteServiceAccount(sharedauth.ContextFromGin(c), id, companyID); err != nil {
		if de := serror.GetDomainError(err); de != nil {
			c.JSON(de.Code, gin.H{"error": de.Message})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "An internal error occurred."})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"message": "Service account deleted successfully",
	})
}

func mapServiceAccountToDTO(sa *domain.ServiceAccount) *dto.ServiceAccount {
	if sa == nil {
		return nil
	}
	return &dto.ServiceAccount{
		ID:          sa.ID,
		CompanyID:   sa.CompanyID,
		TeamID:      sa.TeamID,
		Name:        sa.Name,
		Description: sa.Description,
		IsActive:    sa.IsActive,
		CreatedBy:   sa.CreatedBy,
		LastUsedAt:  sa.LastUsedAt,
		CreatedAt:   sa.CreatedAt,
		UpdatedAt:   sa.UpdatedAt,
	}
}
