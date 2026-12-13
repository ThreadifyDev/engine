package auth

import (
	"context"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
)

const (
	maxAuthorizationHeaderLength = 8192
	minBearerTokenLength         = 1
	maxBearerTokenLength         = 8192
)

var (
	ErrMissingAuthHeader = errors.New("authorization header required")

	ErrInvalidAuthFormat = errors.New("invalid authorization header format. Expected: Bearer <token>")

	ErrInvalidToken = errors.New("invalid token format")
)

func ExtractBearerToken(authHeader string) (string, error) {
	if authHeader == "" {
		return "", ErrMissingAuthHeader
	}
	if len(authHeader) > maxAuthorizationHeaderLength {
		return "", ErrInvalidAuthFormat
	}

	parts := strings.Fields(authHeader)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return "", ErrInvalidAuthFormat
	}

	token := parts[1]
	if err := validateBearerTokenValue(token); err != nil {
		return "", err
	}
	return token, nil
}

func validateBearerTokenValue(token string) error {
	if len(token) < minBearerTokenLength || len(token) > maxBearerTokenLength {
		return ErrInvalidToken
	}
	if !utf8.ValidString(token) {
		return ErrInvalidToken
	}
	for _, r := range token {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return ErrInvalidToken
		}
	}
	return nil
}

func SetGinContextFromClaims(c *gin.Context, claims *TokenClaims) {
	// Service sessions retain their principal type for management RBAC.
	if claims.PrincipalType == "service_account" {
		c.Set("serviceAccountID", claims.UserID)
	} else {
		c.Set(CtxUserID, claims.UserID)
	}
	c.Set(CtxAuthUserID, claims.AuthUserID) // Auth subject ID (for RBAC)
	c.Set(CtxCompanyID, claims.CompanyID)
	c.Set(CtxEmail, claims.Email)
	c.Set(CtxRoles, claims.Roles)
	seesAll := SeesAllTeams(claims.Roles)
	claims.SeesAllTeams = seesAll
	c.Set(CtxTeamID, claims.TeamID)
	c.Set(CtxIsDefaultTeam, claims.IsDefaultTeam)
	c.Set(CtxSeesAllTeams, seesAll)
	c.Set(CtxAuthSub, claims.Sub)
	c.Set(CtxClaims, claims)
}

// canonicalGinContextKeys are the auth and team keys copied from Gin context
// into standard Go request contexts for downstream handlers, services, and GraphQL.
var canonicalGinContextKeys = []string{
	CtxUserID,
	CtxCompanyID,
	CtxRoles,
	CtxAuthUserID,
	CtxEmail,
	CtxAuthSub,
	CtxClaims,
	CtxOAuthAccess,
	CtxSessionAuth,
	CtxTeamID,
	CtxIsDefaultTeam,
	CtxSeesAllTeams,
}

// ContextFromGin copies all canonical auth and team values from Gin's key map
// into c.Request.Context() so services and repositories read one consistent context.
func ContextFromGin(c *gin.Context) context.Context {
	ctx := c.Request.Context()
	for _, key := range canonicalGinContextKeys {
		if v, ok := c.Get(key); ok {
			ctx = context.WithValue(ctx, key, v)
		}
	}
	return ctx
}

// AttachRequestContext replaces c.Request with one carrying ContextFromGin(c).
func AttachRequestContext(c *gin.Context) {
	c.Request = c.Request.WithContext(ContextFromGin(c))
}
