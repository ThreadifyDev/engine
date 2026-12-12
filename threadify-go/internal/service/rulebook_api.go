package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	sharedauth "threadify-go/shared/auth"
	shderrors "threadify-go/shared/errors"
	"threadify-go/shared/teams"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/dto"
	"github.com/threadify/engine/internal/mapper"
	"github.com/threadify/engine/internal/repository/postgres"
	"github.com/threadify/engine/pkg/rulebook"
)

type rulebookPoolProvider interface {
	Pool() *pgxpool.Pool
}

type rulebookTeamResolver interface {
	ResolveTeam(ctx context.Context, companyID, idOrSlug string) (*teams.Team, error)
}

// RulebookStore is the persistence interface required by RulebookAPIService.
// *postgres.RulebookRepository satisfies this interface directly.
type RulebookStore interface {
	domain.RulebookRepository
	SetVersionStatus(
		ctx context.Context,
		rulebookID string,
		version int,
		status string,
		publishedBy *string,
		publishedAt *time.Time,
		setLive bool,
	) (*domain.StoredRulebook, *domain.StoredRulebookVersion, error)
	GetImporters(ctx context.Context, companyID, targetName string) (*domain.RulebookReach, error)
	GetRulebookReachByName(ctx context.Context, companyID, targetName string) (*domain.StoredRulebook, *domain.RulebookReach, error)
	GetRulebookWithAllVersions(ctx context.Context, companyID string, id, name *string, includeReach bool) (*domain.StoredRulebook, []*domain.StoredRulebookVersion, *domain.RulebookReach, error)
	ActiveImporters(ctx context.Context, companyID, targetName string, filter domain.ActiveImportersFilter) ([]domain.RulebookImporter, error)
	UpdateRulebookSharing(ctx context.Context, companyID, rulebookID, sharing string, teamIDs []string, actorID string) (*domain.StoredRulebook, []domain.RulebookImporter, error)
	SetRulebookDeprecation(ctx context.Context, companyID, rulebookID, message string, date *string, actorID string) (*domain.StoredRulebook, error)
	ClearRulebookDeprecation(ctx context.Context, companyID, rulebookID string) (*domain.StoredRulebook, error)
	GetImportStatusesBatch(ctx context.Context, companyID string, rulebookIDs []string) (map[string]domain.RulebookImportStatuses, error)
}

// BacktestReader loads historical threads and recorded steps for stateless rulebook backtesting.
type BacktestReader interface {
	QueryThreads(ctx context.Context, companyID string, sel postgres.BacktestThreadSelector) ([]postgres.BacktestThreadData, error)
}

// RulebookAPIService implements the `/v1/rulebooks` HTTP APIs shared by the CLI
// (`threadify rule`) and the dashboard Rulebook page.
type RulebookAPIService struct {
	store         RulebookStore
	planSvc       domain.PlanService
	codeRulebooks *CodeRulebookService
	backtest      BacktestReader
	logger        *zap.Logger
}

// NewRulebookAPIService creates a RulebookAPIService.
func NewRulebookAPIService(
	store RulebookStore,
	planSvc domain.PlanService,
	codeRulebooks *CodeRulebookService,
	backtest BacktestReader,
	logger *zap.Logger,
) *RulebookAPIService {
	if logger == nil {
		logger = zap.NewNop()
	}
	if codeRulebooks == nil && store != nil {
		codeRulebooks = NewCodeRulebookService(store, nil, logger)
	}
	return &RulebookAPIService{
		store:         store,
		planSvc:       planSvc,
		codeRulebooks: codeRulebooks,
		backtest:      backtest,
		logger:        logger,
	}
}

// Store is where rulebooks and their versions are kept, for the GraphQL reads.
func (s *RulebookAPIService) Store() RulebookStore { return s.store }

// InvalidateLiveCache clears cached live-version pointers and sharing state.
func (s *RulebookAPIService) InvalidateLiveCache() {
	if s != nil && s.codeRulebooks != nil {
		s.codeRulebooks.InvalidateLiveCache()
	}
}

// SyncRulebookRequest is the JSON payload for POST /v1/rulebooks/sync.
type SyncRulebookRequest struct {
	CreateOnly  bool    `json:"-"`
	CreationID  string  `json:"-"`
	Source      string  `json:"source"`
	Compiled    string  `json:"compiled"`
	BaseVersion *int    `json:"baseVersion,omitempty"`
	Force       bool    `json:"force,omitempty"`
	Publish     bool    `json:"publish,omitempty"`
	Origin      string  `json:"origin,omitempty"`
	GitCommit   *string `json:"gitCommit,omitempty"`
	Team        string  `json:"team,omitempty"`
}

// SyncRulebookResponse is returned by POST /v1/rulebooks/sync.
type SyncRulebookResponse struct {
	Rulebook          *dto.Rulebook                    `json:"rulebook"`
	RulebookVersion   *dto.RulebookVersion             `json:"version"`
	Reach             *domain.RulebookReach            `json:"reach,omitempty"`
	DeprecatedImports []domain.DeprecatedImportWarning `json:"deprecatedImports,omitempty"`
	Warnings          []string                         `json:"warnings,omitempty"`
	Created           bool                             `json:"created"`
	Unchanged         bool                             `json:"unchanged,omitempty"`
}

// SyncConflictResponse is returned with HTTP 409 when baseVersion lags behind latestVersion.
type SyncConflictResponse struct {
	Message             string  `json:"message"`
	ExpectedBaseVersion int     `json:"expectedBaseVersion"`
	RemoteLatestVersion int     `json:"remoteLatestVersion"`
	RemoteLiveVersion   *int    `json:"remoteLiveVersion,omitempty"`
	RemoteSource        string  `json:"remoteSource"`
	RemoteContentHash   string  `json:"remoteContentHash"`
	RemoteStatus        string  `json:"remoteStatus"`
	RemoteOrigin        string  `json:"remoteOrigin"`
	RemoteCreatedBy     string  `json:"remoteCreatedBy"`
	RemoteGitCommit     *string `json:"remoteGitCommit,omitempty"`
}

// RulebookDetailResponse is returned by GET /v1/rulebooks/:name.
type RulebookDetailResponse struct {
	Rulebook *dto.Rulebook         `json:"rulebook"`
	Version  *dto.RulebookVersion  `json:"version"`
	Reach    *domain.RulebookReach `json:"reach,omitempty"`
}

// RulebookVersionsResponse is returned by GET /v1/rulebooks/:name/versions.
type RulebookVersionsResponse struct {
	Rulebook *dto.Rulebook          `json:"rulebook"`
	Versions []*dto.RulebookVersion `json:"versions"`
	Reach    *domain.RulebookReach  `json:"reach,omitempty"`
}

// TransitionStatusRequest is the JSON payload for POST /v1/rulebooks/:name/versions/:version/status.
type TransitionStatusRequest struct {
	Status string `json:"status"`
}

// UpdateRulebookSharingRequest is the JSON payload for PUT /v1/rulebooks/:name/sharing.
type UpdateRulebookSharingRequest struct {
	Sharing string   `json:"sharing"`
	Teams   []string `json:"teams,omitempty"`
}

// UpdateRulebookSharingResponse is returned by PUT /v1/rulebooks/:name/sharing.
type UpdateRulebookSharingResponse struct {
	Rulebook          *dto.Rulebook             `json:"rulebook"`
	Sharing           string                    `json:"sharing"`
	SharedTeams       []string                  `json:"sharedTeams"`
	AffectedImporters []domain.RulebookImporter `json:"affectedImporters"`
}

// SetRulebookDeprecationRequest is the JSON payload for PUT /v1/rulebooks/:name/deprecation.
type SetRulebookDeprecationRequest struct {
	Message string  `json:"message"`
	Date    *string `json:"date,omitempty"`
}

// RulebookDeprecationResponse is returned by PUT/DELETE /v1/rulebooks/:name/deprecation.
type RulebookDeprecationResponse struct {
	Rulebook    *dto.Rulebook               `json:"rulebook"`
	Deprecation *domain.RulebookDeprecation `json:"deprecation"`
}

// BacktestOverride supplies unsynced compiled JS for an imported local rulebook.
type BacktestOverride struct {
	Compiled string `json:"compiled"`
}

// BacktestRulebookRequest is the JSON payload for POST /v1/rulebooks/test.
type BacktestRulebookRequest struct {
	Compiled       string                          `json:"compiled"`
	Source         string                          `json:"source,omitempty"`
	Overrides      map[string]BacktestOverride     `json:"overrides,omitempty"`
	AgainstVersion int                             `json:"againstVersion,omitempty"`
	PrivateKeys    []string                        `json:"privateKeys,omitempty"`
	Selectors      postgres.BacktestThreadSelector `json:"selectors"`
}

// BacktestViolation describes a single rule failure on a backtested thread.
type BacktestViolation struct {
	Step           string `json:"step"`
	Rule           string `json:"rule"`
	SourceRulebook string `json:"sourceRulebook"`
	SourceVersion  int    `json:"sourceVersion,omitempty"`
	Severity       string `json:"severity"`
	Outcome        string `json:"outcome"`
	Message        string `json:"message"`
	Evidence       any    `json:"evidence,omitempty"`
}

// BacktestThreadExample summarizes one example thread with violations or changes.
type BacktestThreadExample struct {
	ThreadID  string              `json:"threadId"`
	Status    string              `json:"status"`
	Refs      map[string]string   `json:"refs,omitempty"`
	Tags      []string            `json:"tags,omitempty"`
	Added     []BacktestViolation `json:"added,omitempty"`
	Resolved  []BacktestViolation `json:"resolved,omitempty"`
	Unchanged []BacktestViolation `json:"unchanged,omitempty"`
	WouldPass bool                `json:"wouldPass"`
}

// BacktestRulebookResponse is returned by POST /v1/rulebooks/test.
type BacktestRulebookResponse struct {
	Rulebook            string                           `json:"rulebook"`
	BaselineVersion     *int                             `json:"baselineVersion,omitempty"`
	OverridesUsed       []string                         `json:"overridesUsed,omitempty"`
	ThreadsEvaluated    int                              `json:"threadsEvaluated"`
	WouldPass           int                              `json:"wouldPass"`
	WouldFail           int                              `json:"wouldFail"`
	BaselineViolations  int                              `json:"baselineViolations"`
	CandidateViolations int                              `json:"candidateViolations"`
	NewViolations       int                              `json:"newViolations"`
	ResolvedViolations  int                              `json:"resolvedViolations"`
	UnchangedViolations int                              `json:"unchangedViolations"`
	Examples            []BacktestThreadExample          `json:"examples"`
	DeprecatedImports   []domain.DeprecatedImportWarning `json:"deprecatedImports,omitempty"`
	Warnings            []string                         `json:"warnings,omitempty"`
}

// GetRulebook fetches a rulebook by name and version (or live/latest).
func (s *RulebookAPIService) GetRulebook(ctx context.Context, companyID, name string, version *int, status string) (int, any) {
	wantLive := (version == nil || *version <= 0) && strings.EqualFold(status, domain.RulebookVersionStatusLive)
	targetVer := -1
	if version != nil && *version > 0 {
		targetVer = *version
	} else if wantLive {
		targetVer = 0
	}
	rulebookRec, ver, err := s.store.GetRulebookAndVersionByName(ctx, name, companyID, targetVer)
	if err != nil && rulebookRec == nil {
		if errors.Is(err, shderrors.ErrRulebookNotFound) {
			return 404, map[string]string{"message": fmt.Sprintf("Rulebook %q not found", name)}
		}
		return 500, map[string]string{"message": "Failed to load rulebook"}
	}
	if !postgres.TeamScopeFromContext(ctx).AllowsRulebookRead(rulebookRec) {
		return 403, map[string]string{"message": "Access denied: rulebook belongs to another team"}
	}
	if wantLive && (rulebookRec.LiveVersion == nil || *rulebookRec.LiveVersion <= 0) {
		return 404, map[string]string{"message": fmt.Sprintf("Rulebook %q has no live published version", name)}
	}
	if err != nil || ver == nil {
		if err == nil || errors.Is(err, shderrors.ErrRulebookNotFound) {
			return 404, map[string]string{"message": "Rulebook version not found"}
		}
		return 500, map[string]string{"message": "Failed to load rulebook version"}
	}

	verDTO, err := mapper.ToRulebookVersionDTO(ver, rulebookRec.Name)
	if err != nil {
		return 500, map[string]string{"message": "Failed to serialize rulebook version"}
	}
	reach, _ := s.store.GetImporters(ctx, companyID, rulebookRec.Name)
	return 200, RulebookDetailResponse{
		Rulebook: mapper.ToRulebookDTO(rulebookRec),
		Version:  verDTO,
		Reach:    reach,
	}
}

// GetReach returns all rulebooks importing targetName.
func (s *RulebookAPIService) GetReach(ctx context.Context, companyID, name string) (int, any) {
	rulebookRec, reach, err := s.store.GetRulebookReachByName(ctx, companyID, name)
	if err != nil || rulebookRec == nil {
		if errors.Is(err, shderrors.ErrRulebookNotFound) {
			return 404, map[string]string{"message": fmt.Sprintf("Rulebook %q not found", name)}
		}
		return 500, map[string]string{"message": "Failed to load rulebook"}
	}
	if !postgres.TeamScopeFromContext(ctx).AllowsRulebookRead(rulebookRec) {
		return 403, map[string]string{"message": "Access denied: rulebook belongs to another team"}
	}
	return 200, reach
}

// RulebookResultsReader counts what a rulebook version caught on real threads.
// *postgres.BacktestRepository satisfies it.
type RulebookResultsReader interface {
	VersionResults(ctx context.Context, companyID, name string, version int, since time.Time, recent int) (*postgres.RulebookResults, error)
}

// RulebookResultsResponse is what the rulebookResults GraphQL query returns.
type RulebookResultsResponse struct {
	Name    string    `json:"name"`
	Version int       `json:"version"`
	Days    int       `json:"days"`
	Since   time.Time `json:"since"`
	*postgres.RulebookResults
}

// GetResults returns what one version caught over the last `days` days:
// threads checked, how they turned out, rules broken most, and the latest
// violations. Without a version it reports the live one, else the latest.
func (s *RulebookAPIService) GetResults(ctx context.Context, companyID, name string, version *int, days int, now time.Time) (int, any) {
	reader, ok := s.backtest.(RulebookResultsReader)
	if !ok || reader == nil {
		return 503, map[string]string{"message": "Results need the Engine's PostgreSQL store"}
	}
	if days <= 0 {
		days = 30
	}
	if days > 365 {
		return 400, map[string]string{"message": "days must be between 1 and 365"}
	}
	targetVer := 0
	if version != nil && *version > 0 {
		targetVer = *version
	}
	rulebookRec, ver, err := s.store.GetRulebookAndVersionByName(ctx, name, companyID, targetVer)
	if err != nil && rulebookRec == nil {
		if errors.Is(err, shderrors.ErrRulebookNotFound) {
			return 404, map[string]string{"message": fmt.Sprintf("Rulebook %q not found", name)}
		}
		return 500, map[string]string{"message": "Failed to load rulebook"}
	}
	if !postgres.TeamScopeFromContext(ctx).AllowsRulebookRead(rulebookRec) {
		return 403, map[string]string{"message": "Access denied: rulebook belongs to another team"}
	}
	if err != nil || ver == nil {
		if err == nil || errors.Is(err, shderrors.ErrRulebookNotFound) {
			return 404, map[string]string{"message": "Rulebook version not found"}
		}
		return 500, map[string]string{"message": "Failed to load rulebook version"}
	}
	since := now.UTC().Add(-time.Duration(days) * 24 * time.Hour)
	results, err := reader.VersionResults(ctx, companyID, rulebookRec.Name, ver.Version, since, 20)
	if err != nil {
		s.logger.Error("rulebook results failed", zap.String("rulebook", rulebookRec.Name), zap.Int("version", ver.Version), zap.Error(err))
		return 500, map[string]string{"message": "Failed to load rulebook results"}
	}
	return 200, RulebookResultsResponse{Name: rulebookRec.Name, Version: ver.Version, Days: days, Since: since, RulebookResults: results}
}

// SyncRulebook uploads a compiled + authored rulebook as a new draft version (or live when publish=true).
func (s *RulebookAPIService) SyncRulebook(ctx context.Context, ownerID, companyID, actorID string, req SyncRulebookRequest) (int, any) {
	if strings.TrimSpace(req.Compiled) == "" {
		return 400, map[string]string{"message": "compiled JavaScript is required"}
	}
	compiled, statusCode, errResp := compileUpload(req.Compiled)
	if statusCode != 0 {
		return statusCode, errResp
	}
	source := req.Source
	if strings.TrimSpace(source) == "" {
		source = req.Compiled
	}
	origin := normalizeOrigin(req.Origin)

	existing, latest, err := s.store.GetRulebookAndVersionByName(ctx, compiled.Name, companyID, -1)
	if err != nil && !errors.Is(err, shderrors.ErrRulebookNotFound) {
		return 500, map[string]string{"message": "Failed to look up rulebook"}
	}
	if existing != nil && !postgres.TeamScopeFromContext(ctx).AllowsTeam(existing.TeamID) {
		return 403, map[string]string{"message": "Access denied: rulebook belongs to another team"}
	}
	if existing != nil && req.CreateOnly {
		return 409, map[string]string{"message": "A rulebook with this name already exists"}
	}

	var newTeamID string
	var importerTeamID string
	if existing != nil {
		importerTeamID = existing.TeamID
	} else {
		var teamStatus int
		var teamErr any
		newTeamID, teamStatus, teamErr = s.resolveNewRulebookTeamID(ctx, companyID, req.Team)
		if teamStatus != 0 {
			return teamStatus, teamErr
		}
		importerTeamID = newTeamID
		if importerTeamID == "" {
			importerTeamID = s.resolveDefaultTeamID(ctx, companyID)
		}
	}

	// Validate imports exist, are permitted by sharing rules, and form no cycles.
	if err := s.validateImports(ctx, companyID, importerTeamID, compiled, req.Publish); err != nil {
		status := 400
		if errors.Is(err, shderrors.ErrAccessDenied) {
			status = 403
		}
		return status, map[string]any{
			"message": "Rulebook imports are not valid",
			"errors":  []string{err.Error()},
		}
	}
	depImports, depWarnings := s.collectDeprecatedImports(ctx, companyID, compiled, nil)

	graphJSON, err := codeRulebookGraphJSON(compiled)
	if err != nil {
		return 500, map[string]string{"message": "Failed to describe rulebook"}
	}
	hash := calculateContentHash(source + "\x00" + req.Compiled)
	now := time.Now()
	versionStatus := domain.RulebookVersionStatusDraft
	var pubAt *time.Time
	var pubBy *string
	if req.Publish {
		versionStatus = domain.RulebookVersionStatusLive
		pubAt = &now
		pubBy = &actorID
	}

	if existing == nil {
		// Verify Registry license access before creating a new rulebook.
		if s.planSvc != nil {
			if err := s.planSvc.CheckCompany(ctx, companyID); err != nil {
				return 500, map[string]string{"message": "Failed to verify Threadify license"}
			}
		}
		teamID := newTeamID
		if teamID == "" {
			teamID = importerTeamID
		}
		var liveVer *int
		if req.Publish {
			v := 1
			liveVer = &v
		}
		rulebookModel := &domain.StoredRulebook{
			ID:            createResourceID(req.CreationID),
			Name:          compiled.Name,
			CompanyID:     companyID,
			TeamID:        teamID,
			ContentHash:   &hash,
			LatestVersion: 1,
			LiveVersion:   liveVer,
			OwnerID:       ownerID,
			CreatedAt:     now,
			UpdatedAt:     now,
		}
		versionModel := &domain.StoredRulebookVersion{
			ID:          uuid.New().String(),
			Version:     1,
			Content:     req.Compiled,
			Source:      source,
			ContentHash: hash,
			RulebookID:  rulebookModel.ID,
			CreatedBy:   actorID,
			Graph:       graphJSON,
			Status:      versionStatus,
			Origin:      origin,
			GitCommit:   req.GitCommit,
			PublishedAt: pubAt,
			PublishedBy: pubBy,
			Imports:     domainImportsFromRulebook(compiled),
			CreatedAt:   now,
			UpdatedAt:   now,
		}
		if err := s.store.CreateRulebookWithVersion(ctx, rulebookModel, versionModel); err != nil {
			if errors.Is(err, shderrors.ErrRulebookAlreadyExists) {
				return 409, map[string]string{"message": "A rulebook with this name already exists; pull and retry"}
			}
			if status, ok := teams.HTTPStatus(err); ok {
				return status, map[string]string{"message": err.Error()}
			}
			s.logger.Error("create rulebook failed", zap.Error(err))
			return 500, map[string]string{"message": "Failed to create rulebook"}
		}
		s.codeRulebooks.InvalidateLiveCache()
		verDTO, err := mapper.ToRulebookVersionDTO(versionModel, rulebookModel.Name)
		if err != nil {
			return 500, map[string]string{"message": "Failed to serialize rulebook version"}
		}
		reach, _ := s.store.GetImporters(ctx, companyID, rulebookModel.Name)
		return 200, SyncRulebookResponse{
			Rulebook:          mapper.ToRulebookDTO(rulebookModel),
			RulebookVersion:   verDTO,
			Reach:             reach,
			DeprecatedImports: depImports,
			Warnings:          depWarnings,
			Created:           true,
		}
	}

	if latest == nil {
		return 500, map[string]string{"message": "Failed to load latest rulebook version"}
	}

	// Optimistic lock check against the caller's baseVersion.
	if !req.Force && req.BaseVersion != nil && *req.BaseVersion != existing.LatestVersion {
		return 409, SyncConflictResponse{
			Message:             fmt.Sprintf("Rulebook %q was updated to v%d since your last pull (v%d). Run `threadify rule pull %s`, merge, and sync again, or pass --force.", existing.Name, existing.LatestVersion, *req.BaseVersion, existing.Name),
			ExpectedBaseVersion: *req.BaseVersion,
			RemoteLatestVersion: existing.LatestVersion,
			RemoteLiveVersion:   existing.LiveVersion,
			RemoteSource:        latest.Source,
			RemoteContentHash:   latest.ContentHash,
			RemoteStatus:        latest.Status,
			RemoteOrigin:        latest.Origin,
			RemoteCreatedBy:     latest.CreatedBy,
			RemoteGitCommit:     latest.GitCommit,
		}
	}

	// Unchanged content handling: idempotent if status matches, or promote draft -> live when --publish is requested.
	if latest.ContentHash == hash {
		if req.Publish && latest.Status != domain.RulebookVersionStatusLive {
			updatedRulebook, updatedVersion, err := s.store.SetVersionStatus(
				ctx, existing.ID, latest.Version, domain.RulebookVersionStatusLive, &actorID, &now, true,
			)
			if err != nil {
				return 500, map[string]string{"message": "Failed to publish existing draft version"}
			}
			s.codeRulebooks.InvalidateLiveCache()
			verDTO, err := mapper.ToRulebookVersionDTO(updatedVersion, updatedRulebook.Name)
			if err != nil {
				return 500, map[string]string{"message": "Failed to serialize rulebook version"}
			}
			reach, _ := s.store.GetImporters(ctx, companyID, updatedRulebook.Name)
			return 200, SyncRulebookResponse{
				Rulebook:          mapper.ToRulebookDTO(updatedRulebook),
				RulebookVersion:   verDTO,
				Reach:             reach,
				DeprecatedImports: depImports,
				Warnings:          depWarnings,
				Unchanged:         false,
			}
		}
		verDTO, err := mapper.ToRulebookVersionDTO(latest, existing.Name)
		if err != nil {
			return 500, map[string]string{"message": "Failed to serialize rulebook version"}
		}
		reach, _ := s.store.GetImporters(ctx, companyID, existing.Name)
		return 200, SyncRulebookResponse{
			Rulebook:          mapper.ToRulebookDTO(existing),
			RulebookVersion:   verDTO,
			Reach:             reach,
			DeprecatedImports: depImports,
			Warnings:          depWarnings,
			Unchanged:         true,
		}
	}

	// Verify Registry license access before publishing a new rulebook version.
	if s.planSvc != nil {
		if err := s.planSvc.CheckCompany(ctx, companyID); err != nil {
			return 500, map[string]string{"message": "Failed to verify Threadify license"}
		}
	}

	next := existing.LatestVersion + 1
	var liveVer *int
	if req.Publish {
		liveVer = &next
	}
	versionModel := &domain.StoredRulebookVersion{
		ID:          uuid.New().String(),
		Version:     next,
		Content:     req.Compiled,
		Source:      source,
		ContentHash: hash,
		RulebookID:  existing.ID,
		CreatedBy:   actorID,
		Graph:       graphJSON,
		Status:      versionStatus,
		Origin:      origin,
		GitCommit:   req.GitCommit,
		PublishedAt: pubAt,
		PublishedBy: pubBy,
		Imports:     domainImportsFromRulebook(compiled),
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	updateParams := domain.UpdateRulebookParams{
		RulebookID:      existing.ID,
		Description:     existing.Description,
		ContentHash:     hash,
		LatestVersion:   next,
		LiveVersion:     liveVer,
		ExpectedVersion: existing.LatestVersion,
		UpdatedAt:       now,
	}
	updated, err := s.store.UpdateAndCreateVersion(ctx, updateParams, versionModel, req.Publish)
	if err != nil {
		if strings.Contains(err.Error(), "concurrent update detected") {
			return 409, map[string]string{"message": "The rulebook was updated by another process. Please pull and try again."}
		}
		return 500, map[string]string{"message": "Failed to update rulebook"}
	}
	if req.Publish {
		s.codeRulebooks.InvalidateLiveCache()
	}
	verDTO, err := mapper.ToRulebookVersionDTO(versionModel, updated.Name)
	if err != nil {
		return 500, map[string]string{"message": "Failed to serialize rulebook version"}
	}
	reach, _ := s.store.GetImporters(ctx, companyID, updated.Name)
	return 200, SyncRulebookResponse{
		Rulebook:          mapper.ToRulebookDTO(updated),
		RulebookVersion:   verDTO,
		Reach:             reach,
		DeprecatedImports: depImports,
		Warnings:          depWarnings,
		Created:           false,
	}
}

// TransitionStatus moves a rulebook version through Draft -> Testing -> Live -> Archived.
// Publishing marks the previously live version as replaced, and the live version
// can't be archived until another version is published.
func (s *RulebookAPIService) TransitionStatus(ctx context.Context, companyID, actorID, name string, version int, target string) (int, any) {
	target = strings.ToLower(strings.TrimSpace(target))
	switch target {
	case domain.RulebookVersionStatusTesting, domain.RulebookVersionStatusLive, domain.RulebookVersionStatusArchived:
	default:
		return 400, map[string]string{"message": "status must be testing, live, or archived"}
	}

	rulebookRec, ver, err := s.store.GetRulebookAndVersionByName(ctx, name, companyID, version)
	if err != nil && rulebookRec == nil {
		if errors.Is(err, shderrors.ErrRulebookNotFound) {
			return 404, map[string]string{"message": fmt.Sprintf("Rulebook %q not found", name)}
		}
		return 500, map[string]string{"message": "Failed to load rulebook"}
	}
	if !postgres.TeamScopeFromContext(ctx).AllowsTeam(rulebookRec.TeamID) {
		return 403, map[string]string{"message": "Access denied: rulebook belongs to another team"}
	}
	if err != nil || ver == nil {
		if err == nil || errors.Is(err, shderrors.ErrRulebookNotFound) {
			return 404, map[string]string{"message": "Rulebook version not found"}
		}
		return 500, map[string]string{"message": "Failed to load rulebook version"}
	}

	if target == domain.RulebookVersionStatusArchived && rulebookRec.LiveVersion != nil && *rulebookRec.LiveVersion == version {
		return 400, map[string]string{"message": fmt.Sprintf("Version %d is live. Publish another version before archiving it.", version)}
	}
	if !allowedStatusTransition(ver.Status, target) {
		return 400, map[string]string{"message": fmt.Sprintf("Cannot transition rulebook version from %q to %q", ver.Status, target)}
	}

	var pubAt *time.Time
	var pubBy *string
	setLive := false
	if target == domain.RulebookVersionStatusLive {
		compiled, err := rulebook.Compile(ver.Content, rulebook.DefaultLimits)
		if err != nil {
			return 400, map[string]string{"message": fmt.Sprintf("Cannot publish invalid rulebook: %v", err)}
		}
		if err := s.validateImports(ctx, companyID, rulebookRec.TeamID, compiled, true); err != nil {
			status := 400
			if errors.Is(err, shderrors.ErrAccessDenied) {
				status = 403
			}
			return status, map[string]string{"message": fmt.Sprintf("Cannot publish rulebook: %v", err)}
		}
		now := time.Now()
		pubAt = &now
		pubBy = &actorID
		setLive = true
	}

	updatedRulebook, updatedVersion, err := s.store.SetVersionStatus(ctx, rulebookRec.ID, version, target, pubBy, pubAt, setLive)
	if err != nil {
		return 500, map[string]string{"message": "Failed to update rulebook status"}
	}
	s.codeRulebooks.InvalidateLiveCache()
	verDTO, err := mapper.ToRulebookVersionDTO(updatedVersion, updatedRulebook.Name)
	if err != nil {
		return 500, map[string]string{"message": "Failed to serialize rulebook version"}
	}
	reach, _ := s.store.GetImporters(ctx, companyID, updatedRulebook.Name)
	return 200, RulebookDetailResponse{
		Rulebook: mapper.ToRulebookDTO(updatedRulebook),
		Version:  verDTO,
		Reach:    reach,
	}
}

// BacktestRulebook evaluates an unsynced compiled rulebook (plus optional local
// overrides for imported rulebooks) against historical threads without mutating state.
func (s *RulebookAPIService) BacktestRulebook(ctx context.Context, companyID string, req BacktestRulebookRequest) (int, any) {
	return s.backtestRulebookWithThreads(ctx, companyID, req, nil, nil)
}

func (s *RulebookAPIService) backtestRulebookWithThreads(
	ctx context.Context,
	companyID string,
	req BacktestRulebookRequest,
	preloadedThreads []postgres.BacktestThreadData,
	preloadedExisting *domain.StoredRulebook,
) (int, any) {
	if preloadedThreads == nil && s.backtest == nil {
		return 503, map[string]string{"message": "Backtest query store is not available"}
	}
	if strings.TrimSpace(req.Compiled) == "" {
		return 400, map[string]string{"message": "compiled JavaScript is required"}
	}
	candidate, statusCode, errResp := compileUpload(req.Compiled)
	if statusCode != 0 {
		return statusCode, errResp
	}

	overrides := make(map[string]*rulebook.Rulebook, len(req.Overrides))
	var overridesUsed []string
	for name, ov := range req.Overrides {
		if strings.TrimSpace(ov.Compiled) == "" {
			continue
		}
		ovRB, st, er := compileUpload(ov.Compiled)
		if st != 0 {
			return st, er
		}
		if ovRB.Name != name {
			return 400, map[string]string{"message": fmt.Sprintf("Override %q compiled as rulebook %q", name, ovRB.Name)}
		}
		overrides[name] = ovRB
		overridesUsed = append(overridesUsed, name)
	}

	scope := postgres.TeamScopeFromContext(ctx)
	existing := preloadedExisting
	if existing == nil {
		existing, _ = s.store.GetByNameAndCompany(ctx, candidate.Name, companyID)
	}
	baselineAllowed := true
	if !scope.All && existing != nil && !scope.AllowsRulebookRead(existing) {
		baselineAllowed = false
	}
	importerTeamID := sharedauth.CallerTeamID(ctx)
	if existing != nil {
		if scope.AllowsTeam(existing.TeamID) {
			importerTeamID = existing.TeamID
		} else if baselineAllowed && s.candidateImportsSubsetOfExisting(ctx, companyID, existing, candidate) {
			importerTeamID = existing.TeamID
		}
	}
	if importerTeamID == "" {
		importerTeamID = s.resolveDefaultTeamID(ctx, companyID)
	}
	if err := validateImportSharing(ctx, s.store, companyID, importerTeamID, candidate, overrides); err != nil {
		return 403, map[string]any{
			"message": "Failed to resolve candidate rulebook imports",
			"errors":  []string{err.Error()},
		}
	}

	candidateBundle, err := s.codeRulebooks.BuildBundleForCandidate(ctx, companyID, candidate, overrides)
	if err != nil {
		return 400, map[string]any{
			"message": "Failed to resolve candidate rulebook imports",
			"errors":  []string{err.Error()},
		}
	}

	// Resolve baseline bundle (live or requested againstVersion) if available and visible to caller's team.
	var baselineBundle *rulebook.Bundle
	var baselineVer *int
	if req.AgainstVersion > 0 {
		if !baselineAllowed {
			return 403, map[string]string{"message": "Access denied: rulebook belongs to another team"}
		}
		v, b, err := s.codeRulebooks.ResolveBundle(ctx, candidate.Name, req.AgainstVersion, companyID, nil)
		if err != nil {
			return 404, map[string]string{"message": fmt.Sprintf("Baseline version %d unavailable: %v", req.AgainstVersion, err)}
		}
		baselineBundle = b
		baselineVer = &v
	} else if baselineAllowed {
		if v, b, err := s.codeRulebooks.ResolveBundle(ctx, candidate.Name, 0, companyID, nil); err == nil {
			baselineBundle = b
			baselineVer = &v
		}
	}

	sel := req.Selectors
	if sel.Rulebook == "*" {
		sel.Rulebook = ""
	} else if sel.Rulebook == "" && len(sel.Refs) == 0 && sel.Step == "" && sel.Tag == "" && candidate.Name != "" {
		// Default to the rulebook's own rulebook so backtesting doesn't pull in
		// threads belonging to unrelated rulebooks. Pass rulebook="*" (or any
		// explicit ref/step/tag selector) to evaluate across all rulebooks.
		sel.Rulebook = candidate.Name
	}

	threads := preloadedThreads
	if threads == nil {
		var err error
		threads, err = s.backtest.QueryThreads(ctx, companyID, sel)
		if err != nil {
			s.logger.Error("backtest thread query failed", zap.Error(err))
			return 500, map[string]string{"message": "Failed to query threads for backtest"}
		}
	}

	const maxExamples = 25
	depImports, depWarnings := s.collectDeprecatedImports(ctx, companyID, candidate, overrides)
	resp := BacktestRulebookResponse{
		Rulebook:          candidate.Name,
		BaselineVersion:   baselineVer,
		OverridesUsed:     overridesUsed,
		Examples:          make([]BacktestThreadExample, 0),
		DeprecatedImports: depImports,
		Warnings:          depWarnings,
	}

	relProvider, _ := s.backtest.(backtestRelationProvider)
	for _, item := range threads {
		if err := ctx.Err(); err != nil {
			return 499, map[string]string{"message": "Backtest cancelled"}
		}
		resp.ThreadsEvaluated++
		candViolations, err := replayThreadWithRelations(ctx, candidateBundle, item, req.PrivateKeys, companyID, relProvider)
		if err != nil {
			s.logger.Warn("candidate backtest replay error", zap.String("thread_id", item.Thread.ID), zap.Error(err))
			continue
		}
		var baseViolations []BacktestViolation
		if baselineBundle != nil {
			baseViolations, err = replayThreadWithRelations(ctx, baselineBundle, item, req.PrivateKeys, companyID, relProvider)
			if err != nil {
				s.logger.Warn("baseline backtest replay error", zap.String("thread_id", item.Thread.ID), zap.Error(err))
			}
		}

		if len(candViolations) == 0 {
			resp.WouldPass++
		} else {
			resp.WouldFail++
		}
		resp.CandidateViolations += len(candViolations)
		resp.BaselineViolations += len(baseViolations)

		added, resolved, unchanged := diffViolations(baseViolations, candViolations)
		resp.NewViolations += len(added)
		resp.ResolvedViolations += len(resolved)
		resp.UnchangedViolations += len(unchanged)

		if len(resp.Examples) < maxExamples && (len(added) > 0 || len(resolved) > 0 || len(unchanged) > 0) {
			resp.Examples = append(resp.Examples, BacktestThreadExample{
				ThreadID:  item.Thread.ID,
				Status:    string(item.Thread.Status),
				Refs:      item.Thread.Refs,
				Tags:      item.Thread.Tags,
				Added:     added,
				Resolved:  resolved,
				Unchanged: unchanged,
				WouldPass: len(candViolations) == 0,
			})
		}
	}

	return 200, resp
}

func (s *RulebookAPIService) validateImports(ctx context.Context, companyID, importerTeamID string, rb *rulebook.Rulebook, requireLive bool) error {
	if len(rb.Imports) == 0 {
		return nil
	}
	if requireLive {
		if err := validateImportSharing(ctx, s.store, companyID, importerTeamID, rb, nil); err != nil {
			return err
		}
		_, err := s.codeRulebooks.BuildBundleForCandidate(ctx, companyID, rb, nil)
		return err
	}
	// For draft syncs, check existence, sharing permissions per edge, and acyclicity in one walk,
	// batch-loading all direct imports at each depth level in 1 SQL query.
	stack := []string{rb.Name}
	inStack := map[string]bool{rb.Name: true}
	checked := map[string]bool{}
	var walk func(parentName, parentTeamID, parentTeamLabel string, imports []rulebook.ImportRef, depth int) error
	walk = func(parentName, parentTeamID, parentTeamLabel string, imports []rulebook.ImportRef, depth int) error {
		if depth > rulebook.MaxImportDepth {
			return fmt.Errorf("rulebook imports exceed maximum depth of %d", rulebook.MaxImportDepth)
		}
		var batchItems map[string]domain.RulebookWithSelectedVersion
		var batchRulebooks map[string]*domain.StoredRulebook
		if len(imports) > 0 {
			bNames := make([]string, 0, len(imports))
			bVers := make([]int, 0, len(imports))
			for _, imp := range imports {
				if inStack[imp.Name] {
					continue
				}
				vReq := 0
				if imp.Version != nil {
					vReq = *imp.Version
				}
				bNames = append(bNames, imp.Name)
				bVers = append(bVers, vReq)
			}
			if len(bNames) > 0 {
				var bErr error
				batchItems, batchRulebooks, bErr = s.store.GetRulebooksAndVersionsBatch(ctx, companyID, bNames, bVers)
				if bErr != nil {
					return bErr
				}
			}
		}

		for _, imp := range imports {
			if inStack[imp.Name] {
				return fmt.Errorf("%w: %s", ErrCircularRulebookImport, joinChain(append(append([]string(nil), stack...), imp.Name)))
			}
			c := batchRulebooks[imp.Name]
			if c == nil {
				return fmt.Errorf("imported rulebook %q was not found", imp.Name)
			}
			if !c.AllowsTeamImport(parentTeamID) {
				if depth == 1 {
					return &ImportNotSharedError{
						Message: fmt.Sprintf("%s is no longer shared with your team. Remove the import to publish.", imp.Name),
					}
				}
				label := parentTeamLabel
				if label == "" {
					label = parentTeamID
				}
				return &ImportNotSharedError{
					Message: fmt.Sprintf("%s imports %s, which is no longer shared with team %s.", parentName, imp.Name, label),
				}
			}
			verNum := c.LatestVersion
			reqVer := 0
			if imp.Version != nil {
				verNum = *imp.Version
				reqVer = *imp.Version
			} else if c.LiveVersion != nil && *c.LiveVersion > 0 {
				verNum = *c.LiveVersion
			}
			key := fmt.Sprintf("%s@%d", c.Name, verNum)
			if checked[key] {
				continue
			}
			item, ok := batchItems[fmt.Sprintf("%s@%d", imp.Name, reqVer)]
			if !ok {
				return fmt.Errorf("imported rulebook %q v%d was not found", imp.Name, verNum)
			}
			vCopy := item.Version
			if !isCodeRulebookVersion(&vCopy) {
				return fmt.Errorf("imported rulebook %q v%d is not a code rulebook", imp.Name, verNum)
			}
			depRB, err := rulebook.Compile(vCopy.Content, rulebook.DefaultLimits)
			if err != nil {
				return fmt.Errorf("imported rulebook %q v%d is invalid: %w", imp.Name, verNum, err)
			}
			if len(depRB.Imports) > 0 {
				stack = append(stack, depRB.Name)
				inStack[depRB.Name] = true
				if err := walk(c.Name, c.TeamID, c.SharingState().TeamLabel(), depRB.Imports, depth+1); err != nil {
					return err
				}
				delete(inStack, depRB.Name)
				stack = stack[:len(stack)-1]
			}
			checked[key] = true
		}
		return nil
	}
	return walk(rb.Name, importerTeamID, "", rb.Imports, 1)
}

func allowedStatusTransition(from, to string) bool {
	if from == "" {
		from = domain.RulebookVersionStatusLive
	}
	if from == to {
		return true
	}
	switch from {
	case domain.RulebookVersionStatusDraft:
		return to == domain.RulebookVersionStatusTesting || to == domain.RulebookVersionStatusLive || to == domain.RulebookVersionStatusArchived
	case domain.RulebookVersionStatusTesting:
		return to == domain.RulebookVersionStatusLive || to == domain.RulebookVersionStatusArchived
	case domain.RulebookVersionStatusLive:
		return to == domain.RulebookVersionStatusArchived
	case domain.RulebookVersionStatusReplaced:
		return to == domain.RulebookVersionStatusLive || to == domain.RulebookVersionStatusArchived
	default:
		return false
	}
}

func normalizeOrigin(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case domain.RulebookVersionOriginCLI:
		return domain.RulebookVersionOriginCLI
	case domain.RulebookVersionOriginGenerated:
		return domain.RulebookVersionOriginGenerated
	case domain.RulebookVersionOriginDashboard:
		return domain.RulebookVersionOriginDashboard
	default:
		return domain.RulebookVersionOriginCLI
	}
}

type backtestRelationProvider interface {
	RelationResolver(companyID string, asOf time.Time) rulebook.RelationResolver
}

func replayThread(ctx context.Context, bundle *rulebook.Bundle, item postgres.BacktestThreadData, privateKeys []string) ([]BacktestViolation, error) {
	return replayThreadWithRelations(ctx, bundle, item, privateKeys, "", nil)
}

func replayThreadWithRelations(
	ctx context.Context,
	bundle *rulebook.Bundle,
	item postgres.BacktestThreadData,
	privateKeys []string,
	companyID string,
	relProvider backtestRelationProvider,
) ([]BacktestViolation, error) {
	resolverAt := func(at time.Time) rulebook.RelationResolver {
		if relProvider == nil || companyID == "" {
			return nil
		}
		return relProvider.RelationResolver(companyID, at)
	}
	var violations []BacktestViolation
	seen := make([]rulebook.Step, 0, len(item.Steps))
	omitted := map[string]int64{}
	var denials []rulebook.StepDenial
	var nextSteps []rulebook.NextStepExpectation
	if bundle.HasThreadStartRules() {
		startAt := item.Thread.StartedAt.UTC()
		startRes, err := bundle.Evaluate(ctx, rulebook.Input{
			Trigger:     rulebook.TriggerThreadStart,
			Thread:      ruleThread(item.Thread, nil),
			Relations:   resolverAt(startAt),
			PrivateKeys: privateKeys,
		})
		if err != nil {
			return nil, err
		}
		nextSteps = rulebook.ApplyNextStepTransition(nextSteps, nil, startRes.NextSteps, startAt.Format(time.RFC3339Nano))
	}
	for i := range item.Steps {
		step := item.Steps[i]
		scopeCheck := bundle.CheckStepScope(step.Name)
		switch scopeCheck.Action {
		case rulebook.StepScopeIgnore:
			omitted = rulebook.IncrementOmittedStep(omitted, step.Name)
			continue
		case rulebook.StepScopeDeny:
			violations = append(violations, BacktestViolation{
				Step:           step.Name,
				Rule:           scopeCheck.Rule,
				SourceRulebook: scopeCheck.SourceRulebook,
				SourceVersion:  scopeCheck.SourceVersion,
				Severity:       "major",
				Outcome:        rulebook.OutcomeDenied,
				Message:        scopeCheck.Message,
			})
			denials = append(denials, rulebook.StepDenial{
				Step:    step.Name,
				Rule:    scopeCheck.Rule,
				Message: scopeCheck.Message,
				Actor:   step.Actor,
				Count:   1,
				FirstAt: step.At,
				LastAt:  step.At,
			})
			continue
		}
		if strictCheck := rulebook.CheckStrictNextStep(nextSteps, step.Name); strictCheck.Action == rulebook.StepScopeDeny {
			violations = append(violations, BacktestViolation{
				Step:           step.Name,
				Rule:           strictCheck.Rule,
				SourceRulebook: strictCheck.SourceRulebook,
				Severity:       "major",
				Outcome:        rulebook.OutcomeDenied,
				Message:        strictCheck.Message,
			})
			denials = append(denials, rulebook.StepDenial{
				Step:    step.Name,
				Rule:    strictCheck.Rule,
				Message: strictCheck.Message,
				Actor:   step.Actor,
				Count:   1,
				FirstAt: step.At,
				LastAt:  step.At,
			})
			continue
		}
		seen = append(seen, step)
		stepAt, _ := parseStepTimestamp(step.At)
		rt := ruleThread(item.Thread, seen)
		rt.OmittedSteps = omitted
		rt.Denials = denials
		rt.NextSteps = nextSteps
		res, err := bundle.Evaluate(ctx, rulebook.Input{
			Trigger:     rulebook.TriggerStep,
			Step:        &step,
			Thread:      rt,
			Relations:   resolverAt(stepAt),
			PrivateKeys: privateKeys,
		})
		if err != nil {
			return nil, err
		}
		nextSteps = rulebook.ApplyNextStepTransition(nextSteps, &step, res.NextSteps, step.At)
		for _, v := range res.Verdicts {
			if v.Outcome == rulebook.OutcomePassed {
				continue
			}
			violations = append(violations, BacktestViolation{
				Step:           step.Name,
				Rule:           v.Rule,
				SourceRulebook: v.SourceRulebook,
				SourceVersion:  v.SourceVersion,
				Severity:       v.Severity,
				Outcome:        v.Outcome,
				Message:        v.Message,
				Evidence:       v.Evidence,
			})
		}
	}

	afterViolations, err := replayAfterRulesWithRelations(ctx, bundle, item, privateKeys, time.Now().UTC(), companyID, relProvider)
	if err != nil {
		return nil, err
	}
	violations = append(violations, afterViolations...)

	if item.Thread.Status.IsTerminal() {
		var endAt time.Time
		if item.Thread.CompletedAt != nil {
			endAt = item.Thread.CompletedAt.UTC()
		}
		endThread := ruleThread(item.Thread, seen)
		endThread.OmittedSteps = omitted
		endThread.Denials = denials
		endThread.NextSteps = nextSteps
		res, err := bundle.Evaluate(ctx, rulebook.Input{
			Trigger:     rulebook.TriggerThreadEnd,
			Thread:      endThread,
			Relations:   resolverAt(endAt),
			PrivateKeys: privateKeys,
		})
		if err != nil {
			return nil, err
		}
		for _, v := range res.Verdicts {
			if v.Outcome == rulebook.OutcomePassed {
				continue
			}
			violations = append(violations, BacktestViolation{
				Step:           "$thread." + string(item.Thread.Status),
				Rule:           v.Rule,
				SourceRulebook: v.SourceRulebook,
				SourceVersion:  v.SourceVersion,
				Severity:       v.Severity,
				Outcome:        v.Outcome,
				Message:        v.Message,
				Evidence:       v.Evidence,
			})
		}
	}
	return violations, nil
}

func parseStepTimestamp(raw string) (time.Time, bool) {
	if raw == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t.UTC(), true
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.UTC(), true
	}
	return time.Time{}, false
}

// replayAfterRules deterministically evaluates time-based `after` rules against
// a historical thread by reconstructing the exact step log as of each deadline.
func replayAfterRules(
	ctx context.Context,
	bundle *rulebook.Bundle,
	item postgres.BacktestThreadData,
	privateKeys []string,
	now time.Time,
) ([]BacktestViolation, error) {
	return replayAfterRulesWithRelations(ctx, bundle, item, privateKeys, now, "", nil)
}

func replayAfterRulesWithRelations(
	ctx context.Context,
	bundle *rulebook.Bundle,
	item postgres.BacktestThreadData,
	privateKeys []string,
	now time.Time,
	companyID string,
	relProvider backtestRelationProvider,
) ([]BacktestViolation, error) {
	type scheduledCheck struct {
		sourceRulebook string
		rule           rulebook.Rule
		triggerStep    *rulebook.Step
		deadline       time.Time
		stepLabel      string
	}
	var checks []scheduledCheck
	for _, m := range bundle.Members {
		if m.Rulebook == nil {
			continue
		}
		for _, rule := range m.Rulebook.Rules {
			if rule.After == nil || rule.After.WaitDuration() <= 0 {
				continue
			}
			wait := rule.After.WaitDuration()
			if len(rule.After.Steps) == 0 {
				if item.Thread.StartedAt.IsZero() {
					continue
				}
				checks = append(checks, scheduledCheck{
					sourceRulebook: m.Rulebook.Name,
					rule:           rule,
					deadline:       item.Thread.StartedAt.UTC().Add(wait),
					stepLabel:      "after:" + rule.After.Wait,
				})
				continue
			}
			for i := range item.Steps {
				st := item.Steps[i]
				if !rule.After.MatchesStep(st.Name, st.Status) {
					continue
				}
				stepAt, ok := parseStepTimestamp(st.At)
				if !ok {
					continue
				}
				stepCopy := st
				checks = append(checks, scheduledCheck{
					sourceRulebook: m.Rulebook.Name,
					rule:           rule,
					triggerStep:    &stepCopy,
					deadline:       stepAt.Add(wait),
					stepLabel:      st.Name,
				})
			}
		}
	}
	if len(checks) == 0 {
		return nil, nil
	}

	var violations []BacktestViolation
	for _, chk := range checks {
		// Thread ended before the timer expired: timer would have been cancelled.
		if item.Thread.CompletedAt != nil && item.Thread.CompletedAt.UTC().Before(chk.deadline) {
			continue
		}
		// Active thread whose deadline is still in the future: hasn't fired yet.
		if item.Thread.CompletedAt == nil && chk.deadline.After(now) {
			continue
		}
		snapshotSteps := make([]rulebook.Step, 0, len(item.Steps))
		for _, st := range item.Steps {
			if stepAt, ok := parseStepTimestamp(st.At); ok && !stepAt.After(chk.deadline) {
				snapshotSteps = append(snapshotSteps, st)
			}
		}
		var rels rulebook.RelationResolver
		if relProvider != nil && companyID != "" {
			rels = relProvider.RelationResolver(companyID, chk.deadline)
		}
		res, err := bundle.Evaluate(ctx, rulebook.Input{
			Trigger:        rulebook.TriggerAfter,
			Step:           chk.triggerStep,
			RuleName:       chk.rule.Name,
			SourceRulebook: chk.sourceRulebook,
			DeadlineAt:     chk.deadline.UTC().Format(time.RFC3339Nano),
			Thread:         ruleThread(item.Thread, snapshotSteps),
			Relations:      rels,
			PrivateKeys:    privateKeys,
		})
		if err != nil {
			return nil, err
		}
		for _, v := range res.Verdicts {
			if v.Outcome == rulebook.OutcomePassed {
				continue
			}
			violations = append(violations, BacktestViolation{
				Step:           chk.stepLabel,
				Rule:           v.Rule,
				SourceRulebook: v.SourceRulebook,
				SourceVersion:  v.SourceVersion,
				Severity:       v.Severity,
				Outcome:        v.Outcome,
				Message:        v.Message,
				Evidence:       v.Evidence,
			})
		}
	}
	return violations, nil
}

func violationKey(v BacktestViolation) string {
	return v.Step + "\x00" + v.SourceRulebook + "\x00" + v.Rule + "\x00" + v.Outcome
}

func diffViolations(base, cand []BacktestViolation) (added, resolved, unchanged []BacktestViolation) {
	baseCounts := map[string]int{}
	for _, v := range base {
		baseCounts[violationKey(v)]++
	}
	candCounts := map[string]int{}
	for _, v := range cand {
		k := violationKey(v)
		candCounts[k]++
		if baseCounts[k] > 0 {
			baseCounts[k]--
			unchanged = append(unchanged, v)
		} else {
			added = append(added, v)
		}
	}
	for _, v := range base {
		k := violationKey(v)
		if candCounts[k] > 0 {
			candCounts[k]--
		} else {
			resolved = append(resolved, v)
		}
	}
	return added, resolved, unchanged
}

func (s *RulebookAPIService) resolveNewRulebookTeamID(ctx context.Context, companyID, reqTeam string) (string, int, any) {
	scope := postgres.TeamScopeFromContext(ctx)
	if teamRef := strings.TrimSpace(reqTeam); teamRef != "" {
		var (
			team *teams.Team
			err  error
		)
		switch store := s.store.(type) {
		case rulebookPoolProvider:
			if store.Pool() != nil {
				team, err = teams.Get(ctx, store.Pool(), companyID, teamRef, true)
			} else {
				if !scope.AllowsTeam(teamRef) {
					return "", 403, map[string]string{"message": "Access denied: cannot create a rulebook in another team"}
				}
				return teamRef, 0, nil
			}
		case rulebookTeamResolver:
			team, err = store.ResolveTeam(ctx, companyID, teamRef)
		default:
			if !scope.AllowsTeam(teamRef) {
				return "", 403, map[string]string{"message": "Access denied: cannot create a rulebook in another team"}
			}
			return teamRef, 0, nil
		}
		if err != nil {
			if errors.Is(err, teams.ErrTeamDeleted) {
				if !scope.All {
					return "", 403, map[string]string{"message": "Access denied: cannot create a rulebook in another team"}
				}
				return "", 400, map[string]string{"message": err.Error()}
			}
			if errors.Is(err, teams.ErrNotFound) {
				if !scope.All {
					return "", 403, map[string]string{"message": "Access denied: cannot create a rulebook in another team"}
				}
				return "", 404, map[string]string{"message": err.Error()}
			}
			s.logger.Error("resolve rulebook team failed", zap.String("team", teamRef), zap.Error(err))
			return "", 500, map[string]string{"message": "Failed to resolve team"}
		}
		if !scope.AllowsTeam(team.ID) {
			return "", 403, map[string]string{"message": "Access denied: cannot create a rulebook in another team"}
		}
		if team.DeletedAt != nil {
			return "", 400, map[string]string{"message": teams.ErrTeamDeleted.Error()}
		}
		return team.ID, 0, nil
	}
	callerTeamID, restricted := sharedauth.CallerTeamScope(ctx)
	if restricted && callerTeamID == "" {
		return "", 403, map[string]string{"message": "Access denied: caller has no assigned team"}
	}
	if !scope.All && !scope.AllowsTeam(callerTeamID) {
		return "", 403, map[string]string{"message": "Access denied: cannot create a rulebook in another team"}
	}
	return callerTeamID, 0, nil
}

func (s *RulebookAPIService) resolveDefaultTeamID(ctx context.Context, companyID string) string {
	if pp, ok := s.store.(rulebookPoolProvider); ok && pp.Pool() != nil {
		if id, err := teams.DefaultID(ctx, pp.Pool(), companyID); err == nil {
			return id
		}
	}
	return ""
}

func (s *RulebookAPIService) candidateImportsSubsetOfExisting(ctx context.Context, companyID string, existing *domain.StoredRulebook, candidate *rulebook.Rulebook) bool {
	if existing == nil || candidate == nil || len(candidate.Imports) == 0 {
		return false
	}
	_, ver, err := s.store.GetRulebookAndVersionByName(ctx, existing.Name, companyID, 0)
	if err != nil || ver == nil {
		return false
	}
	allowed := map[string]bool{}
	for _, imp := range ver.Imports {
		allowed[imp.TargetName] = true
	}
	if len(allowed) == 0 && len(ver.Graph) > 0 {
		var g codeRulebookGraph
		if json.Unmarshal(ver.Graph, &g) == nil {
			for _, imp := range g.Imports {
				allowed[imp.Name] = true
			}
		}
	}
	if len(allowed) == 0 && ver.Content != "" {
		if compiled, cErr := rulebook.Compile(ver.Content, rulebook.DefaultLimits); cErr == nil {
			for _, imp := range compiled.Imports {
				allowed[imp.Name] = true
			}
		}
	}
	for _, imp := range candidate.Imports {
		if !allowed[imp.Name] {
			return false
		}
	}
	return true
}

// UpdateSharing changes a rulebook's sharing mode (private | teams | engine) and
// explicit shared teams list. Always applied; returns the updated rulebook along with
// any active importers that lose access as a result of the change.
func (s *RulebookAPIService) UpdateSharing(
	ctx context.Context,
	companyID, actorID, name string,
	req UpdateRulebookSharingRequest,
) (int, any) {
	sharing := strings.ToLower(strings.TrimSpace(req.Sharing))
	switch sharing {
	case domain.RulebookSharingPrivate, domain.RulebookSharingTeams, domain.RulebookSharingEngine:
	default:
		return 400, map[string]string{"message": "sharing must be private, teams, or engine"}
	}

	rulebookRec, err := s.store.GetByNameAndCompany(ctx, name, companyID)
	if err != nil {
		if errors.Is(err, shderrors.ErrRulebookNotFound) {
			return 404, map[string]string{"message": fmt.Sprintf("Rulebook %q not found", name)}
		}
		return 500, map[string]string{"message": "Failed to load rulebook"}
	}
	if !postgres.TeamScopeFromContext(ctx).AllowsTeam(rulebookRec.TeamID) {
		return 403, map[string]string{"message": "Access denied: rulebook belongs to another team"}
	}
	if sharing == domain.RulebookSharingEngine && !sharedauth.CallerSeesAllTeams(ctx) {
		return 403, map[string]string{"message": "Only admins can share a rulebook with the whole engine"}
	}

	var resolvedTeams []string
	if sharing == domain.RulebookSharingTeams {
		var statusCode int
		var errResp any
		resolvedTeams, statusCode, errResp = s.resolveShareTeamIDs(ctx, companyID, rulebookRec.TeamID, req.Teams)
		if statusCode != 0 {
			return statusCode, errResp
		}
	}

	updated, affected, err := s.store.UpdateRulebookSharing(ctx, companyID, rulebookRec.ID, sharing, resolvedTeams, actorID)
	if err != nil {
		if errors.Is(err, shderrors.ErrRulebookNotFound) {
			return 404, map[string]string{"message": fmt.Sprintf("Rulebook %q not found", name)}
		}
		s.logger.Error("update rulebook sharing failed", zap.String("rulebook", name), zap.Error(err))
		return 500, map[string]string{"message": "Failed to update rulebook sharing"}
	}
	s.codeRulebooks.InvalidateLiveCache()

	sharedTeams := updated.SharedTeamIDs
	if sharedTeams == nil {
		sharedTeams = []string{}
	}
	if affected == nil {
		affected = []domain.RulebookImporter{}
	}
	return 200, UpdateRulebookSharingResponse{
		Rulebook:          mapper.ToRulebookDTO(updated),
		Sharing:           updated.EffectiveSharing(),
		SharedTeams:       sharedTeams,
		AffectedImporters: affected,
	}
}

func (s *RulebookAPIService) resolveShareTeamIDs(ctx context.Context, companyID, ownerTeamID string, refs []string) ([]string, int, any) {
	seen := make(map[string]struct{}, len(refs))
	out := make([]string, 0, len(refs))
	for _, raw := range refs {
		ref := strings.TrimSpace(raw)
		if ref == "" {
			continue
		}
		var (
			team *teams.Team
			err  error
		)
		switch store := s.store.(type) {
		case rulebookPoolProvider:
			if store.Pool() != nil {
				team, err = teams.Get(ctx, store.Pool(), companyID, ref, true)
			} else {
				team = &teams.Team{ID: ref}
			}
		case rulebookTeamResolver:
			team, err = store.ResolveTeam(ctx, companyID, ref)
		default:
			team = &teams.Team{ID: ref}
		}
		if err != nil {
			if errors.Is(err, teams.ErrTeamDeleted) {
				return nil, 400, map[string]string{"message": err.Error()}
			}
			if errors.Is(err, teams.ErrNotFound) {
				return nil, 404, map[string]string{"message": fmt.Sprintf("Team %q not found", ref)}
			}
			s.logger.Error("resolve share team failed", zap.String("team", ref), zap.Error(err))
			return nil, 500, map[string]string{"message": "Failed to resolve team"}
		}
		if team.DeletedAt != nil {
			return nil, 400, map[string]string{"message": teams.ErrTeamDeleted.Error()}
		}
		if team.ID == ownerTeamID {
			continue
		}
		if _, dup := seen[team.ID]; dup {
			continue
		}
		seen[team.ID] = struct{}{}
		out = append(out, team.ID)
	}
	return out, 0, nil
}

// SetDeprecation marks a rulebook deprecated with a required message and optional YYYY-MM-DD date.
// Notice only: never blocks imports, threads, or publishing.
func (s *RulebookAPIService) SetDeprecation(
	ctx context.Context,
	companyID, actorID, name string,
	req SetRulebookDeprecationRequest,
) (int, any) {
	msg := strings.TrimSpace(req.Message)
	if msg == "" {
		return 400, map[string]string{"message": "deprecation message is required"}
	}
	var datePtr *string
	if req.Date != nil {
		trimmed := strings.TrimSpace(*req.Date)
		if trimmed != "" {
			if _, err := time.Parse("2006-01-02", trimmed); err != nil {
				return 400, map[string]string{"message": "deprecation date must be formatted as YYYY-MM-DD"}
			}
			datePtr = &trimmed
		}
	}

	rulebookRec, err := s.store.GetByNameAndCompany(ctx, name, companyID)
	if err != nil {
		if errors.Is(err, shderrors.ErrRulebookNotFound) {
			return 404, map[string]string{"message": fmt.Sprintf("Rulebook %q not found", name)}
		}
		return 500, map[string]string{"message": "Failed to load rulebook"}
	}
	if !postgres.TeamScopeFromContext(ctx).AllowsTeam(rulebookRec.TeamID) {
		return 403, map[string]string{"message": "Access denied: rulebook belongs to another team"}
	}

	updated, err := s.store.SetRulebookDeprecation(ctx, companyID, rulebookRec.ID, msg, datePtr, actorID)
	if err != nil {
		if errors.Is(err, shderrors.ErrRulebookNotFound) {
			return 404, map[string]string{"message": fmt.Sprintf("Rulebook %q not found", name)}
		}
		s.logger.Error("set rulebook deprecation failed", zap.String("rulebook", name), zap.Error(err))
		return 500, map[string]string{"message": "Failed to deprecate rulebook"}
	}
	return 200, RulebookDeprecationResponse{
		Rulebook:    mapper.ToRulebookDTO(updated),
		Deprecation: updated.Deprecation(),
	}
}

// ClearDeprecation removes a deprecation notice from a rulebook.
func (s *RulebookAPIService) ClearDeprecation(ctx context.Context, companyID, name string) (int, any) {
	rulebookRec, err := s.store.GetByNameAndCompany(ctx, name, companyID)
	if err != nil {
		if errors.Is(err, shderrors.ErrRulebookNotFound) {
			return 404, map[string]string{"message": fmt.Sprintf("Rulebook %q not found", name)}
		}
		return 500, map[string]string{"message": "Failed to load rulebook"}
	}
	if !postgres.TeamScopeFromContext(ctx).AllowsTeam(rulebookRec.TeamID) {
		return 403, map[string]string{"message": "Access denied: rulebook belongs to another team"}
	}

	updated, err := s.store.ClearRulebookDeprecation(ctx, companyID, rulebookRec.ID)
	if err != nil {
		if errors.Is(err, shderrors.ErrRulebookNotFound) {
			return 404, map[string]string{"message": fmt.Sprintf("Rulebook %q not found", name)}
		}
		s.logger.Error("clear rulebook deprecation failed", zap.String("rulebook", name), zap.Error(err))
		return 500, map[string]string{"message": "Failed to clear rulebook deprecation"}
	}
	return 200, RulebookDeprecationResponse{
		Rulebook:    mapper.ToRulebookDTO(updated),
		Deprecation: nil,
	}
}

// GetSharingImpact computes which active importers would lose access under a proposed sharing change.
// Read-only; used by the unshare/narrow warning modal and CLI prompt.
func (s *RulebookAPIService) GetSharingImpact(
	ctx context.Context,
	companyID, name, rawSharing string,
	teamRefs []string,
) (int, any) {
	sharing := strings.ToLower(strings.TrimSpace(rawSharing))
	switch sharing {
	case domain.RulebookSharingPrivate, domain.RulebookSharingTeams, domain.RulebookSharingEngine:
	default:
		return 400, map[string]string{"message": "sharing must be private, teams, or engine"}
	}

	rulebookRec, err := s.store.GetByNameAndCompany(ctx, name, companyID)
	if err != nil {
		if errors.Is(err, shderrors.ErrRulebookNotFound) {
			return 404, map[string]string{"message": fmt.Sprintf("Rulebook %q not found", name)}
		}
		return 500, map[string]string{"message": "Failed to load rulebook"}
	}
	if !postgres.TeamScopeFromContext(ctx).AllowsTeam(rulebookRec.TeamID) {
		return 403, map[string]string{"message": "Access denied: rulebook belongs to another team"}
	}

	var resolvedTeams []string
	if sharing == domain.RulebookSharingTeams {
		var statusCode int
		var errResp any
		resolvedTeams, statusCode, errResp = s.resolveShareTeamIDs(ctx, companyID, rulebookRec.TeamID, teamRefs)
		if statusCode != 0 {
			return statusCode, errResp
		}
	}

	allActive, err := s.store.ActiveImporters(ctx, companyID, rulebookRec.Name, domain.ActiveImportersFilter{})
	if err != nil {
		return 500, map[string]string{"message": "Failed to load active importers"}
	}
	oldState := rulebookRec.SharingState()
	newState := domain.RulebookSharingState{
		TeamID:        rulebookRec.TeamID,
		Sharing:       sharing,
		SharedTeamIDs: resolvedTeams,
	}
	affected := []domain.RulebookImporter{}
	for _, imp := range allActive {
		if oldState.AllowsTeamImport(imp.TeamID) && !newState.AllowsTeamImport(imp.TeamID) {
			affected = append(affected, imp)
		}
	}
	return 200, affected
}

// formatDeprecatedImportWarning builds the human-readable CLI/API warning line for one deprecated import.
func formatDeprecatedImportWarning(w domain.DeprecatedImportWarning) string {
	base := fmt.Sprintf("Imported rulebook %q is deprecated: %s", w.Name, w.Deprecation.Message)
	if w.Deprecation.Date != nil && *w.Deprecation.Date != "" {
		base += fmt.Sprintf(" (date: %s)", *w.Deprecation.Date)
	}
	return base
}

// collectDeprecatedImports walks all direct and transitive imports of rb and returns
// any deprecated imported rulebooks along with formatted warning lines.
func (s *RulebookAPIService) collectDeprecatedImports(
	ctx context.Context,
	companyID string,
	rb *rulebook.Rulebook,
	overrides map[string]*rulebook.Rulebook,
) ([]domain.DeprecatedImportWarning, []string) {
	if rb == nil || len(rb.Imports) == 0 || s.store == nil {
		return nil, nil
	}
	visited := map[string]bool{}
	seenDep := map[string]bool{}
	var depImports []domain.DeprecatedImportWarning
	var warnings []string

	var walk func(imports []rulebook.ImportRef, depth int)
	walk = func(imports []rulebook.ImportRef, depth int) {
		if depth > rulebook.MaxImportDepth || len(imports) == 0 {
			return
		}
		bNames := make([]string, 0, len(imports))
		bVers := make([]int, 0, len(imports))
		for _, imp := range imports {
			if overrides != nil && overrides[imp.Name] != nil {
				continue
			}
			vReq := 0
			if imp.Version != nil {
				vReq = *imp.Version
			}
			bNames = append(bNames, imp.Name)
			bVers = append(bVers, vReq)
		}
		var batchItems map[string]domain.RulebookWithSelectedVersion
		var batchRulebooks map[string]*domain.StoredRulebook
		if len(bNames) > 0 {
			batchItems, batchRulebooks, _ = s.store.GetRulebooksAndVersionsBatch(ctx, companyID, bNames, bVers)
		}
		for _, imp := range imports {
			if overrides != nil && overrides[imp.Name] != nil {
				ov := overrides[imp.Name]
				key := ov.Name + "@override"
				if !visited[key] {
					visited[key] = true
					walk(ov.Imports, depth+1)
				}
				continue
			}
			c := batchRulebooks[imp.Name]
			if c == nil {
				continue
			}
			if dep := c.Deprecation(); dep != nil && !seenDep[c.Name] {
				seenDep[c.Name] = true
				w := domain.DeprecatedImportWarning{
					Name:        c.Name,
					Version:     imp.Version,
					Deprecation: *dep,
				}
				depImports = append(depImports, w)
				warnings = append(warnings, formatDeprecatedImportWarning(w))
			}
			verNum := c.LatestVersion
			reqVer := 0
			if imp.Version != nil {
				verNum = *imp.Version
				reqVer = *imp.Version
			} else if c.LiveVersion != nil && *c.LiveVersion > 0 {
				verNum = *c.LiveVersion
			}
			key := fmt.Sprintf("%s@%d", c.Name, verNum)
			if visited[key] {
				continue
			}
			visited[key] = true
			item, ok := batchItems[fmt.Sprintf("%s@%d", imp.Name, reqVer)]
			if !ok {
				continue
			}
			vCopy := item.Version
			if !isCodeRulebookVersion(&vCopy) {
				continue
			}
			if depRB, err := rulebook.Compile(vCopy.Content, rulebook.DefaultLimits); err == nil && len(depRB.Imports) > 0 {
				walk(depRB.Imports, depth+1)
			}
		}
	}
	walk(rb.Imports, 1)
	return depImports, warnings
}
