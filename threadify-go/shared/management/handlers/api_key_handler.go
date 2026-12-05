package handlers

import (
	"context"
	"net/http"
	sharedauth "threadify-go/shared/auth"
	serror "threadify-go/shared/errors"
	"threadify-go/shared/management/domain"
	"threadify-go/shared/management/dto"
	"threadify-go/shared/management/ports"
	"threadify-go/shared/management/validation"
	"threadify-go/shared/teams"

	"github.com/gin-gonic/gin"
)

type APIKeyHandler struct {
	apiKeyService ports.APIKeyService
}

func NewAPIKeyHandler(apiKeyService ports.APIKeyService) *APIKeyHandler {
	return &APIKeyHandler{
		apiKeyService: apiKeyService,
	}
}

func (h *APIKeyHandler) CreateAPIKey(c *gin.Context) {
	userID, exists := ctxString(c, sharedauth.CtxUserID)
	if !exists {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return
	}
	companyID, exists := ctxString(c, sharedauth.CtxCompanyID)
	if !exists {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return
	}

	var req dto.CreateAPIKeyRequest
	if !bindJSON(c, &req) {
		return
	}

	if err := validation.ValidateCreateAPIKeyRequest(&req); err != nil {
		respondValidationError(c, err)
		return
	}

	response, err := h.apiKeyService.CreateAPIKey(sharedauth.ContextFromGin(c), userID, companyID, &domain.CreateAPIKeyCmd{
		Name:                 req.Name,
		ExpiresIn:            req.ExpiresIn,
		ExpiresAt:            req.ExpiresAt,
		ServiceAccountID:     req.ServiceAccountID,
		CreateServiceAccount: req.CreateServiceAccount,
		ServiceAccountRole:   req.ServiceAccountRole,
		TeamID:               req.TeamID,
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

	c.JSON(http.StatusCreated, &dto.CreateAPIKeyResponse{
		Key:       response.Key,
		KeyPrefix: response.KeyPrefix,
		APIKey:    mapAPIKeyToDTO(response.APIKey),
	})
}

// APIKeys is the apiKeys GraphQL query.
func (h *APIKeyHandler) APIKeys(ctx context.Context, companyID string) (gin.H, error) {
	if companyID == "" {
		return nil, readError(http.StatusUnauthorized, "Unauthorized")
	}
	keys, err := h.apiKeyService.ListAPIKeys(ctx, companyID)
	if err != nil {
		if de := serror.GetDomainError(err); de != nil {
			return nil, readError(de.Code, de.Message)
		}
		return nil, readError(http.StatusInternalServerError, "Failed to fetch API keys")
	}

	dtos := make([]*dto.APIKeyInfo, len(keys))
	for i, k := range keys {
		dtos[i] = mapAPIKeyToDTO(k)
	}
	return gin.H{"api_keys": dtos}, nil
}

func mapAPIKeyToDTO(k *domain.APIKey) *dto.APIKeyInfo {
	if k == nil {
		return nil
	}
	return &dto.APIKeyInfo{
		ID:               k.ID,
		CreatedAt:        k.CreatedAt,
		CompanyID:        k.CompanyID,
		KeyPrefix:        k.KeyPrefix,
		Name:             k.Name,
		UserID:           k.UserID,
		ServiceAccountID: k.ServiceAccountID,
		LastUsedAt:       k.LastUsedAt,
		ExpiresAt:        k.ExpiresAt,
		RevokedAt:        k.RevokedAt,
	}
}

func (h *APIKeyHandler) RevokeAPIKey(c *gin.Context) {
	companyID, exists := ctxString(c, sharedauth.CtxCompanyID)
	if !exists {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return
	}
	keyID := c.Param("id")

	if keyID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "API key ID is required"})
		return
	}

	err := h.apiKeyService.RevokeAPIKey(sharedauth.ContextFromGin(c), keyID, companyID)
	if err != nil {
		if de := serror.GetDomainError(err); de != nil {
			c.JSON(de.Code, gin.H{"error": de.Message})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "An internal error occurred."})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"message": "API key revoked successfully",
	})
}
