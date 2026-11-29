package graphql

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"

	"github.com/vektah/gqlparser/v2/gqlerror"

	"github.com/threadify/engine/internal/graphql/scalars"
)

// ReadDispatcher runs one of the Engine's read handlers in-process for the
// caller of a GraphQL query, with the caller's own credentials.
type ReadDispatcher interface {
	Read(ctx context.Context, path string, query url.Values) (status int, body []byte, err error)
}

// SetReads enables the settings and account queries (engineSettings,
// aiSettings, userProfile and the rest). Each one runs the handler that used
// to serve its REST GET, so permissions and payloads stay exactly the same.
func (r *Resolver) SetReads(reads ReadDispatcher) { r.reads = reads }

type httpRequestKey struct{}

// WithHTTPRequest keeps the GraphQL HTTP request, whose credentials the
// in-process reads reuse.
func WithHTTPRequest(ctx context.Context, req *http.Request) context.Context {
	return context.WithValue(ctx, httpRequestKey{}, req)
}

// HTTPRequestFrom returns the GraphQL HTTP request kept by WithHTTPRequest.
func HTTPRequestFrom(ctx context.Context) *http.Request {
	req, _ := ctx.Value(httpRequestKey{}).(*http.Request)
	return req
}

// readDocument runs a read handler and returns its JSON document unchanged.
// A failed read becomes a GraphQL error carrying the handler's message, its
// HTTP status and its error code, so clients can treat it as before.
func (r *queryResolver) readDocument(ctx context.Context, path string, query url.Values) (scalars.JSON, error) {
	if r.reads == nil {
		return nil, gqlerror.Errorf("This read isn't available on this engine")
	}
	status, body, err := r.reads.Read(ctx, path, query)
	if err != nil {
		return nil, gqlerror.Errorf("Failed to read %s", path)
	}
	if status < 200 || status >= 300 {
		return nil, readError(status, body)
	}
	if !json.Valid(body) {
		return nil, gqlerror.Errorf("Failed to read %s", path)
	}
	return json.RawMessage(body), nil
}

func readError(status int, body []byte) *gqlerror.Error {
	var payload map[string]any
	_ = json.Unmarshal(body, &payload)
	message, _ := payload["message"].(string)
	code, _ := payload["error"].(string)
	if message == "" {
		message = code
	}
	if message == "" {
		message = http.StatusText(status)
	}
	extensions := map[string]any{"status": status}
	if code != "" {
		extensions["code"] = code
	}
	for key, value := range payload {
		if key != "message" && key != "error" {
			extensions[key] = value
		}
	}
	return &gqlerror.Error{Message: message, Extensions: extensions}
}

func pathPart(value string) string { return url.PathEscape(strings.TrimSpace(value)) }

func (r *queryResolver) settingsUserProfile(ctx context.Context, minimal *bool) (scalars.JSON, error) {
	query := url.Values{}
	if minimal != nil && *minimal {
		query.Set("minimal", "true")
	}
	return r.readDocument(ctx, "/v1/user/profile", query)
}

func (r *queryResolver) settingsRoles(ctx context.Context, level string) (scalars.JSON, error) {
	if strings.TrimSpace(level) == "" {
		return nil, gqlerror.Errorf("level is required")
	}
	return r.readDocument(ctx, "/v1/roles/"+pathPart(level), nil)
}

func (r *queryResolver) settingsCodeSamples(ctx context.Context, codeType *string) (scalars.JSON, error) {
	query := url.Values{}
	if codeType != nil && strings.TrimSpace(*codeType) != "" {
		query.Set("codeType", strings.TrimSpace(*codeType))
	}
	return r.readDocument(ctx, "/v1/code-samples", query)
}

func (r *queryResolver) settingsEntityProfileView(ctx context.Context, typeID string) (scalars.JSON, error) {
	if strings.TrimSpace(typeID) == "" {
		return nil, gqlerror.Errorf("typeId is required")
	}
	return r.readDocument(ctx, "/v1/entity-profile-views/"+pathPart(typeID), nil)
}
