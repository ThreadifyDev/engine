package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const mcpThreadsListQuery = `query (
	$rulebookName: String,
	$rulebookVersion: Int,
	$status: String,
	$actor: String,
	$tags: [String!],
	$startedAfter: String,
	$startedBefore: String,
	$completedAfter: String,
	$completedBefore: String,
	$limit: Int,
	$offset: Int
) {
	threads(
		rulebookName: $rulebookName,
		rulebookVersion: $rulebookVersion,
		status: $status,
		actor: $actor,
		tags: $tags,
		startedAfter: $startedAfter,
		startedBefore: $startedBefore,
		completedAfter: $completedAfter,
		completedBefore: $completedBefore,
		limit: $limit,
		offset: $offset
	) {
		threads { id status rulebookName rulebookVersion startedAt completedAt error }
		totalCount
	}
}`

type mcpThreadFilterArgs struct {
	RulebookName    string   `json:"rulebookName,omitempty" jsonschema_description:"Filter by exact rulebook name"`
	RulebookVersion *int     `json:"rulebookVersion,omitempty" jsonschema_description:"Filter by exact integer rulebook version"`
	Status          string   `json:"status,omitempty" jsonschema_description:"Filter by status: ACTIVE, COMPLETED, FAILED"`
	Actor           string   `json:"actor,omitempty" jsonschema_description:"Filter by exact actor identifier"`
	Tags            []string `json:"tags,omitempty" jsonschema_description:"Filter by tags"`
	StartedAfter    string   `json:"startedAfter,omitempty" jsonschema_description:"ISO8601 timestamp"`
	StartedBefore   string   `json:"startedBefore,omitempty" jsonschema_description:"ISO8601 timestamp"`
	CompletedAfter  string   `json:"completedAfter,omitempty" jsonschema_description:"ISO8601 timestamp"`
	CompletedBefore string   `json:"completedBefore,omitempty" jsonschema_description:"ISO8601 timestamp"`
}

func threadFilterVars(args mcpThreadFilterArgs) map[string]interface{} {
	vars := map[string]interface{}{}
	setIfNonEmpty(vars, "rulebookName", args.RulebookName)
	if args.RulebookVersion != nil {
		vars["rulebookVersion"] = *args.RulebookVersion
	}
	setIfNonEmpty(vars, "status", args.Status)
	setIfNonEmpty(vars, "actor", args.Actor)
	if len(args.Tags) > 0 {
		vars["tags"] = args.Tags
	}
	setIfNonEmpty(vars, "startedAfter", args.StartedAfter)
	setIfNonEmpty(vars, "startedBefore", args.StartedBefore)
	setIfNonEmpty(vars, "completedAfter", args.CompletedAfter)
	setIfNonEmpty(vars, "completedBefore", args.CompletedBefore)
	return vars
}

func clampMCPPageLimit(limit, def int) int {
	if limit <= 0 {
		return def
	}
	if limit > 100 {
		return 100
	}
	return limit
}

func clampMCPOffset(offset int) int {
	if offset < 0 {
		return 0
	}
	return offset
}

func parseThreadsTotalCount(body []byte) int {
	var env struct {
		Data struct {
			Threads struct {
				TotalCount int `json:"totalCount"`
			} `json:"threads"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return 0
	}
	return env.Data.Threads.TotalCount
}

func registerMCPGetOldestThreadTool(mcpSrv *mcp.Server, port int, direct http.Handler) {
	mcp.AddTool(mcpSrv, &mcp.Tool{
		Name:        "get_oldest_thread",
		Description: "Return the single oldest Threadify thread matching typed filters.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, func(ctx context.Context, req *mcp.CallToolRequest, args mcpThreadFilterArgs) (*mcp.CallToolResult, any, error) {
		vars := threadFilterVars(args)
		vars["limit"] = 1
		vars["offset"] = 0
		body, err := executeGraphQLQuery(ctx, port, direct, mcpThreadsListQuery, vars)
		if err != nil {
			return nil, nil, err
		}
		if total := parseThreadsTotalCount(body); total > 1 {
			vars["offset"] = total - 1
			body, err = executeGraphQLQuery(ctx, port, direct, mcpThreadsListQuery, vars)
			if err != nil {
				return nil, nil, err
			}
		}
		return graphQLTextResult(body), nil, nil
	})
}

func registerMCPListRulebooksTool(mcpSrv *mcp.Server, port int, direct http.Handler) {
	type ListRulebooksArgs struct {
		Search string `json:"search,omitempty" jsonschema_description:"Optional rulebook name search text; empty lists accessible rulebooks."`
		Limit  int    `json:"limit,omitempty" jsonschema_description:"Page size, bounded to 1..100 (default 20)."`
		Offset int    `json:"offset,omitempty" jsonschema_description:"Zero-based result offset."`
	}
	mcp.AddTool(mcpSrv, &mcp.Tool{
		Name:        "list_rulebooks",
		Description: "Find accessible rulebooks and their exact IDs before reading or opening one.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, func(ctx context.Context, req *mcp.CallToolRequest, args ListRulebooksArgs) (*mcp.CallToolResult, any, error) {
		vars := map[string]interface{}{
			"limit":  clampMCPPageLimit(args.Limit, 20),
			"offset": clampMCPOffset(args.Offset),
		}
		setIfNonEmpty(vars, "search", strings.TrimSpace(args.Search))
		return graphQLQuery(ctx, port, direct,
			`query ListRulebooks($search: String, $limit: Int, $offset: Int) {
				rulebooks(search: $search, limit: $limit, offset: $offset) {
					totalCount
					items { id name description latestVersion liveVersion createdAt updatedAt }
				}
			}`,
			vars,
		)
	})
}

func registerMCPGetRulebookTool(mcpSrv *mcp.Server, port int, direct http.Handler) {
	type GetRulebookArgs struct {
		ID      string `json:"id" jsonschema_description:"Exact rulebook UUID returned by list_rulebooks."`
		Version *int   `json:"version,omitempty" jsonschema_description:"Optional positive integer version to fetch."`
	}
	mcp.AddTool(mcpSrv, &mcp.Tool{
		Name:        "get_rulebook",
		Description: "Read a rulebook's TypeScript source, rules, and metadata, including an optional exact version.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, func(ctx context.Context, req *mcp.CallToolRequest, args GetRulebookArgs) (*mcp.CallToolResult, any, error) {
		parsedID, err := uuid.Parse(strings.TrimSpace(args.ID))
		if err != nil {
			return nil, nil, fmt.Errorf("id must be a rulebook UUID")
		}
		vars := map[string]interface{}{"id": parsedID.String()}
		if args.Version != nil {
			if *args.Version < 1 {
				return nil, nil, fmt.Errorf("version must be a positive integer")
			}
			vars["version"] = *args.Version
		}
		return graphQLQuery(ctx, port, direct,
			`query GetRulebook($id: ID!, $version: Int) {
				rulebook(id: $id, version: $version) {
					rulebook { id name description latestVersion liveVersion isOwner createdAt updatedAt }
					version {
						version status origin gitCommit sourceFormat source contentHash
						createdAt createdBy publishedAt publishedBy
						imports { name version }
						rules { name description severity on before after { steps stepStatus wait waitMs } }
					}
					reach {
						followingLatest { name version status pinnedVersion }
						pinned { name version status pinnedVersion }
					}
				}
			}`,
			vars,
		)
	})
}

func registerMCPListEntityProfileTypesTool(mcpSrv *mcp.Server, port int, direct http.Handler) {
	type ListEntityProfileTypesArgs struct{}
	mcp.AddTool(mcpSrv, &mcp.Tool{
		Name:        "list_entity_profile_types",
		Description: "List accessible entity profile types before searching for an entity.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, func(ctx context.Context, req *mcp.CallToolRequest, _ ListEntityProfileTypesArgs) (*mcp.CallToolResult, any, error) {
		return graphQLQuery(ctx, port, direct,
			`query { entityProfileTypes { id slug name type description } }`,
			map[string]interface{}{},
		)
	})
}

func registerMCPListEntityProfilesTool(mcpSrv *mcp.Server, port int, direct http.Handler) {
	type ListEntityProfilesArgs struct {
		Type   string `json:"type" jsonschema_description:"Exact profile type name returned by list_entity_profile_types."`
		Search string `json:"search,omitempty" jsonschema_description:"Optional text matched against entity names and reference values."`
		Limit  int    `json:"limit,omitempty" jsonschema_description:"Page size, bounded to 1..100 (default 20)."`
		Offset int    `json:"offset,omitempty" jsonschema_description:"Zero-based result offset."`
	}
	mcp.AddTool(mcpSrv, &mcp.Tool{
		Name:        "list_entity_profiles",
		Description: "Find entity identifiers within a known profile type.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, func(ctx context.Context, req *mcp.CallToolRequest, args ListEntityProfilesArgs) (*mcp.CallToolResult, any, error) {
		profileType := strings.TrimSpace(args.Type)
		if profileType == "" {
			return nil, nil, fmt.Errorf("type must be a non-empty profile type name")
		}
		vars := map[string]interface{}{
			"type":   profileType,
			"search": args.Search,
			"limit":  clampMCPPageLimit(args.Limit, 20),
			"offset": clampMCPOffset(args.Offset),
		}
		return graphQLQuery(ctx, port, direct,
			`query ListEntityProfiles($type: String!, $search: String, $limit: Int, $offset: Int) {
				entityProfilesByType(type: $type, search: $search, limit: $limit, offset: $offset) {
					items { id refKey name }
					totalCount
				}
			}`,
			vars,
		)
	})
}
