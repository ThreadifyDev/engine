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
	"threadify-go/shared/rbac"

	"errors"

	"github.com/gin-gonic/gin"
)

type UserHandler struct {
	userService ports.UserService
}

func NewUserHandler(userService ports.UserService) *UserHandler {
	return &UserHandler{
		userService: userService,
	}
}

// Profile is the userProfile GraphQL query for a person.
func (h *UserHandler) Profile(ctx context.Context, userID, companyID string, minimal bool) (any, error) {
	if userID == "" || companyID == "" {
		return nil, readError(http.StatusUnauthorized, "Unauthorized")
	}
	result, err := h.userService.GetProfile(ctx, userID, companyID)
	if err != nil {
		if de := serror.GetDomainError(err); de != nil {
			return nil, readError(de.Code, de.Message)
		}
		return nil, readError(http.StatusInternalServerError, "An internal error occurred.")
	}
	return mapUserProfileToDTO(result, minimal), nil
}

func (h *UserHandler) UpdateProfile(c *gin.Context) {
	userCtx := getUserAndCompanyID(c)
	if userCtx == nil {
		return
	}

	var req dto.UpdateProfileRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request body"})
		return
	}

	if err := validation.ValidateUpdateProfileRequest(&req); err != nil {
		writeProfileValidationError(c, err)
		return
	}

	if hasCompanyProfileFields(&req) && !hasCompanyUpdatePermission(c) {
		c.JSON(http.StatusForbidden, gin.H{"error": "Insufficient permissions", "required": "company.update"})
		return
	}
	user, err := h.userService.UpdateProfile(c.Request.Context(), userCtx.UserID, userCtx.CompanyID, &domain.UpdateProfileCmd{
		FullName:            &req.FullName,
		JobRole:             &req.JobRole,
		Industry:            &req.Industry,
		CompanySize:         &req.CompanySize,
		UseCase:             &req.UseCase,
		CompanyName:         &req.CompanyName,
		ThreadRetentionDays: req.ThreadRetentionDays,
	})
	if err != nil {
		writeServiceError(c, err)
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"message": "Profile updated successfully",
		"user":    mapUserToDTO(user),
	})
}

func writeProfileValidationError(c *gin.Context, err error) {
	var vErr *validation.RequestValidationError
	if errors.As(err, &vErr) {
		c.JSON(http.StatusBadRequest, gin.H{
			"error":    vErr.FirstMessage(),
			"problems": vErr.Problems(),
		})
		return
	}
	c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request"})
}

func hasCompanyProfileFields(req *dto.UpdateProfileRequest) bool {
	return req.Industry != "" || req.CompanySize != "" || req.UseCase != "" || req.CompanyName != "" || req.ThreadRetentionDays != nil
}

func hasCompanyUpdatePermission(c *gin.Context) bool {
	raw, _ := c.Get(sharedauth.CtxRoles)
	roles, _ := raw.([]string)
	loader := rbac.DefaultEmbeddedLoader()
	return loader != nil && loader.HasPermission(roles, "company.update")
}

func writeServiceError(c *gin.Context, err error) {
	if de := serror.GetDomainError(err); de != nil {
		c.JSON(de.Code, gin.H{"error": de.Message})
		return
	}
	c.JSON(http.StatusInternalServerError, gin.H{"error": "An internal error occurred."})
}

func (h *UserHandler) MarkInstrumentationDone(c *gin.Context) {
	userID, ok := getUserID(c)
	if !ok {
		return
	}

	user, err := h.userService.MarkInstrumentationDone(c.Request.Context(), userID)
	if err != nil {
		if de := serror.GetDomainError(err); de != nil {
			c.JSON(de.Code, gin.H{"error": de.Message})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "An internal error occurred."})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"message": "Instrumentation status updated",
		"user":    mapUserToDTO(user),
	})
}

func mapUserProfileToDTO(result *domain.UserProfile, minimal bool) gin.H {
	user := mapUserToDTO(result.User)
	company := result.Company

	detailsCompleted := company.Industry != nil || company.Size != nil || company.UseCase != nil

	if minimal {
		return gin.H{
			"user": user,
			"company": gin.H{
				"details_completed": detailsCompleted,
			},
		}
	}

	return gin.H{
		"user": user,
		"company": gin.H{
			"details_completed":     detailsCompleted,
			"name":                  company.Name,
			"industry":              stringPtrToString(company.Industry),
			"company_size":          stringPtrToString(company.Size),
			"use_case":              stringPtrToString(company.UseCase),
			"thread_retention_days": company.ThreadRetentionDays,
		},
	}
}

func mapUserToDTO(user *domain.User) *dto.User {
	if user == nil {
		return nil
	}
	return &dto.User{
		ID:                       user.ID,
		Email:                    user.Email,
		FullName:                 user.FullName,
		JobRole:                  user.JobRole,
		EmailVerified:            user.EmailVerified,
		OnboardingCompleted:      user.OnboardingCompleted,
		FirstInstrumentationDone: user.FirstInstrumentationDone,
		LastLoginAt:              user.LastLoginAt,
	}
}

func stringPtrToString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func getUserID(c *gin.Context) (string, bool) {
	userID, exists := c.Get(sharedauth.CtxUserID)
	if !exists {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return "", false
	}
	return userID.(string), true
}

type userContext struct {
	UserID    string
	CompanyID string
}

func getUserAndCompanyID(c *gin.Context) *userContext {
	userID, exists := c.Get(sharedauth.CtxUserID)
	if !exists {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return nil
	}
	companyID, exists := c.Get(sharedauth.CtxCompanyID)
	if !exists {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return nil
	}
	return &userContext{UserID: userID.(string), CompanyID: companyID.(string)}
}
