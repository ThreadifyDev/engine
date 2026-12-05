package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/dto"
	"github.com/threadify/engine/internal/mapper"
	"github.com/threadify/engine/internal/repository/postgres"
	"github.com/threadify/engine/pkg/rulebook"
	sharedauth "threadify-go/shared/auth"
	shderrors "threadify-go/shared/errors"
	"threadify-go/shared/teams"
)

type rulebookPoolProvider interface {
	Pool() *pgxpool.Pool
}

type rulebookTeamResolver interface {
	ResolveTeam(ctx context.Context, companyID, idOrSlug string) (*teams.Team, error)
}

// RulebookStore is the persistence interface required by RulebookAPIService.
// *postgres.ContractRepository satisfies this interface directly.
type RulebookStore interface {
	domain.ContractRepository
	SetVersionStatus(
		ctx context.Context,
		contractID string,
		version int,
		status string,
		publishedBy *string,
		publishedAt *time.Time,
		setLive bool,
	) (*domain.Contract, *domain.ContractVersion, error)
	GetImporters(ctx context.Context, companyID, targetName string) (*domain.RulebookReach, error)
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

// SyncRulebookRequest is the JSON payload for POST /v1/rulebooks/sync.
type SyncRulebookRequest struct {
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
	Contract        *dto.Contract         `json:"contract"`
	ContractVersion *dto.ContractVersion  `json:"version"`
	Reach           *domain.RulebookReach `json:"reach,omitempty"`
	Created         bool                  `json:"created"`
	Unchanged       bool                  `json:"unchanged,omitempty"`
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
	Contract *dto.Contract         `json:"contract"`
	Version  *dto.ContractVersion  `json:"version"`
	Reach    *domain.RulebookReach `json:"reach,omitempty"`
}

// RulebookVersionsResponse is returned by GET /v1/rulebooks/:name/versions.
type RulebookVersionsResponse struct {
	Contract *dto.Contract          `json:"contract"`
	Versions []*dto.ContractVersion `json:"versions"`
	Reach    *domain.RulebookReach  `json:"reach,omitempty"`
}

// TransitionStatusRequest is the JSON payload for POST /v1/rulebooks/:name/versions/:version/status.
type TransitionStatusRequest struct {
	Status string `json:"status"`
}

// BacktestOverride supplies unsynced compiled JS for an imported local rulebook.
type BacktestOverride struct {
	Compiled string `json:"compiled"`
}

// BacktestRulebookRequest is the JSON payload for POST /v1/rulebooks/test.
type BacktestRulebookRequest struct {
	Compiled       string                           `json:"compiled"`
	Source         string                           `json:"source,omitempty"`
	Overrides      map[string]BacktestOverride      `json:"overrides,omitempty"`
	AgainstVersion int                              `json:"againstVersion,omitempty"`
	PrivateKeys    []string                         `json:"privateKeys,omitempty"`
	Selectors      postgres.BacktestThreadSelector  `json:"selectors"`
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
	ThreadID   string              `json:"threadId"`
	Status     string              `json:"status"`
	Refs       map[string]string   `json:"refs,omitempty"`
	Tags       []string            `json:"tags,omitempty"`
	Added      []BacktestViolation `json:"added,omitempty"`
	Resolved   []BacktestViolation `json:"resolved,omitempty"`
	Unchanged  []BacktestViolation `json:"unchanged,omitempty"`
	WouldPass  bool                `json:"wouldPass"`
}

// BacktestRulebookResponse is returned by POST /v1/rulebooks/test.
type BacktestRulebookResponse struct {
	Rulebook            string                  `json:"rulebook"`
	BaselineVersion     *int                    `json:"baselineVersion,omitempty"`
	OverridesUsed       []string                `json:"overridesUsed,omitempty"`
	ThreadsEvaluated    int                     `json:"threadsEvaluated"`
	WouldPass           int                     `json:"wouldPass"`
	WouldFail           int                     `json:"wouldFail"`
	BaselineViolations  int                     `json:"baselineViolations"`
	CandidateViolations int                     `json:"candidateViolations"`
	NewViolations       int                     `json:"newViolations"`
	ResolvedViolations  int                     `json:"resolvedViolations"`
	UnchangedViolations int                     `json:"unchangedViolations"`
	Examples            []BacktestThreadExample `json:"examples"`
}

// GetRulebook fetches a rulebook by name and version (or live/latest).
func (s *RulebookAPIService) GetRulebook(ctx context.Context, companyID, name string, version *int, status string) (int, any) {
	contract, err := s.store.GetByNameAndCompany(ctx, name, companyID)
	if err != nil {
		if errors.Is(err, shderrors.ErrContractNotFound) {
			return 404, map[string]string{"message": fmt.Sprintf("Rulebook %q not found", name)}
		}
		return 500, map[string]string{"message": "Failed to load rulebook"}
	}
	if !postgres.TeamScopeFromContext(ctx).AllowsTeam(contract.TeamID) {
		return 403, map[string]string{"message": "Access denied: rulebook belongs to another team"}
	}

	var ver *domain.ContractVersion
	switch {
	case version != nil && *version > 0:
		ver, err = s.store.GetVersion(ctx, contract.ID, *version)
	case strings.EqualFold(status, domain.ContractVersionStatusLive):
		if contract.LiveVersion == nil || *contract.LiveVersion <= 0 {
			return 404, map[string]string{"message": fmt.Sprintf("Rulebook %q has no live published version", name)}
		}
		ver, err = s.store.GetVersion(ctx, contract.ID, *contract.LiveVersion)
	default:
		ver, err = s.store.GetLatestVersion(ctx, contract.ID)
	}
	if err != nil {
		if errors.Is(err, shderrors.ErrContractNotFound) {
			return 404, map[string]string{"message": "Rulebook version not found"}
		}
		return 500, map[string]string{"message": "Failed to load rulebook version"}
	}

	verDTO, err := mapper.ToContractVersionDTO(ver, contract.Name)
	if err != nil {
		return 500, map[string]string{"message": "Failed to serialize rulebook version"}
	}
	reach, _ := s.store.GetImporters(ctx, companyID, contract.Name)
	return 200, RulebookDetailResponse{
		Contract: mapper.ToContractDTO(contract),
		Version:  verDTO,
		Reach:    reach,
	}
}

// GetReach returns all rulebooks importing targetName.
func (s *RulebookAPIService) GetReach(ctx context.Context, companyID, name string) (int, any) {
	contract, err := s.store.GetByNameAndCompany(ctx, name, companyID)
	if err != nil {
		if errors.Is(err, shderrors.ErrContractNotFound) {
			return 404, map[string]string{"message": fmt.Sprintf("Rulebook %q not found", name)}
		}
		return 500, map[string]string{"message": "Failed to load rulebook"}
	}
	if !postgres.TeamScopeFromContext(ctx).AllowsTeam(contract.TeamID) {
		return 403, map[string]string{"message": "Access denied: rulebook belongs to another team"}
	}
	reach, err := s.store.GetImporters(ctx, companyID, name)
	if err != nil {
		return 500, map[string]string{"message": "Failed to inspect rulebook reach"}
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
	contract, err := s.store.GetByNameAndCompany(ctx, name, companyID)
	if err != nil {
		if errors.Is(err, shderrors.ErrContractNotFound) {
			return 404, map[string]string{"message": fmt.Sprintf("Rulebook %q not found", name)}
		}
		return 500, map[string]string{"message": "Failed to load rulebook"}
	}
	if !postgres.TeamScopeFromContext(ctx).AllowsTeam(contract.TeamID) {
		return 403, map[string]string{"message": "Access denied: rulebook belongs to another team"}
	}
	var ver *domain.ContractVersion
	switch {
	case version != nil && *version > 0:
		ver, err = s.store.GetVersion(ctx, contract.ID, *version)
	case contract.LiveVersion != nil && *contract.LiveVersion > 0:
		ver, err = s.store.GetVersion(ctx, contract.ID, *contract.LiveVersion)
	default:
		ver, err = s.store.GetLatestVersion(ctx, contract.ID)
	}
	if err != nil || ver == nil {
		if err == nil || errors.Is(err, shderrors.ErrContractNotFound) {
			return 404, map[string]string{"message": "Rulebook version not found"}
		}
		return 500, map[string]string{"message": "Failed to load rulebook version"}
	}
	since := now.UTC().Add(-time.Duration(days) * 24 * time.Hour)
	results, err := reader.VersionResults(ctx, companyID, contract.Name, ver.Version, since, 20)
	if err != nil {
		s.logger.Error("rulebook results failed", zap.String("rulebook", contract.Name), zap.Int("version", ver.Version), zap.Error(err))
		return 500, map[string]string{"message": "Failed to load rulebook results"}
	}
	return 200, RulebookResultsResponse{Name: contract.Name, Version: ver.Version, Days: days, Since: since, RulebookResults: results}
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

	existing, err := s.store.GetByNameAndCompany(ctx, compiled.Name, companyID)
	if err != nil && !errors.Is(err, shderrors.ErrContractNotFound) {
		return 500, map[string]string{"message": "Failed to look up rulebook"}
	}
	if existing != nil && !postgres.TeamScopeFromContext(ctx).AllowsTeam(existing.TeamID) {
		return 403, map[string]string{"message": "Access denied: rulebook belongs to another team"}
	}

	// Validate imports exist, are team-accessible, and form no cycles.
	if err := s.validateImports(ctx, companyID, compiled, req.Publish); err != nil {
		status := 400
		if errors.Is(err, shderrors.ErrAccessDenied) {
			status = 403
		}
		return status, map[string]any{
			"message": "Rulebook imports are not valid",
			"errors":  []string{err.Error()},
		}
	}

	graphJSON, err := codeRulebookGraphJSON(compiled)
	if err != nil {
		return 500, map[string]string{"message": "Failed to describe rulebook"}
	}
	hash := calculateContentHash(source + "\x00" + req.Compiled)
	now := time.Now()
	versionStatus := domain.ContractVersionStatusDraft
	var pubAt *time.Time
	var pubBy *string
	if req.Publish {
		versionStatus = domain.ContractVersionStatusLive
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
		teamID, teamStatus, teamErr := s.resolveNewRulebookTeamID(ctx, companyID, req.Team)
		if teamStatus != 0 {
			return teamStatus, teamErr
		}
		var liveVer *int
		if req.Publish {
			v := 1
			liveVer = &v
		}
		contractModel := &domain.Contract{
			ID:            uuid.New().String(),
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
		versionModel := &domain.ContractVersion{
			ID:          uuid.New().String(),
			Version:     1,
			Content:     req.Compiled,
			Source:      source,
			ContentHash: hash,
			ContractID:  contractModel.ID,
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
		if err := s.store.CreateContractWithVersion(ctx, contractModel, versionModel); err != nil {
			if errors.Is(err, shderrors.ErrContractAlreadyExists) {
				return 409, map[string]string{"message": "A rulebook with this name already exists; pull and retry"}
			}
			if status, ok := teams.HTTPStatus(err); ok {
				return status, map[string]string{"message": err.Error()}
			}
			s.logger.Error("create rulebook failed", zap.Error(err))
			return 500, map[string]string{"message": "Failed to create rulebook"}
		}
		verDTO, err := mapper.ToContractVersionDTO(versionModel, contractModel.Name)
		if err != nil {
			return 500, map[string]string{"message": "Failed to serialize rulebook version"}
		}
		reach, _ := s.store.GetImporters(ctx, companyID, contractModel.Name)
		return 200, SyncRulebookResponse{
			Contract:        mapper.ToContractDTO(contractModel),
			ContractVersion: verDTO,
			Reach:           reach,
			Created:         true,
		}
	}

	latest, err := s.store.GetLatestVersion(ctx, existing.ID)
	if err != nil {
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
		if req.Publish && latest.Status != domain.ContractVersionStatusLive {
			updatedContract, updatedVersion, err := s.store.SetVersionStatus(
				ctx, existing.ID, latest.Version, domain.ContractVersionStatusLive, &actorID, &now, true,
			)
			if err != nil {
				return 500, map[string]string{"message": "Failed to publish existing draft version"}
			}
			s.markReplaced(ctx, existing.ID, existing.LiveVersion, latest.Version)
			verDTO, err := mapper.ToContractVersionDTO(updatedVersion, updatedContract.Name)
			if err != nil {
				return 500, map[string]string{"message": "Failed to serialize rulebook version"}
			}
			reach, _ := s.store.GetImporters(ctx, companyID, updatedContract.Name)
			return 200, SyncRulebookResponse{
				Contract:        mapper.ToContractDTO(updatedContract),
				ContractVersion: verDTO,
				Reach:           reach,
				Unchanged:       false,
			}
		}
		verDTO, err := mapper.ToContractVersionDTO(latest, existing.Name)
		if err != nil {
			return 500, map[string]string{"message": "Failed to serialize rulebook version"}
		}
		reach, _ := s.store.GetImporters(ctx, companyID, existing.Name)
		return 200, SyncRulebookResponse{
			Contract:        mapper.ToContractDTO(existing),
			ContractVersion: verDTO,
			Reach:           reach,
			Unchanged:       true,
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
	updated, err := s.store.Update(ctx, domain.UpdateContractParams{
		ContractID:      existing.ID,
		Description:     existing.Description,
		ContentHash:     hash,
		LatestVersion:   next,
		LiveVersion:     liveVer,
		ExpectedVersion: existing.LatestVersion,
		UpdatedAt:       now,
	})
	if err != nil {
		if strings.Contains(err.Error(), "concurrent update detected") {
			return 409, map[string]string{"message": "The rulebook was updated by another process. Please pull and try again."}
		}
		return 500, map[string]string{"message": "Failed to update rulebook"}
	}
	versionModel := &domain.ContractVersion{
		ID:          uuid.New().String(),
		Version:     next,
		Content:     req.Compiled,
		Source:      source,
		ContentHash: hash,
		ContractID:  existing.ID,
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
	if err := s.store.CreateVersion(ctx, versionModel); err != nil {
		return 500, map[string]string{"message": "Failed to create new rulebook version"}
	}
	if req.Publish {
		s.markReplaced(ctx, existing.ID, existing.LiveVersion, next)
	}
	verDTO, err := mapper.ToContractVersionDTO(versionModel, updated.Name)
	if err != nil {
		return 500, map[string]string{"message": "Failed to serialize rulebook version"}
	}
	reach, _ := s.store.GetImporters(ctx, companyID, updated.Name)
	return 200, SyncRulebookResponse{
		Contract:        mapper.ToContractDTO(updated),
		ContractVersion: verDTO,
		Reach:           reach,
		Created:         false,
	}
}

// TransitionStatus moves a rulebook version through Draft -> Testing -> Live -> Archived.
// Publishing marks the previously live version as replaced, and the live version
// can't be archived until another version is published.
func (s *RulebookAPIService) TransitionStatus(ctx context.Context, companyID, actorID, name string, version int, target string) (int, any) {
	target = strings.ToLower(strings.TrimSpace(target))
	switch target {
	case domain.ContractVersionStatusTesting, domain.ContractVersionStatusLive, domain.ContractVersionStatusArchived:
	default:
		return 400, map[string]string{"message": "status must be testing, live, or archived"}
	}

	contract, err := s.store.GetByNameAndCompany(ctx, name, companyID)
	if err != nil {
		if errors.Is(err, shderrors.ErrContractNotFound) {
			return 404, map[string]string{"message": fmt.Sprintf("Rulebook %q not found", name)}
		}
		return 500, map[string]string{"message": "Failed to load rulebook"}
	}
	if !postgres.TeamScopeFromContext(ctx).AllowsTeam(contract.TeamID) {
		return 403, map[string]string{"message": "Access denied: rulebook belongs to another team"}
	}
	ver, err := s.store.GetVersion(ctx, contract.ID, version)
	if err != nil {
		if errors.Is(err, shderrors.ErrContractNotFound) {
			return 404, map[string]string{"message": "Rulebook version not found"}
		}
		return 500, map[string]string{"message": "Failed to load rulebook version"}
	}

	if target == domain.ContractVersionStatusArchived && contract.LiveVersion != nil && *contract.LiveVersion == version {
		return 400, map[string]string{"message": fmt.Sprintf("Version %d is live. Publish another version before archiving it.", version)}
	}
	if !allowedStatusTransition(ver.Status, target) {
		return 400, map[string]string{"message": fmt.Sprintf("Cannot transition rulebook version from %q to %q", ver.Status, target)}
	}

	var pubAt *time.Time
	var pubBy *string
	setLive := false
	if target == domain.ContractVersionStatusLive {
		compiled, err := rulebook.Compile(ver.Content, rulebook.DefaultLimits)
		if err != nil {
			return 400, map[string]string{"message": fmt.Sprintf("Cannot publish invalid rulebook: %v", err)}
		}
		if err := s.validateImports(ctx, companyID, compiled, true); err != nil {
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

	updatedContract, updatedVersion, err := s.store.SetVersionStatus(ctx, contract.ID, version, target, pubBy, pubAt, setLive)
	if err != nil {
		return 500, map[string]string{"message": "Failed to update rulebook status"}
	}
	if setLive {
		s.markReplaced(ctx, contract.ID, contract.LiveVersion, version)
	}
	verDTO, err := mapper.ToContractVersionDTO(updatedVersion, updatedContract.Name)
	if err != nil {
		return 500, map[string]string{"message": "Failed to serialize rulebook version"}
	}
	reach, _ := s.store.GetImporters(ctx, companyID, updatedContract.Name)
	return 200, RulebookDetailResponse{
		Contract: mapper.ToContractDTO(updatedContract),
		Version:  verDTO,
		Reach:    reach,
	}
}

// BacktestRulebook evaluates an unsynced compiled rulebook (plus optional local
// overrides for imported rulebooks) against historical threads without mutating state.
func (s *RulebookAPIService) BacktestRulebook(ctx context.Context, companyID string, req BacktestRulebookRequest) (int, any) {
	if s.backtest == nil {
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
	if err := validateImportTeamScope(ctx, s.store, companyID, candidate, overrides); err != nil {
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
	baselineAllowed := true
	if !scope.All {
		if existing, cErr := s.store.GetByNameAndCompany(ctx, candidate.Name, companyID); cErr == nil && existing != nil && !scope.AllowsTeam(existing.TeamID) {
			baselineAllowed = false
		}
	}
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
	if sel.Contract == "*" {
		sel.Contract = ""
	} else if sel.Contract == "" && len(sel.Refs) == 0 && sel.Step == "" && sel.Tag == "" && candidate.Name != "" {
		// Default to the rulebook's own contract so backtesting doesn't pull in
		// threads belonging to unrelated contracts. Pass contract="*" (or any
		// explicit ref/step/tag selector) to evaluate across all contracts.
		sel.Contract = candidate.Name
	}

	threads, err := s.backtest.QueryThreads(ctx, companyID, sel)
	if err != nil {
		s.logger.Error("backtest thread query failed", zap.Error(err))
		return 500, map[string]string{"message": "Failed to query threads for backtest"}
	}

	const maxExamples = 25
	resp := BacktestRulebookResponse{
		Rulebook:        candidate.Name,
		BaselineVersion: baselineVer,
		OverridesUsed:   overridesUsed,
		Examples:        make([]BacktestThreadExample, 0),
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

func (s *RulebookAPIService) validateImports(ctx context.Context, companyID string, rb *rulebook.Rulebook, requireLive bool) error {
	if len(rb.Imports) == 0 {
		return nil
	}
	if requireLive {
		if err := validateImportTeamScope(ctx, s.store, companyID, rb, nil); err != nil {
			return err
		}
		_, err := s.codeRulebooks.BuildBundleForCandidate(ctx, companyID, rb, nil)
		return err
	}
	scope := postgres.TeamScopeFromContext(ctx)
	// For draft syncs, check existence, team access, and acyclicity in one walk.
	stack := []string{rb.Name}
	inStack := map[string]bool{rb.Name: true}
	checked := map[string]bool{}
	var walk func(imports []rulebook.ImportRef, depth int) error
	walk = func(imports []rulebook.ImportRef, depth int) error {
		if depth > rulebook.MaxImportDepth {
			return fmt.Errorf("rulebook imports exceed maximum depth of %d", rulebook.MaxImportDepth)
		}
		for _, imp := range imports {
			if inStack[imp.Name] {
				return fmt.Errorf("%w: %s", ErrCircularRulebookImport, joinChain(append(append([]string(nil), stack...), imp.Name)))
			}
			c, err := s.store.GetByNameAndCompany(ctx, imp.Name, companyID)
			if err != nil {
				return fmt.Errorf("imported rulebook %q was not found", imp.Name)
			}
			if !scope.AllowsTeam(c.TeamID) {
				return fmt.Errorf("%w: imported rulebook %q belongs to another team", shderrors.ErrAccessDenied, imp.Name)
			}
			verNum := c.LatestVersion
			if imp.Version != nil {
				verNum = *imp.Version
			} else if c.LiveVersion != nil && *c.LiveVersion > 0 {
				verNum = *c.LiveVersion
			}
			key := fmt.Sprintf("%s@%d", c.Name, verNum)
			if checked[key] {
				continue
			}
			ver, err := s.store.GetVersion(ctx, c.ID, verNum)
			if err != nil {
				return fmt.Errorf("imported rulebook %q v%d was not found", imp.Name, verNum)
			}
			if !isCodeRulebookVersion(ver) {
				return fmt.Errorf("imported rulebook %q v%d is not a code rulebook", imp.Name, verNum)
			}
			depRB, err := rulebook.Compile(ver.Content, rulebook.DefaultLimits)
			if err != nil {
				return fmt.Errorf("imported rulebook %q v%d is invalid: %w", imp.Name, verNum, err)
			}
			if len(depRB.Imports) > 0 {
				stack = append(stack, depRB.Name)
				inStack[depRB.Name] = true
				if err := walk(depRB.Imports, depth+1); err != nil {
					return err
				}
				delete(inStack, depRB.Name)
				stack = stack[:len(stack)-1]
			}
			checked[key] = true
		}
		return nil
	}
	return walk(rb.Imports, 1)
}

// markReplaced records that newLive took over from the previously live
// version. The old version keeps working for threads and imports that name it,
// and can be made live again. A failure leaves its status as it was, which
// only affects how it's labelled, so it's logged rather than returned.
func (s *RulebookAPIService) markReplaced(ctx context.Context, contractID string, previousLive *int, newLive int) {
	if previousLive == nil || *previousLive <= 0 || *previousLive == newLive {
		return
	}
	prev, err := s.store.GetVersion(ctx, contractID, *previousLive)
	if err != nil {
		s.logger.Warn("load previously live rulebook version", zap.String("contract_id", contractID), zap.Int("version", *previousLive), zap.Error(err))
		return
	}
	if prev.Status != "" && prev.Status != domain.ContractVersionStatusLive {
		return
	}
	if _, _, err := s.store.SetVersionStatus(ctx, contractID, *previousLive, domain.ContractVersionStatusReplaced, nil, nil, false); err != nil {
		s.logger.Warn("mark rulebook version replaced", zap.String("contract_id", contractID), zap.Int("version", *previousLive), zap.Error(err))
	}
}

func allowedStatusTransition(from, to string) bool {
	if from == "" {
		from = domain.ContractVersionStatusLive
	}
	if from == to {
		return true
	}
	switch from {
	case domain.ContractVersionStatusDraft:
		return to == domain.ContractVersionStatusTesting || to == domain.ContractVersionStatusLive || to == domain.ContractVersionStatusArchived
	case domain.ContractVersionStatusTesting:
		return to == domain.ContractVersionStatusLive || to == domain.ContractVersionStatusArchived
	case domain.ContractVersionStatusLive:
		return to == domain.ContractVersionStatusArchived
	case domain.ContractVersionStatusReplaced:
		return to == domain.ContractVersionStatusLive || to == domain.ContractVersionStatusArchived
	default:
		return false
	}
}

func normalizeOrigin(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case domain.ContractVersionOriginCLI:
		return domain.ContractVersionOriginCLI
	case domain.ContractVersionOriginGenerated:
		return domain.ContractVersionOriginGenerated
	case domain.ContractVersionOriginDashboard:
		return domain.ContractVersionOriginDashboard
	default:
		return domain.ContractVersionOriginCLI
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
	for i := range item.Steps {
		step := item.Steps[i]
		seen = append(seen, step)
		stepAt, _ := parseStepTimestamp(step.At)
		res, err := bundle.Evaluate(ctx, rulebook.Input{
			Trigger:     rulebook.TriggerStep,
			Step:        &step,
			Thread:      ruleThread(item.Thread, seen),
			Relations:   resolverAt(stepAt),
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

	if item.Thread.Status == domain.ThreadStatusCompleted || item.Thread.Status == domain.ThreadStatusCancelled {
		var endAt time.Time
		if item.Thread.CompletedAt != nil {
			endAt = item.Thread.CompletedAt.UTC()
		}
		res, err := bundle.Evaluate(ctx, rulebook.Input{
			Trigger:     rulebook.TriggerThreadEnd,
			Thread:      ruleThread(item.Thread, seen),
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
