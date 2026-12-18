package registry

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

const mcpSkillMeterMaxBodyBytes = 16 * 1024

type restoredReadCloser struct {
	io.Reader
	closer io.Closer
}

func (r *restoredReadCloser) Close() error { return r.closer.Close() }

// isUnmeteredMCPSkillRequest inspects up to 16 KB of a POST /mcp body and
// restores the body untouched for downstream handlers. Only single JSON-RPC
// requests for skills/list, skills/get, resources/read on a skill:// URI, or
// tools/call on skill_overview/search_skill skip licence metering.
func isUnmeteredMCPSkillRequest(req *http.Request) bool {
	if !isMCPPostRequest(req) || req.Body == nil {
		return false
	}
	origBody := req.Body
	peek, err := io.ReadAll(io.LimitReader(origBody, mcpSkillMeterMaxBodyBytes+1))
	if err != nil || len(peek) > mcpSkillMeterMaxBodyBytes {
		req.Body = &restoredReadCloser{
			Reader: io.MultiReader(bytes.NewReader(peek), origBody),
			closer: origBody,
		}
		return false
	}
	req.Body = &restoredReadCloser{
		Reader: bytes.NewReader(peek),
		closer: origBody,
	}
	return isMCPSkillRPCBody(peek)
}

func isMCPPostRequest(req *http.Request) bool {
	return req.Method == http.MethodPost && (req.URL.Path == "/mcp" || req.URL.Path == "/mcp/")
}

func isMCPSkillRPCBody(body []byte) bool {
	fields, ok := parseStrictJSONObject(body)
	if !ok {
		return false
	}
	if decodeJSONString(fields["jsonrpc"]) != "2.0" {
		return false
	}
	method := decodeJSONString(fields["method"])
	switch method {
	case "skills/list", "skills/get":
		return true
	case "resources/read":
		return isSkillResourceReadParams(fields["params"])
	case "tools/call":
		return isSkillToolCallParams(fields["params"])
	default:
		return false
	}
}

func isSkillResourceReadParams(raw json.RawMessage) bool {
	params, ok := parseStrictJSONObject(raw)
	if !ok {
		return false
	}
	return strings.HasPrefix(decodeJSONString(params["uri"]), "skill://")
}

func isSkillToolCallParams(raw json.RawMessage) bool {
	params, ok := parseStrictJSONObject(raw)
	if !ok {
		return false
	}
	name := decodeJSONString(params["name"])
	return name == "skill_overview" || name == "search_skill"
}

func parseStrictJSONObject(data []byte) (map[string]json.RawMessage, bool) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return nil, false
	}
	fields, ok := readStrictObjectFields(dec)
	if !ok {
		return nil, false
	}
	return fields, isDecoderEOF(dec)
}

func readStrictObjectFields(dec *json.Decoder) (map[string]json.RawMessage, bool) {
	fields := make(map[string]json.RawMessage)
	for dec.More() {
		key, ok := nextStringToken(dec)
		if !ok {
			return nil, false
		}
		if _, dup := fields[key]; dup {
			return nil, false
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, false
		}
		fields[key] = raw
	}
	end, err := dec.Token()
	return fields, err == nil && end == json.Delim('}')
}

func nextStringToken(dec *json.Decoder) (string, bool) {
	tok, err := dec.Token()
	if err != nil {
		return "", false
	}
	key, ok := tok.(string)
	return key, ok
}

func isDecoderEOF(dec *json.Decoder) bool {
	_, err := dec.Token()
	return err == io.EOF
}

func decodeJSONString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return ""
	}
	return s
}
