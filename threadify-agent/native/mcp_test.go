package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestVariableBounds(t *testing.T) {
	for _, tc := range []struct {
		name           string
		args, expected object
	}{
		{"list_rulebooks", object{"limit": 0, "offset": -1, "search": "   "}, object{"limit": 50, "offset": 0}},
		{
			"list_entity_profiles",
			object{"type": " user "},
			object{"type": "user", "search": "", "limit": 20, "offset": 0},
		},
		{
			"get_entity_profile",
			object{"type": " user ", "refKey": " x "},
			object{"type": "user", "refKey": "x", "range": "7d"},
		},
		{"get_rulebook_violations", object{"limit": 400}, object{"limit": 100}},
		{"get_thread", object{"id": " id "}, object{"id": "id"}},
		{"get_oldest_thread", object{"status": "COMPLETED", "limit": 5, "offset": 2}, object{"status": "COMPLETED"}},
	} {
		if err := variables(tc.name, tc.args); err != nil || encoded(tc.args) != encoded(tc.expected) {
			t.Errorf("%s: %s %v", tc.name, encoded(tc.args), err)
		}
	}
	for name, args := range map[string]object{
		"get_thread":           {"id": " "},
		"get_entity_profile":   {"type": "user", "refKey": "key", "range": "1d"},
		"list_entity_profiles": {"type": strings.Repeat("ü", 501)},
		"search_threads":       {"actor": strings.Repeat("ü", 50001)},
	} {
		if variables(name, args) == nil {
			t.Error(name)
		}
	}
}

func TestMCPCallJSONAndSSEResponses(t *testing.T) {
	for _, tc := range []struct {
		name        string
		contentType string
		body        string
		wantThread  string
	}{
		{
			name:        "json",
			contentType: "application/json",
			body:        `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"{\"data\":{\"thread\":{\"id\":\"t-json\"}}}"}]}}`,
			wantThread:  "t-json",
		},
		{
			name:        "sse",
			contentType: "text/event-stream",
			body:        "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"{\\\"data\\\":{\\\"thread\\\":{\\\"id\\\":\\\"t-sse\\\"}}}\"}]}}\n\n",
			wantThread:  "t-sse",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gotMethod, gotTool, gotAccept, gotProto, gotAuth string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotAccept = r.Header.Get("Accept")
				gotProto = r.Header.Get("MCP-Protocol-Version")
				gotAuth = r.Header.Get("Authorization")
				var req struct {
					Method string `json:"method"`
					Params struct {
						Name string `json:"name"`
					} `json:"params"`
				}
				_ = json.NewDecoder(r.Body).Decode(&req)
				gotMethod = req.Method
				gotTool = req.Params.Name
				w.Header().Set("Content-Type", tc.contentType)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			e := engine{
				ctx:      context.Background(),
				settings: connection{MCP: server.URL, Authorization: "Bearer caller-jwt", Timeout: "3", MaxBytes: "4096"},
			}
			out := e.callMCPTool("get_thread", object{"id": tc.wantThread})
			if gotMethod != "tools/call" || gotTool != "get_thread" {
				t.Fatalf("unexpected RPC call: method=%q tool=%q", gotMethod, gotTool)
			}
			if !strings.Contains(gotAccept, "text/event-stream") || gotProto != mcpProtocolVersion || gotAuth != "Bearer caller-jwt" {
				t.Fatalf("unexpected headers: accept=%q proto=%q auth=%q", gotAccept, gotProto, gotAuth)
			}
			if str(obj(obj(out["data"])["thread"])["id"]) != tc.wantThread {
				t.Fatalf("unexpected decoded payload: %v", out)
			}
		})
	}
}

func TestMCPErrors(t *testing.T) {
	for _, tc := range []struct {
		code           int
		contentType    string
		body, contains string
	}{
		{401, "application/json", "secret", "credentials"},
		{403, "application/json", "secret", "credentials"},
		{402, "application/json", "secret", "credits"},
		{429, "application/json", "secret", "limit"},
		{500, "application/json", "secret", "HTTP 500"},
		{200, "application/json", "[]", "envelope"},
		{200, "application/json", "{", "invalid JSON"},
		{200, "application/json", `{"jsonrpc":"2.0","id":1,"error":{"code":-32602,"message":"bad args"}}`, "bad args"},
		{200, "application/json", `{"jsonrpc":"2.0","id":1,"result":{"isError":true,"content":[{"type":"text","text":"id must be a UUID"}]}}`, "id must be a UUID"},
		{200, "text/event-stream", "event: ping\n\n", "empty event stream"},
		{200, "application/json", strings.Repeat("a", 1025), "exceeded"},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", tc.contentType)
			w.WriteHeader(tc.code)
			_, _ = w.Write([]byte(tc.body))
		}))
		e := engine{
			ctx:      context.Background(),
			settings: connection{MCP: server.URL, Authorization: "Bearer secret", Timeout: "3", MaxBytes: "1024"},
		}
		out := encoded(e.callMCPTool("get_thread", object{}))
		server.Close()
		if !strings.Contains(out, tc.contains) || strings.Contains(out, "secret") {
			t.Errorf("code=%d body=%q got=%s want=%q", tc.code, tc.body, out, tc.contains)
		}
	}
}
