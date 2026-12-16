package app

import (
	"context"
	"errors"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode"

	sharedauth "threadify-go/shared/auth"
	"threadify-go/shared/rbac"

	"github.com/gin-gonic/gin"
	"github.com/threadify/engine/internal/config"
)

var agentResourceID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,200}$`)

const maxAgentModelHeaderLen = 200

func validAgentModelHeader(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > maxAgentModelHeaderLen {
		return "", false
	}
	for _, r := range trimmed {
		if r < 32 || r == 127 || unicode.IsSpace(r) {
			return "", false
		}
	}
	return trimmed, true
}

// agentServiceURL returns the configured external Threadify agent URL.
func agentServiceURL() string {
	return os.Getenv("THREADIFY_AGENT_URL")
}

// configuredAgentProxy lets the Engine disable AI by configuration without removing routes.
func configuredAgentProxy(rawURL string, ai *config.AIConfig) http.Handler {
	if ai != nil && ai.Enabled != nil && !*ai.Enabled {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"Threadify AI is disabled by configuration."}`))
		})
	}
	return agentProxy(rawURL)
}

// Only expose the conversation transport, never Harnest's administration/playground.
func allowedAgentRoute(method, path string) bool {
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	switch len(parts) {
	case 1:
		return allowedAgentCollectionRoute(method, parts[0])
	case 2:
		return agentResourceID.MatchString(parts[1]) && allowedAgentResourceRoute(method, parts[0])
	case 3:
		return agentResourceID.MatchString(parts[1]) && parts[0] == "sessions" && parts[2] == "messages" && method == "GET"
	default:
		return false
	}
}

func allowedAgentCollectionRoute(method, resource string) bool {
	if resource == "sessions" {
		return method == "GET" || method == "POST"
	}
	return resource == "responses" && method == "POST"
}

func allowedAgentResourceRoute(method, resource string) bool {
	if resource == "client-tools" {
		return method == "POST"
	}
	return resource == "sessions" && (method == "GET" || method == "DELETE")
}

func agentProxy(rawURL string) http.Handler {
	return agentProxyWithTransport(rawURL, nil)
}

func hasDisallowedURLParts(target *url.URL) bool {
	if target.User != nil || target.RawQuery != "" || target.ForceQuery {
		return true
	}
	if target.Fragment != "" || target.RawPath != "" {
		return true
	}
	return target.Path != "" && target.Path != "/"
}

func validAgentURL(rawURL string) (*url.URL, error) {
	target, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || target.Host == "" || (target.Scheme != "http" && target.Scheme != "https") || hasDisallowedURLParts(target) {
		return nil, errors.New("agent URL must be an HTTP(S) origin without credentials, path, query, or fragment")
	}
	return target, nil
}

func rewriteAgentProxyRequest(target *url.URL, p *httputil.ProxyRequest) {
	p.SetURL(target)
	p.Out.URL.Path = strings.TrimPrefix(p.In.URL.Path, "/api/harnest")
	p.Out.URL.RawPath = ""
	p.Out.Header = make(http.Header)
	for _, name := range []string{"Content-Type", "Accept"} {
		if value := p.In.Header.Get(name); value != "" {
			p.Out.Header.Set(name, value)
		}
	}
	if auth := p.In.Header.Get("Authorization"); strings.TrimSpace(auth) != "" {
		p.Out.Header.Set("Authorization", auth)
	} else if apiKey := p.In.Header.Get("X-API-Key"); strings.TrimSpace(apiKey) != "" {
		p.Out.Header.Set("X-API-Key", apiKey)
		if model, ok := validAgentModelHeader(p.In.Header.Get("X-Threadify-Agent-Model")); ok {
			p.Out.Header.Set("X-Threadify-Agent-Model", model)
		}
	}
}

func handleAgentProxyError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, context.Canceled) || r.Context().Err() != nil {
		return
	}
	http.Error(w, `{"error":"Threadify agent is unavailable. Check the Threadify agent service."}`, http.StatusBadGateway)
}

func agentProxyWithTransport(rawURL string, transport http.RoundTripper) http.Handler {
	target, err := validAgentURL(rawURL)
	if err != nil {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, `{"error":"Threadify agent is not configured. Set THREADIFY_AGENT_URL on the Engine."}`, http.StatusServiceUnavailable)
		})
	}
	proxy := &httputil.ReverseProxy{
		FlushInterval: -1,
		Transport:     transport,
		Rewrite: func(p *httputil.ProxyRequest) {
			rewriteAgentProxyRequest(target, p)
		},
		ModifyResponse: func(r *http.Response) error {
			if r.StatusCode >= 300 && r.StatusCode < 400 {
				return errors.New("agent redirects are not supported")
			}
			r.Header.Del("Set-Cookie")
			r.Header.Set("Cache-Control", "no-store")
			return nil
		},
		ErrorHandler: handleAgentProxyError,
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !allowedAgentRoute(r.Method, strings.TrimPrefix(r.URL.Path, "/api/harnest")) {
			http.NotFound(w, r)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1024*1024)
		// Model streams may outlive the Engine's normal 30-second write deadline.
		_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
		proxy.ServeHTTP(w, r)
	})
}

// Harnest introspects opaque, revocable Engine sessions and managed CLI
// credentials through the same auth middleware as other requests. Only
// selected identity facts leave this handler.
func agentIdentity(loader *rbac.Loader) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		rolesRaw, _ := c.Get(sharedauth.CtxRoles)
		roles, _ := rolesRaw.([]string)
		permissions := []string{}
		if loader != nil {
			permissions = loader.EffectivePermissions(roles)
		}
		payload := gin.H{
			"user_id":     c.GetString(sharedauth.CtxUserID),
			"company_id":  c.GetString(sharedauth.CtxCompanyID),
			"permissions": permissions,
		}
		if !c.GetBool(sharedauth.CtxSessionAuth) && strings.TrimSpace(c.GetHeader("X-API-Key")) != "" {
			payload["client_surface"] = "cli"
		}
		c.JSON(http.StatusOK, payload)
	}
}
