package webhook

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

const maxSchemaRenderDepth = 6

// EventSpec describes one provider-agnostic inbound webhook event and its
// optional JSON Schema for `event.body` autocomplete in `@threadify/webhooks`.
// Any connector (Fused, Nango, etc.) produces EventSpecs that merge into
// `.threadify/types/webhook-events.d.ts`.
type EventSpec struct {
	Key         string
	Service     string
	Event       string
	Summary     string
	Description string
	Source      string
	Schema      map[string]any
	Components  map[string]any
}

// ParseOpenAPIWebhooks extracts OpenAPI 3.1 top-level `webhooks` entries into
// provider-agnostic EventSpecs (retaining `components.schemas` for `$ref` resolution).
func ParseOpenAPIWebhooks(openapiJSON json.RawMessage) []EventSpec {
	if len(openapiJSON) == 0 {
		return nil
	}
	var doc map[string]any
	if err := json.Unmarshal(openapiJSON, &doc); err != nil {
		return nil
	}
	rawWebhooks, _ := doc["webhooks"].(map[string]any)
	if len(rawWebhooks) == 0 {
		return nil
	}
	var componentsSchemas map[string]any
	if comp, ok := doc["components"].(map[string]any); ok {
		componentsSchemas, _ = comp["schemas"].(map[string]any)
	}

	keys := make([]string, 0, len(rawWebhooks))
	for k := range rawWebhooks {
		if strings.TrimSpace(k) != "" && !strings.Contains(k, "*") {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)

	out := make([]EventSpec, 0, len(keys))
	for _, key := range keys {
		pathItem, ok := rawWebhooks[key].(map[string]any)
		if !ok {
			continue
		}
		op := pickWebhookOperation(pathItem)
		if op == nil {
			continue
		}
		serviceName, _ := op["x-fused-service"].(string)
		eventName, _ := op["x-fused-event"].(string)
		if serviceName == "" || eventName == "" {
			if idx := strings.IndexByte(key, '.'); idx > 0 {
				if serviceName == "" {
					serviceName = key[:idx]
				}
				if eventName == "" {
					eventName = key[idx+1:]
				}
			}
		}
		summary, _ := op["summary"].(string)
		description, _ := op["description"].(string)
		bodySchema := extractWebhookRequestBodySchema(op)
		out = append(out, EventSpec{
			Key:         strings.TrimSpace(key),
			Service:     strings.TrimSpace(serviceName),
			Event:       strings.TrimSpace(eventName),
			Summary:     strings.TrimSpace(summary),
			Description: strings.TrimSpace(description),
			Schema:      bodySchema,
			Components:  componentsSchemas,
		})
	}
	return out
}

func pickWebhookOperation(pathItem map[string]any) map[string]any {
	for _, method := range []string{"post", "put", "patch", "get", "delete"} {
		if op, ok := pathItem[method].(map[string]any); ok {
			return op
		}
	}
	for _, v := range pathItem {
		if op, ok := v.(map[string]any); ok {
			return op
		}
	}
	return nil
}

func extractWebhookRequestBodySchema(op map[string]any) map[string]any {
	reqBody, _ := op["requestBody"].(map[string]any)
	content, _ := reqBody["content"].(map[string]any)
	if len(content) == 0 {
		return nil
	}
	if appJSON, ok := content["application/json"].(map[string]any); ok {
		if schema, ok := appJSON["schema"].(map[string]any); ok {
			return schema
		}
	}
	mediaTypes := make([]string, 0, len(content))
	for mt := range content {
		mediaTypes = append(mediaTypes, mt)
	}
	sort.Strings(mediaTypes)
	for _, mt := range mediaTypes {
		if entry, ok := content[mt].(map[string]any); ok {
			if schema, ok := entry["schema"].(map[string]any); ok {
				return schema
			}
		}
	}
	return nil
}

func renderJSONSchemaToTS(
	schema map[string]any,
	components map[string]any,
	visiting map[string]bool,
	depth int,
	indent string,
) string {
	if len(schema) == 0 || depth > maxSchemaRenderDepth {
		return "Record<string, any>"
	}
	if ref, ok := schema["$ref"].(string); ok && ref != "" {
		const prefix = "#/components/schemas/"
		if strings.HasPrefix(ref, prefix) && len(components) > 0 {
			name := strings.TrimPrefix(ref, prefix)
			if visiting[name] {
				return "Record<string, any>"
			}
			if target, ok := components[name].(map[string]any); ok {
				visiting[name] = true
				res := renderJSONSchemaToTS(target, components, visiting, depth+1, indent)
				delete(visiting, name)
				return res
			}
		}
		return "Record<string, any>"
	}
	if rawEnum, ok := schema["enum"].([]any); ok && len(rawEnum) > 0 {
		parts := make([]string, 0, len(rawEnum))
		for _, v := range rawEnum {
			if encoded, err := json.Marshal(v); err == nil {
				parts = append(parts, string(encoded))
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, " | ")
		}
	}
	for _, kw := range []string{"oneOf", "anyOf"} {
		if branches, ok := schema[kw].([]any); ok && len(branches) > 0 {
			parts := make([]string, 0, len(branches))
			for _, br := range branches {
				if brMap, ok := br.(map[string]any); ok {
					parts = append(parts, renderJSONSchemaToTS(brMap, components, visiting, depth+1, indent))
				}
			}
			if len(parts) > 0 {
				return strings.Join(uniqueOrderedStrings(parts), " | ")
			}
		}
	}
	if branches, ok := schema["allOf"].([]any); ok && len(branches) > 0 {
		parts := make([]string, 0, len(branches))
		for _, br := range branches {
			if brMap, ok := br.(map[string]any); ok {
				parts = append(parts, renderJSONSchemaToTS(brMap, components, visiting, depth+1, indent))
			}
		}
		if len(parts) > 0 {
			return strings.Join(uniqueOrderedStrings(parts), " & ")
		}
	}

	// OpenAPI 3.1 allows `type: ["string", "null"]`
	if typeArr, ok := schema["type"].([]any); ok && len(typeArr) > 0 {
		parts := make([]string, 0, len(typeArr))
		for _, item := range typeArr {
			if s, ok := item.(string); ok {
				clone := make(map[string]any, len(schema))
				for k, v := range schema {
					clone[k] = v
				}
				clone["type"] = s
				parts = append(parts, renderJSONSchemaToTS(clone, components, visiting, depth+1, indent))
			}
		}
		if len(parts) > 0 {
			return strings.Join(uniqueOrderedStrings(parts), " | ")
		}
	}

	typeStr, _ := schema["type"].(string)
	if props, ok := schema["properties"].(map[string]any); ok && len(props) > 0 {
		return renderObjectSchemaToTS(props, schema["required"], schema["additionalProperties"], components, visiting, depth, indent)
	}
	switch typeStr {
	case "string":
		return "string"
	case "integer", "number":
		return "number"
	case "boolean":
		return "boolean"
	case "null":
		return "null"
	case "array":
		if items, ok := schema["items"].(map[string]any); ok {
			itemTS := renderJSONSchemaToTS(items, components, visiting, depth+1, indent)
			if strings.Contains(itemTS, " | ") || strings.Contains(itemTS, " & ") {
				return "(" + itemTS + ")[]"
			}
			return itemTS + "[]"
		}
		return "any[]"
	case "object":
		if addl, ok := schema["additionalProperties"].(map[string]any); ok {
			valTS := renderJSONSchemaToTS(addl, components, visiting, depth+1, indent)
			return fmt.Sprintf("Record<string, %s>", valTS)
		}
		return "Record<string, any>"
	default:
		return "Record<string, any>"
	}
}

func renderObjectSchemaToTS(
	props map[string]any,
	rawRequired any,
	additionalProps any,
	components map[string]any,
	visiting map[string]bool,
	depth int,
	indent string,
) string {
	reqSet := map[string]bool{}
	if reqArr, ok := rawRequired.([]any); ok {
		for _, r := range reqArr {
			if s, ok := r.(string); ok {
				reqSet[s] = true
			}
		}
	}
	keys := make([]string, 0, len(props))
	for k := range props {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	nextIndent := indent + "  "
	var b strings.Builder
	b.WriteString("{\n")
	for _, k := range keys {
		propSchema, _ := props[k].(map[string]any)
		propType := renderJSONSchemaToTS(propSchema, components, visiting, depth+1, nextIndent)
		opt := "?"
		if reqSet[k] {
			opt = ""
		}
		propKey := formatTSPropertyKey(k)
		b.WriteString(nextIndent + propKey + opt + ": " + propType + ";\n")
	}
	// Preserve index signature unless additionalProperties is explicitly false.
	if allowAddl, isBool := additionalProps.(bool); !isBool || allowAddl {
		b.WriteString(nextIndent + "[key: string]: any;\n")
	}
	b.WriteString(indent + "}")
	return b.String()
}

func formatTSPropertyKey(k string) string {
	if isSimpleTSIdentifier(k) {
		return k
	}
	raw, _ := json.Marshal(k)
	return string(raw)
}

func isSimpleTSIdentifier(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if i == 0 {
			if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '_' || r == '$') {
				return false
			}
		} else {
			if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '$') {
				return false
			}
		}
	}
	return true
}

func uniqueOrderedStrings(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}
