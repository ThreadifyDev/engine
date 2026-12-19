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
	profiles      RulebookProfileResolver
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
	CreateOnly  bool     `json:"-"`
	CreationID  string   `json:"-"`
	Source      string   `json:"source"`
	Compiled    string   `json:"compiled"`
	BaseVersion *int     `json:"baseVersion,omitempty"`
	Force       bool     `json:"force,omitempty"`
	Publish     bool     `json:"publish,omitempty"`
	Origin      string   `json:"origin,omitempty"`
	GitCommit   *string  `json:"gitCommit,omitempty"`
	Team        string   `json:"team,omitempty"`
	PrivateKeys []string `json:"privateKeys,omitempty"`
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

func rulebookAPIResolveTargetVersion(version *int, status string) (int, bool) {
	wantLive := (version == nil || *version <= 0) && strings.EqualFold(status, domain.RulebookVersionStatusLive)
	if version != nil && *version > 0 {
		return *version, wantLive
	}
	if wantLive {
		return 0, true
	}
	return -1, false
}

func rulebookAPICheckLoadedRulebook(ctx context.Context, name string, rec *domain.StoredRulebook, err error, writeAccess bool) (int, any) {
	if err != nil && rec == nil {
		if errors.Is(err, shderrors.ErrRulebookNotFound) {
			return 404, map[string]string{"message": fmt.Sprintf("Rulebook %q not found", name)}
		}
		return 500, map[string]string{"message": "Failed to load rulebook"}
	}
	scope := postgres.TeamScopeFromContext(ctx)
	allowed := scope.AllowsRulebookRead(rec)
	if writeAccess {
		allowed = scope.AllowsTeam(rec.TeamID)
	}
	if !allowed {
		return 403, map[string]string{"message": "Access denied: rulebook belongs to another team"}
	}
	return 0, nil
}

func rulebookAPICheckLoadedVersion(ver *domain.StoredRulebookVersion, err error) (int, any) {
	if err == nil && ver != nil {
		return 0, nil
	}
	if err == nil || errors.Is(err, shderrors.ErrRulebookNotFound) {
		return 404, map[string]string{"message": "Rulebook version not found"}
	}
	return 500, map[string]string{"message": "Failed to load rulebook version"}
}

func (s *RulebookAPIService) loadRulebookAndVersion(
	ctx context.Context,
	companyID, name string,
	targetVer int,
	writeAccess, wantLive bool,
) (*domain.StoredRulebook, *domain.StoredRulebookVersion, int, any) {
	rec, ver, err := s.store.GetRulebookAndVersionByName(ctx, name, companyID, targetVer)
	if status, errResp := rulebookAPICheckLoadedRulebook(ctx, name, rec, err, writeAccess); status != 0 {
		return nil, nil, status, errResp
	}
	if wantLive && (rec.LiveVersion == nil || *rec.LiveVersion <= 0) {
		return nil, nil, 404, map[string]string{"message": fmt.Sprintf("Rulebook %q has no live published version", name)}
	}
	if status, errResp := rulebookAPICheckLoadedVersion(ver, err); status != 0 {
		return nil, nil, status, errResp
	}
	return rec, ver, 0, nil
}

func (s *RulebookAPIService) buildRulebookDetailResponse(
	ctx context.Context,
	companyID string,
	rec *domain.StoredRulebook,
	ver *domain.StoredRulebookVersion,
) (int, any) {
	verDTO, err := mapper.ToRulebookVersionDTO(ver, rec.Name)
	if err != nil {
		return 500, map[string]string{"message": "Failed to serialize rulebook version"}
	}
	reach, _ := s.store.GetImporters(ctx, companyID, rec.Name)
	return 200, RulebookDetailResponse{
		Rulebook: mapper.ToRulebookDTO(rec),
		Version:  verDTO,
		Reach:    reach,
	}
}

// GetRulebook fetches a rulebook by name and version (or live/latest).
func (s *RulebookAPIService) GetRulebook(ctx context.Context, companyID, name string, version *int, status string) (int, any) {
	targetVer, wantLive := rulebookAPIResolveTargetVersion(version, status)
	rulebookRec, ver, code, errResp := s.loadRulebookAndVersion(ctx, companyID, name, targetVer, false, wantLive)
	if code != 0 {
		return code, errResp
	}
	return s.buildRulebookDetailResponse(ctx, companyID, rulebookRec, ver)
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
	rulebookRec, ver, code, errResp := s.loadRulebookAndVersion(ctx, companyID, name, targetVer, false, false)
	if code != 0 {
		return code, errResp
	}
	since := now.UTC().Add(-time.Duration(days) * 24 * time.Hour)
	results, err := reader.VersionResults(ctx, companyID, rulebookRec.Name, ver.Version, since, 20)
	if err != nil {
		s.logger.Error("rulebook results failed", zap.String("rulebook", rulebookRec.Name), zap.Int("version", ver.Version), zap.Error(err))
		return 500, map[string]string{"message": "Failed to load rulebook results"}
	}
	return 200, RulebookResultsResponse{Name: rulebookRec.Name, Version: ver.Version, Days: days, Since: since, RulebookResults: results}
}

type rulebookAPISyncPlan struct {
	compiled      *rulebook.Rulebook
	source        string
	origin        string
	hash          string
	graphJSON     json.RawMessage
	now           time.Time
	versionStatus string
	pubAt         *time.Time
	pubBy         *string
	depImports    []domain.DeprecatedImportWarning
	depWarnings   []string
}

func (s *RulebookAPIService) buildSyncResponse(
	ctx context.Context,
	companyID string,
	rec *domain.StoredRulebook,
	ver *domain.StoredRulebookVersion,
	plan *rulebookAPISyncPlan,
	created, unchanged bool,
) (int, any) {
	verDTO, err := mapper.ToRulebookVersionDTO(ver, rec.Name)
	if err != nil {
		return 500, map[string]string{"message": "Failed to serialize rulebook version"}
	}
	reach, _ := s.store.GetImporters(ctx, companyID, rec.Name)
	return 200, SyncRulebookResponse{
		Rulebook:          mapper.ToRulebookDTO(rec),
		RulebookVersion:   verDTO,
		Reach:             reach,
		DeprecatedImports: plan.depImports,
		Warnings:          plan.depWarnings,
		Created:           created,
		Unchanged:         unchanged,
	}
}

func (s *RulebookAPIService) syncCheckLicense(ctx context.Context, companyID string) (int, any) {
	if s.planSvc == nil {
		return 0, nil
	}
	if err := s.planSvc.CheckCompany(ctx, companyID); err != nil {
		return 500, map[string]string{"message": "Failed to verify Threadify license"}
	}
	return 0, nil
}

func (s *RulebookAPIService) syncResolveTargetAndTeam(
	ctx context.Context,
	companyID string,
	req SyncRulebookRequest,
	name string,
) (*domain.StoredRulebook, *domain.StoredRulebookVersion, string, string, int, any) {
	existing, latest, err := s.store.GetRulebookAndVersionByName(ctx, name, companyID, -1)
	if err != nil && !errors.Is(err, shderrors.ErrRulebookNotFound) {
		return nil, nil, "", "", 500, map[string]string{"message": "Failed to look up rulebook"}
	}
	if existing != nil {
		if !postgres.TeamScopeFromContext(ctx).AllowsTeam(existing.TeamID) {
			return nil, nil, "", "", 403, map[string]string{"message": "Access denied: rulebook belongs to another team"}
		}
		if req.CreateOnly {
			return nil, nil, "", "", 409, map[string]string{"message": "A rulebook with this name already exists"}
		}
		return existing, latest, "", existing.TeamID, 0, nil
	}
	newTeamID, teamStatus, teamErr := s.resolveNewRulebookTeamID(ctx, companyID, req.Team)
	if teamStatus != 0 {
		return nil, nil, "", "", teamStatus, teamErr
	}
	importerTeamID := newTeamID
	if importerTeamID == "" {
		importerTeamID = s.resolveDefaultTeamID(ctx, companyID)
	}
	return nil, nil, newTeamID, importerTeamID, 0, nil
}

func (s *RulebookAPIService) syncValidateImports(
	ctx context.Context,
	companyID, importerTeamID string,
	compiled *rulebook.Rulebook,
	publish bool,
) (int, any) {
	err := s.validateImports(ctx, companyID, importerTeamID, compiled, publish)
	if err == nil {
		return 0, nil
	}
	status := 400
	if errors.Is(err, shderrors.ErrAccessDenied) {
		status = 403
	}
	return status, map[string]any{
		"message": "Rulebook imports are not valid",
		"errors":  []string{err.Error()},
	}
}

func (s *RulebookAPIService) syncCreateNewRulebook(
	ctx context.Context,
	ownerID, companyID, actorID string,
	req SyncRulebookRequest,
	plan *rulebookAPISyncPlan,
	newTeamID, importerTeamID string,
) (int, any) {
	if status, errResp := s.syncCheckLicense(ctx, companyID); status != 0 {
		return status, errResp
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
		Name:          plan.compiled.Name,
		CompanyID:     companyID,
		TeamID:        teamID,
		ContentHash:   &plan.hash,
		LatestVersion: 1,
		LiveVersion:   liveVer,
		OwnerID:       ownerID,
		CreatedAt:     plan.now,
		UpdatedAt:     plan.now,
	}
	versionModel := &domain.StoredRulebookVersion{
		ID:          uuid.New().String(),
		Version:     1,
		Content:     req.Compiled,
		Source:      plan.source,
		ContentHash: plan.hash,
		RulebookID:  rulebookModel.ID,
		CreatedBy:   actorID,
		Graph:       plan.graphJSON,
		Status:      plan.versionStatus,
		Origin:      plan.origin,
		GitCommit:   req.GitCommit,
		PublishedAt: plan.pubAt,
		PublishedBy: plan.pubBy,
		Imports:     domainImportsFromRulebook(plan.compiled),
		CreatedAt:   plan.now,
		UpdatedAt:   plan.now,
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
	return s.buildSyncResponse(ctx, companyID, rulebookModel, versionModel, plan, true, false)
}

func (s *RulebookAPIService) syncHandleUnchanged(
	ctx context.Context,
	companyID, actorID string,
	existing *domain.StoredRulebook,
	latest *domain.StoredRulebookVersion,
	req SyncRulebookRequest,
	plan *rulebookAPISyncPlan,
) (int, any) {
	if req.Publish && latest.Status != domain.RulebookVersionStatusLive {
		updatedRulebook, updatedVersion, err := s.setVersionStatusPersistGraph(
			ctx, existing.ID, latest.Version, domain.RulebookVersionStatusLive, &actorID, &plan.now, true, plan.graphJSON,
		)
		if err != nil {
			return 500, map[string]string{"message": "Failed to publish existing draft version"}
		}
		s.codeRulebooks.InvalidateLiveCache()
		return s.buildSyncResponse(ctx, companyID, updatedRulebook, updatedVersion, plan, false, false)
	}
	return s.buildSyncResponse(ctx, companyID, existing, latest, plan, false, true)
}

func rulebookAPICheckBaseVersionConflict(
	existing *domain.StoredRulebook,
	latest *domain.StoredRulebookVersion,
	req SyncRulebookRequest,
) (int, any) {
	if req.Force || req.BaseVersion == nil || *req.BaseVersion == existing.LatestVersion {
		return 0, nil
	}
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

func (s *RulebookAPIService) syncUpdateExistingRulebook(
	ctx context.Context,
	companyID, actorID string,
	existing *domain.StoredRulebook,
	latest *domain.StoredRulebookVersion,
	req SyncRulebookRequest,
	plan *rulebookAPISyncPlan,
) (int, any) {
	if latest == nil {
		return 500, map[string]string{"message": "Failed to load latest rulebook version"}
	}
	if status, errResp := rulebookAPICheckBaseVersionConflict(existing, latest, req); status != 0 {
		return status, errResp
	}
	if latest.ContentHash == plan.hash {
		return s.syncHandleUnchanged(ctx, companyID, actorID, existing, latest, req, plan)
	}
	if status, errResp := s.syncCheckLicense(ctx, companyID); status != 0 {
		return status, errResp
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
		Source:      plan.source,
		ContentHash: plan.hash,
		RulebookID:  existing.ID,
		CreatedBy:   actorID,
		Graph:       plan.graphJSON,
		Status:      plan.versionStatus,
		Origin:      plan.origin,
		GitCommit:   req.GitCommit,
		PublishedAt: plan.pubAt,
		PublishedBy: plan.pubBy,
		Imports:     domainImportsFromRulebook(plan.compiled),
		CreatedAt:   plan.now,
		UpdatedAt:   plan.now,
	}
	updateParams := domain.UpdateRulebookParams{
		RulebookID:      existing.ID,
		Description:     existing.Description,
		ContentHash:     plan.hash,
		LatestVersion:   next,
		LiveVersion:     liveVer,
		ExpectedVersion: existing.LatestVersion,
		UpdatedAt:       plan.now,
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
	return s.buildSyncResponse(ctx, companyID, updated, versionModel, plan, false, false)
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

	existing, latest, newTeamID, importerTeamID, statusCode, errResp := s.syncResolveTargetAndTeam(ctx, companyID, req, compiled.Name)
	if statusCode != 0 {
		return statusCode, errResp
	}
	if statusCode, errResp := s.syncValidateImports(ctx, companyID, importerTeamID, compiled, req.Publish); statusCode != 0 {
		return statusCode, errResp
	}
	if statusCode, errResp := s.syncValidateProfileReads(ctx, companyID, importerTeamID, compiled, req.Publish, req.PrivateKeys); statusCode != 0 {
		return statusCode, errResp
	}
	graphJSON, err := codeRulebookGraphJSON(compiled)
	if err != nil {
		return 500, map[string]string{"message": "Failed to describe rulebook"}
	}
	depImports, depWarnings := s.collectDeprecatedImports(ctx, companyID, compiled, nil)
	now := time.Now()
	plan := &rulebookAPISyncPlan{
		compiled:      compiled,
		source:        source,
		origin:        normalizeOrigin(req.Origin),
		hash:          calculateContentHash(source + "\x00" + req.Compiled),
		graphJSON:     graphJSON,
		now:           now,
		versionStatus: domain.RulebookVersionStatusDraft,
		depImports:    depImports,
		depWarnings:   depWarnings,
	}
	if req.Publish {
		plan.versionStatus = domain.RulebookVersionStatusLive
		plan.pubAt = &now
		plan.pubBy = &actorID
	}
	if existing == nil {
		return s.syncCreateNewRulebook(ctx, ownerID, companyID, actorID, req, plan, newTeamID, importerTeamID)
	}
	return s.syncUpdateExistingRulebook(ctx, companyID, actorID, existing, latest, req, plan)
}

func rulebookAPIIsValidTransitionTarget(target string) bool {
	switch target {
	case domain.RulebookVersionStatusTesting, domain.RulebookVersionStatusLive, domain.RulebookVersionStatusArchived:
		return true
	default:
		return false
	}
}

func (s *RulebookAPIService) preparePublishTransition(
	ctx context.Context,
	companyID, actorID string,
	rec *domain.StoredRulebook,
	ver *domain.StoredRulebookVersion,
) (*time.Time, *string, json.RawMessage, int, any) {
	compiled, err := rulebook.Compile(ver.Content, rulebook.DefaultLimits)
	if err != nil {
		return nil, nil, nil, 400, map[string]string{"message": fmt.Sprintf("Cannot publish invalid rulebook: %v", err)}
	}
	if err := s.validateImports(ctx, companyID, rec.TeamID, compiled, true); err != nil {
		status := 400
		if errors.Is(err, shderrors.ErrAccessDenied) {
			status = 403
		}
		return nil, nil, nil, status, map[string]string{"message": fmt.Sprintf("Cannot publish rulebook: %v", err)}
	}
	if err := s.validateAndPinProfileReads(ctx, companyID, rec.TeamID, compiled, true, nil); err != nil {
		status := 400
		if errors.Is(err, shderrors.ErrAccessDenied) {
			status = 403
		}
		return nil, nil, nil, status, map[string]string{"message": fmt.Sprintf("Cannot publish rulebook: %v", err)}
	}
	var pinnedGraph json.RawMessage
	if rulebookHasProfileReads(compiled) {
		pinnedGraph, err = codeRulebookGraphJSON(compiled)
		if err != nil {
			return nil, nil, nil, 500, map[string]string{"message": "Failed to pin rulebook profile dependencies"}
		}
	}
	now := time.Now()
	return &now, &actorID, pinnedGraph, 0, nil
}

// TransitionStatus moves a rulebook version through Draft -> Testing -> Live -> Archived.
// Publishing marks the previously live version as replaced, and the live version
// can't be archived until another version is published.
func (s *RulebookAPIService) TransitionStatus(ctx context.Context, companyID, actorID, name string, version int, target string) (int, any) {
	target = strings.ToLower(strings.TrimSpace(target))
	if !rulebookAPIIsValidTransitionTarget(target) {
		return 400, map[string]string{"message": "status must be testing, live, or archived"}
	}

	rulebookRec, ver, code, errResp := s.loadRulebookAndVersion(ctx, companyID, name, version, true, false)
	if code != 0 {
		return code, errResp
	}
	if target == domain.RulebookVersionStatusArchived && rulebookRec.LiveVersion != nil && *rulebookRec.LiveVersion == version {
		return 400, map[string]string{"message": fmt.Sprintf("Version %d is live. Publish another version before archiving it.", version)}
	}
	if !allowedStatusTransition(ver.Status, target) {
		return 400, map[string]string{"message": fmt.Sprintf("Cannot transition rulebook version from %q to %q", ver.Status, target)}
	}

	var pubAt *time.Time
	var pubBy *string
	var pinnedGraph json.RawMessage
	setLive := false
	if target == domain.RulebookVersionStatusLive {
		var status int
		var errResp any
		pubAt, pubBy, pinnedGraph, status, errResp = s.preparePublishTransition(ctx, companyID, actorID, rulebookRec, ver)
		if status != 0 {
			return status, errResp
		}
		setLive = true
	}

	updatedRulebook, updatedVersion, err := s.setVersionStatusPersistGraph(ctx, rulebookRec.ID, version, target, pubBy, pubAt, setLive, pinnedGraph)
	if err != nil {
		return 500, map[string]string{"message": "Failed to update rulebook status"}
	}
	s.codeRulebooks.InvalidateLiveCache()
	return s.buildRulebookDetailResponse(ctx, companyID, updatedRulebook, updatedVersion)
}

// BacktestRulebook evaluates an unsynced compiled rulebook (plus optional local
// overrides for imported rulebooks) against historical threads without mutating state.
func (s *RulebookAPIService) BacktestRulebook(ctx context.Context, companyID string, req BacktestRulebookRequest) (int, any) {
	return s.backtestRulebookWithThreads(ctx, companyID, req, nil, nil)
}

func rulebookAPICompileOverrides(
	raw map[string]BacktestOverride,
) (map[string]*rulebook.Rulebook, []string, int, any) {
	overrides := make(map[string]*rulebook.Rulebook, len(raw))
	var overridesUsed []string
	for name, ov := range raw {
		if strings.TrimSpace(ov.Compiled) == "" {
			continue
		}
		ovRB, st, er := compileUpload(ov.Compiled)
		if st != 0 {
			return nil, nil, st, er
		}
		if ovRB.Name != name {
			return nil, nil, 400, map[string]string{"message": fmt.Sprintf("Override %q compiled as rulebook %q", name, ovRB.Name)}
		}
		overrides[name] = ovRB
		overridesUsed = append(overridesUsed, name)
	}
	return overrides, overridesUsed, 0, nil
}

func (s *RulebookAPIService) resolveBacktestAccess(
	ctx context.Context,
	companyID string,
	candidate *rulebook.Rulebook,
	preloadedExisting *domain.StoredRulebook,
) (bool, string) {
	scope := postgres.TeamScopeFromContext(ctx)
	existing := preloadedExisting
	if existing == nil {
		existing, _ = s.store.GetByNameAndCompany(ctx, candidate.Name, companyID)
	}
	baselineAllowed := scope.All || existing == nil || scope.AllowsRulebookRead(existing)
	importerTeamID := sharedauth.CallerTeamID(ctx)
	if existing != nil {
		if scope.AllowsTeam(existing.TeamID) || (baselineAllowed && s.candidateImportsSubsetOfExisting(ctx, companyID, existing, candidate)) {
			importerTeamID = existing.TeamID
		}
	}
	if importerTeamID == "" {
		importerTeamID = s.resolveDefaultTeamID(ctx, companyID)
	}
	return baselineAllowed, importerTeamID
}

func (s *RulebookAPIService) resolveBacktestBaseline(
	ctx context.Context,
	companyID, candidateName string,
	againstVersion int,
	baselineAllowed bool,
) (*rulebook.Bundle, *int, int, any) {
	if againstVersion > 0 {
		if !baselineAllowed {
			return nil, nil, 403, map[string]string{"message": "Access denied: rulebook belongs to another team"}
		}
		v, b, err := s.codeRulebooks.ResolveBundle(ctx, candidateName, againstVersion, companyID, nil)
		if err != nil {
			return nil, nil, 404, map[string]string{"message": fmt.Sprintf("Baseline version %d unavailable: %v", againstVersion, err)}
		}
		return b, &v, 0, nil
	}
	if baselineAllowed {
		if v, b, err := s.codeRulebooks.ResolveBundle(ctx, candidateName, 0, companyID, nil); err == nil {
			return b, &v, 0, nil
		}
	}
	return nil, nil, 0, nil
}

func rulebookAPINormalizeBacktestSelector(sel postgres.BacktestThreadSelector, candidateName string) postgres.BacktestThreadSelector {
	if sel.Rulebook == "*" {
		sel.Rulebook = ""
		return sel
	}
	if sel.Rulebook == "" && len(sel.Refs) == 0 && sel.Step == "" && sel.Tag == "" && candidateName != "" {
		// Default to the rulebook's own rulebook so backtesting doesn't pull in
		// threads belonging to unrelated rulebooks. Pass rulebook="*" (or any
		// explicit ref/step/tag selector) to evaluate across all rulebooks.
		sel.Rulebook = candidateName
	}
	return sel
}

func (s *RulebookAPIService) loadBacktestThreads(
	ctx context.Context,
	companyID string,
	sel postgres.BacktestThreadSelector,
	preloaded []postgres.BacktestThreadData,
) ([]postgres.BacktestThreadData, int, any) {
	if preloaded != nil {
		return preloaded, 0, nil
	}
	threads, err := s.backtest.QueryThreads(ctx, companyID, sel)
	if err != nil {
		s.logger.Error("backtest thread query failed", zap.Error(err))
		return nil, 500, map[string]string{"message": "Failed to query threads for backtest"}
	}
	return threads, 0, nil
}

func appendBacktestExample(resp *BacktestRulebookResponse, item postgres.BacktestThreadData, added, resolved, unchanged []BacktestViolation, wouldPass bool, maxExamples int) {
	if len(resp.Examples) >= maxExamples || (len(added) == 0 && len(resolved) == 0 && len(unchanged) == 0) {
		return
	}
	resp.Examples = append(resp.Examples, BacktestThreadExample{
		ThreadID: item.Thread.ID, Status: string(item.Thread.Status), Refs: item.Thread.Refs,
		Tags: item.Thread.Tags, Added: added, Resolved: resolved, Unchanged: unchanged, WouldPass: wouldPass,
	})
}

func (s *RulebookAPIService) evaluateBacktestThread(
	ctx context.Context,
	companyID string,
	candidateBundle, baselineBundle *rulebook.Bundle,
	item postgres.BacktestThreadData,
	privateKeys []string,
	relProvider backtestRelationProvider,
	resp *BacktestRulebookResponse,
	maxExamples int,
) bool {
	resp.ThreadsEvaluated++
	candViolations, candMissing, err := replayThreadWithRelationsReport(ctx, candidateBundle, item, privateKeys, companyID, relProvider)
	if err != nil {
		s.logger.Warn("candidate backtest replay error", zap.String("thread_id", item.Thread.ID), zap.Error(err))
		return candMissing
	}
	var baseViolations []BacktestViolation
	var baseMissing bool
	if baselineBundle != nil {
		baseViolations, baseMissing, err = replayThreadWithRelationsReport(ctx, baselineBundle, item, privateKeys, companyID, relProvider)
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
	appendBacktestExample(resp, item, added, resolved, unchanged, len(candViolations) == 0, maxExamples)
	return candMissing || baseMissing
}

func (s *RulebookAPIService) validateBacktestProfileReads(ctx context.Context, companyID, importerTeamID string, candidate *rulebook.Rulebook, overrides map[string]*rulebook.Rulebook, privateKeys []string) (int, any) {
	if rulebookHasProfileReads(candidate) {
		if status, errResp := s.syncValidateProfileReads(ctx, companyID, importerTeamID, candidate, false, privateKeys); status != 0 {
			return status, errResp
		}
	}
	for _, ov := range overrides {
		if rulebookHasProfileReads(ov) {
			if status, errResp := s.syncValidateProfileReads(ctx, companyID, importerTeamID, ov, false, privateKeys); status != 0 {
				return status, errResp
			}
		}
	}
	return 0, nil
}

func (s *RulebookAPIService) prepareBacktestCandidate(
	ctx context.Context,
	companyID string,
	req BacktestRulebookRequest,
	preloadedExisting *domain.StoredRulebook,
) (*rulebook.Rulebook, map[string]*rulebook.Rulebook, []string, *rulebook.Bundle, bool, int, any) {
	if strings.TrimSpace(req.Compiled) == "" {
		return nil, nil, nil, nil, false, 400, map[string]string{"message": "compiled JavaScript is required"}
	}
	candidate, statusCode, errResp := compileUpload(req.Compiled)
	if statusCode != 0 {
		return nil, nil, nil, nil, false, statusCode, errResp
	}
	overrides, overridesUsed, statusCode, errResp := rulebookAPICompileOverrides(req.Overrides)
	if statusCode != 0 {
		return nil, nil, nil, nil, false, statusCode, errResp
	}
	baselineAllowed, importerTeamID := s.resolveBacktestAccess(ctx, companyID, candidate, preloadedExisting)
	if err := validateImportSharing(ctx, s.store, companyID, importerTeamID, candidate, overrides); err != nil {
		return nil, nil, nil, nil, false, 403, map[string]any{
			"message": "Failed to resolve candidate rulebook imports",
			"errors":  []string{err.Error()},
		}
	}
	if statusCode, errResp := s.validateBacktestProfileReads(ctx, companyID, importerTeamID, candidate, overrides, req.PrivateKeys); statusCode != 0 {
		return nil, nil, nil, nil, false, statusCode, errResp
	}
	candidateBundle, err := s.codeRulebooks.BuildBundleForCandidate(ctx, companyID, candidate, overrides)
	if err != nil {
		return nil, nil, nil, nil, false, 400, map[string]any{
			"message": "Failed to resolve candidate rulebook imports",
			"errors":  []string{err.Error()},
		}
	}
	return candidate, overrides, overridesUsed, candidateBundle, baselineAllowed, 0, nil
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
	candidate, overrides, overridesUsed, candidateBundle, baselineAllowed, statusCode, errResp := s.prepareBacktestCandidate(ctx, companyID, req, preloadedExisting)
	if statusCode != 0 {
		return statusCode, errResp
	}
	baselineBundle, baselineVer, statusCode, errResp := s.resolveBacktestBaseline(ctx, companyID, candidate.Name, req.AgainstVersion, baselineAllowed)
	if statusCode != 0 {
		return statusCode, errResp
	}
	sel := rulebookAPINormalizeBacktestSelector(req.Selectors, candidate.Name)
	threads, statusCode, errResp := s.loadBacktestThreads(ctx, companyID, sel, preloadedThreads)
	if statusCode != 0 {
		return statusCode, errResp
	}

	const maxExamples = 25
	depImports, depWarnings := s.collectDeprecatedImports(ctx, companyID, candidate, overrides)
	warnings := append([]string(nil), depWarnings...)
	warnings = append(warnings, collectFailedOnlyRuleWarnings(candidate)...)
	resp := BacktestRulebookResponse{
		Rulebook:          candidate.Name,
		BaselineVersion:   baselineVer,
		OverridesUsed:     overridesUsed,
		Examples:          make([]BacktestThreadExample, 0),
		DeprecatedImports: depImports,
		Warnings:          warnings,
	}

	relProvider, _ := s.backtest.(backtestRelationProvider)
	missingProfileEvidence := false
	for _, item := range threads {
		if err := ctx.Err(); err != nil {
			return 499, map[string]string{"message": "Backtest cancelled"}
		}
		if s.evaluateBacktestThread(ctx, companyID, candidateBundle, baselineBundle, item, req.PrivateKeys, relProvider, &resp, maxExamples) {
			missingProfileEvidence = true
		}
	}
	if missingProfileEvidence {
		resp.Warnings = append(resp.Warnings, "Some historical steps lacked recorded profile decision evidence and were marked unavailable; current profile values were not substituted.")
	}
	return 200, resp
}

func collectFailedOnlyRuleWarnings(rb *rulebook.Rulebook) []string {
	if rb == nil {
		return nil
	}
	var warnings []string
	for _, r := range rb.Rules {
		if r.After != nil && r.After.StepStatus == "failed" {
			warnings = append(warnings, fmt.Sprintf(
				`Rule %q waits on step status "failed" only; returned Go errors and thrown exceptions record status "error". Use status: "*" and check step?.status === "failed" || step?.status === "error" in check() to catch both.`,
				r.Name,
			))
		}
	}
	return warnings
}

type rulebookAPIDraftImportValidator struct {
	ctx       context.Context
	store     domain.RulebookRepository
	companyID string
	stack     []string
	inStack   map[string]bool
	checked   map[string]bool
}

func rulebookAPIImportNotSharedErr(parentName, impName, parentTeamID, parentTeamLabel string, depth int) error {
	if depth == 1 {
		return &ImportNotSharedError{
			Message: fmt.Sprintf("%s is no longer shared with your team. Remove the import to publish.", impName),
		}
	}
	label := parentTeamLabel
	if label == "" {
		label = parentTeamID
	}
	return &ImportNotSharedError{
		Message: fmt.Sprintf("%s imports %s, which is no longer shared with team %s.", parentName, impName, label),
	}
}

func rulebookAPIResolveImportVersion(c *domain.StoredRulebook, imp rulebook.ImportRef) (int, int) {
	if imp.Version != nil {
		return *imp.Version, *imp.Version
	}
	if c.LiveVersion != nil && *c.LiveVersion > 0 {
		return *c.LiveVersion, 0
	}
	return c.LatestVersion, 0
}

func (v *rulebookAPIDraftImportValidator) fetchBatch(
	imports []rulebook.ImportRef,
) (map[string]domain.RulebookWithSelectedVersion, map[string]*domain.StoredRulebook, error) {
	bNames := make([]string, 0, len(imports))
	bVers := make([]int, 0, len(imports))
	for _, imp := range imports {
		if v.inStack[imp.Name] {
			continue
		}
		vReq := 0
		if imp.Version != nil {
			vReq = *imp.Version
		}
		bNames = append(bNames, imp.Name)
		bVers = append(bVers, vReq)
	}
	if len(bNames) == 0 {
		return nil, nil, nil
	}
	return v.store.GetRulebooksAndVersionsBatch(v.ctx, v.companyID, bNames, bVers)
}

func (v *rulebookAPIDraftImportValidator) walk(
	parentName, parentTeamID, parentTeamLabel string,
	imports []rulebook.ImportRef,
	depth int,
) error {
	if depth > rulebook.MaxImportDepth {
		return fmt.Errorf("rulebook imports exceed maximum depth of %d", rulebook.MaxImportDepth)
	}
	batchItems, batchRulebooks, err := v.fetchBatch(imports)
	if err != nil {
		return err
	}
	for _, imp := range imports {
		if err := v.validateOne(parentName, parentTeamID, parentTeamLabel, imp, depth, batchItems, batchRulebooks); err != nil {
			return err
		}
	}
	return nil
}

func (v *rulebookAPIDraftImportValidator) validateStoredDependency(
	c *domain.StoredRulebook,
	impName string,
	verNum int,
	item domain.RulebookWithSelectedVersion,
	depth int,
) error {
	depRB, err := rulebook.Compile(item.Version.Content, rulebook.DefaultLimits)
	if err != nil {
		return fmt.Errorf("imported rulebook %q v%d is invalid: %w", impName, verNum, err)
	}
	if len(depRB.Imports) == 0 {
		return nil
	}
	v.stack = append(v.stack, depRB.Name)
	v.inStack[depRB.Name] = true
	err = v.walk(c.Name, c.TeamID, c.SharingState().TeamLabel(), depRB.Imports, depth+1)
	delete(v.inStack, depRB.Name)
	v.stack = v.stack[:len(v.stack)-1]
	return err
}

func (v *rulebookAPIDraftImportValidator) validateOne(
	parentName, parentTeamID, parentTeamLabel string,
	imp rulebook.ImportRef,
	depth int,
	batchItems map[string]domain.RulebookWithSelectedVersion,
	batchRulebooks map[string]*domain.StoredRulebook,
) error {
	if v.inStack[imp.Name] {
		return fmt.Errorf("%w: %s", ErrCircularRulebookImport, joinChain(append(append([]string(nil), v.stack...), imp.Name)))
	}
	c := batchRulebooks[imp.Name]
	if c == nil {
		return fmt.Errorf("imported rulebook %q was not found", imp.Name)
	}
	if !c.AllowsTeamImport(parentTeamID) {
		return rulebookAPIImportNotSharedErr(parentName, imp.Name, parentTeamID, parentTeamLabel, depth)
	}
	verNum, reqVer := rulebookAPIResolveImportVersion(c, imp)
	key := fmt.Sprintf("%s@%d", c.Name, verNum)
	if v.checked[key] {
		return nil
	}
	item, ok := batchItems[fmt.Sprintf("%s@%d", imp.Name, reqVer)]
	if !ok {
		return fmt.Errorf("imported rulebook %q v%d was not found", imp.Name, verNum)
	}
	if err := v.validateStoredDependency(c, imp.Name, verNum, item, depth); err != nil {
		return err
	}
	v.checked[key] = true
	return nil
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
	validator := &rulebookAPIDraftImportValidator{
		ctx:       ctx,
		store:     s.store,
		companyID: companyID,
		stack:     []string{rb.Name},
		inStack:   map[string]bool{rb.Name: true},
		checked:   map[string]bool{},
	}
	return validator.walk(rb.Name, importerTeamID, "", rb.Imports, 1)
}

var rulebookAPIAllowedStatusTransitions = map[string]map[string]bool{
	domain.RulebookVersionStatusDraft: {
		domain.RulebookVersionStatusTesting:  true,
		domain.RulebookVersionStatusLive:     true,
		domain.RulebookVersionStatusArchived: true,
	},
	domain.RulebookVersionStatusTesting: {
		domain.RulebookVersionStatusLive:     true,
		domain.RulebookVersionStatusArchived: true,
	},
	domain.RulebookVersionStatusLive: {
		domain.RulebookVersionStatusArchived: true,
	},
	domain.RulebookVersionStatusReplaced: {
		domain.RulebookVersionStatusLive:     true,
		domain.RulebookVersionStatusArchived: true,
	},
}

func allowedStatusTransition(from, to string) bool {
	if from == "" {
		from = domain.RulebookVersionStatusLive
	}
	if from == to {
		return true
	}
	return rulebookAPIAllowedStatusTransitions[from][to]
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

type rulebookAPIReplayState struct {
	violations []BacktestViolation
	seen       []rulebook.Step
	omitted    map[string]int64
	denials    []rulebook.StepDenial
	nextSteps  []rulebook.NextStepExpectation
}

func rulebookAPIRelationResolverAt(relProvider backtestRelationProvider, companyID string, at time.Time) rulebook.RelationResolver {
	if relProvider == nil || companyID == "" {
		return nil
	}
	return relProvider.RelationResolver(companyID, at)
}

func rulebookAPIRecordDenial(
	state *rulebookAPIReplayState,
	step rulebook.Step,
	rule, sourceRulebook string,
	sourceVersion int,
	msg string,
) {
	state.violations = append(state.violations, BacktestViolation{
		Step:           step.Name,
		Rule:           rule,
		SourceRulebook: sourceRulebook,
		SourceVersion:  sourceVersion,
		Severity:       "major",
		Outcome:        rulebook.OutcomeDenied,
		Message:        msg,
	})
	state.denials = append(state.denials, rulebook.StepDenial{
		Step:    step.Name,
		Rule:    rule,
		Message: msg,
		Actor:   step.Actor,
		Count:   1,
		FirstAt: step.At,
		LastAt:  step.At,
	})
}

func rulebookAPIAppendVerdictViolations(dst []BacktestViolation, stepLabel string, verdicts []rulebook.Verdict) []BacktestViolation {
	for _, v := range verdicts {
		if v.Outcome == rulebook.OutcomePassed {
			continue
		}
		dst = append(dst, BacktestViolation{
			Step:           stepLabel,
			Rule:           v.Rule,
			SourceRulebook: v.SourceRulebook,
			SourceVersion:  v.SourceVersion,
			Severity:       v.Severity,
			Outcome:        v.Outcome,
			Message:        v.Message,
			Evidence:       v.Evidence,
		})
	}
	return dst
}

func rulebookAPIReplayStep(
	ctx context.Context,
	bundle *rulebook.Bundle,
	item postgres.BacktestThreadData,
	step rulebook.Step,
	privateKeys []string,
	companyID string,
	relProvider backtestRelationProvider,
	state *rulebookAPIReplayState,
) error {
	scopeCheck := bundle.CheckStepScope(step.Name)
	switch scopeCheck.Action {
	case rulebook.StepScopeIgnore:
		state.omitted = rulebook.IncrementOmittedStep(state.omitted, step.Name)
		return nil
	case rulebook.StepScopeDeny:
		rulebookAPIRecordDenial(state, step, scopeCheck.Rule, scopeCheck.SourceRulebook, scopeCheck.SourceVersion, scopeCheck.Message)
		return nil
	}
	if strictCheck := rulebook.CheckStrictNextStep(state.nextSteps, step.Name); strictCheck.Action == rulebook.StepScopeDeny {
		rulebookAPIRecordDenial(state, step, strictCheck.Rule, strictCheck.SourceRulebook, 0, strictCheck.Message)
		return nil
	}
	state.seen = append(state.seen, step)
	stepAt, _ := parseStepTimestamp(step.At)
	rt := ruleThread(item.Thread, state.seen)
	rt.OmittedSteps = state.omitted
	rt.Denials = state.denials
	rt.NextSteps = state.nextSteps
	res, err := bundle.Evaluate(ctx, rulebook.Input{
		Trigger:     rulebook.TriggerStep,
		Step:        &step,
		Thread:      rt,
		Relations:   rulebookAPIRelationResolverAt(relProvider, companyID, stepAt),
		PrivateKeys: privateKeys,
	})
	if err != nil {
		return err
	}
	state.nextSteps = rulebook.ApplyNextStepTransition(state.nextSteps, &step, res.NextSteps, step.At)
	state.violations = rulebookAPIAppendVerdictViolations(state.violations, step.Name, res.Verdicts)
	return nil
}

func rulebookAPIReplayThreadEnd(
	ctx context.Context,
	bundle *rulebook.Bundle,
	item postgres.BacktestThreadData,
	privateKeys []string,
	companyID string,
	relProvider backtestRelationProvider,
	state *rulebookAPIReplayState,
) error {
	var endAt time.Time
	if item.Thread.CompletedAt != nil {
		endAt = item.Thread.CompletedAt.UTC()
	}
	endThread := ruleThread(item.Thread, state.seen)
	endThread.OmittedSteps = state.omitted
	endThread.Denials = state.denials
	endThread.NextSteps = state.nextSteps
	res, err := bundle.Evaluate(ctx, rulebook.Input{
		Trigger:     rulebook.TriggerThreadEnd,
		Thread:      endThread,
		Relations:   rulebookAPIRelationResolverAt(relProvider, companyID, endAt),
		PrivateKeys: privateKeys,
	})
	if err != nil {
		return err
	}
	state.violations = rulebookAPIAppendVerdictViolations(state.violations, "$thread."+string(item.Thread.Status), res.Verdicts)
	return nil
}

func unavailableProfileViolation(stepName string, m rulebook.MatchedProfileRead, msg string) BacktestViolation {
	return BacktestViolation{
		Step: stepName, Rule: m.Rule, SourceRulebook: m.Rulebook, SourceVersion: m.RulebookVersion,
		Severity: "error", Outcome: "unavailable", Message: msg,
	}
}

func replayOneProfileDecision(ctx context.Context, bundle *rulebook.Bundle, item postgres.BacktestThreadData, rec domain.ProfileDecisionRecord, privateKeys []string, companyID string, relProvider backtestRelationProvider, covered map[string]int, state *rulebookAPIReplayState) (bool, error) {
	matched := bundle.MatchingBeforeProfileReads(rec.StepName)
	if len(matched) == 0 {
		return false, nil
	}
	switch rec.Decision {
	case "allowed", "observed_denied", "observed_unavailable":
		covered[rec.StepName]++
	}
	res, err := ReplayBeforeDecision(ctx, bundle, item.Thread, replayHistoryBefore(item.Steps, rec), rec, ReplayBeforeOptions{
		Relations:   rulebookAPIRelationResolverAt(relProvider, companyID, rec.AsOf),
		PrivateKeys: privateKeys,
	})
	if err != nil {
		if errors.Is(err, ErrProfileDecisionUnavailable) {
			msg := missingProfileReplayMessage
			var profErr *ProfileDecisionError
			if errors.As(err, &profErr) && profErr.Message != "" {
				msg = profErr.Message
			}
			state.violations = append(state.violations, unavailableProfileViolation(rec.StepName, matched[0], msg))
			return true, nil
		}
		return false, err
	}
	state.violations = rulebookAPIAppendVerdictViolations(state.violations, rec.StepName, res.Verdicts)
	return false, nil
}

func replayUncoveredProfileSteps(bundle *rulebook.Bundle, steps []rulebook.Step, covered map[string]int, state *rulebookAPIReplayState) bool {
	missing := false
	for _, step := range steps {
		if bundle.CheckStepScope(step.Name).Action != rulebook.StepScopeAllow {
			continue
		}
		matched := bundle.MatchingBeforeProfileReads(step.Name)
		if len(matched) == 0 {
			continue
		}
		if covered[step.Name] > 0 {
			covered[step.Name]--
			continue
		}
		missing = true
		state.violations = append(state.violations, unavailableProfileViolation(step.Name, matched[0], missingProfileReplayMessage))
	}
	return missing
}

func rulebookAPIReplayProfileDecisions(ctx context.Context, bundle *rulebook.Bundle, item postgres.BacktestThreadData, privateKeys []string, companyID string, relProvider backtestRelationProvider, state *rulebookAPIReplayState) (bool, error) {
	if !bundleHasBeforeProfileReads(bundle) {
		return false, nil
	}
	covered, missing := map[string]int{}, false
	for _, rec := range item.ProfileDecisions {
		m, err := replayOneProfileDecision(ctx, bundle, item, rec, privateKeys, companyID, relProvider, covered, state)
		if err != nil {
			return false, err
		}
		missing = missing || m
	}
	return replayUncoveredProfileSteps(bundle, item.Steps, covered, state) || missing, nil
}

func replayThreadWithRelations(
	ctx context.Context,
	bundle *rulebook.Bundle,
	item postgres.BacktestThreadData,
	privateKeys []string,
	companyID string,
	relProvider backtestRelationProvider,
) ([]BacktestViolation, error) {
	violations, _, err := replayThreadWithRelationsReport(ctx, bundle, item, privateKeys, companyID, relProvider)
	return violations, err
}

func replayThreadWithRelationsReport(
	ctx context.Context,
	bundle *rulebook.Bundle,
	item postgres.BacktestThreadData,
	privateKeys []string,
	companyID string,
	relProvider backtestRelationProvider,
) ([]BacktestViolation, bool, error) {
	state := &rulebookAPIReplayState{
		seen:    make([]rulebook.Step, 0, len(item.Steps)),
		omitted: map[string]int64{},
	}
	if bundle.HasThreadStartRules() {
		startAt := item.Thread.StartedAt.UTC()
		startRes, err := bundle.Evaluate(ctx, rulebook.Input{
			Trigger:     rulebook.TriggerThreadStart,
			Thread:      ruleThread(item.Thread, nil),
			Relations:   rulebookAPIRelationResolverAt(relProvider, companyID, startAt),
			PrivateKeys: privateKeys,
		})
		if err != nil {
			return nil, false, err
		}
		state.nextSteps = rulebook.ApplyNextStepTransition(state.nextSteps, nil, startRes.NextSteps, startAt.Format(time.RFC3339Nano))
	}
	for i := range item.Steps {
		if err := rulebookAPIReplayStep(ctx, bundle, item, item.Steps[i], privateKeys, companyID, relProvider, state); err != nil {
			return nil, false, err
		}
	}
	missingProfileEvidence, err := rulebookAPIReplayProfileDecisions(ctx, bundle, item, privateKeys, companyID, relProvider, state)
	if err != nil {
		return nil, false, err
	}

	afterViolations, err := replayAfterRulesWithRelations(ctx, bundle, item, privateKeys, time.Now().UTC(), companyID, relProvider)
	if err != nil {
		return nil, false, err
	}
	state.violations = append(state.violations, afterViolations...)

	if item.Thread.Status.IsTerminal() {
		if err := rulebookAPIReplayThreadEnd(ctx, bundle, item, privateKeys, companyID, relProvider, state); err != nil {
			return nil, false, err
		}
	}
	return state.violations, missingProfileEvidence, nil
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

type rulebookAPIAfterCheck struct {
	sourceRulebook string
	rule           rulebook.Rule
	triggerStep    *rulebook.Step
	deadline       time.Time
	stepLabel      string
}

func rulebookAPIAppendRuleAfterChecks(
	sourceName string,
	rule rulebook.Rule,
	item postgres.BacktestThreadData,
	checks *[]rulebookAPIAfterCheck,
) {
	if rule.After == nil || rule.After.WaitDuration() <= 0 {
		return
	}
	wait := rule.After.WaitDuration()
	if len(rule.After.Steps) == 0 {
		if item.Thread.StartedAt.IsZero() {
			return
		}
		*checks = append(*checks, rulebookAPIAfterCheck{
			sourceRulebook: sourceName,
			rule:           rule,
			deadline:       item.Thread.StartedAt.UTC().Add(wait),
			stepLabel:      "after:" + rule.After.Wait,
		})
		return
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
		*checks = append(*checks, rulebookAPIAfterCheck{
			sourceRulebook: sourceName,
			rule:           rule,
			triggerStep:    &stepCopy,
			deadline:       stepAt.Add(wait),
			stepLabel:      st.Name,
		})
	}
}

func rulebookAPICollectAfterChecks(bundle *rulebook.Bundle, item postgres.BacktestThreadData) []rulebookAPIAfterCheck {
	var checks []rulebookAPIAfterCheck
	for _, m := range bundle.Members {
		if m.Rulebook == nil {
			continue
		}
		for _, rule := range m.Rulebook.Rules {
			rulebookAPIAppendRuleAfterChecks(m.Rulebook.Name, rule, item, &checks)
		}
	}
	return checks
}

func rulebookAPISnapshotSteps(steps []rulebook.Step, deadline time.Time) []rulebook.Step {
	snapshot := make([]rulebook.Step, 0, len(steps))
	for _, st := range steps {
		if stepAt, ok := parseStepTimestamp(st.At); ok && !stepAt.After(deadline) {
			snapshot = append(snapshot, st)
		}
	}
	return snapshot
}

func rulebookAPIAfterCheckFired(thread *domain.Thread, deadline, now time.Time) bool {
	// Thread ended before the timer expired: timer would have been cancelled.
	if thread.CompletedAt != nil && thread.CompletedAt.UTC().Before(deadline) {
		return false
	}
	// Active thread whose deadline is still in the future: hasn't fired yet.
	if thread.CompletedAt == nil && deadline.After(now) {
		return false
	}
	return true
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
	checks := rulebookAPICollectAfterChecks(bundle, item)
	if len(checks) == 0 {
		return nil, nil
	}

	var violations []BacktestViolation
	for _, chk := range checks {
		if !rulebookAPIAfterCheckFired(item.Thread, chk.deadline, now) {
			continue
		}
		snapshotSteps := rulebookAPISnapshotSteps(item.Steps, chk.deadline)
		res, err := bundle.Evaluate(ctx, rulebook.Input{
			Trigger:        rulebook.TriggerAfter,
			Step:           chk.triggerStep,
			RuleName:       chk.rule.Name,
			SourceRulebook: chk.sourceRulebook,
			DeadlineAt:     chk.deadline.UTC().Format(time.RFC3339Nano),
			Thread:         ruleThread(item.Thread, snapshotSteps),
			Relations:      rulebookAPIRelationResolverAt(relProvider, companyID, chk.deadline),
			PrivateKeys:    privateKeys,
		})
		if err != nil {
			return nil, err
		}
		violations = rulebookAPIAppendVerdictViolations(violations, chk.stepLabel, res.Verdicts)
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

func (s *RulebookAPIService) lookupTeamRef(ctx context.Context, companyID, ref string) (*teams.Team, bool, error) {
	switch store := s.store.(type) {
	case rulebookPoolProvider:
		if store.Pool() != nil {
			t, err := teams.Get(ctx, store.Pool(), companyID, ref, true)
			return t, true, err
		}
		return &teams.Team{ID: ref}, false, nil
	case rulebookTeamResolver:
		t, err := store.ResolveTeam(ctx, companyID, ref)
		return t, true, err
	default:
		return &teams.Team{ID: ref}, false, nil
	}
}

func (s *RulebookAPIService) mapNewRulebookTeamErr(teamRef string, err error, scope postgres.TeamScope) (int, any) {
	if errors.Is(err, teams.ErrTeamDeleted) {
		if !scope.All {
			return 403, map[string]string{"message": "Access denied: cannot create a rulebook in another team"}
		}
		return 400, map[string]string{"message": err.Error()}
	}
	if errors.Is(err, teams.ErrNotFound) {
		if !scope.All {
			return 403, map[string]string{"message": "Access denied: cannot create a rulebook in another team"}
		}
		return 404, map[string]string{"message": err.Error()}
	}
	s.logger.Error("resolve rulebook team failed", zap.String("team", teamRef), zap.Error(err))
	return 500, map[string]string{"message": "Failed to resolve team"}
}

func (s *RulebookAPIService) resolveExplicitRulebookTeamID(
	ctx context.Context,
	companyID, teamRef string,
	scope postgres.TeamScope,
) (string, int, any) {
	team, resolved, err := s.lookupTeamRef(ctx, companyID, teamRef)
	if err != nil {
		status, errResp := s.mapNewRulebookTeamErr(teamRef, err, scope)
		return "", status, errResp
	}
	if !scope.AllowsTeam(team.ID) {
		return "", 403, map[string]string{"message": "Access denied: cannot create a rulebook in another team"}
	}
	if resolved && team.DeletedAt != nil {
		return "", 400, map[string]string{"message": teams.ErrTeamDeleted.Error()}
	}
	return team.ID, 0, nil
}

func (s *RulebookAPIService) resolveNewRulebookTeamID(ctx context.Context, companyID, reqTeam string) (string, int, any) {
	scope := postgres.TeamScopeFromContext(ctx)
	if teamRef := strings.TrimSpace(reqTeam); teamRef != "" {
		return s.resolveExplicitRulebookTeamID(ctx, companyID, teamRef, scope)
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

func rulebookAPIAllowedImportsFromVersion(ver *domain.StoredRulebookVersion) map[string]bool {
	allowed := map[string]bool{}
	for _, imp := range ver.Imports {
		allowed[imp.TargetName] = true
	}
	if len(allowed) > 0 {
		return allowed
	}
	if len(ver.Graph) > 0 {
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
	return allowed
}

func (s *RulebookAPIService) candidateImportsSubsetOfExisting(ctx context.Context, companyID string, existing *domain.StoredRulebook, candidate *rulebook.Rulebook) bool {
	if existing == nil || candidate == nil || len(candidate.Imports) == 0 {
		return false
	}
	_, ver, err := s.store.GetRulebookAndVersionByName(ctx, existing.Name, companyID, 0)
	if err != nil || ver == nil {
		return false
	}
	allowed := rulebookAPIAllowedImportsFromVersion(ver)
	for _, imp := range candidate.Imports {
		if !allowed[imp.Name] {
			return false
		}
	}
	return true
}

func rulebookAPINormalizeSharing(raw string) (string, bool) {
	sharing := strings.ToLower(strings.TrimSpace(raw))
	switch sharing {
	case domain.RulebookSharingPrivate, domain.RulebookSharingTeams, domain.RulebookSharingEngine:
		return sharing, true
	default:
		return "", false
	}
}

func (s *RulebookAPIService) loadOwnedRulebookForWrite(ctx context.Context, companyID, name string) (*domain.StoredRulebook, int, any) {
	rulebookRec, err := s.store.GetByNameAndCompany(ctx, name, companyID)
	if err != nil {
		if errors.Is(err, shderrors.ErrRulebookNotFound) {
			return nil, 404, map[string]string{"message": fmt.Sprintf("Rulebook %q not found", name)}
		}
		return nil, 500, map[string]string{"message": "Failed to load rulebook"}
	}
	if !postgres.TeamScopeFromContext(ctx).AllowsTeam(rulebookRec.TeamID) {
		return nil, 403, map[string]string{"message": "Access denied: rulebook belongs to another team"}
	}
	return rulebookRec, 0, nil
}

func rulebookAPIBuildSharingResponse(updated *domain.StoredRulebook, affected []domain.RulebookImporter) UpdateRulebookSharingResponse {
	sharedTeams := updated.SharedTeamIDs
	if sharedTeams == nil {
		sharedTeams = []string{}
	}
	if affected == nil {
		affected = []domain.RulebookImporter{}
	}
	return UpdateRulebookSharingResponse{
		Rulebook:          mapper.ToRulebookDTO(updated),
		Sharing:           updated.EffectiveSharing(),
		SharedTeams:       sharedTeams,
		AffectedImporters: affected,
	}
}

// UpdateSharing changes a rulebook's sharing mode (private | teams | engine) and
// explicit shared teams list. Always applied; returns the updated rulebook along with
// any active importers that lose access as a result of the change.
func (s *RulebookAPIService) UpdateSharing(
	ctx context.Context,
	companyID, actorID, name string,
	req UpdateRulebookSharingRequest,
) (int, any) {
	sharing, ok := rulebookAPINormalizeSharing(req.Sharing)
	if !ok {
		return 400, map[string]string{"message": "sharing must be private, teams, or engine"}
	}
	rulebookRec, statusCode, errResp := s.loadOwnedRulebookForWrite(ctx, companyID, name)
	if statusCode != 0 {
		return statusCode, errResp
	}
	if sharing == domain.RulebookSharingEngine && !sharedauth.CallerSeesAllTeams(ctx) {
		return 403, map[string]string{"message": "Only admins can share a rulebook with the whole engine"}
	}

	var resolvedTeams []string
	if sharing == domain.RulebookSharingTeams {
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
	return 200, rulebookAPIBuildSharingResponse(updated, affected)
}

func (s *RulebookAPIService) resolveOneShareTeamID(ctx context.Context, companyID, ref string) (string, int, any) {
	team, _, err := s.lookupTeamRef(ctx, companyID, ref)
	if err != nil {
		if errors.Is(err, teams.ErrTeamDeleted) {
			return "", 400, map[string]string{"message": err.Error()}
		}
		if errors.Is(err, teams.ErrNotFound) {
			return "", 404, map[string]string{"message": fmt.Sprintf("Team %q not found", ref)}
		}
		s.logger.Error("resolve share team failed", zap.String("team", ref), zap.Error(err))
		return "", 500, map[string]string{"message": "Failed to resolve team"}
	}
	if team.DeletedAt != nil {
		return "", 400, map[string]string{"message": teams.ErrTeamDeleted.Error()}
	}
	return team.ID, 0, nil
}

func (s *RulebookAPIService) resolveShareTeamIDs(ctx context.Context, companyID, ownerTeamID string, refs []string) ([]string, int, any) {
	seen := make(map[string]struct{}, len(refs))
	out := make([]string, 0, len(refs))
	for _, raw := range refs {
		ref := strings.TrimSpace(raw)
		if ref == "" {
			continue
		}
		teamID, status, errResp := s.resolveOneShareTeamID(ctx, companyID, ref)
		if status != 0 {
			return nil, status, errResp
		}
		if teamID == ownerTeamID {
			continue
		}
		if _, dup := seen[teamID]; dup {
			continue
		}
		seen[teamID] = struct{}{}
		out = append(out, teamID)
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

	rulebookRec, statusCode, errResp := s.loadOwnedRulebookForWrite(ctx, companyID, name)
	if statusCode != 0 {
		return statusCode, errResp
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
	rulebookRec, statusCode, errResp := s.loadOwnedRulebookForWrite(ctx, companyID, name)
	if statusCode != 0 {
		return statusCode, errResp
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
	sharing, ok := rulebookAPINormalizeSharing(rawSharing)
	if !ok {
		return 400, map[string]string{"message": "sharing must be private, teams, or engine"}
	}
	rulebookRec, statusCode, errResp := s.loadOwnedRulebookForWrite(ctx, companyID, name)
	if statusCode != 0 {
		return statusCode, errResp
	}

	var resolvedTeams []string
	if sharing == domain.RulebookSharingTeams {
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

type rulebookAPIDeprecatedWalker struct {
	ctx        context.Context
	store      domain.RulebookRepository
	companyID  string
	overrides  map[string]*rulebook.Rulebook
	visited    map[string]bool
	seenDep    map[string]bool
	depImports []domain.DeprecatedImportWarning
	warnings   []string
}

func (w *rulebookAPIDeprecatedWalker) fetchBatch(
	imports []rulebook.ImportRef,
) (map[string]domain.RulebookWithSelectedVersion, map[string]*domain.StoredRulebook) {
	bNames := make([]string, 0, len(imports))
	bVers := make([]int, 0, len(imports))
	for _, imp := range imports {
		if w.overrides != nil && w.overrides[imp.Name] != nil {
			continue
		}
		vReq := 0
		if imp.Version != nil {
			vReq = *imp.Version
		}
		bNames = append(bNames, imp.Name)
		bVers = append(bVers, vReq)
	}
	if len(bNames) == 0 {
		return nil, nil
	}
	items, rbs, _ := w.store.GetRulebooksAndVersionsBatch(w.ctx, w.companyID, bNames, bVers)
	return items, rbs
}

func (w *rulebookAPIDeprecatedWalker) recordDeprecation(c *domain.StoredRulebook, version *int) {
	dep := c.Deprecation()
	if dep == nil || w.seenDep[c.Name] {
		return
	}
	w.seenDep[c.Name] = true
	warn := domain.DeprecatedImportWarning{
		Name:        c.Name,
		Version:     version,
		Deprecation: *dep,
	}
	w.depImports = append(w.depImports, warn)
	w.warnings = append(w.warnings, formatDeprecatedImportWarning(warn))
}

func (w *rulebookAPIDeprecatedWalker) visitStoredImport(
	c *domain.StoredRulebook,
	imp rulebook.ImportRef,
	depth int,
	batchItems map[string]domain.RulebookWithSelectedVersion,
) {
	w.recordDeprecation(c, imp.Version)
	verNum, reqVer := rulebookAPIResolveImportVersion(c, imp)
	key := fmt.Sprintf("%s@%d", c.Name, verNum)
	if w.visited[key] {
		return
	}
	w.visited[key] = true
	item, ok := batchItems[fmt.Sprintf("%s@%d", imp.Name, reqVer)]
	if !ok {
		return
	}
	if depRB, err := rulebook.Compile(item.Version.Content, rulebook.DefaultLimits); err == nil && len(depRB.Imports) > 0 {
		w.walk(depRB.Imports, depth+1)
	}
}

func (w *rulebookAPIDeprecatedWalker) walk(imports []rulebook.ImportRef, depth int) {
	if depth > rulebook.MaxImportDepth || len(imports) == 0 {
		return
	}
	batchItems, batchRulebooks := w.fetchBatch(imports)
	for _, imp := range imports {
		if w.overrides != nil && w.overrides[imp.Name] != nil {
			ov := w.overrides[imp.Name]
			key := ov.Name + "@override"
			if !w.visited[key] {
				w.visited[key] = true
				w.walk(ov.Imports, depth+1)
			}
			continue
		}
		if c := batchRulebooks[imp.Name]; c != nil {
			w.visitStoredImport(c, imp, depth, batchItems)
		}
	}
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
	w := &rulebookAPIDeprecatedWalker{
		ctx:       ctx,
		store:     s.store,
		companyID: companyID,
		overrides: overrides,
		visited:   map[string]bool{},
		seenDep:   map[string]bool{},
	}
	w.walk(rb.Imports, 1)
	return w.depImports, w.warnings
}
