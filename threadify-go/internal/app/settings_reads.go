package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"

	"threadify-go/shared/actionmapping"
	sharedauth "threadify-go/shared/auth"
	"threadify-go/shared/ingestion"
	mgmtdto "threadify-go/shared/management/dto"
	"threadify-go/shared/rbac"
	"threadify-go/shared/registry"
	"threadify-go/shared/teams"

	"github.com/threadify/engine/internal/graphql"
	"github.com/threadify/engine/internal/service"
)

// settingsReads answers the settings and account GraphQL queries by calling the
// same functions the management writes use. The HTTP API has no read routes
// for these: every read the CLI and the dashboard make is a GraphQL query.
type settingsReads struct {
	inf        *infra
	browser    *sharedauth.BrowserService
	mgmt       *managementHandlers
	roles      *rbac.Loader
	agent      *agentConnection
	publicURL  string
	aiDefaults sharedauth.AIGatewayDefaults
	ingestion  ingestion.Store
	mappings   actionmapping.Store
	fused      *service.FusedService
}

var _ graphql.SettingsReads = (*settingsReads)(nil)

// oauthDenied refuses OAuth access tokens, which may run thread queries only.
func oauthDenied(ctx context.Context) *sharedauth.ReadError {
	if granted, _ := ctx.Value(sharedauth.CtxOAuthAccess).(bool); granted {
		return sharedauth.NewReadError(http.StatusUnauthorized, "OAuth scope does not permit this query")
	}
	return nil
}

// caller is who is asking, as the GraphQL route's authentication found them.
type caller struct {
	userID, companyID string
	roles             []string
}

func callerFrom(ctx context.Context) (caller, error) {
	if err := oauthDenied(ctx); err != nil {
		return caller{}, err
	}
	userID, _ := ctx.Value(sharedauth.CtxUserID).(string)
	companyID, _ := ctx.Value(sharedauth.CtxCompanyID).(string)
	roles, _ := ctx.Value(sharedauth.CtxRoles).([]string)
	return caller{userID: userID, companyID: companyID, roles: roles}, nil
}

// permitted is the caller, when one of their roles grants permission.
func (s *settingsReads) permitted(ctx context.Context, permission string) (caller, error) {
	who, err := callerFrom(ctx)
	if err != nil {
		return caller{}, err
	}
	if refused := requirePermission(s.roles, who.roles, permission); refused != nil {
		return caller{}, refused
	}
	return who, nil
}

// actor returns the authenticated caller's claims from context.
func (s *settingsReads) actor(ctx context.Context) (*sharedauth.TokenClaims, error) {
	if err := oauthDenied(ctx); err != nil {
		return nil, err
	}
	claims, _ := ctx.Value(sharedauth.CtxClaims).(*sharedauth.TokenClaims)
	if claims == nil {
		return nil, sharedauth.NewReadError(http.StatusUnauthorized, "authentication_required")
	}
	return claims, nil
}

func (s *settingsReads) EngineSettings(ctx context.Context) (any, error) {
	actor, err := s.actor(ctx)
	if err != nil {
		return nil, err
	}
	return s.browser.EngineSettingsFor(ctx, actor, s.publicURL)
}

func (s *settingsReads) AISettings(ctx context.Context) (any, error) {
	actor, err := s.actor(ctx)
	if err != nil {
		return nil, err
	}
	return s.browser.AISettingsFor(ctx, actor, s.aiDefaults)
}

func (s *settingsReads) IngestionRules(ctx context.Context) (any, error) {
	actor, err := s.actor(ctx)
	if err != nil {
		return nil, err
	}
	return s.browser.IngestionRulesFor(ctx, actor, s.ingestion)
}

func (s *settingsReads) BrowserActionMappings(ctx context.Context) (any, error) {
	actor, err := s.actor(ctx)
	if err != nil {
		return nil, err
	}
	return s.browser.BrowserActionMappingsFor(ctx, actor, s.mappings)
}

func (s *settingsReads) ObservedBrowserActions(ctx context.Context) (any, error) {
	actor, err := s.actor(ctx)
	if err != nil {
		return nil, err
	}
	return s.browser.ObservedBrowserActionsFor(ctx, actor)
}

func (s *settingsReads) EngineUsers(ctx context.Context) (any, error) {
	actor, err := s.actor(ctx)
	if err != nil {
		return nil, err
	}
	return s.browser.EngineUsersFor(ctx, actor, graphql.RequestOriginFrom(ctx))
}

func (s *settingsReads) UserProfile(ctx context.Context, minimal bool) (any, error) {
	who, err := callerFrom(ctx)
	if err != nil {
		return nil, err
	}
	// A service account signed in to the dashboard sees its own session.
	if sessionAuth, _ := ctx.Value(sharedauth.CtxSessionAuth).(bool); sessionAuth {
		if claims, _ := ctx.Value(sharedauth.CtxClaims).(*sharedauth.TokenClaims); claims != nil && claims.PrincipalType == "service_account" {
			return s.browser.SessionProfile(ctx, claims), nil
		}
	}
	// Fast single-JOIN path when backed by PostgreSQL (merges humanPrincipal + user + company + team: 4 queries -> 1).
	if s.inf != nil && s.inf.db != nil && s.inf.db.Pool != nil {
		if who.userID == "" || who.companyID == "" {
			return nil, sharedauth.NewReadError(http.StatusUnauthorized, "Unauthorized")
		}
		callerTeamID := sharedauth.CallerTeamID(ctx)
		var (
			userDTO                                 mgmtdto.User
			compName                                string
			compIndustry, compSize, compUseCase     *string
			compRetention                           int
			tmID, tmName, tmSlug                    *string
			tmDefault                               *bool
			lastLoginAt                             *time.Time
		)
		qErr := s.inf.db.Pool.QueryRow(ctx, `
			SELECT u.id, u.email, u.full_name, u.job_role,
			       u.email_verified, u.onboarding_completed, u.first_instrumentation_done, u.last_login_at,
			       c.name, c.industry, c.size, c.use_case, c.thread_retention_days,
			       tm.id, tm.name, tm.slug, tm.is_default
			  FROM users u
			  JOIN companies c ON c.id = $2
			  LEFT JOIN teams tm ON tm.id = $3 AND tm.company_id = $2 AND tm.deleted_at IS NULL
			 WHERE u.id = $1 AND u.company_id = $2`,
			who.userID, who.companyID, callerTeamID,
		).Scan(
			&userDTO.ID, &userDTO.Email, &userDTO.FullName, &userDTO.JobRole,
			&userDTO.EmailVerified, &userDTO.OnboardingCompleted, &userDTO.FirstInstrumentationDone, &lastLoginAt,
			&compName, &compIndustry, &compSize, &compUseCase, &compRetention,
			&tmID, &tmName, &tmSlug, &tmDefault,
		)
		if errors.Is(qErr, pgx.ErrNoRows) {
			return nil, sharedauth.NewReadError(http.StatusForbidden, "human_profile_required")
		}
		if qErr != nil {
			return nil, sharedauth.NewReadError(http.StatusInternalServerError, "profile_unavailable")
		}
		userDTO.LastLoginAt = lastLoginAt
		if callerTeamID != "" {
			userDTO.TeamID = callerTeamID
			if tmID != nil && tmName != nil && tmSlug != nil && tmDefault != nil {
				t := &teams.Team{ID: *tmID, Name: *tmName, Slug: *tmSlug, IsDefault: *tmDefault}
				userDTO.Team = t.SummaryMap()
			}
		}
		detailsCompleted := compIndustry != nil || compSize != nil || compUseCase != nil
		if minimal {
			return gin.H{
				"user":    &userDTO,
				"company": gin.H{"details_completed": detailsCompleted},
			}, nil
		}
		deref := func(p *string) string {
			if p == nil {
				return ""
			}
			return *p
		}
		return gin.H{
			"user": &userDTO,
			"company": gin.H{
				"details_completed":     detailsCompleted,
				"name":                  compName,
				"industry":              deref(compIndustry),
				"company_size":          deref(compSize),
				"use_case":              deref(compUseCase),
				"thread_retention_days": compRetention,
			},
		}, nil
	}

	if refused := humanPrincipal(ctx, s.inf, who.userID, who.companyID); refused != nil {
		return nil, refused
	}
	profile, err := s.mgmt.user.Profile(ctx, who.userID, who.companyID, minimal)
	if err != nil {
		return nil, err
	}
	if m, ok := profile.(map[string]any); ok {
		if teamID, _ := ctx.Value(sharedauth.CtxTeamID).(string); teamID != "" {
			if userMap, ok := m["user"].(map[string]any); ok {
				userMap["team_id"] = teamID
				if t, terr := teams.Get(ctx, s.inf.db.Pool, who.companyID, teamID, true); terr == nil {
					userMap["team"] = map[string]any{
						"id":         t.ID,
						"name":       t.Name,
						"slug":       t.Slug,
						"is_default": t.IsDefault,
					}
				}
			}
		}
	}
	return profile, nil
}

func (s *settingsReads) ServiceAccounts(ctx context.Context) (any, error) {
	who, err := s.permitted(ctx, "serviceaccount.read")
	if err != nil {
		return nil, err
	}
	return s.mgmt.account.ServiceAccounts(ctx, who.companyID)
}

func (s *settingsReads) Roles(ctx context.Context, level string) (any, error) {
	if _, err := callerFrom(ctx); err != nil {
		return nil, err
	}
	return s.mgmt.role.RolesByLevel(level)
}

func (s *settingsReads) APIKeys(ctx context.Context) (any, error) {
	who, err := s.permitted(ctx, "apikey.read")
	if err != nil {
		return nil, err
	}
	return s.mgmt.key.APIKeys(ctx, who.companyID)
}

func (s *settingsReads) CodeSamples(ctx context.Context, codeType string) (any, error) {
	if _, err := callerFrom(ctx); err != nil {
		return nil, err
	}
	var samples map[string]map[string]string
	if err := json.Unmarshal(managementCodeSamples, &samples); err != nil {
		return nil, sharedauth.NewReadError(http.StatusInternalServerError, "code_samples_unavailable")
	}
	if codeType == "" {
		codeType = "basic_instrumentation"
	}
	value, ok := samples[codeType]
	if !ok {
		return nil, sharedauth.NewReadError(http.StatusNotFound, "unknown_code_type")
	}
	return gin.H{"code_type": codeType, "samples": value}, nil
}

func (s *settingsReads) BillingPlan(ctx context.Context) (any, error) {
	if _, err := callerFrom(ctx); err != nil {
		return nil, err
	}
	rt := registry.Default()
	snapshot, err := rt.Snapshot()
	if err != nil {
		return nil, sharedauth.NewReadError(registry.StatusCode(err), err.Error())
	}
	out := gin.H{"billing_source": "registry", "account_id": snapshot.AccountID, "entitlements": snapshot.Entitlements}
	// A newer Registry supplies plan choices and hosted rollout progress. Keep
	// current allowances available while an older Registry is being upgraded.
	if billing, billingErr := rt.ThreadifyBilling(ctx); billingErr == nil {
		for key, value := range billing {
			if key == "billing_source" || key == "account_id" || key == "entitlements" || key == "credit_account" {
				continue
			}
			out[key] = value
		}
	}
	// Enrich the plan readout with the account's live prepaid AI credit wallet when Registry exposes it.
	if credits, credErr := rt.GetAICredits(ctx); credErr == nil && credits != nil {
		out["credit_account"] = gin.H{
			"available":                     credits.Available,
			"credit_balance_millicents":     credits.BalanceMillicents,
			"monthly_charged_millicents":    credits.MonthlySpentMillicents,
			"max_monthly_charge_millicents": credits.MaxMonthlyChargeMillicents,
		}
	}
	return out, nil
}

func (s *settingsReads) EntityProfileView(ctx context.Context, typeID string) (any, error) {
	who, err := callerFrom(ctx)
	if err != nil {
		return nil, err
	}
	return s.mgmt.profileView.View(ctx, who.userID, who.companyID, who.roles, typeID)
}

func (s *settingsReads) EntityProfileTypes(ctx context.Context) (any, error) {
	who, err := s.permitted(ctx, "entity_profile_type.read")
	if err != nil {
		return nil, err
	}
	return s.mgmt.profile.ProfileTypes(ctx, who.companyID)
}

func (s *settingsReads) MetricsTemplates(ctx context.Context) (any, error) {
	if _, err := s.permitted(ctx, "metrics_template.read"); err != nil {
		return nil, err
	}
	return s.mgmt.profile.MetricsTemplates(ctx)
}

// AgentStatus is for the dashboard, so integration API keys don't get it.
func (s *settingsReads) AgentStatus(ctx context.Context) (any, error) {
	if err := oauthDenied(ctx); err != nil {
		return nil, err
	}
	if sessionAuth, _ := ctx.Value(sharedauth.CtxSessionAuth).(bool); !sessionAuth {
		return nil, sharedauth.NewReadError(http.StatusUnauthorized, "Authorization header required")
	}
	return s.agent.snapshot(), nil
}

func fusedServiceReadResult(code int, body any) (any, error) {
	if code >= 200 && code < 300 {
		return body, nil
	}
	if fields, ok := body.(map[string]any); ok {
		return nil, &sharedauth.ReadError{Status: code, Fields: fields}
	}
	return nil, sharedauth.NewReadError(code, "fused_read_failed")
}

func (s *settingsReads) FusedConnector(ctx context.Context, team string) (any, error) {
	who, err := s.permitted(ctx, "fused_connector.read")
	if err != nil {
		return nil, err
	}
	if s.fused == nil {
		return nil, sharedauth.NewReadError(http.StatusServiceUnavailable, "fused_unavailable")
	}
	canManage := s.roles == nil || s.roles.HasPermission(who.roles, "fused_connector.update")
	code, body := s.fused.GetConnectionStatus(ctx, who.companyID, team, canManage, graphql.RequestOriginFrom(ctx))
	return fusedServiceReadResult(code, body)
}

func (s *settingsReads) FusedOpenAPI(ctx context.Context, team string) (any, error) {
	who, err := s.permitted(ctx, "fused_connector.read")
	if err != nil {
		return nil, err
	}
	if s.fused == nil {
		return nil, sharedauth.NewReadError(http.StatusServiceUnavailable, "fused_unavailable")
	}
	code, body := s.fused.GetOpenAPIAndTypes(ctx, who.companyID, team)
	return fusedServiceReadResult(code, body)
}

func (s *settingsReads) FusedEventMappings(ctx context.Context, team string) (any, error) {
	who, err := s.permitted(ctx, "fused_connector.read")
	if err != nil {
		return nil, err
	}
	if s.fused == nil {
		return nil, sharedauth.NewReadError(http.StatusServiceUnavailable, "fused_unavailable")
	}
	code, body := s.fused.ListEventMappings(ctx, who.companyID, team)
	return fusedServiceReadResult(code, body)
}
