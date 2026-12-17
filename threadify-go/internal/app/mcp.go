package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	sharedauth "threadify-go/shared/auth"

	"github.com/gin-gonic/gin"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/threadify/engine/internal/config"
	"github.com/threadify/engine/internal/graphql"
	"go.uber.org/zap"
)

type contextKeyAPIKey struct{}
type contextKeyBearer struct{}

func pullContextAuthMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		apiKey := c.GetHeader("X-API-Key")
		ctx := sharedauth.ContextFromGin(c)
		ctx = context.WithValue(ctx, contextKeyAPIKey{}, apiKey)
		ctx = context.WithValue(ctx, contextKeyBearer{}, c.GetHeader("Authorization"))
		c.Request = c.Request.WithContext(ctx)
		c.Next()
	}
}

// mcpInitializePatchMiddleware patches incoming JSON-RPC initialize requests
// that lack required params, making the server compatible with clients that
// send minimal or empty initialize payloads.
func mcpInitializePatchMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Method != http.MethodPost {
			c.Next()
			return
		}

		body, err := io.ReadAll(c.Request.Body)
		if err != nil {
			c.Next()
			return
		}
		c.Request.Body.Close()

		var msg map[string]json.RawMessage
		if err := json.Unmarshal(body, &msg); err != nil {
			// Not JSON-RPC; pass through unchanged.
			c.Request.Body = io.NopCloser(bytes.NewReader(body))
			c.Next()
			return
		}

		method, _ := msg["method"]
		if string(method) == `"initialize"` {
			params, hasParams := msg["params"]
			if !hasParams || string(params) == "null" || string(params) == "{}" {
				msg["params"] = json.RawMessage(`{
					"protocolVersion": "2024-11-05",
					"capabilities": {},
					"clientInfo": {"name":"client","version":"1.0.0"}
				}`)
				patched, _ := json.Marshal(msg)
				body = patched
			}
		}

		c.Request.Body = io.NopCloser(bytes.NewReader(body))
		c.Request.ContentLength = int64(len(body))
		c.Next()
	}
}

func graphQLTextResult(body []byte) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: string(body)},
		},
	}
}

func graphQLQueryDirect(ctx context.Context, direct http.Handler, reqBody []byte) (*mcp.CallToolResult, any, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "/graphql", bytes.NewReader(reqBody))
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	direct.ServeHTTP(rec, req)
	body := rec.Body.Bytes()
	if rec.Code >= 400 {
		return nil, nil, fmt.Errorf("GraphQL error (status %d): %s", rec.Code, string(body))
	}
	return graphQLTextResult(body), nil, nil
}

func applyGraphQLAuthHeaders(ctx context.Context, req *http.Request) {
	apiKey := ""
	if ginCtx, ok := ctx.Value("ginContext").(*gin.Context); ok && ginCtx != nil {
		apiKey = ginCtx.GetHeader("X-API-Key")
	}
	if apiKey == "" {
		apiKey, _ = ctx.Value(contextKeyAPIKey{}).(string)
	}
	if apiKey != "" {
		req.Header.Set("X-API-Key", apiKey)
		return
	}
	if bearer, _ := ctx.Value(contextKeyBearer{}).(string); bearer != "" {
		req.Header.Set("Authorization", bearer)
	}
}

func graphQLQuery(ctx context.Context, apiPort int, direct http.Handler, query string, variables map[string]interface{}) (*mcp.CallToolResult, any, error) {
	reqBody, err := json.Marshal(map[string]interface{}{
		"query":     query,
		"variables": variables,
	})
	if err != nil {
		return nil, nil, err
	}
	if direct != nil {
		return graphQLQueryDirect(ctx, direct, reqBody)
	}

	req, err := http.NewRequestWithContext(
		ctx, "POST",
		fmt.Sprintf("http://localhost:%d/graphql", apiPort),
		bytes.NewReader(reqBody),
	)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	applyGraphQLAuthHeaders(ctx, req)

	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, nil, fmt.Errorf("GraphQL error (status %d): %s", resp.StatusCode, string(body))
	}
	return graphQLTextResult(body), nil, nil
}

func clampMCPLimit(limit int) int {
	if limit <= 0 {
		return 50
	}
	if limit > 100 {
		return 100
	}
	return limit
}

func setIfNonEmpty(vars map[string]interface{}, key, val string) {
	if val != "" {
		vars[key] = val
	}
}

func registerMCPEntityProfileTool(mcpSrv *mcp.Server, port int, direct http.Handler) {
	type GetEntityProfileArgs struct {
		RefKey string `json:"refKey" jsonschema_description:"REQUIRED: The customer/partner identifier (e.g., 'CUST-4981', 'user_123'). Use this alongside 'type'."`
		Type   string `json:"type" jsonschema_description:"REQUIRED: The profile type (e.g., 'Customer profile', 'Partner'). Use this alongside 'refKey'."`
		Range  string `json:"range,omitempty" jsonschema_description:"Optional. Time range for computed metrics. Allowed: '7d', '30d', '90d'. Defaults to '7d'."`
	}
	mcp.AddTool(mcpSrv, &mcp.Tool{
		Name:        "get_entity_profile",
		Description: "Get full entity profile including computed metrics, health score, and delivery intelligence",
	}, func(ctx context.Context, req *mcp.CallToolRequest, args GetEntityProfileArgs) (*mcp.CallToolResult, any, error) {
		vars := map[string]interface{}{}
		setIfNonEmpty(vars, "refKey", args.RefKey)
		setIfNonEmpty(vars, "type", args.Type)
		setIfNonEmpty(vars, "range", args.Range)
		return graphQLQuery(ctx, port, direct,
			`query ($refKey: String, $type: String, $range: String) {
				entityProfile(refKey: $refKey, type: $type) {
					id refKey name createdAt lastActiveAt
					metrics { totalDeliveries completedSuccessfully validationViolations deliveryHealthScore prevDeliveryHealthScore healthTrendSlope averageDeliveryTimeMs }
					computedMetrics(range: $range)
				}
			}`,
			vars,
		)
	})
}

func registerMCPSearchThreadsTool(mcpSrv *mcp.Server, port int, direct http.Handler) {
	type SearchThreadsArgs struct {
		RulebookName    string   `json:"rulebookName,omitempty" jsonschema_description:"Filter by rulebook name"`
		Status          string   `json:"status,omitempty" jsonschema_description:"Filter by status: ACTIVE, COMPLETED, FAILED"`
		Actor           string   `json:"actor,omitempty" jsonschema_description:"Filter by actor"`
		Tags            []string `json:"tags,omitempty" jsonschema_description:"Filter by tags"`
		StartedAfter    string   `json:"startedAfter,omitempty" jsonschema_description:"ISO8601 timestamp"`
		CompletedBefore string   `json:"completedBefore,omitempty" jsonschema_description:"ISO8601 timestamp"`
		Limit           int      `json:"limit,omitempty" jsonschema_description:"Maximum number of results (default 50, max 100)"`
	}
	mcp.AddTool(mcpSrv, &mcp.Tool{
		Name:        "search_threads",
		Description: "Search threads with flexible filters (rulebook, actor, date range, tags, outcome)",
	}, func(ctx context.Context, req *mcp.CallToolRequest, args SearchThreadsArgs) (*mcp.CallToolResult, any, error) {
		vars := map[string]interface{}{"limit": clampMCPLimit(args.Limit)}
		setIfNonEmpty(vars, "rulebookName", args.RulebookName)
		setIfNonEmpty(vars, "status", args.Status)
		setIfNonEmpty(vars, "actor", args.Actor)
		if len(args.Tags) > 0 {
			vars["tags"] = args.Tags
		}
		setIfNonEmpty(vars, "startedAfter", args.StartedAfter)
		setIfNonEmpty(vars, "completedBefore", args.CompletedBefore)
		return graphQLQuery(ctx, port, direct,
			`query ($rulebookName: String, $status: String, $actor: String, $tags: [String!], $startedAfter: String, $completedBefore: String, $limit: Int) {
				threads(rulebookName: $rulebookName, status: $status, actor: $actor, tags: $tags, startedAfter: $startedAfter, completedBefore: $completedBefore, limit: $limit) {
					threads { id status rulebookName rulebookVersion startedAt completedAt error }
					totalCount
				}
			}`,
			vars,
		)
	})
}

func registerMCPGetThreadTool(mcpSrv *mcp.Server, port int, direct http.Handler) {
	type GetThreadArgs struct {
		ID string `json:"id" jsonschema_description:"The UUID of the thread"`
	}
	mcp.AddTool(mcpSrv, &mcp.Tool{
		Name:        "get_thread",
		Description: "Deep dive into a single thread. Fetches steps, history, outcomes, actors, and rulebook validations.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, args GetThreadArgs) (*mcp.CallToolResult, any, error) {
		return graphQLQuery(ctx, port, direct,
			`query ($id: ID!) { 
				thread(id: $id) { 
					id rulebookId rulebookName rulebookVersion status startedAt completedAt error refs
					steps { 
						stepName status retryCount actor actorService latestContext 
						history { status timestamp context error duration actor actorService }
					}
					notifications {
						notificationId source notificationType stepStatus validationStatus violationType severity message timestamp
					}
				} 
			}`,
			map[string]interface{}{"id": args.ID},
		)
	})
}

func registerMCPRulebookViolationsTool(mcpSrv *mcp.Server, port int, direct http.Handler) {
	type GetRulebookViolationsArgs struct {
		RulebookName  string   `json:"rulebookName,omitempty" jsonschema_description:"Filter by rulebook name"`
		RefKey        string   `json:"refKey,omitempty" jsonschema_description:"Filter by a specific reference key (e.g., 'customer_id')"`
		RefValue      string   `json:"refValue,omitempty" jsonschema_description:"Filter by a specific reference value"`
		Severity      []string `json:"severity,omitempty" jsonschema_description:"Filter by severity: 'critical', 'warning', 'info'"`
		StartedAfter  string   `json:"startedAfter,omitempty" jsonschema_description:"ISO8601 timestamp"`
		StartedBefore string   `json:"startedBefore,omitempty" jsonschema_description:"ISO8601 timestamp"`
		Limit         int      `json:"limit,omitempty" jsonschema_description:"Maximum number of results (default 50, max 100)"`
	}
	mcp.AddTool(mcpSrv, &mcp.Tool{
		Name:        "get_rulebook_violations",
		Description: "Retrieve rule violations across multiple threads, filterable by rulebook, entity, and severity",
	}, func(ctx context.Context, req *mcp.CallToolRequest, args GetRulebookViolationsArgs) (*mcp.CallToolResult, any, error) {
		vars := map[string]interface{}{"limit": clampMCPLimit(args.Limit)}
		setIfNonEmpty(vars, "rulebookName", args.RulebookName)
		setIfNonEmpty(vars, "refKey", args.RefKey)
		setIfNonEmpty(vars, "refValue", args.RefValue)
		if len(args.Severity) > 0 {
			vars["severity"] = args.Severity
		}
		setIfNonEmpty(vars, "startedAfter", args.StartedAfter)
		setIfNonEmpty(vars, "startedBefore", args.StartedBefore)
		return graphQLQuery(ctx, port, direct,
			`query ($rulebookName: String, $refKey: String, $refValue: String, $severity: [String!], $startedAfter: String, $startedBefore: String, $limit: Int) {
				rulebookViolations(rulebookName: $rulebookName, refKey: $refKey, refValue: $refValue, severity: $severity, startedAfter: $startedAfter, startedBefore: $startedBefore, limit: $limit) {
					threadId stepName source notificationType severity message details timestamp
				}
			}`,
			vars,
		)
	})
}

func registerMCPQueryTool(mcpSrv *mcp.Server, port int, direct http.Handler) {
	type GraphQLQueryArgs struct {
		Query     string                 `json:"query" jsonschema_description:"GraphQL query string (required). Use the 'graphql_schema' resource to discover available types and fields."`
		Variables map[string]interface{} `json:"variables,omitempty" jsonschema_description:"Optional query variables as a JSON object"`
	}
	mcp.AddTool(mcpSrv, &mcp.Tool{
		Name:        "query",
		Description: "Execute custom GraphQL queries for precise data retrieval. Use when specialized tools don't provide exact fields needed. Check 'graphql_schema' resource for available fields.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, args GraphQLQueryArgs) (*mcp.CallToolResult, any, error) {
		if args.Variables == nil {
			args.Variables = map[string]interface{}{}
		}
		return graphQLQuery(ctx, port, direct, args.Query, args.Variables)
	})
}

func registerMCPResourcesAndPrompts(mcpSrv *mcp.Server) {
	mcpSrv.AddResource(&mcp.Resource{
		URI:         "graphql://schema",
		Name:        "graphql_schema",
		Description: "Threadify GraphQL schema - shows all available queries for investigating business process execution. Threadify tracks distributed workflow execution step-by-step, helping debug silent failures where services succeed but downstream processes never run. Use this schema to discover how to query threads, steps, validation results, and cryptographic integrity verification.",
		MIMEType:    "application/graphql",
	}, func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		content := graphql.Schema
		return &mcp.ReadResourceResult{
			Contents: []*mcp.ResourceContents{
				{
					URI:      "graphql://schema",
					MIMEType: "application/graphql",
					Text:     string(content),
				},
			},
		}, nil
	})

	prompts := []struct {
		name, desc, resultDesc, text string
	}{
		{
			name:       "analyse_entity_delivery",
			desc:       "Synthesize a narrative summary of delivery health for a specific entity.",
			resultDesc: "Analyse Entity Delivery",
			text:       "Use the 'get_entity_profile' tool to fetch the entity's profile. Then, synthesize a narrative summary of their delivery health, pointing out top errors, success rates, and any notable trends.",
		},
		{
			name:       "investigate_thread",
			desc:       "Deep dive into a single thread to explain what happened and why it failed.",
			resultDesc: "Investigate Thread",
			text:       "Use the 'get_thread' tool to fetch the thread's execution graph. Explain what happened, which step failed, which actors were involved, and the root cause of any rule violations in plain language.",
		},
		{
			name:       "identify_delivery_failures",
			desc:       "Surface patterns across failed threads for an entity or rulebook.",
			resultDesc: "Identify Delivery Failures",
			text:       "Use the 'search_threads' tool to filter for 'FAILED' threads for the given entity or rulebook. Identify any common patterns, failing steps, or actors that appear across these failures.",
		},
	}
	for _, p := range prompts {
		p := p
		mcpSrv.AddPrompt(&mcp.Prompt{
			Name:        p.name,
			Description: p.desc,
		}, func(ctx context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
			return &mcp.GetPromptResult{
				Description: p.resultDesc,
				Messages: []*mcp.PromptMessage{
					{
						Role:    "user",
						Content: &mcp.TextContent{Text: p.text},
					},
				},
			}, nil
		})
	}
}

// Patch Accept header for clients that don't send both required types.
func mcpAcceptPatchMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Method == http.MethodPost || c.Request.Method == http.MethodGet {
			accept := c.Request.Header.Get("Accept")
			if accept != "" && accept != "*/*" {
				// Ensure both JSON and SSE are accepted.
				if !strings.Contains(accept, "application/json") || !strings.Contains(accept, "text/event-stream") {
					c.Request.Header.Set("Accept", accept+", application/json, text/event-stream")
				}
			}
		}
		c.Next()
	}
}

func mountMCPServer(r *gin.RouterGroup, cfg *config.Config, logger *zap.Logger, gqlDirect ...http.Handler) {
	mcpSrv := mcp.NewServer(
		&mcp.Implementation{Name: "threadify", Version: "1.0.0"},
		nil,
	)
	port := cfg.Server.Port
	var direct http.Handler
	if len(gqlDirect) > 0 {
		direct = gqlDirect[0]
	}

	registerMCPEntityProfileTool(mcpSrv, port, direct)
	registerMCPSearchThreadsTool(mcpSrv, port, direct)
	registerMCPGetThreadTool(mcpSrv, port, direct)
	registerMCPRulebookViolationsTool(mcpSrv, port, direct)
	registerMCPQueryTool(mcpSrv, port, direct)
	registerMCPResourcesAndPrompts(mcpSrv)

	streamHandler := mcp.NewStreamableHTTPHandler(func(request *http.Request) *mcp.Server {
		return mcpSrv
	}, &mcp.StreamableHTTPOptions{
		Stateless:                  true,
		DisableLocalhostProtection: false,
	})

	acceptPatch := mcpAcceptPatchMiddleware()
	r.Any("", acceptPatch, pullContextAuthMiddleware(), mcpInitializePatchMiddleware(), gin.WrapH(streamHandler))
	r.Any("/", acceptPatch, pullContextAuthMiddleware(), mcpInitializePatchMiddleware(), gin.WrapH(streamHandler))

	logger.Info("MCP server mounted", zap.String("path", r.BasePath()))
}
