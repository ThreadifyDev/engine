package mcpskills

import (
	"context"
	"fmt"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ApplyCapabilities advertises the official MCP skills extension with empty
// settings on caps before passing caps to mcp.NewServer.
func ApplyCapabilities(caps *mcp.ServerCapabilities) {
	caps.AddExtension(ExtensionName, map[string]any{})
}

// Register attaches the canonical Threadify skill resources, skills/list and
// skills/get custom methods, and the skill_overview / search_skill tools to srv.
func Register(srv *mcp.Server, cacheTTL time.Duration, cacheScope string) (*Catalog, error) {
	catalog, err := Load()
	if err != nil {
		return nil, err
	}
	if err := registerSkillMethods(srv, catalog, cacheTTL, cacheScope); err != nil {
		return nil, err
	}
	registerSkillResources(srv, catalog)
	registerSkillTools(srv, catalog.Index)
	return catalog, nil
}

func registerSkillMethods(srv *mcp.Server, catalog *Catalog, cacheTTL time.Duration, cacheScope string) error {
	cache := mcp.Cacheable{
		TTLMs:      int(cacheTTL / time.Millisecond),
		CacheScope: cacheScope,
	}
	if err := mcp.AddReceivingCustomMethod(srv, "skills/list",
		func(_ context.Context, _ *mcp.ServerSession, params *ListSkillsParams) (*ListSkillsResult, error) {
			if params != nil && params.Cursor != "" {
				return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "invalid cursor"}
			}
			return &ListSkillsResult{
				Cacheable:  cache,
				ResultType: "complete",
				Skills:     catalog.Entries,
			}, nil
		}); err != nil {
		return fmt.Errorf("mcpskills: register skills/list: %w", err)
	}
	if err := mcp.AddReceivingCustomMethod(srv, "skills/get",
		func(_ context.Context, _ *mcp.ServerSession, params *GetSkillParams) (*GetSkillResult, error) {
			uri := ""
			if params != nil {
				uri = params.URI
			}
			entry, ok := catalog.EntriesByURI[uri]
			if !ok {
				return nil, &jsonrpc.Error{
					Code:    jsonrpc.CodeInvalidParams,
					Message: fmt.Sprintf("unknown skill URI: %q", uri),
				}
			}
			return &GetSkillResult{
				Cacheable:  cache,
				ResultType: "complete",
				Skill:      entry,
			}, nil
		}); err != nil {
		return fmt.Errorf("mcpskills: register skills/get: %w", err)
	}
	return nil
}

func registerSkillResources(srv *mcp.Server, catalog *Catalog) {
	for _, f := range catalog.Files {
		file := f
		text := string(file.Content)
		srv.AddResource(&mcp.Resource{
			URI:      file.URI,
			Name:     file.SkillName + "/" + file.RelPath,
			MIMEType: file.MIMEType,
			Size:     int64(file.Size),
		}, func(_ context.Context, _ *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			return &mcp.ReadResourceResult{
				Contents: []*mcp.ResourceContents{
					{
						URI:      file.URI,
						MIMEType: file.MIMEType,
						Text:     text,
					},
				},
			}, nil
		})
	}
}

func registerSkillTools(srv *mcp.Server, idx *Index) {
	mcp.AddTool(srv, &mcp.Tool{
		Name:        ToolOverview,
		Description: "Return the table of contents for the Threadify Agent Skills catalog by skill/topic, including one-sentence summaries and section IDs with sizes.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, func(_ context.Context, _ *mcp.CallToolRequest, args OverviewArgs) (*mcp.CallToolResult, any, error) {
		return textToolResult(idx.Overview(args.Topic)), nil, nil
	})

	mcp.AddTool(srv, &mcp.Tool{
		Name:        ToolSearch,
		Description: "Search across all Threadify skills by keywords or regex, or read a single section by its ID from skill_overview. Returns complete sections with code examples intact.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, func(_ context.Context, _ *mcp.CallToolRequest, args SearchArgs) (*mcp.CallToolResult, any, error) {
		out, err := idx.Search(args)
		if err != nil {
			return nil, nil, err
		}
		return textToolResult(out), nil, nil
	})
}

func textToolResult(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: text},
		},
	}
}
