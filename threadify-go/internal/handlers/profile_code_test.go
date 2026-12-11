package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/99designs/gqlgen/graphql/handler"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	sharedauth "threadify-go/shared/auth"
	"threadify-go/shared/rbac"

	gqlresolver "github.com/threadify/engine/internal/graphql"
	"github.com/threadify/engine/internal/graphql/generated"
	"github.com/threadify/engine/internal/middleware"
	"github.com/threadify/engine/internal/service"
)

func setupProfileCodeTestRouter(t *testing.T, roles []string) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)

	loader, err := rbac.NewEmbeddedLoader()
	require.NoError(t, err)

	svc := service.NewProfileCodeService(nil, nil, nil, zap.NewNop())
	h := NewProfileCodeHandler(svc, zap.NewNop())

	resolver := &gqlresolver.Resolver{}
	resolver.SetProfileCode(svc, loader)
	gql := handler.NewDefaultServer(generated.NewExecutableSchema(generated.Config{Resolvers: resolver}))

	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set(sharedauth.CtxUserID, "user-1")
		c.Set(sharedauth.CtxCompanyID, "co-1")
		c.Set(sharedauth.CtxRoles, roles)
		c.Set(sharedauth.CtxTeamID, "team-1")
		sharedauth.AttachRequestContext(c)
		c.Next()
	})

	writeGuard := middleware.RulebookRBACMiddleware(loader, "entity_profile_type.update")
	r.POST("/v1/profiles/sync", writeGuard, h.SyncProfile)
	r.POST("/v1/profiles/:slug/versions/:version/status", writeGuard, h.TransitionStatus)
	r.POST("/graphql", func(c *gin.Context) {
		gql.ServeHTTP(c.Writer, c.Request.WithContext(sharedauth.ContextFromGin(c)))
	})
	return r
}

func doJSONRequest(t *testing.T, r *gin.Engine, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if s, ok := body.(string); ok {
		buf.WriteString(s)
	} else if body != nil {
		require.NoError(t, json.NewEncoder(&buf).Encode(body))
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestProfileCodeHandler_SyncAndStatusValidationAndRBAC(t *testing.T) {
	memberRouter := setupProfileCodeTestRouter(t, []string{"member"})

	// Invalid JSON on sync -> 400.
	w := doJSONRequest(t, memberRouter, http.MethodPost, "/v1/profiles/sync", "{not-json")
	require.Equal(t, http.StatusBadRequest, w.Code)

	// Missing compiled JS -> 400.
	w = doJSONRequest(t, memberRouter, http.MethodPost, "/v1/profiles/sync", map[string]any{"source": "// empty"})
	require.Equal(t, http.StatusBadRequest, w.Code)

	// Invalid profile definition -> 400.
	w = doJSONRequest(t, memberRouter, http.MethodPost, "/v1/profiles/sync", map[string]any{
		"source":   "bad",
		"compiled": `const { profile } = require("@threadify/profiles"); module.exports = profile("BAD SLUG", { name: "X", refs: ["id"] });`,
	})
	require.Equal(t, http.StatusBadRequest, w.Code)
	require.Contains(t, w.Body.String(), "Invalid profile definition")

	// Status transition: invalid version param -> 400.
	w = doJSONRequest(t, memberRouter, http.MethodPost, "/v1/profiles/customers/versions/0/status", map[string]any{"status": "live"})
	require.Equal(t, http.StatusBadRequest, w.Code)
	w = doJSONRequest(t, memberRouter, http.MethodPost, "/v1/profiles/customers/versions/abc/status", map[string]any{"status": "live"})
	require.Equal(t, http.StatusBadRequest, w.Code)

	// Status transition: invalid JSON -> 400.
	w = doJSONRequest(t, memberRouter, http.MethodPost, "/v1/profiles/customers/versions/1/status", "{bad")
	require.Equal(t, http.StatusBadRequest, w.Code)

	// Status transition: unsupported status -> 400.
	w = doJSONRequest(t, memberRouter, http.MethodPost, "/v1/profiles/customers/versions/1/status", map[string]any{"status": "testing"})
	require.Equal(t, http.StatusBadRequest, w.Code)

	// Viewer lacks entity_profile_type.update -> 403 on both write endpoints.
	viewerRouter := setupProfileCodeTestRouter(t, []string{"viewer"})
	w = doJSONRequest(t, viewerRouter, http.MethodPost, "/v1/profiles/sync", map[string]any{"compiled": "x"})
	require.Equal(t, http.StatusForbidden, w.Code)
	w = doJSONRequest(t, viewerRouter, http.MethodPost, "/v1/profiles/customers/versions/1/status", map[string]any{"status": "live"})
	require.Equal(t, http.StatusForbidden, w.Code)
}

func TestProfileCodeGraphQL_ProfilesSdkAndPermissions(t *testing.T) {
	type gqlResp struct {
		Data   map[string]json.RawMessage `json:"data"`
		Errors []struct {
			Message    string         `json:"message"`
			Extensions map[string]any `json:"extensions"`
		} `json:"errors"`
	}
	runGQL := func(r *gin.Engine, q string, vars map[string]any) gqlResp {
		w := doJSONRequest(t, r, http.MethodPost, "/graphql", map[string]any{"query": q, "variables": vars})
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var resp gqlResp
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		return resp
	}

	// Viewer has entity_profile_type.read -> profilesSdk succeeds and returns @threadify/profiles types.
	viewerRouter := setupProfileCodeTestRouter(t, []string{"viewer"})
	res := runGQL(viewerRouter, `query ProfilesSdk { profilesSdk { etag types } }`, nil)
	require.Empty(t, res.Errors)
	var sdk struct {
		Etag  string `json:"etag"`
		Types string `json:"types"`
	}
	require.NoError(t, json.Unmarshal(res.Data["profilesSdk"], &sdk))
	require.NotEmpty(t, sdk.Etag)
	require.Contains(t, sdk.Types, `declare module "@threadify/profiles"`)

	// profileTest validates compiled input and range cleanly via GraphQL.
	res = runGQL(viewerRouter, `query ProfileTest($input: ProfileTestInput!) {
		profileTest(input: $input) {
			slug name refs range liveVersion
			entitiesMatched existingProfiles wouldCreateProfiles
			metrics { key label unit sql explainOk explainError }
			entities {
				refValue profileId existsInLive name
				metrics { key label value liveValue changed error }
			}
			overviewValid warnings
		}
	}`, map[string]any{
		"input": map[string]any{
			"compiled": `const { profile, query, agg } = require("@threadify/profiles");
module.exports = profile("customers", {
  name: "Customers",
  refs: ["customer_id"],
  metrics: { total: { label: "Total", query: query.threads().select({ value: agg.count() }) } },
});`,
			"range": "invalid",
		},
	})
	require.Len(t, res.Errors, 1)
	require.Contains(t, res.Errors[0].Message, "range must be 7d, 30d, or 90d")

	// Role without entity_profile_type.read is denied with 403.
	noPermRouter := setupProfileCodeTestRouter(t, []string{"unknown_role"})
	res = runGQL(noPermRouter, `query ProfilesSdk { profilesSdk { etag types } }`, nil)
	require.Len(t, res.Errors, 1)
	require.Contains(t, res.Errors[0].Message, "Insufficient permissions")

	res = runGQL(noPermRouter, `query ProfileDefinitions($search: String, $team: String, $limit: Int, $offset: Int) {
		profileDefinitions(search: $search, team: $team, limit: $limit, offset: $offset) {
			totalCount
			items {
				id slug name description refs status latestVersion liveVersion
				team { id name slug }
				createdAt updatedAt
			}
		}
	}`, map[string]any{"limit": 10, "offset": 0})
	require.Len(t, res.Errors, 1)
	require.Contains(t, res.Errors[0].Message, "Insufficient permissions")

	res = runGQL(noPermRouter, `query ProfileDefinition($slug: String!, $version: Int, $status: String) {
		profileDefinition(slug: $slug, version: $version, status: $status) {
			profile {
				id slug name description refs status latestVersion liveVersion
				team { id name slug }
				createdAt updatedAt
			}
			version {
				id slug version status origin gitCommit source compiled contentHash refs
				metrics { key label unit queryAst }
				overview createdAt createdBy publishedAt publishedBy
			}
		}
	}`, map[string]any{"slug": "customers"})
	require.Len(t, res.Errors, 1)
	require.Contains(t, res.Errors[0].Message, "Insufficient permissions")

	res = runGQL(noPermRouter, `query ProfileVersions($slug: String!) {
		profileVersions(slug: $slug) {
			profile {
				id slug name description refs status latestVersion liveVersion
				team { id name slug }
				createdAt updatedAt
			}
			versions {
				id slug version status origin gitCommit contentHash refs
				metrics { key label unit queryAst }
				overview createdAt createdBy publishedAt publishedBy
			}
		}
	}`, map[string]any{"slug": "customers"})
	require.Len(t, res.Errors, 1)
	require.Contains(t, res.Errors[0].Message, "Insufficient permissions")

	// Unauthenticated request on REST sync -> 401.
	unauthRouter := gin.New()
	svc := service.NewProfileCodeService(nil, nil, nil, zap.NewNop())
	h := NewProfileCodeHandler(svc, zap.NewNop())
	unauthRouter.POST("/v1/profiles/sync", h.SyncProfile)
	w := doJSONRequest(t, unauthRouter, http.MethodPost, "/v1/profiles/sync", map[string]any{"compiled": "x"})
	require.Equal(t, http.StatusUnauthorized, w.Code)

	// Unauthenticated GraphQL request -> authentication required error.
	resolver := &gqlresolver.Resolver{}
	resolver.SetProfileCode(svc, nil)
	gql := handler.NewDefaultServer(generated.NewExecutableSchema(generated.Config{Resolvers: resolver}))
	unauthGQL := gin.New()
	unauthGQL.POST("/graphql", func(c *gin.Context) {
		gql.ServeHTTP(c.Writer, c.Request.WithContext(context.Background()))
	})
	res = runGQL(unauthGQL, `query ProfilesSdk { profilesSdk { etag types } }`, nil)
	require.Len(t, res.Errors, 1)
	require.Contains(t, res.Errors[0].Message, "authentication required")
}
