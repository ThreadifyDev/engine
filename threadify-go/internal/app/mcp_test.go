package app

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/internal/config"
	"github.com/threadify/engine/internal/mcpskills"
	"go.uber.org/zap"
)

type mcpTestFixture struct {
	server    *httptest.Server
	gqlHits   *atomic.Int64
	lastQuery *atomic.Value
}

func newMCPTestFixture(t *testing.T) *mcpTestFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)
	var gqlHits atomic.Int64
	var lastQuery atomic.Value
	directGQL := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gqlHits.Add(1)
		body, _ := io.ReadAll(r.Body)
		lastQuery.Store(string(body))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"threads":{"threads":[],"totalCount":0}}}`))
	})
	router := gin.New()
	cfg := &config.Config{}
	require.NoError(t, mountMCPServer(router.Group("/mcp"), cfg, zap.NewNop(), directGQL))
	srv := httptest.NewServer(router)
	t.Cleanup(srv.Close)
	return &mcpTestFixture{server: srv, gqlHits: &gqlHits, lastQuery: &lastQuery}
}

func postMCPJSON(t *testing.T, url string, headers map[string]string, payload any) (int, map[string]any) {
	t.Helper()
	raw, err := json.Marshal(payload)
	require.NoError(t, err)
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(raw))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)

	// Streamable HTTP may reply with application/json or text/event-stream.
	jsonPayload := body
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		jsonPayload = extractFirstSSEData(t, body)
	}
	var out map[string]any
	if len(bytes.TrimSpace(jsonPayload)) > 0 {
		_ = json.Unmarshal(jsonPayload, &out)
	}
	return resp.StatusCode, out
}

func extractFirstSSEData(t *testing.T, body []byte) []byte {
	t.Helper()
	for _, line := range strings.Split(string(body), "\n") {
		if strings.HasPrefix(line, "data:") {
			data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if data != "" {
				return []byte(data)
			}
		}
	}
	t.Fatalf("no data line found in SSE response: %q", string(body))
	return nil
}

func TestMCPProtocol2025And2026ListAndCallTools(t *testing.T) {
	f := newMCPTestFixture(t)
	endpoint := f.server.URL + "/mcp"

	t.Run("2025-11-25 legacy client", func(t *testing.T) {
		status, initResp := postMCPJSON(t, endpoint, nil, map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "initialize",
			"params": map[string]any{
				"protocolVersion": "2025-11-25",
				"capabilities":    map[string]any{},
				"clientInfo":      map[string]any{"name": "legacy-client", "version": "1.0.0"},
			},
		})
		require.Equal(t, http.StatusOK, status)
		res := initResp["result"].(map[string]any)
		require.Equal(t, "2025-11-25", res["protocolVersion"])
		caps := res["capabilities"].(map[string]any)
		require.NotContains(t, caps, "logging", "deprecated logging capability must be dropped")
		require.Contains(t, res["instructions"], "skill_overview")

		headers := map[string]string{"MCP-Protocol-Version": "2025-11-25"}
		status, listResp := postMCPJSON(t, endpoint, headers, map[string]any{
			"jsonrpc": "2.0",
			"id":      2,
			"method":  "tools/list",
			"params":  map[string]any{},
		})
		require.Equal(t, http.StatusOK, status)
		tools := listResp["result"].(map[string]any)["tools"].([]any)
		names := map[string]bool{}
		for _, item := range tools {
			tool := item.(map[string]any)
			names[tool["name"].(string)] = true
			ann, ok := tool["annotations"].(map[string]any)
			require.True(t, ok, "tool %s missing annotations", tool["name"])
			require.Equal(t, true, ann["readOnlyHint"], "tool %s must be read-only", tool["name"])
		}
		for _, expected := range []string{
			"get_entity_profile", "search_threads", "get_oldest_thread", "get_thread",
			"get_rulebook_violations", "list_rulebooks", "get_rulebook",
			"list_entity_profile_types", "list_entity_profiles",
			"query", "skill_overview", "search_skill",
		} {
			require.True(t, names[expected], "missing tool %s", expected)
		}

		status, callResp := postMCPJSON(t, endpoint, headers, map[string]any{
			"jsonrpc": "2.0",
			"id":      3,
			"method":  "tools/call",
			"params": map[string]any{
				"name":      "search_threads",
				"arguments": map[string]any{"limit": 1},
			},
		})
		require.Equal(t, http.StatusOK, status)
		callRes := callResp["result"].(map[string]any)
		require.NotEqual(t, true, callRes["isError"])
		content := callRes["content"].([]any)[0].(map[string]any)["text"].(string)
		require.Contains(t, content, "totalCount")
	})

	t.Run("2026-07-28 client discovery, tools, and skills", func(t *testing.T) {
		meta := map[string]any{
			"io.modelcontextprotocol/protocolVersion":    "2026-07-28",
			"io.modelcontextprotocol/clientCapabilities": map[string]any{},
			"io.modelcontextprotocol/clientInfo":         map[string]any{"name": "modern-client", "version": "1.0.0"},
		}
		v2026Headers := func(method, name string) map[string]string {
			h := map[string]string{
				"MCP-Protocol-Version": "2026-07-28",
				"Mcp-Method":           method,
			}
			if name != "" {
				h["Mcp-Name"] = name
			}
			return h
		}

		status, discResp := postMCPJSON(t, endpoint, v2026Headers("server/discover", ""), map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "server/discover",
			"params":  map[string]any{"_meta": meta},
		})
		require.Equal(t, http.StatusOK, status)
		res := discResp["result"].(map[string]any)
		require.Equal(t, "complete", res["resultType"])
		require.Equal(t, "private", res["cacheScope"])
		require.Equal(t, float64(300000), res["ttlMs"])
		require.Contains(t, res["instructions"], "skill_overview")
		require.Contains(t, res["instructions"], "search_skill")

		caps := res["capabilities"].(map[string]any)
		require.NotContains(t, caps, "logging")
		exts := caps["extensions"].(map[string]any)
		skillExt, ok := exts[mcpskills.ExtensionName].(map[string]any)
		require.True(t, ok, "server/discover must advertise %s", mcpskills.ExtensionName)
		require.Empty(t, skillExt)

		// tools/list on 2026-07-28 carries private cacheScope and 5-minute TTL.
		status, listResp := postMCPJSON(t, endpoint, v2026Headers("tools/list", ""), map[string]any{
			"jsonrpc": "2.0",
			"id":      2,
			"method":  "tools/list",
			"params":  map[string]any{"_meta": meta},
		})
		require.Equal(t, http.StatusOK, status)
		listRes := listResp["result"].(map[string]any)
		require.Equal(t, "private", listRes["cacheScope"])
		require.Equal(t, float64(300000), listRes["ttlMs"])

		// Call search_threads on 2026-07-28.
		status, callResp := postMCPJSON(t, endpoint, v2026Headers("tools/call", "search_threads"), map[string]any{
			"jsonrpc": "2.0",
			"id":      3,
			"method":  "tools/call",
			"params": map[string]any{
				"_meta":     meta,
				"name":      "search_threads",
				"arguments": map[string]any{"limit": 1},
			},
		})
		require.Equal(t, http.StatusOK, status)
		require.NotEqual(t, true, callResp["result"].(map[string]any)["isError"])

		// skills/list returns all canonical Threadify skills with SHA-256 digests and sizes.
		status, skillsResp := postMCPJSON(t, endpoint, v2026Headers("skills/list", ""), map[string]any{
			"jsonrpc": "2.0",
			"id":      4,
			"method":  "skills/list",
			"params":  map[string]any{"_meta": meta},
		})
		require.Equal(t, http.StatusOK, status)
		skillsRes := skillsResp["result"].(map[string]any)
		require.Equal(t, "complete", skillsRes["resultType"])
		require.Equal(t, "private", skillsRes["cacheScope"])
		require.Equal(t, float64(300000), skillsRes["ttlMs"])
		skills := skillsRes["skills"].([]any)
		require.Len(t, skills, 10)

		var rulebookEntry map[string]any
		for _, item := range skills {
			entry := item.(map[string]any)
			if entry["uri"] == "skill://rulebook-design/SKILL.md" {
				rulebookEntry = entry
			}
		}
		require.NotNil(t, rulebookEntry, "expected rulebook-design in skills/list")

		// skills/get returns the same entry by URI, and -32602 for unknown URI.
		status, getResp := postMCPJSON(t, endpoint, v2026Headers("skills/get", ""), map[string]any{
			"jsonrpc": "2.0",
			"id":      5,
			"method":  "skills/get",
			"params":  map[string]any{"_meta": meta, "uri": "skill://rulebook-design/SKILL.md"},
		})
		require.Equal(t, http.StatusOK, status)
		require.Equal(t, rulebookEntry, getResp["result"].(map[string]any)["skill"])

		status, badGet := postMCPJSON(t, endpoint, v2026Headers("skills/get", ""), map[string]any{
			"jsonrpc": "2.0",
			"id":      6,
			"method":  "skills/get",
			"params":  map[string]any{"_meta": meta, "uri": "skill://unknown/SKILL.md"},
		})
		require.Equal(t, http.StatusBadRequest, status)
		errObj := badGet["error"].(map[string]any)
		require.Equal(t, float64(jsonrpc.CodeInvalidParams), errObj["code"])

		// Every file across every skill manifest is readable via resources/read with matching digest & size.
		for _, rawSkill := range skills {
			entry := rawSkill.(map[string]any)
			for _, rawRes := range entry["resources"].([]any) {
				resItem := rawRes.(map[string]any)
				uri := resItem["uri"].(string)
				wantDigest := resItem["digest"].(string)
				wantSize := int(resItem["size"].(float64))

				status, readResp := postMCPJSON(t, endpoint, v2026Headers("resources/read", uri), map[string]any{
					"jsonrpc": "2.0",
					"id":      7,
					"method":  "resources/read",
					"params":  map[string]any{"_meta": meta, "uri": uri},
				})
				require.Equal(t, http.StatusOK, status)
				readRes := readResp["result"].(map[string]any)
				require.Equal(t, "private", readRes["cacheScope"])
				text := readRes["contents"].([]any)[0].(map[string]any)["text"].(string)
				sum := sha256.Sum256([]byte(text))
				require.Equal(t, wantDigest, "sha256:"+hex.EncodeToString(sum[:]), "digest mismatch for %s", uri)
				require.Equal(t, wantSize, len(text), "size mismatch for %s", uri)
			}
		}
	})
}

func TestMCPQueryToolRejectsMutations(t *testing.T) {
	f := newMCPTestFixture(t)
	ctx := t.Context()

	client := mcp.NewClient(&mcp.Implementation{Name: "mutation-test", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:             f.server.URL + "/mcp",
		DisableStandaloneSSE: true,
	}, nil)
	require.NoError(t, err)
	defer session.Close()

	for _, tc := range []struct {
		name  string
		query string
	}{
		{name: "direct mutation", query: `mutation { recordLLMUsage(tokens: 100) }`},
		{name: "named mutation alongside query", query: `query A { threads { totalCount } } mutation B { recordLLMUsage(tokens: 1) }`},
		{name: "subscription", query: `subscription { threadUpdated }`},
		{name: "empty query", query: `   `},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := f.gqlHits.Load()
			res, err := session.CallTool(ctx, &mcp.CallToolParams{
				Name:      "query",
				Arguments: map[string]any{"query": tc.query},
			})
			require.NoError(t, err)
			require.True(t, res.IsError, "expected query tool to reject %s", tc.name)
			require.Equal(t, before, f.gqlHits.Load(), "rejected operation must not hit GraphQL handler")
		})
	}

	// A valid query still succeeds.
	before := f.gqlHits.Load()
	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "query",
		Arguments: map[string]any{"query": `query { threads { totalCount } }`},
	})
	require.NoError(t, err)
	require.False(t, res.IsError)
	require.Equal(t, before+1, f.gqlHits.Load())
	require.Contains(t, res.Content[0].(*mcp.TextContent).Text, "totalCount")
}

func TestMCPGoSDKClientCallsSkillTools(t *testing.T) {
	f := newMCPTestFixture(t)
	ctx := t.Context()

	client := mcp.NewClient(&mcp.Implementation{Name: "skill-client", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:             f.server.URL + "/mcp",
		DisableStandaloneSSE: true,
	}, nil)
	require.NoError(t, err)
	defer session.Close()

	overview, err := session.CallTool(ctx, &mcp.CallToolParams{Name: mcpskills.ToolOverview})
	require.NoError(t, err)
	require.False(t, overview.IsError)
	overviewText := overview.Content[0].(*mcp.TextContent).Text
	require.Contains(t, overviewText, "## cli-guidance")
	require.Contains(t, overviewText, "## sdk-guidance")
	require.Contains(t, overviewText, "## connector-guidance")
	require.Contains(t, overviewText, "## rulebook-design")

	searchRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      mcpskills.ToolSearch,
		Arguments: map[string]any{"query": "trigger-only step python"},
	})
	require.NoError(t, err)
	require.False(t, searchRes.IsError)
	searchText := searchRes.Content[0].(*mcp.TextContent).Text
	require.Contains(t, searchText, "[sdk-guidance/triggered-steps/python]")
	require.Contains(t, searchText, "sdk-guidance/types-python/triggered-step")
}

func TestMCPSpecNonCompliantRequestsRejectedWithoutPatches(t *testing.T) {
	f := newMCPTestFixture(t)
	endpoint := f.server.URL + "/mcp"

	// Accept header with JSON only is rejected (406/400) without mcpAcceptPatchMiddleware.
	req, err := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	require.GreaterOrEqual(t, resp.StatusCode, 400)
	require.Less(t, resp.StatusCode, 500)

	// initialize with empty params {} is still accepted natively by go-sdk v1.9.1.
	status, _ := postMCPJSON(t, endpoint, nil, map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params":  map[string]any{},
	})
	require.Equal(t, http.StatusOK, status)
}

func TestMCPTypedReadToolsParity(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var seenOffsets []float64
	directGQL := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(body.Query, "threads("):
			offset, _ := body.Variables["offset"].(float64)
			seenOffsets = append(seenOffsets, offset)
			id := "newest"
			if offset == 2 {
				id = "oldest"
			}
			_, _ = w.Write([]byte(`{"data":{"threads":{"threads":[{"id":"` + id + `"}],"totalCount":3}}}`))
		case strings.Contains(body.Query, "entityProfileTypes"):
			_, _ = w.Write([]byte(`{"data":{"entityProfileTypes":[{"id":"pt1","name":"Customer","type":["customer_id"]}]}}`))
		case strings.Contains(body.Query, "entityProfilesByType"):
			_, _ = w.Write([]byte(`{"data":{"entityProfilesByType":{"items":[{"id":"ep1","refKey":"CUST-1"}],"totalCount":1}}}`))
		case strings.Contains(body.Query, "rulebooks("):
			_, _ = w.Write([]byte(`{"data":{"rulebooks":{"totalCount":1,"items":[{"id":"11111111-1111-1111-1111-111111111111","name":"orders"}]}}}`))
		case strings.Contains(body.Query, "rulebook("):
			_, _ = w.Write([]byte(`{"data":{"rulebook":{"rulebook":{"id":"11111111-1111-1111-1111-111111111111","name":"orders"}}}}`))
		default:
			_, _ = w.Write([]byte(`{"data":{}}`))
		}
	})
	router := gin.New()
	require.NoError(t, mountMCPServer(router.Group("/mcp"), &config.Config{}, zap.NewNop(), directGQL))
	srv := httptest.NewServer(router)
	defer srv.Close()

	meta := map[string]any{
		"io.modelcontextprotocol/protocolVersion":    "2026-07-28",
		"io.modelcontextprotocol/clientCapabilities": map[string]any{},
		"io.modelcontextprotocol/clientInfo":         map[string]any{"name": "threadify-agent", "version": "1.0.0"},
	}
	callTool := func(name string, args map[string]any) map[string]any {
		headers := map[string]string{
			"MCP-Protocol-Version": "2026-07-28",
			"Mcp-Method":           "tools/call",
			"Mcp-Name":             name,
		}
		status, resp := postMCPJSON(t, srv.URL+"/mcp", headers, map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "tools/call",
			"params":  map[string]any{"_meta": meta, "name": name, "arguments": args},
		})
		require.Equal(t, http.StatusOK, status)
		return resp["result"].(map[string]any)
	}

	oldest := callTool("get_oldest_thread", map[string]any{"status": "COMPLETED"})
	require.NotEqual(t, true, oldest["isError"])
	require.Equal(t, []float64{0, 2}, seenOffsets)
	require.Contains(t, oldest["content"].([]any)[0].(map[string]any)["text"], `"oldest"`)

	typesRes := callTool("list_entity_profile_types", map[string]any{})
	require.NotEqual(t, true, typesRes["isError"])
	require.Contains(t, typesRes["content"].([]any)[0].(map[string]any)["text"], `"Customer"`)

	profilesRes := callTool("list_entity_profiles", map[string]any{"type": "Customer"})
	require.NotEqual(t, true, profilesRes["isError"])
	require.Contains(t, profilesRes["content"].([]any)[0].(map[string]any)["text"], `"CUST-1"`)

	rbsRes := callTool("list_rulebooks", map[string]any{"search": "ord"})
	require.NotEqual(t, true, rbsRes["isError"])
	require.Contains(t, rbsRes["content"].([]any)[0].(map[string]any)["text"], `"orders"`)

	rbRes := callTool("get_rulebook", map[string]any{"id": "11111111-1111-1111-1111-111111111111"})
	require.NotEqual(t, true, rbRes["isError"])
	require.Contains(t, rbRes["content"].([]any)[0].(map[string]any)["text"], `"orders"`)

	badRB := callTool("get_rulebook", map[string]any{"id": "not-a-uuid"})
	require.Equal(t, true, badRB["isError"])
}
