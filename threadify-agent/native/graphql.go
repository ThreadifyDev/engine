package main

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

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
		return errors.New("GraphQL variables exceed the 100000 byte limit")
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
		m["limit"] = 1
		m["offset"] = 0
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

func graphqlTool(e *engine, name string, args object) object {
	if err := variables(name, args); err != nil {
		return queryError(err)
	}
	if err := e.connect("threadify-graphql"); err != nil {
		return queryError(err)
	}
	result := e.query(name, args)
	if name == "get_oldest_thread" {
		total := number(obj(obj(result["data"])["threads"])["totalCount"], 0)
		if total > 1 {
			args["offset"] = total - 1
			result = e.query(name, args)
		}
	}
	// Harnest's media walker expects a scalar type. Preserve JSON Schema unions losslessly.
	if hasSchemaType(result) {
		return object{"data_json": encoded(result)}
	}
	return result
}

func hasSchemaType(v any) bool {
	for k, x := range obj(v) {
		if k == "type" && (obj(x) != nil || list(x) != nil) || hasSchemaType(x) {
			return true
		}
	}
	for _, x := range list(v) {
		if hasSchemaType(x) {
			return true
		}
	}
	return false
}

func (e *engine) query(name string, args object) object {
	s := e.settings
	endpoint := strings.TrimSpace(s.GraphQL)
	if _, valid := parseURL(endpoint); !valid {
		return queryError("THREADIFY_GRAPHQL_URL must be an absolute HTTP(S) URL without credentials or a fragment")
	}
	timeout, err := strconv.ParseFloat(s.Timeout, 64)
	if err != nil || !(timeout > 0) {
		return queryError("GraphQL timeout must be positive")
	}
	limit, err := strconv.ParseInt(s.MaxBytes, 10, 63)
	if err != nil || limit < 1024 {
		return queryError("GraphQL response limit must be at least 1024 bytes")
	}
	status, body, err := request(e.ctx, "POST", endpoint, s.Authorization, object{"query": queries[name], "variables": args}, time.Duration(timeout*float64(time.Second)), limit)
	if errors.Is(err, errOversize) {
		return queryError("Threadify GraphQL response exceeded the configured limit")
	}
	if err != nil {
		return queryError("Threadify GraphQL request failed.")
	}

	return queryResponse(status, body)
}

func queryResponse(status int, body []byte) object {
	switch status {
	case 401, 403:
		return queryError("Threadify rejected the caller's credentials.")
	case 402:
		return queryError("Threadify reported insufficient credits")
	case 422:
		return rejection(body)
	}
	if status < 200 || status >= 300 {
		return queryError(fmt.Sprintf("Threadify GraphQL request failed with HTTP %d", status))
	}
	var value any
	if decode(body, &value) != nil {
		return queryError("Threadify GraphQL returned invalid JSON")
	}
	if obj(value) == nil {
		return queryError("Threadify GraphQL returned an invalid response envelope")
	}
	return obj(value)
}

func rejection(body []byte) object {
	var result object
	if decode(body, &result) == nil {
		items := list(result["errors"])
		errs := []any{}
		for _, item := range items[:min(len(items), 5)] {
			if m := trim(obj(item)["message"]); m != "" {
				errs = append(errs, object{"message": bounded(m)})
			}
		}
		if len(errs) > 0 {
			return object{"data": nil, "errors": errs}
		}
	}
	return queryError("Threadify rejected the GraphQL document. Check the loaded schema reference and retry with supported fields and arguments.")
}
