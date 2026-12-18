package middleware

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/parser"
	"threadify-go/shared/registry"

	sharedauth "threadify-go/shared/auth"

	"github.com/gin-gonic/gin"
	"github.com/threadify/engine/internal/domain"
)

type AuthMode int

const (
	AuthAPIKey AuthMode = 1 << iota
	AuthJWT
	AuthDual = AuthAPIKey | AuthJWT
)

func (m AuthMode) has(flag AuthMode) bool { return m&flag != 0 }

func AuthMiddleware(authSvc domain.AuthService, mode AuthMode) gin.HandlerFunc {
	return func(c *gin.Context) {
		if mode.has(AuthAPIKey) {
			if apiKey := c.GetHeader("X-API-Key"); apiKey != "" {
				authenticateAPIKey(c, authSvc, apiKey)
				return
			}
		}

		if mode.has(AuthJWT) {
			if authHeader := c.GetHeader("Authorization"); authHeader != "" {
				authenticateBearer(c, authSvc, authHeader)
				return
			}
		}

		abort(c, unauthorizedMessage(mode))
	}
}

func authenticateAPIKey(c *gin.Context, authSvc domain.AuthService, apiKey string) {
	userInfo, err := authSvc.ValidateApiKey(apiKey)
	if err != nil {
		abort(c, "invalid API key")
		return
	}
	if err := registry.Default().CheckCompany(userInfo.CompanyID); err != nil {
		abort(c, err.Error())
		return
	}
	setAPIKeyContext(c, userInfo)
	c.Next()
}

func authenticateBearer(c *gin.Context, authSvc domain.AuthService, authHeader string) {
	token, err := sharedauth.ExtractBearerToken(authHeader)
	if err != nil {
		abort(c, err.Error())
		return
	}

	claims, err := authSvc.VerifyToken(c.Request.Context(), token)
	if err != nil {
		abort(c, err.Error())
		return
	}

	hydrateSessionRoles(c, authSvc, claims)

	if claims.OAuthAccess && !authorizeOAuthAccess(c, claims) {
		return
	}

	if err := registry.Default().CheckCompany(claims.CompanyID); err != nil {
		abort(c, err.Error())
		return
	}
	sharedauth.SetGinContextFromClaims(c, claims)
	if !claims.OAuthAccess {
		c.Set(sharedauth.CtxSessionAuth, true)
	}
	// Engine thread operations address both human and service principals by owner ID.
	c.Set(sharedauth.CtxUserID, claims.UserID)
	sharedauth.AttachRequestContext(c)
	c.Next()
}

func hydrateSessionRoles(c *gin.Context, authSvc domain.AuthService, claims *sharedauth.TokenClaims) {
	if sharedauth.BrowserSessionsEnabled() {
		return
	}
	if dbRoles, err := authSvc.GetUserRoles(c.Request.Context(), claims.UserID, "user", claims.ExpiresAt); err == nil && len(dbRoles) > 0 {
		claims.Roles = dbRoles
	}
}

func authorizeOAuthAccess(c *gin.Context, claims *sharedauth.TokenClaims) bool {
	path := c.FullPath()
	permission := oauthRoutePermission(c.Request.Method, path, claims)
	if permission == "" {
		abort(c, "OAuth scope does not permit this route")
		return false
	}
	if !sharedauth.OAuthCanUse(c.Request.Context(), claims, permission) {
		abort(c, "OAuth scope denied")
		return false
	}
	if path == "/graphql" && !oauthGraphQLQueriesOnly(c.Request) {
		abort(c, "OAuth GraphQL access permits queries only")
		return false
	}
	c.Set(sharedauth.CtxOAuthAccess, true)
	return true
}

func oauthRoutePermission(method, path string, claims *sharedauth.TokenClaims) string {
	allowedRoute := path == "/mcp" || path == "/mcp/" || (method == http.MethodPost && path == "/graphql")
	if allowedRoute && hasOAuthScope(claims, "query.execution.read") {
		return "query.execution.read"
	}
	return ""
}

func hasOAuthScope(claims *sharedauth.TokenClaims, required string) bool {
	for _, scope := range claims.OAuthScopes {
		if scope == required {
			return true
		}
	}
	return false
}

// GraphQLQueriesOnly reports whether query parses as a non-empty GraphQL
// document containing only query operations (no mutations or subscriptions).
func GraphQLQueriesOnly(query string) bool {
	if strings.TrimSpace(query) == "" {
		return false
	}
	document, err := parser.ParseQuery(&ast.Source{Input: query})
	if err != nil || len(document.Operations) == 0 {
		return false
	}
	for _, operation := range document.Operations {
		if operation.Operation != ast.Query {
			return false
		}
	}
	return true
}

// OAuth GraphQL access is limited to query operations, including when a document
// contains several named operations. Restore the body for the GraphQL handler.
func oauthGraphQLQueriesOnly(r *http.Request) bool {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20+1))
	if err != nil || len(body) > 1<<20 {
		return false
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	var input struct {
		Query string `json:"query"`
	}
	if json.Unmarshal(body, &input) != nil {
		return false
	}
	return GraphQLQueriesOnly(input.Query)
}

func abort(c *gin.Context, msg string) {
	if resource := c.GetString("oauth_resource_metadata"); resource != "" {
		c.Header("WWW-Authenticate", `Bearer resource_metadata="`+resource+`", scope="query.execution.read"`)
	}
	c.JSON(http.StatusUnauthorized, gin.H{"error": msg})
	c.Abort()
}

func unauthorizedMessage(mode AuthMode) string {
	switch mode {
	case AuthAPIKey:
		return "X-API-Key header required"
	case AuthJWT:
		return "Authorization header required"
	default:
		return "either X-API-Key or Authorization header required"
	}
}

func setAPIKeyContext(c *gin.Context, userInfo *domain.UserInfo) {
	roles := userInfo.Roles
	if len(roles) == 0 && userInfo.Role != "" {
		roles = []string{userInfo.Role}
	}
	c.Set(sharedauth.CtxUserID, userInfo.OwnerID)
	c.Set(sharedauth.CtxCompanyID, userInfo.CompanyID)
	c.Set(sharedauth.CtxRoles, roles)
	c.Set(sharedauth.CtxTeamID, userInfo.TeamID)
	c.Set(sharedauth.CtxIsDefaultTeam, userInfo.IsDefaultTeam)
	c.Set(sharedauth.CtxSeesAllTeams, sharedauth.SeesAllTeams(roles))
	if userInfo.Claims != nil {
		c.Set(sharedauth.CtxClaims, userInfo.Claims)
	}
	sharedauth.AttachRequestContext(c)
}
