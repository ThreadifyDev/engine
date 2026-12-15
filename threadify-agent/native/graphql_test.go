package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/parser"
)

func TestQueryAllowlist(t *testing.T) {
	if len(queries) != 9 {
		t.Fatal("incomplete query registry")
	}
	for name, query := range queries {
		t.Run(name, func(t *testing.T) {
			doc, err := parser.ParseQuery(&ast.Source{Input: query})
			if err != nil || len(doc.Operations) != 1 || doc.Operations[0].Operation != ast.Query || size(query) > 20000 {
				t.Fatalf("invalid read-only query: %v", err)
			}
		})
	}
}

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

func TestGraphQLErrors(t *testing.T) {
	for _, tc := range []struct {
		code           int
		body, contains string
	}{
		{401, "secret", "credentials"}, {403, "secret", "credentials"}, {402, "secret", "credits"}, {500, "secret", "HTTP 500"},
		{422, "bad", "rejected"}, {422, `{"errors":[{"message":"a   b","detail":"secret"}]}`, "a b"},
		{200, "[]", "envelope"}, {200, "{", "invalid JSON"}, {200, strings.Repeat("a", 1025), "exceeded"},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(tc.code); _, _ = w.Write([]byte(tc.body)) }))
		e := engine{
			ctx:      context.Background(),
			settings: connection{GraphQL: server.URL, Authorization: "Bearer secret", Timeout: "3", MaxBytes: "1024"},
		}
		out := encoded(e.query("get_thread", object{}))
		server.Close()
		if !strings.Contains(out, tc.contains) || strings.Contains(out, "secret") {
			t.Error(out)
		}
	}
}
