package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"go.uber.org/zap"

	"threadify-go/shared/teams"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/repository/postgres"
	"github.com/threadify/engine/pkg/webhook"
)

type SyncWebhookRequest struct {
	CreateOnly bool   `json:"-"`
	CreationID string `json:"-"`
	Team       string `json:"team,omitempty"`
	Source     string `json:"source"`
	Compiled   string `json:"compiled"`
	Publish    bool   `json:"publish"`
	Origin     string `json:"origin,omitempty"`
	GitCommit  string `json:"gitCommit,omitempty"`
}

type TransitionWebhookStatusRequest struct {
	Status string `json:"status"`
}

type SetWebhookEnabledRequest struct {
	Team    string `json:"team,omitempty"`
	Enabled bool   `json:"enabled"`
}

type TestWebhookRequest struct {
	Team     string            `json:"team,omitempty"`
	Compiled string            `json:"compiled"`
	Event    string            `json:"event,omitempty"`
	ID       string            `json:"id,omitempty"`
	Payload  map[string]any    `json:"payload,omitempty"`
	Headers  map[string]string `json:"headers,omitempty"`
}

// WebhookThreadLookup performs a read-only active-thread lookup for dry-run webhook testing.
type WebhookThreadLookup interface {
	FindActiveThreadSummaryByRef(ctx context.Context, companyID, teamID, refKey, refValue string) (threadID, rulebookName, label string, err error)
}

// WebhookEventCatalogProvider supplies available `<service>.<event>` webhook specs
// (and optional JSON Schemas) for one connected provider (e.g. Fused, Nango).
type WebhookEventCatalogProvider interface {
	ListWebhookEventSpecs(ctx context.Context, companyID, teamID string) (sourceLabel string, connected bool, specs []webhook.EventSpec, err error)
}

type WebhookTypesResponse struct {
	Connected bool            `json:"connected"`
	Team      FusedTeamRefDTO `json:"team"`
	Sources   []string        `json:"sources"`
	Events    []string        `json:"events"`
	Types     string          `json:"types"`
}

type WebhookThreadResolution struct {
	Action   string `json:"action"` // "join_existing" | "start_new"
	ThreadID string `json:"threadId,omitempty"`
	Label    string `json:"label,omitempty"`
	Rulebook string `json:"rulebook,omitempty"`
	General  bool   `json:"general,omitempty"`
	RefKey   string `json:"refKey,omitempty"`
	RefValue string `json:"refValue,omitempty"`
}

type ExecutedWebhookOutput struct {
	HandlerName string
	Version     int
	Output      *webhook.StepOutput
}

// WebhookService manages `@threadify/webhooks` handler versions, QuickJS bytecode caching,
// dry-run testing, provider-agnostic webhook event `.d.ts` generation, and live inbound execution.
type WebhookService struct {
	store          domain.WebhookHandlerStore
	threadLookup   WebhookThreadLookup
	eventProviders []WebhookEventCatalogProvider
	logger         *zap.Logger
	onChanged      func()

	cacheMu  sync.RWMutex
	compiled map[string]*webhook.Handler
}

func NewWebhookService(store domain.WebhookHandlerStore, logger *zap.Logger) *WebhookService {
	if logger == nil {
		logger = zap.NewNop()
	}
	return &WebhookService{
		store:    store,
		logger:   logger,
		compiled: make(map[string]*webhook.Handler),
	}
}

func (s *WebhookService) SetThreadLookup(l WebhookThreadLookup) {
	if s != nil {
		s.threadLookup = l
	}
}

func (s *WebhookService) RegisterEventProvider(p WebhookEventCatalogProvider) {
	if s != nil && p != nil {
		s.eventProviders = append(s.eventProviders, p)
	}
}

// GetWebhookTypes aggregates webhook event specs across all registered connected
// providers (e.g. Fused, Nango) for the scoped team into `.threadify/types/webhook-events.d.ts`.
func (s *WebhookService) GetWebhookTypes(ctx context.Context, companyID, teamRef string) (int, any) {
	team, code, errBody := s.resolveScopedTeam(ctx, companyID, teamRef)
	if code != 0 {
		return code, errBody
	}
	teamDTO := FusedTeamRefDTO{ID: team.ID, Name: team.Name, Slug: team.Slug, IsDefault: team.IsDefault}
	var sources []string
	var specs []webhook.EventSpec
	connected := false
	for _, provider := range s.eventProviders {
		src, isConn, pSpecs, err := provider.ListWebhookEventSpecs(ctx, companyID, team.ID)
		if err != nil {
			s.logger.Warn("webhook event catalog provider failed", zap.Error(err))
			continue
		}
		if isConn {
			connected = true
			if strings.TrimSpace(src) != "" {
				sources = append(sources, strings.TrimSpace(src))
			}
		}
		specs = append(specs, pSpecs...)
	}
	if sources == nil {
		sources = []string{}
	}
	dts, allEvents := webhook.GenerateWebhookEventsDTS(sources, specs)
	return http.StatusOK, WebhookTypesResponse{
		Connected: connected,
		Team:      teamDTO,
		Sources:   sources,
		Events:    allEvents,
		Types:     dts,
	}
}

func (s *WebhookService) SetOnChanged(fn func()) {
	s.onChanged = fn
}

func (s *WebhookService) notifyChanged() {
	if s.onChanged != nil {
		s.onChanged()
	}
}

func (s *WebhookService) cacheKey(companyID, handlerID string, version int) string {
	return companyID + ":" + handlerID + ":" + strconv.Itoa(version)
}

func (s *WebhookService) putCompiled(companyID, handlerID string, version int, h *webhook.Handler) {
	if h == nil || handlerID == "" || version <= 0 {
		return
	}
	s.cacheMu.Lock()
	s.compiled[s.cacheKey(companyID, handlerID, version)] = h
	s.cacheMu.Unlock()
}

func (s *WebhookService) getOrCompile(companyID string, v domain.WebhookHandlerVersion) (*webhook.Handler, error) {
	key := s.cacheKey(companyID, v.HandlerID, v.Version)
	s.cacheMu.RLock()
	cached := s.compiled[key]
	s.cacheMu.RUnlock()
	if cached != nil {
		return cached, nil
	}
	compiled, err := webhook.Compile(v.CompiledJS, webhook.DefaultLimits)
	if err != nil {
		return nil, err
	}
	s.putCompiled(companyID, v.HandlerID, v.Version, compiled)
	return compiled, nil
}

func (s *WebhookService) resolveScopedTeam(ctx context.Context, companyID, teamRef string) (*domain.FusedTeamInfo, int, map[string]any) {
	scope := postgres.TeamScopeFromContext(ctx)
	requested := strings.TrimSpace(teamRef)
	if requested == "" && !scope.All && len(scope.TeamIDs) > 0 {
		requested = scope.TeamIDs[0]
	}
	info, err := s.store.ResolveTeam(ctx, companyID, requested)
	if err != nil {
		if status, ok := teams.HTTPStatus(err); ok {
			return nil, status, map[string]any{"error": "team_not_found", "message": err.Error()}
		}
		return nil, http.StatusInternalServerError, map[string]any{"error": "team_lookup_failed", "message": "Failed to resolve team"}
	}
	if !scope.AllowsTeam(info.ID) {
		return nil, http.StatusForbidden, map[string]any{"error": "access_denied", "message": "Access denied for the requested team"}
	}
	return info, 0, nil
}

func computeWebhookHash(source, compiled string) string {
	basis := strings.TrimSpace(source)
	if basis == "" {
		basis = strings.TrimSpace(compiled)
	}
	sum := sha256.Sum256([]byte(basis))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func (s *WebhookService) SyncWebhook(ctx context.Context, companyID, actorID string, req SyncWebhookRequest) (int, any) {
	if strings.TrimSpace(req.Compiled) == "" {
		return http.StatusBadRequest, map[string]any{"error": "invalid_webhook", "message": "compiled JavaScript is required"}
	}
	compiled, err := webhook.Compile(req.Compiled, webhook.DefaultLimits)
	if err != nil {
		return http.StatusBadRequest, map[string]any{"error": "invalid_webhook", "message": err.Error()}
	}

	teamID, code, errBody := s.resolveSyncTeamID(ctx, companyID, compiled.Name, req)
	if code != 0 {
		return code, errBody
	}

	h, v, created, err := s.store.SaveVersion(ctx, domain.SaveWebhookVersionParams{
		CreateOnly:    req.CreateOnly,
		CreationID:    req.CreationID,
		CompanyID:     companyID,
		TeamID:        teamID,
		Name:          compiled.Name,
		Description:   compiled.Description,
		Events:        compiled.Events,
		DeclaredSteps: compiled.DeclaredSteps,
		SourceTS:      req.Source,
		CompiledJS:    req.Compiled,
		ContentHash:   computeWebhookHash(req.Source, req.Compiled),
		Origin:        req.Origin,
		GitCommit:     req.GitCommit,
		ActorID:       actorID,
		Publish:       req.Publish,
	})
	if err != nil {
		if errors.Is(err, domain.ErrWebhookHandlerAlreadyExists) {
			return 409, map[string]any{"message": "A webhook handler with this name already exists"}
		}
		return http.StatusInternalServerError, map[string]any{"error": "sync_failed", "message": err.Error()}
	}
	if h != nil && v != nil {
		s.putCompiled(companyID, h.ID, v.Version, compiled)
	}
	s.notifyChanged()
	return http.StatusOK, map[string]any{
		"handler": h,
		"version": v,
		"created": created,
	}
}

// resolveSyncTeamID preserves the owning team of an existing handler unless `--team` explicitly matches it.
func (s *WebhookService) resolveSyncTeamID(ctx context.Context, companyID, compiledName string, req SyncWebhookRequest) (string, int, any) {
	scope := postgres.TeamScopeFromContext(ctx)
	existing, gErr := s.store.GetByName(ctx, companyID, compiledName)
	if existing != nil && req.CreateOnly {
		return "", 409, map[string]any{"message": "A webhook handler with this name already exists"}
	}
	if gErr != nil || existing == nil {
		teamInfo, code, errBody := s.resolveScopedTeam(ctx, companyID, req.Team)
		if code != 0 {
			return "", code, errBody
		}
		return teamInfo.ID, 0, nil
	}
	if !scope.AllowsTeam(existing.TeamID) {
		return "", http.StatusForbidden, map[string]any{"error": "access_denied", "message": "Access denied for this webhook handler's team"}
	}
	if strings.TrimSpace(req.Team) != "" {
		teamInfo, code, errBody := s.resolveScopedTeam(ctx, companyID, req.Team)
		if code != 0 {
			return "", code, errBody
		}
		if teamInfo.ID != existing.TeamID {
			return "", http.StatusConflict, map[string]any{
				"error":   "team_conflict",
				"message": fmt.Sprintf("webhook handler %q already belongs to team %q", compiledName, existing.TeamSlug),
			}
		}
	}
	return existing.TeamID, 0, nil
}

func (s *WebhookService) TransitionStatus(ctx context.Context, companyID, actorID, name string, version int, status string) (int, any) {
	existing, err := s.store.GetByName(ctx, companyID, name)
	if errors.Is(err, domain.ErrWebhookHandlerNotFound) {
		return http.StatusNotFound, map[string]any{"error": "not_found", "message": fmt.Sprintf("webhook handler %q not found", name)}
	}
	if err != nil {
		return http.StatusInternalServerError, map[string]any{"error": "load_failed", "message": "Failed to load webhook handler"}
	}
	if !postgres.TeamScopeFromContext(ctx).AllowsTeam(existing.TeamID) {
		return http.StatusForbidden, map[string]any{"error": "access_denied", "message": "Access denied for this webhook handler"}
	}
	h, v, err := s.store.TransitionVersionStatus(ctx, companyID, name, version, strings.ToLower(strings.TrimSpace(status)), actorID)
	if errors.Is(err, domain.ErrWebhookVersionNotFound) {
		return http.StatusNotFound, map[string]any{"error": "not_found", "message": fmt.Sprintf("webhook %q version %d not found", name, version)}
	}
	if err != nil {
		return http.StatusBadRequest, map[string]any{"error": "transition_failed", "message": err.Error()}
	}
	s.notifyChanged()
	return http.StatusOK, map[string]any{
		"handler": h,
		"version": v,
	}
}

func (s *WebhookService) SetEnabled(ctx context.Context, companyID, actorID, name string, req SetWebhookEnabledRequest) (int, any) {
	existing, err := s.store.GetByName(ctx, companyID, name)
	if errors.Is(err, domain.ErrWebhookHandlerNotFound) {
		return http.StatusNotFound, map[string]any{"error": "not_found", "message": fmt.Sprintf("webhook handler %q not found", name)}
	}
	if err != nil {
		return http.StatusInternalServerError, map[string]any{"error": "load_failed", "message": "Failed to load webhook handler"}
	}
	if !postgres.TeamScopeFromContext(ctx).AllowsTeam(existing.TeamID) {
		return http.StatusForbidden, map[string]any{"error": "access_denied", "message": "Access denied for this webhook handler"}
	}
	updated, err := s.store.SetEnabled(ctx, companyID, existing.TeamID, name, req.Enabled, actorID)
	if err != nil {
		return http.StatusInternalServerError, map[string]any{"error": "update_failed", "message": "Failed to update webhook handler"}
	}
	s.notifyChanged()
	return http.StatusOK, map[string]any{"handler": updated}
}

func (s *WebhookService) ListWebhooks(ctx context.Context, companyID, teamRef string) (int, any) {
	if strings.TrimSpace(teamRef) != "" {
		team, code, errBody := s.resolveScopedTeam(ctx, companyID, teamRef)
		if code != 0 {
			return code, errBody
		}
		items, err := s.store.ListByTeam(ctx, companyID, team.ID)
		if err != nil {
			return http.StatusInternalServerError, map[string]any{"error": "load_failed", "message": "Failed to list webhook handlers"}
		}
		return http.StatusOK, map[string]any{
			"items":      items,
			"totalCount": len(items),
		}
	}
	all, err := s.store.ListByCompany(ctx, companyID)
	if err != nil {
		return http.StatusInternalServerError, map[string]any{"error": "load_failed", "message": "Failed to list webhook handlers"}
	}
	scope := postgres.TeamScopeFromContext(ctx)
	filtered := make([]domain.WebhookHandler, 0, len(all))
	for _, h := range all {
		if scope.AllowsTeam(h.TeamID) {
			filtered = append(filtered, h)
		}
	}
	return http.StatusOK, map[string]any{
		"items":      filtered,
		"totalCount": len(filtered),
	}
}

func (s *WebhookService) ListByTeamForStatus(ctx context.Context, companyID, teamID string) []domain.WebhookHandler {
	if s == nil || s.store == nil {
		return []domain.WebhookHandler{}
	}
	items, err := s.store.ListByTeam(ctx, companyID, teamID)
	if err != nil || items == nil {
		return []domain.WebhookHandler{}
	}
	return items
}

func (s *WebhookService) ListAllByCompany(ctx context.Context, companyID string) ([]domain.WebhookHandler, error) {
	if s == nil || s.store == nil {
		return []domain.WebhookHandler{}, nil
	}
	return s.store.ListByCompany(ctx, companyID)
}

func (s *WebhookService) GetWebhook(ctx context.Context, companyID, name string, version int, wantLive bool) (int, any) {
	h, v, err := s.store.GetVersion(ctx, companyID, name, version, wantLive)
	if errors.Is(err, domain.ErrWebhookHandlerNotFound) {
		return http.StatusNotFound, map[string]any{"error": "not_found", "message": fmt.Sprintf("webhook handler %q not found", name)}
	}
	if errors.Is(err, domain.ErrWebhookVersionNotFound) {
		return http.StatusNotFound, map[string]any{"error": "version_not_found", "message": fmt.Sprintf("requested version of %q not found", name)}
	}
	if err != nil {
		return http.StatusInternalServerError, map[string]any{"error": "load_failed", "message": "Failed to load webhook handler"}
	}
	if !postgres.TeamScopeFromContext(ctx).AllowsTeam(h.TeamID) {
		return http.StatusForbidden, map[string]any{"error": "access_denied", "message": "Access denied for this webhook handler"}
	}
	return http.StatusOK, map[string]any{
		"handler": h,
		"version": v,
	}
}

func (s *WebhookService) ListVersions(ctx context.Context, companyID, name string) (int, any) {
	h, versions, err := s.store.ListVersions(ctx, companyID, name)
	if errors.Is(err, domain.ErrWebhookHandlerNotFound) {
		return http.StatusNotFound, map[string]any{"error": "not_found", "message": fmt.Sprintf("webhook handler %q not found", name)}
	}
	if err != nil {
		return http.StatusInternalServerError, map[string]any{"error": "load_failed", "message": "Failed to list webhook handler versions"}
	}
	if !postgres.TeamScopeFromContext(ctx).AllowsTeam(h.TeamID) {
		return http.StatusForbidden, map[string]any{"error": "access_denied", "message": "Access denied for this webhook handler"}
	}
	return http.StatusOK, map[string]any{
		"handler":  h,
		"versions": versions,
	}
}

func (s *WebhookService) TestWebhook(ctx context.Context, companyID string, req TestWebhookRequest) (int, any) {
	compiled, err := webhook.Compile(req.Compiled, webhook.DefaultLimits)
	if err != nil {
		return http.StatusBadRequest, map[string]any{"error": "invalid_webhook", "message": err.Error()}
	}
	evPath := strings.TrimSpace(req.Event)
	if evPath == "" {
		evPath = compiled.Events[0]
	}
	matched := false
	for _, declared := range compiled.Events {
		if strings.EqualFold(declared, evPath) {
			evPath = declared
			matched = true
			break
		}
	}
	if !matched {
		return http.StatusBadRequest, map[string]any{
			"error":   "unsubscribed_event",
			"message": fmt.Sprintf("event %q is not in %q on: %v", evPath, compiled.Name, compiled.Events),
		}
	}
	svc, ev := normalizeServiceAndEvent("", evPath)
	raw := req.Payload
	if raw == nil {
		raw = map[string]any{}
	}
	deliveryID := strings.TrimSpace(req.ID)
	if deliveryID == "" {
		deliveryID = "test_evt_1"
	}
	out, execErr := compiled.Execute(ctx, webhook.EventInput{
		ID:      deliveryID,
		Name:    evPath,
		Service: svc,
		Event:   ev,
		Body:    unwrapWebhookBody(raw),
		Headers: extractWebhookHeaders(raw, req.Headers),
		Raw:     raw,
	})
	if execErr != nil {
		return http.StatusBadRequest, map[string]any{"error": "execution_failed", "message": execErr.Error()}
	}

	resolution := s.dryRunResolveThread(ctx, companyID, req.Team, out)

	return http.StatusOK, map[string]any{
		"handler": map[string]any{
			"name":          compiled.Name,
			"description":   compiled.Description,
			"events":        compiled.Events,
			"declaredSteps": compiled.DeclaredSteps,
		},
		"event":            evPath,
		"output":           out,
		"threadResolution": resolution,
	}
}

func (s *WebhookService) dryRunResolveThread(ctx context.Context, companyID, teamRef string, out *webhook.StepOutput) *WebhookThreadResolution {
	if out == nil || out.Skip != "" {
		return nil
	}
	refKey := strings.TrimSpace(out.Thread.RefKey)
	refVal := strings.TrimSpace(out.Thread.Value)
	rulebook := strings.TrimSpace(out.Thread.Rulebook)
	if refVal == "" {
		return &WebhookThreadResolution{
			Action:   "start_new",
			Rulebook: rulebook,
			General:  rulebook == "",
		}
	}
	if s.threadLookup != nil && strings.TrimSpace(companyID) != "" {
		if team, code, _ := s.resolveScopedTeam(ctx, companyID, teamRef); code == 0 && team != nil {
			if tid, rulebookRec, label, err := s.threadLookup.FindActiveThreadSummaryByRef(ctx, companyID, team.ID, refKey, refVal); err == nil && tid != "" {
				return &WebhookThreadResolution{
					Action:   "join_existing",
					ThreadID: tid,
					Rulebook: rulebookRec,
					Label:    label,
					RefKey:   refKey,
					RefValue: refVal,
				}
			}
		}
	}
	return &WebhookThreadResolution{
		Action:   "start_new",
		Rulebook: rulebook,
		General:  rulebook == "",
		RefKey:   refKey,
		RefValue: refVal,
	}
}

func (s *WebhookService) SubscribedEventsByTeam(ctx context.Context) (map[string][]string, error) {
	if s == nil || s.store == nil {
		return map[string][]string{}, nil
	}
	records, err := s.store.ListAllActiveLive(ctx)
	if err != nil {
		return nil, err
	}
	byTeam := make(map[string][]string)
	for _, rec := range records {
		key := rec.Handler.CompanyID + ":" + rec.Handler.TeamID
		byTeam[key] = append(byTeam[key], rec.Version.Events...)
	}
	return byTeam, nil
}

func (s *WebhookService) ExecuteLiveForEvent(
	ctx context.Context,
	companyID, teamID, deliveryID, serviceSlug, eventName string,
	rawPayload map[string]any,
) ([]ExecutedWebhookOutput, error) {
	if s == nil || s.store == nil {
		return nil, nil
	}
	records, err := s.store.ListActiveLiveByTeam(ctx, companyID, teamID)
	if err != nil {
		return nil, err
	}
	target := strings.ToLower(strings.TrimSpace(serviceSlug) + "." + strings.TrimSpace(eventName))
	matched := webhookSvcFilterRecordsForEvent(records, target)
	if len(matched) == 0 {
		return nil, nil
	}

	body := unwrapWebhookBody(rawPayload)
	headers := extractWebhookHeaders(rawPayload, nil)
	fullEventName := strings.TrimSpace(serviceSlug) + "." + strings.TrimSpace(eventName)

	outputs := make([]ExecutedWebhookOutput, 0, len(matched))
	for _, rec := range matched {
		compiled, cErr := s.getOrCompile(companyID, rec.Version)
		if cErr != nil {
			return nil, fmt.Errorf("compile live webhook %q v%d: %w", rec.Handler.Name, rec.Version.Version, cErr)
		}
		out, execErr := compiled.Execute(ctx, webhook.EventInput{
			ID:      deliveryID,
			Name:    fullEventName,
			Service: serviceSlug,
			Event:   eventName,
			Body:    body,
			Headers: headers,
			Raw:     rawPayload,
		})
		if execErr != nil {
			return nil, execErr
		}
		if out.Skip != "" {
			s.logger.Info("webhook event skipped by handler",
				zap.String("team_id", teamID),
				zap.String("handler", rec.Handler.Name),
				zap.String("event", fullEventName),
				zap.String("delivery_id", deliveryID),
				zap.String("reason", out.Skip))
		}
		outputs = append(outputs, ExecutedWebhookOutput{
			HandlerName: rec.Handler.Name,
			Version:     rec.Version.Version,
			Output:      out,
		})
	}
	return outputs, nil
}

func webhookSvcFilterRecordsForEvent(records []domain.LiveWebhookRecord, target string) []domain.LiveWebhookRecord {
	var matched []domain.LiveWebhookRecord
	for _, rec := range records {
		for _, ev := range rec.Version.Events {
			if strings.ToLower(strings.TrimSpace(ev)) == target {
				matched = append(matched, rec)
				break
			}
		}
	}
	return matched
}

func unwrapWebhookBody(raw map[string]any) map[string]any {
	if raw == nil {
		return map[string]any{}
	}
	if body, ok := raw["body"].(map[string]any); ok {
		return body
	}
	return raw
}

func extractWebhookHeaders(raw map[string]any, explicit map[string]string) map[string]string {
	out := map[string]string{}
	if raw != nil {
		if hdrs, ok := raw["headers"].(map[string]any); ok {
			for k, v := range hdrs {
				if v != nil {
					out[strings.ToLower(k)] = fmt.Sprint(v)
				}
			}
		}
	}
	for k, v := range explicit {
		out[strings.ToLower(k)] = v
	}
	return out
}
