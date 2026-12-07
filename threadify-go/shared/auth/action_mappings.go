package auth

import (
	"context"
	"errors"
	"net/http"

	"threadify-go/shared/actionmapping"
)

type ActionMappingValidator func(context.Context, string, actionmapping.Rule) error

type actionMappingValCacheKey struct{}

// WithActionMappingValidationCache attaches a request-scoped rulebook validation cache to ctx.
func WithActionMappingValidationCache(ctx context.Context) context.Context {
	return context.WithValue(ctx, actionMappingValCacheKey{}, make(map[string]error))
}

// ActionMappingValidationCacheFromContext returns the request-scoped rulebook validation cache, if present.
func ActionMappingValidationCacheFromContext(ctx context.Context) map[string]error {
	if ctx == nil {
		return nil
	}
	m, _ := ctx.Value(actionMappingValCacheKey{}).(map[string]error)
	return m
}

// ActionMappingsHandler manages OTel span and auto-captured browser action mappings for this Engine.
func (s *BrowserService) ActionMappingsHandler(store actionmapping.Store, validate ActionMappingValidator, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if path != "/v1/engine/browser-action-mappings" || isReadMethod(r) {
			next.ServeHTTP(w, r)
			return
		}
		actor, err := s.managementActor(r)
		if err != nil || actor == nil {
			browserError(w, 401, "authentication_required")
			return
		}
		if actor.CompanyID != s.registry.CompanyID() {
			browserError(w, 403, "forbidden")
			return
		}
		// Reads are the browserActionMappings and observedBrowserActions GraphQL queries.
		switch r.Method {
		case http.MethodPut:
			if !actorHasPermission(actor, "action_mappings.update") {
				browserError(w, 403, "forbidden")
				return
			}
			var body struct {
				Rules    *[]actionmapping.Rule `json:"rules"`
				Revision *string               `json:"revision"`
			}
			if !decodeIngestionBody(w, r, &body) || body.Rules == nil || body.Revision == nil {
				browserError(w, 400, "rules_and_revision_required")
				return
			}
			rules, err := actionmapping.Normalize(*body.Rules)
			if err != nil {
				browserError(w, 400, err.Error())
				return
			}
			valCtx := WithActionMappingValidationCache(r.Context())
			for _, rule := range rules {
				if err := validate(valCtx, actor.CompanyID, rule); err != nil {
					browserError(w, 400, err.Error())
					return
				}
			}
			tx, err := s.pool.Begin(r.Context())
			if err != nil {
				s.userError(w, err)
				return
			}
			defer tx.Rollback(r.Context())
			if err = s.lockAndAuthorizePermission(r.Context(), tx, actor, "action_mappings.update"); err != nil {
				s.userError(w, err)
				return
			}
			result, err := store.Save(r.Context(), actor.CompanyID, *body.Revision, rules)
			if errors.Is(err, actionmapping.ErrConflict) {
				browserError(w, 409, err.Error())
				return
			}
			if err != nil {
				browserError(w, 503, "action_mappings_unavailable")
				return
			}
			browserJSON(w, 200, struct {
				actionmapping.Settings
				CanManage bool `json:"can_manage"`
			}{result, true})
		default:
			browserError(w, 405, "method_not_allowed")
		}
	})
}
