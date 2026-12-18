package main

import (
	"bytes"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

const mcpProtocolVersion = "2026-07-28"

func queryError(msg any) object {
	return object{"data": nil, "errors": []any{object{"message": bounded(msg)}}}
}

func short(m object, k string) bool {
	s := trim(m[k])
	m[k] = s
	return s != "" && size(s) <= 500
}

func page(m object, def int) {
	n := number(m["limit"], def)
	if n <= 0 {
		n = 50
	}
	m["limit"] = min(n, 100)
	m["offset"] = max(number(m["offset"], 0), 0)
}

func variables(name string, m object) error {
	if err := normalizeVariables(name, m); err != nil {
		return err
	}
	if len(encoded(m)) > 100000 {
		return errors.New("tool arguments exceed the 100000 byte limit")
	}
	return nil
}

func normalizeVariables(name string, m object) error {
	switch name {
	case "get_rulebook", "list_rulebooks":
		return rulebookVariables(name, m)
	case "list_entity_profiles", "get_entity_profile":
		return profileVariables(name, m)
	case "get_thread":
		if !short(m, "id") {
			return errors.New("id must be a non-empty Threadify thread identifier.")
		}
	case "get_oldest_thread":
		delete(m, "limit")
		delete(m, "offset")
	case "search_threads":
		page(m, 50)
	case "get_rulebook_violations":
		page(m, 50)
		delete(m, "offset")
	}
	return nil
}

func rulebookVariables(name string, m object) error {
	switch name {
	case "get_rulebook":
		id, err := uuid.Parse(str(m["id"]))
		if err != nil {
			return errors.New("id must be a rulebook UUID.")
		}
		m["id"] = id.String()
		if number(m["version"], 1) < 1 {
			return errors.New("version must be a positive integer.")
		}
	case "list_rulebooks":
		page(m, 20)
		if s := trim(m["search"]); s != "" {
			m["search"] = cut(s, 500)
		} else {
			delete(m, "search")
		}
	}
	return nil
}

func profileVariables(name string, m object) error {
	switch name {
	case "list_entity_profiles":
		if !short(m, "type") {
			return errors.New("type must be a non-empty profile type name.")
		}
		m["search"] = cut(str(m["search"]), 500)
		page(m, 20)
	case "get_entity_profile":
		if !short(m, "refKey") || !short(m, "type") {
			return errors.New("refKey and type are required non-empty strings.")
		}
		if m["range"] == nil {
			m["range"] = "7d"
		}
		switch trim(m["range"]) {
		case "7d", "30d", "90d":
			m["range"] = trim(m["range"])
		default:
			return errors.New("range must be one of: 7d, 30d, 90d.")
		}
	}
	return nil
}

func mcpTool(e *engine, name string, args object) object {
	if args == nil {
		args = object{}
	}
	if err := variables(name, args); err != nil {
		return queryError(err)
	}
	if err := e.connect("threadify-mcp"); err != nil {
		return queryError(err)
	}
	return e.callMCPTool(name, args)
}

func (e *engine) callMCPTool(name string, args object) object {
	s := e.settings
	endpoint := strings.TrimSpace(s.MCP)
	if _, valid := parseURL(endpoint); !valid {
		return queryError("THREADIFY_MCP_URL must be an absolute HTTP(S) URL without credentials or a fragment")
	}
	timeout, err := strconv.ParseFloat(s.Timeout, 64)
	if err != nil || !(timeout > 0) {
		return queryError("MCP timeout must be positive")
	}
	limit, err := strconv.ParseInt(s.MaxBytes, 10, 63)
	if err != nil || limit < 1024 {
		return queryError("MCP response limit must be at least 1024 bytes")
	}
	payload := object{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": object{
			"_meta": object{
				"io.modelcontextprotocol/protocolVersion":    mcpProtocolVersion,
				"io.modelcontextprotocol/clientCapabilities": object{},
				"io.modelcontextprotocol/clientInfo":         object{"name": "threadify-agent", "version": "1.0.0"},
			},
			"name":      name,
			"arguments": args,
		},
	}
	headers := map[string]string{
		"Accept":               "application/json, text/event-stream",
		"MCP-Protocol-Version": mcpProtocolVersion,
		"Mcp-Method":           "tools/call",
		"Mcp-Name":             name,
	}
	status, contentType, body, err := requestWithHeaders(
		e.ctx, "POST", endpoint, s.Authorization, payload, headers,
		time.Duration(timeout*float64(time.Second)), limit,
	)
	if errors.Is(err, errOversize) {
		return queryError("Threadify MCP response exceeded the configured limit")
	}
	if err != nil {
		return queryError("Threadify MCP request failed.")
	}
	return parseMCPResponse(status, contentType, body)
}

func extractSSEPayload(body []byte) ([]byte, bool) {
	for _, rawLine := range bytes.Split(body, []byte("\n")) {
		line := strings.TrimSpace(string(rawLine))
		if data, ok := strings.CutPrefix(line, "data:"); ok {
			trimmed := strings.TrimSpace(data)
			if trimmed != "" {
				return []byte(trimmed), true
			}
		}
	}
	return nil, false
}

func parseMCPResponse(status int, contentType string, body []byte) object {
	if errObj := mcpHTTPStatusError(status); errObj != nil {
		return errObj
	}
	jsonBytes := body
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(contentType)), "text/event-stream") {
		extracted, ok := extractSSEPayload(body)
		if !ok {
			return queryError("Threadify MCP returned an empty event stream")
		}
		jsonBytes = extracted
	}
	var value any
	if decode(jsonBytes, &value) != nil {
		return queryError("Threadify MCP returned invalid JSON")
	}
	env := obj(value)
	if env == nil {
		return queryError("Threadify MCP returned an invalid response envelope")
	}
	if errMap := obj(env["error"]); errMap != nil {
		if msg := trim(errMap["message"]); msg != "" {
			return queryError(msg)
		}
		return queryError("Threadify MCP returned an error")
	}
	return unwrapMCPToolResult(obj(env["result"]))
}

func mcpHTTPStatusError(status int) object {
	switch status {
	case 401, 403:
		return queryError("Threadify rejected the caller's credentials.")
	case 402:
		return queryError("Threadify reported insufficient credits")
	case 429:
		return queryError("Threadify reported rate or usage limit reached")
	}
	if status < 200 || status >= 300 {
		return queryError(fmt.Sprintf("Threadify MCP request failed with HTTP %d", status))
	}
	return nil
}

func firstMCPTextContent(result object) string {
	for _, item := range list(result["content"]) {
		entry := obj(item)
		if entry == nil {
			continue
		}
		if text := str(entry["text"]); text != "" {
			return text
		}
	}
	return ""
}

func unwrapMCPToolResult(result object) object {
	if result == nil {
		return queryError("Threadify MCP returned an empty result")
	}
	text := firstMCPTextContent(result)
	if yes(result["isError"]) {
		if text != "" {
			return queryError(text)
		}
		return queryError("Threadify MCP tool call failed")
	}
	if text == "" {
		return object{"data": object{}}
	}
	var decoded any
	if decode([]byte(text), &decoded) == nil {
		if m := obj(decoded); m != nil {
			return m
		}
	}
	return object{"text": text}
}
