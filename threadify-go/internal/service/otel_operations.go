package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"threadify-go/shared/ingestion"
	"threadify-go/shared/teams"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/repository/postgres"
)

type otelOperationsTeamResolver interface {
	ResolveTeam(ctx context.Context, companyID, teamRef string) (*domain.FusedTeamInfo, error)
}

type otelOperationsContractLister interface {
	ListForFlowGraph(ctx context.Context, companyID, contractFilter string, includeDrafts bool, limit int) ([]domain.ContractWithSelectedVersion, error)
}

type poolTeamResolver struct {
	pool *pgxpool.Pool
}

func (r poolTeamResolver) ResolveTeam(ctx context.Context, companyID, teamRef string) (*domain.FusedTeamInfo, error) {
	t, err := teams.ResolveActiveOrDefault(ctx, r.pool, companyID, strings.TrimSpace(teamRef), false)
	if err != nil {
		return nil, err
	}
	return &domain.FusedTeamInfo{
		CompanyID: companyID,
		ID:        t.ID,
		Name:      t.Name,
		Slug:      t.Slug,
		IsDefault: t.IsDefault,
	}, nil
}

// SaveOTelOperationsRequest is the body of PUT /v1/engine/otel-operations.
type SaveOTelOperationsRequest struct {
	Team     string                     `json:"team,omitempty"`
	Revision string                     `json:"revision"`
	Rows     []ingestion.OperationRule  `json:"rows"`
	Advanced ingestion.AdvancedPatterns `json:"advanced"`
}

// PreviewOTelOperationsRequest is the body of POST /v1/engine/otel-operations/preview.
type PreviewOTelOperationsRequest struct {
	Team        string                     `json:"team,omitempty"`
	Rows        []ingestion.OperationRule  `json:"rows"`
	Advanced    ingestion.AdvancedPatterns `json:"advanced"`
	SampleSpans []string                   `json:"sample_spans,omitempty"`
}

// OTelOperationsService manages per-team OTel operation configs, rolling-window tallies,
// daily volume previews, and rulebook step linkage.
type OTelOperationsService struct {
	store     ingestion.Store
	teams     otelOperationsTeamResolver
	contracts otelOperationsContractLister
	now       func() time.Time
}

func NewOTelOperationsService(
	store ingestion.Store,
	pool *pgxpool.Pool,
	contracts otelOperationsContractLister,
) *OTelOperationsService {
	var tr otelOperationsTeamResolver
	if pool != nil {
		tr = poolTeamResolver{pool: pool}
	}
	return &OTelOperationsService{
		store:     store,
		teams:     tr,
		contracts: contracts,
		now:       func() time.Time { return time.Now().UTC() },
	}
}

func (s *OTelOperationsService) resolveScopedTeam(ctx context.Context, companyID, teamRef string) (*domain.FusedTeamInfo, int, map[string]any) {
	scope := postgres.TeamScopeFromContext(ctx)
	requested := strings.TrimSpace(teamRef)
	if requested == "" && !scope.All && len(scope.TeamIDs) > 0 {
		requested = scope.TeamIDs[0]
	}
	if s.teams == nil {
		return nil, http.StatusServiceUnavailable, map[string]any{"error": "otel_operations_unavailable", "message": "Team resolver unavailable"}
	}
	info, err := s.teams.ResolveTeam(ctx, companyID, requested)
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

// GetOperations returns the team's OTel operations list, counts, rulebook links, and warnings.
func (s *OTelOperationsService) GetOperations(ctx context.Context, companyID, teamRef string, canManage bool) (int, any) {
	if s.store == nil {
		return http.StatusServiceUnavailable, map[string]any{"error": "otel_operations_unavailable", "message": "OTel operations store unavailable"}
	}
	team, code, errBody := s.resolveScopedTeam(ctx, companyID, teamRef)
	if code != 0 {
		return code, errBody
	}
	cfg, err := s.store.LoadConfig(ctx, companyID, team.ID)
	if err != nil {
		return http.StatusServiceUnavailable, map[string]any{"error": "otel_operations_unavailable", "message": "Failed to load OTel operations config"}
	}
	tallies, err := s.store.LoadTallies(ctx, companyID, team.ID, ingestion.DefaultWindowHours)
	if err != nil {
		return http.StatusServiceUnavailable, map[string]any{"error": "otel_operations_unavailable", "message": "Failed to load OTel operation tallies"}
	}
	rbSteps := s.loadTeamRulebookSteps(ctx, companyID, team.ID)
	view := ingestion.BuildTeamOperationsView(cfg, tallies, rbSteps, ingestion.DefaultWindowHours, s.now())
	view.TeamID = team.ID
	view.TeamName = team.Name
	view.TeamSlug = team.Slug
	view.CanManage = canManage
	return http.StatusOK, view
}

// SaveOperations validates and persists the team's OTel operation rows and advanced patterns.
func (s *OTelOperationsService) SaveOperations(ctx context.Context, companyID string, req SaveOTelOperationsRequest) (int, any) {
	if s.store == nil {
		return http.StatusServiceUnavailable, map[string]any{"error": "otel_operations_unavailable", "message": "OTel operations store unavailable"}
	}
	team, code, errBody := s.resolveScopedTeam(ctx, companyID, req.Team)
	if code != 0 {
		return code, errBody
	}
	normRows, err := ingestion.NormalizeRows(req.Rows)
	if err != nil {
		return http.StatusBadRequest, map[string]any{"error": "invalid_rows", "message": err.Error()}
	}
	normAdv, err := ingestion.NormalizeAdvanced(req.Advanced)
	if err != nil {
		return http.StatusBadRequest, map[string]any{"error": "invalid_advanced_patterns", "message": err.Error()}
	}
	saved, err := s.store.SaveConfig(ctx, companyID, team.ID, req.Revision, normRows, normAdv)
	if errors.Is(err, ingestion.ErrConflict) {
		return http.StatusConflict, map[string]any{"error": "conflict", "message": err.Error()}
	}
	if err != nil {
		return http.StatusServiceUnavailable, map[string]any{"error": "otel_operations_unavailable", "message": "Failed to save OTel operations config"}
	}
	tallies, err := s.store.LoadTallies(ctx, companyID, team.ID, ingestion.DefaultWindowHours)
	if err != nil {
		tallies = nil
	}
	rbSteps := s.loadTeamRulebookSteps(ctx, companyID, team.ID)
	view := ingestion.BuildTeamOperationsView(saved, tallies, rbSteps, ingestion.DefaultWindowHours, s.now())
	view.TeamID = team.ID
	view.TeamName = team.Name
	view.TeamSlug = team.Slug
	view.CanManage = true
	return http.StatusOK, view
}

// PreviewOperations computes estimated daily threads/spans, unproduced rulebook steps,
// and optional advanced pattern sample results without saving.
func (s *OTelOperationsService) PreviewOperations(ctx context.Context, companyID string, req PreviewOTelOperationsRequest) (int, any) {
	if s.store == nil {
		return http.StatusServiceUnavailable, map[string]any{"error": "otel_operations_unavailable", "message": "OTel operations store unavailable"}
	}
	team, code, errBody := s.resolveScopedTeam(ctx, companyID, req.Team)
	if code != 0 {
		return code, errBody
	}
	normRows, err := ingestion.NormalizeRows(req.Rows)
	if err != nil {
		return http.StatusBadRequest, map[string]any{"error": "invalid_rows", "message": err.Error()}
	}
	normAdv, err := ingestion.NormalizeAdvanced(req.Advanced)
	if err != nil {
		return http.StatusBadRequest, map[string]any{"error": "invalid_advanced_patterns", "message": err.Error()}
	}
	tallies, err := s.store.LoadTallies(ctx, companyID, team.ID, ingestion.DefaultWindowHours)
	if err != nil {
		return http.StatusServiceUnavailable, map[string]any{"error": "otel_operations_unavailable", "message": "Failed to load OTel operation tallies"}
	}
	rbSteps := s.loadTeamRulebookSteps(ctx, companyID, team.ID)
	proposed := ingestion.TeamConfig{
		TeamID:   team.ID,
		Rows:     normRows,
		Advanced: normAdv,
	}
	view := ingestion.BuildTeamOperationsView(proposed, tallies, rbSteps, ingestion.DefaultWindowHours, s.now())
	ticked := 0
	for _, op := range view.Operations {
		if op.Ticked {
			ticked++
		}
	}
	resp := ingestion.PreviewEstimateResponse{
		EstimatedThreadsPerDay:  view.EstimatedThreadsPerDay,
		EstimatedSpansPerDay:    view.EstimatedSpansPerDay,
		TickedOperations:        ticked,
		TotalOperations:         len(view.Operations),
		UnproducedRulebookSteps: view.UnproducedRulebookSteps,
	}
	if len(req.SampleSpans) > 0 {
		pr, pErr := ingestion.PreviewRules(normAdv.Include, normAdv.Exclude, req.SampleSpans)
		if pErr != nil {
			return http.StatusBadRequest, map[string]any{"error": "invalid_preview", "message": pErr.Error()}
		}
		resp.SampleResults = pr.Spans
	}
	return http.StatusOK, resp
}

func (s *OTelOperationsService) loadTeamRulebookSteps(ctx context.Context, companyID, teamID string) map[string][]ingestion.RulebookRef {
	result := make(map[string][]ingestion.RulebookRef)
	if s.contracts == nil {
		return result
	}
	items, err := s.contracts.ListForFlowGraph(ctx, companyID, "", true, 200)
	if err != nil {
		return result
	}
	seenPerStep := make(map[string]map[string]struct{})
	addStep := func(step string, ref ingestion.RulebookRef) {
		step = strings.TrimSpace(step)
		if step == "" || strings.HasPrefix(step, "$") {
			return
		}
		if seenPerStep[step] == nil {
			seenPerStep[step] = make(map[string]struct{})
		}
		if _, exists := seenPerStep[step][ref.ID]; exists {
			return
		}
		seenPerStep[step][ref.ID] = struct{}{}
		result[step] = append(result[step], ref)
	}

	for i := range items {
		c, ver := &items[i].Contract, &items[i].Version
		if c.IsDeleted || c.TeamID != teamID {
			continue
		}
		var parsed codeRulebookGraph
		if len(ver.Graph) == 0 || json.Unmarshal(ver.Graph, &parsed) != nil || parsed.Format != codeRulebookFormat {
			continue
		}
		ref := ingestion.RulebookRef{ID: c.ID, Name: c.Name}
		for _, r := range parsed.Rules {
			for _, on := range r.On {
				addStep(on, ref)
			}
			for _, before := range r.Before {
				addStep(before, ref)
			}
			if r.After != nil {
				for _, afterStep := range r.After.Steps {
					addStep(afterStep, ref)
				}
			}
		}
	}
	for step := range result {
		sort.Slice(result[step], func(i, j int) bool {
			return result[step][i].Name < result[step][j].Name
		})
	}
	return result
}
