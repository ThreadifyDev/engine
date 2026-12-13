package auth

import (
	"context"
	"errors"
	"net/http"
	"strings"

	sharedconfig "threadify-go/shared/config"
)

type EngineSettings struct {
	PublicURL           string            `json:"public_url"`
	ConfigPublicURL     string            `json:"config_public_url"`
	Source              string            `json:"source"`
	CanManage           bool              `json:"can_manage"`
	ThreadRetentionDays int               `json:"thread_retention_days"`
	Endpoints           map[string]string `json:"endpoints"`
}

func buildEngineSettingsResult(actor *TokenClaims, configured string, retentionDays int, override *string) EngineSettings {
	result := EngineSettings{
		PublicURL:           configured,
		ConfigPublicURL:     configured,
		Source:              "config",
		CanManage:           actorHasPermission(actor, "engine_settings.update"),
		ThreadRetentionDays: retentionDays,
		Endpoints:           map[string]string{},
	}
	if configured == "" {
		result.Source = "unset"
	}
	if override != nil {
		result.PublicURL = *override
		result.Source = "ui"
	}
	if result.PublicURL != "" {
		base := result.PublicURL
		ws := strings.Replace(strings.Replace(base, "https://", "wss://", 1), "http://", "ws://", 1)
		result.Endpoints = map[string]string{"http": base, "websocket": ws + "/threads", "graphql": base + "/graphql", "mcp": base + "/mcp"}
	}
	return result
}

// engineSettings reads the installation override on each request so changes apply across replicas.
func (s *BrowserService) engineSettings(ctx context.Context, actor *TokenClaims, configured string) (EngineSettings, error) {
	if actor == nil || actor.CompanyID != s.registry.CompanyID() || !actorHasPermission(actor, "engine_settings.read") {
		return EngineSettings{}, ErrUserDenied
	}
	var (
		retentionDays int
		override      *string
	)
	err := s.pool.QueryRow(ctx, `
		SELECT c.thread_retention_days, es.public_url
		  FROM companies c
		  LEFT JOIN threadify_engine_settings es
		         ON es.company_id = c.id AND es.installation_id = $2
		 WHERE c.id = $1`,
		actor.CompanyID, s.registry.InstallationID(),
	).Scan(&retentionDays, &override)
	if err != nil {
		return EngineSettings{}, err
	}
	return buildEngineSettingsResult(actor, configured, retentionDays, override), nil
}

func (s *BrowserService) changeThreadRetentionAndRead(ctx context.Context, actor *TokenClaims, days int, configured string) (EngineSettings, error) {
	if days < 0 || days > 36500 {
		return EngineSettings{}, ErrInvalidUser
	}
	if actor == nil || actor.CompanyID != s.registry.CompanyID() {
		return EngineSettings{}, ErrUserDenied
	}
	permittedRoles := rolesGrantingPermission("engine_settings.update")
	if len(permittedRoles) == 0 {
		return EngineSettings{}, ErrUserDenied
	}
	var (
		authOK        bool
		updated       bool
		retentionDays int
		override      *string
	)
	err := s.pool.QueryRow(ctx, `
		WITH _lock AS (
			SELECT pg_advisory_xact_lock(hashtextextended($1, 0))
		),
		auth_ok AS (
			SELECT 1
			  FROM _lock
			 WHERE EXISTS (
			     SELECT 1 FROM user_roles r
			      WHERE r.principal_id = $2 AND r.principal_type = $3 AND r.role_name = ANY($4)
			        AND (
			            ($3 = 'user' AND EXISTS(SELECT 1 FROM users WHERE id = $2 AND company_id = $5 AND status = 'active'))
			            OR ($3 = 'service_account' AND EXISTS(SELECT 1 FROM service_accounts WHERE id = $2 AND company_id = $5 AND is_active))
			        )
			 )
		),
		upd AS (
			UPDATE companies
			   SET thread_retention_days = $6, updated_at = NOW()
			 WHERE id = $5 AND EXISTS (SELECT 1 FROM auth_ok)
			RETURNING thread_retention_days
		)
		SELECT EXISTS(SELECT 1 FROM auth_ok),
		       EXISTS(SELECT 1 FROM upd),
		       COALESCE((SELECT thread_retention_days FROM upd), 0),
		       (SELECT es.public_url FROM threadify_engine_settings es WHERE es.company_id = $5 AND es.installation_id = $7)`,
		s.registry.CompanyID()+":browser-users",
		actor.UserID, actor.PrincipalType, permittedRoles, actor.CompanyID, days, s.registry.InstallationID(),
	).Scan(&authOK, &updated, &retentionDays, &override)
	if err != nil {
		return EngineSettings{}, err
	}
	if !authOK || !updated {
		return EngineSettings{}, ErrUserDenied
	}
	return buildEngineSettingsResult(actor, configured, retentionDays, override), nil
}

func (s *BrowserService) changeThreadRetention(ctx context.Context, actor *TokenClaims, days int) error {
	_, err := s.changeThreadRetentionAndRead(ctx, actor, days, "")
	return err
}

// changeEngineURLAndRead persists an advertised address only and returns the updated settings in 1 round-trip.
func (s *BrowserService) changeEngineURLAndRead(ctx context.Context, actor *TokenClaims, value string, reset bool, configured string) (EngineSettings, error) {
	normalized, err := sharedconfig.NormalizePublicURL(value)
	if err != nil || (!reset && normalized == "") {
		return EngineSettings{}, ErrInvalidUser
	}
	if actor == nil || actor.CompanyID != s.registry.CompanyID() {
		return EngineSettings{}, ErrUserDenied
	}
	permittedRoles := rolesGrantingPermission("engine_settings.update")
	if len(permittedRoles) == 0 {
		return EngineSettings{}, ErrUserDenied
	}
	retentionDays, override, err := s.mutateEngineURL(ctx, actor, permittedRoles, normalized, reset)
	if err != nil {
		return EngineSettings{}, err
	}
	return buildEngineSettingsResult(actor, configured, retentionDays, override), nil
}

func (s *BrowserService) mutateEngineURL(ctx context.Context, actor *TokenClaims, permittedRoles []string, normalized string, reset bool) (int, *string, error) {
	var (
		authOK        bool
		companyFound  bool
		retentionDays int
		override      *string
		err           error
	)
	if reset {
		authOK, companyFound, retentionDays, err = s.resetEngineURLRow(ctx, actor, permittedRoles)
	} else {
		authOK, companyFound, retentionDays, override, err = s.upsertEngineURLRow(ctx, actor, permittedRoles, normalized)
	}
	if err != nil {
		return 0, nil, err
	}
	if !authOK || !companyFound {
		return 0, nil, ErrUserDenied
	}
	return retentionDays, override, nil
}

func (s *BrowserService) resetEngineURLRow(ctx context.Context, actor *TokenClaims, permittedRoles []string) (bool, bool, int, error) {
	var authOK, companyFound bool
	var retentionDays int
	err := s.pool.QueryRow(ctx, `
		WITH _lock AS (
			SELECT pg_advisory_xact_lock(hashtextextended($1, 0))
		),
		auth_ok AS (
			SELECT 1
			  FROM _lock
			 WHERE EXISTS (
			     SELECT 1 FROM user_roles r
			      WHERE r.principal_id = $2 AND r.principal_type = $3 AND r.role_name = ANY($4)
			        AND (
			            ($3 = 'user' AND EXISTS(SELECT 1 FROM users WHERE id = $2 AND company_id = $5 AND status = 'active'))
			            OR ($3 = 'service_account' AND EXISTS(SELECT 1 FROM service_accounts WHERE id = $2 AND company_id = $5 AND is_active))
			        )
			 )
		),
		del AS (
			DELETE FROM threadify_engine_settings
			 WHERE company_id = $5 AND installation_id = $6 AND EXISTS (SELECT 1 FROM auth_ok)
		)
		SELECT EXISTS(SELECT 1 FROM auth_ok),
		       EXISTS(SELECT 1 FROM companies WHERE id = $5),
		       COALESCE((SELECT thread_retention_days FROM companies WHERE id = $5), 0)`,
		s.registry.CompanyID()+":browser-users",
		actor.UserID, actor.PrincipalType, permittedRoles, actor.CompanyID, s.registry.InstallationID(),
	).Scan(&authOK, &companyFound, &retentionDays)
	return authOK, companyFound, retentionDays, err
}

func (s *BrowserService) upsertEngineURLRow(ctx context.Context, actor *TokenClaims, permittedRoles []string, normalized string) (bool, bool, int, *string, error) {
	var authOK, companyFound bool
	var retentionDays int
	var override *string
	err := s.pool.QueryRow(ctx, `
		WITH _lock AS (
			SELECT pg_advisory_xact_lock(hashtextextended($1, 0))
		),
		auth_ok AS (
			SELECT 1
			  FROM _lock
			 WHERE EXISTS (
			     SELECT 1 FROM user_roles r
			      WHERE r.principal_id = $2 AND r.principal_type = $3 AND r.role_name = ANY($4)
			        AND (
			            ($3 = 'user' AND EXISTS(SELECT 1 FROM users WHERE id = $2 AND company_id = $5 AND status = 'active'))
			            OR ($3 = 'service_account' AND EXISTS(SELECT 1 FROM service_accounts WHERE id = $2 AND company_id = $5 AND is_active))
			        )
			 )
		),
		up AS (
			INSERT INTO threadify_engine_settings(company_id,installation_id,public_url,updated_by,updated_at)
			SELECT $5, $6, $7, $2, $8
			  FROM auth_ok
			ON CONFLICT(installation_id) DO UPDATE
			   SET public_url = EXCLUDED.public_url,
			       updated_by = EXCLUDED.updated_by,
			       updated_at = EXCLUDED.updated_at
			RETURNING public_url
		)
		SELECT EXISTS(SELECT 1 FROM auth_ok),
		       EXISTS(SELECT 1 FROM companies WHERE id = $5),
		       COALESCE((SELECT thread_retention_days FROM companies WHERE id = $5), 0),
		       (SELECT public_url FROM up)`,
		s.registry.CompanyID()+":browser-users",
		actor.UserID, actor.PrincipalType, permittedRoles, actor.CompanyID, s.registry.InstallationID(),
		normalized, s.now().UTC(),
	).Scan(&authOK, &companyFound, &retentionDays, &override)
	return authOK, companyFound, retentionDays, override, err
}

// changeEngineURL persists an advertised address only; it never redirects credentials or changes the listener.
func (s *BrowserService) changeEngineURL(ctx context.Context, actor *TokenClaims, value string, reset bool) error {
	_, err := s.changeEngineURLAndRead(ctx, actor, value, reset, "")
	return err
}

// EngineSettingsHandler is mounted by the Engine inside browser CSRF and Registry authorization middleware.
func (s *BrowserService) EngineSettingsHandler(configured string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (r.URL.Path != "/v1/engine/settings" && r.URL.Path != "/v1/engine/settings/retention") || isReadMethod(r) {
			next.ServeHTTP(w, r)
			return
		}
		actor, err := s.managementActor(r)
		if err != nil || actor == nil {
			browserError(w, 401, "authentication_required")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		if r.URL.Path == "/v1/engine/settings/retention" {
			s.handleEngineRetentionUpdate(w, r, actor, configured)
			return
		}
		// Reads are the engineSettings GraphQL query.
		s.handleEngineURLUpdate(w, r, actor, configured)
	})
}

func (s *BrowserService) handleEngineRetentionUpdate(w http.ResponseWriter, r *http.Request, actor *TokenClaims, configured string) {
	if r.Method != http.MethodPut {
		browserError(w, 405, "method_not_allowed")
		return
	}
	var body struct {
		Days *int `json:"thread_retention_days"`
	}
	if !decodeBrowserBody(w, r, &body) || body.Days == nil {
		browserError(w, 400, "invalid_retention_days")
		return
	}
	result, err := s.changeThreadRetentionAndRead(r.Context(), actor, *body.Days, configured)
	s.writeEngineSettingsResponse(w, actor, result, err, "invalid_retention_days")
}

func (s *BrowserService) handleEngineURLUpdate(w http.ResponseWriter, r *http.Request, actor *TokenClaims, configured string) {
	var (
		result EngineSettings
		err    error
	)
	switch r.Method {
	case http.MethodPut:
		var body struct {
			PublicURL string `json:"public_url"`
		}
		if !decodeBrowserBody(w, r, &body) {
			browserError(w, 400, "invalid_request")
			return
		}
		result, err = s.changeEngineURLAndRead(r.Context(), actor, body.PublicURL, false, configured)
	case http.MethodDelete:
		result, err = s.changeEngineURLAndRead(r.Context(), actor, "", true, configured)
	default:
		browserError(w, 405, "method_not_allowed")
		return
	}
	s.writeEngineSettingsResponse(w, actor, result, err, "invalid_public_url")
}

func (s *BrowserService) writeEngineSettingsResponse(w http.ResponseWriter, actor *TokenClaims, result EngineSettings, err error, invalidCode string) {
	if errors.Is(err, ErrInvalidUser) {
		browserError(w, 400, invalidCode)
		return
	}
	if err != nil {
		s.userError(w, err)
		return
	}
	if !actorHasPermission(actor, "engine_settings.read") {
		s.userError(w, ErrUserDenied)
		return
	}
	browserJSON(w, 200, result)
}
