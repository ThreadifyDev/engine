package oauthprovider

import "github.com/Usefused/fused-open-core/oauthserver"

// Threadify owns the delegated scope allowlist. The OAuth protocol stays in fused-open-core.
const (
	ScopeRulebookReadAll = "rulebook.read.*"
	ScopeMCPRead         = "query.execution.read"
)

func PilotScopes() []string { return []string{ScopeRulebookReadAll, ScopeMCPRead} }

var Prefixes = oauthserver.Prefixes{
	ClientID: "toc_", ClientSecret: "tos_", AccessToken: "toat_", RefreshToken: "tort_",
}

// DynamicRegistrationConfig defines Threadify's RFC 7591 registration ceiling.
// Dynamically registered clients default to read-only MCP access, may only hold
// delegable pilot scopes, and always require browser consent and PKCE S256.
func DynamicRegistrationConfig() oauthserver.DynamicRegistrationConfig[string] {
	return oauthserver.DynamicRegistrationConfig[string]{
		Enabled:               true,
		DefaultScopes:         []string{ScopeMCPRead},
		AllowedScopes:         PilotScopes(),
		AllowConfidential:     true,
		AllowCustomURISchemes: true,
		MaxRedirectURIs:       10,
		DefaultClientName:     "MCP Client",
		ActorSubject:          "dynamic_client_registration",
	}
}

// NewService binds the shared OAuth protocol to Threadify's string user IDs,
// role policy, token namespace, and product-owned durable store.
func NewService(store oauthserver.Store[string], revisions oauthserver.RevisionSink, policy *Policy) (*oauthserver.Service[string], error) {
	return oauthserver.NewService[string](store, revisions, policy, Prefixes)
}
