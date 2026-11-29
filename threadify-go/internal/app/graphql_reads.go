package app

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/threadify/engine/internal/graphql"
)

// Reads are GraphQL for the CLI, the dashboard and the agent alike. The HTTP
// API has no read routes for settings and accounts: the GraphQL queries run
// the read handlers below in-process, with the caller's own credentials, so
// permissions and payloads are unchanged, and nothing else can reach them.

// graphQLReadPaths are the read handlers only GraphQL queries reach.
var graphQLReadPaths = map[string]bool{
	"/v1/engine/settings":                         true, // engineSettings
	"/v1/engine/settings/ai":                      true, // aiSettings
	"/v1/engine/ingestion-rules":                  true, // ingestionRules
	"/v1/engine/browser-action-mappings":          true, // browserActionMappings
	"/v1/engine/browser-action-mappings/observed": true, // observedBrowserActions
	"/v1/users":                true, // engineUsers
	"/v1/user/profile":         true, // userProfile
	"/v1/service-accounts":     true, // serviceAccounts
	"/v1/api-keys":             true, // apiKeys
	"/v1/code-samples":         true, // codeSamples
	"/v1/billing/plan":         true, // billingPlan
	"/v1/entity-profile-types": true, // entityProfileTypeDefinitions
	"/v1/metrics-templates":    true, // metricsTemplates
	"/v1/agent/status":         true, // agentStatus
}

// graphQLReadPrefixes cover read handlers addressed by a name or an id.
var graphQLReadPrefixes = []string{
	"/v1/roles/",                // roles(level)
	"/v1/entity-profile-views/", // entityProfileView(typeId)
}

func isGraphQLRead(path string) bool {
	path = strings.TrimRight(path, "/")
	if graphQLReadPaths[path] {
		return true
	}
	for _, prefix := range graphQLReadPrefixes {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

type internalReadKey struct{}

// graphQLOnlyReads answers an outside GET or HEAD for those handlers exactly
// as it answers any path the Engine doesn't serve. Writes pass through.
func graphQLOnlyReads(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
			r.Context().Value(internalReadKey{}) == nil && isGraphQLRead(r.URL.Path) {
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("404 page not found"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// internalReads runs a read handler for the caller of a GraphQL query.
type internalReads struct {
	handler http.Handler
}

const maxInternalReadBytes = 16 << 20

func (d *internalReads) Read(ctx context.Context, path string, query url.Values) (int, []byte, error) {
	orig := graphql.HTTPRequestFrom(ctx)
	if orig == nil {
		return 0, nil, errors.New("graphql request unavailable")
	}
	target := &url.URL{Path: path}
	if len(query) > 0 {
		target.RawQuery = query.Encode()
	}
	req, err := http.NewRequestWithContext(context.WithValue(ctx, internalReadKey{}, true), http.MethodGet, target.String(), nil)
	if err != nil {
		return 0, nil, err
	}
	// The same credentials, origin and forwarding headers as the GraphQL call.
	req.Header = orig.Header.Clone()
	for _, name := range []string{"Content-Type", "Content-Length", "Accept-Encoding"} {
		req.Header.Del(name)
	}
	// A dashboard session arrives as its cookie, and the browser layer has also
	// set it as the bearer token. Send it once, as the cookie, so the read is
	// authenticated exactly as a dashboard request is.
	if bearer, ok := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer "); ok && bearer != "" {
		for _, cookie := range orig.Cookies() {
			if cookie.Value == bearer {
				req.Header.Del("Authorization")
				break
			}
		}
	}
	req.Header.Set("Accept", "application/json")
	req.Host, req.RemoteAddr, req.TLS = orig.Host, orig.RemoteAddr, orig.TLS

	rec := &readRecorder{header: http.Header{}, status: http.StatusOK}
	d.handler.ServeHTTP(rec, req)
	if rec.overflow {
		return 0, nil, errors.New("read response too large")
	}
	return rec.status, rec.body.Bytes(), nil
}

// readRecorder keeps a handler's response in memory.
type readRecorder struct {
	header   http.Header
	status   int
	wrote    bool
	body     bytes.Buffer
	overflow bool
}

func (w *readRecorder) Header() http.Header { return w.header }

func (w *readRecorder) WriteHeader(status int) {
	if !w.wrote {
		w.status, w.wrote = status, true
	}
}

func (w *readRecorder) Write(p []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	if w.body.Len()+len(p) > maxInternalReadBytes {
		w.overflow = true
		return 0, errors.New("read response too large")
	}
	return w.body.Write(p)
}
