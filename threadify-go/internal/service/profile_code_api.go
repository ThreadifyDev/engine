package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	sharedauth "threadify-go/shared/auth"
	shareddomain "threadify-go/shared/domain"
	"threadify-go/shared/metricbuilder"
	"threadify-go/shared/teams"

	"github.com/threadify/engine/internal/repository/postgres"
	"github.com/threadify/engine/pkg/profiledef"
)

const (
	ProfileVersionStatusDraft    = "draft"
	ProfileVersionStatusLive     = "live"
	ProfileVersionStatusReplaced = "replaced"
	ProfileVersionStatusArchived = "archived"

	ProfileOriginCLI = "cli"
	ProfileOriginUI  = "ui"

	defaultProfilePageSize = 50
	maxProfilePageSize     = 200
	defaultBacktestLimit   = 5
	maxBacktestLimit       = 20
)

var (
	errProfileSlugConflict = errors.New("profile slug or ref keys conflict")
)

// ProfileTeamDTO identifies the team owning a profile definition.
type ProfileTeamDTO struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Slug      string `json:"slug"`
	IsDefault bool   `json:"isDefault,omitempty"`
	Deleted   bool   `json:"deleted,omitempty"`
}

// ProfileDefinitionDTO is the summary view of a profile definition.
type ProfileDefinitionDTO struct {
	ID            string          `json:"id"`
	Slug          string          `json:"slug"`
	Name          string          `json:"name"`
	Description   string          `json:"description,omitempty"`
	Refs          []string        `json:"refs,omitempty"`
	Status        string          `json:"status,omitempty"`
	LatestVersion int             `json:"latestVersion"`
	LiveVersion   *int            `json:"liveVersion,omitempty"`
	TeamID        string          `json:"-"`
	Team          *ProfileTeamDTO `json:"team,omitempty"`
	CreatedAt     string          `json:"createdAt,omitempty"`
	UpdatedAt     string          `json:"updatedAt,omitempty"`
}

// ProfileMetricDefDTO describes one metric in a profile version.
type ProfileMetricDefDTO struct {
	Key      string          `json:"key"`
	Label    string          `json:"label"`
	Unit     string          `json:"unit,omitempty"`
	QueryAst json.RawMessage `json:"queryAst,omitempty"`
}

// ProfileDefinitionVersionDTO describes one stored version of a profile.
type ProfileDefinitionVersionDTO struct {
	ID          string                `json:"id"`
	Slug        string                `json:"slug"`
	Version     int                   `json:"version"`
	Status      string                `json:"status"`
	Origin      string                `json:"origin,omitempty"`
	GitCommit   *string               `json:"gitCommit,omitempty"`
	Source      string                `json:"source,omitempty"`
	Compiled    string                `json:"compiled,omitempty"`
	ContentHash string                `json:"contentHash,omitempty"`
	Refs        []string              `json:"refs,omitempty"`
	Metrics     []ProfileMetricDefDTO `json:"metrics,omitempty"`
	Overview    json.RawMessage       `json:"overview,omitempty"`
	CreatedAt   string                `json:"createdAt,omitempty"`
	CreatedBy   string                `json:"createdBy,omitempty"`
	PublishedAt *string               `json:"publishedAt,omitempty"`
	PublishedBy *string               `json:"publishedBy,omitempty"`
}

// ProfileDetailDTO pairs a profile definition with one version.
type ProfileDetailDTO struct {
	Profile ProfileDefinitionDTO        `json:"profile"`
	Version ProfileDefinitionVersionDTO `json:"version"`
}

// ProfileDefinitionListDTO is a paginated list of profile definitions.
type ProfileDefinitionListDTO struct {
	Items      []ProfileDefinitionDTO `json:"items"`
	TotalCount int                    `json:"totalCount"`
}

// ProfileVersionsDTO pairs a profile definition with all of its versions.
type ProfileVersionsDTO struct {
	Profile  ProfileDefinitionDTO          `json:"profile"`
	Versions []ProfileDefinitionVersionDTO `json:"versions"`
}

// SyncProfileRequest is the JSON payload for POST /v1/profiles/sync.
type SyncProfileRequest struct {
	CreateOnly  bool    `json:"-"`
	CreationID  string  `json:"-"`
	Source      string  `json:"source"`
	Compiled    string  `json:"compiled"`
	BaseVersion *int    `json:"baseVersion,omitempty"`
	Publish     bool    `json:"publish"`
	Force       bool    `json:"force"`
	Team        string  `json:"team,omitempty"`
	Origin      string  `json:"origin,omitempty"`
	GitCommit   *string `json:"gitCommit,omitempty"`
}

// SyncProfileResponse is returned by POST /v1/profiles/sync.
type SyncProfileResponse struct {
	Profile   ProfileDefinitionDTO        `json:"profile"`
	Version   ProfileDefinitionVersionDTO `json:"version"`
	Created   bool                        `json:"created"`
	Unchanged bool                        `json:"unchanged"`
}

// ProfileConflictResponse is returned with HTTP 409 when baseVersion lags behind latestVersion.
type ProfileConflictResponse struct {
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

// TransitionProfileStatusRequest is the JSON payload for POST /v1/profiles/:slug/versions/:version/status.
type TransitionProfileStatusRequest struct {
	Status string `json:"status"`
}

// ProfileTestInput configures a read-only profile backtest.
type ProfileTestInput struct {
	Compiled   string `json:"compiled"`
	Source     string `json:"source,omitempty"`
	RefValue   string `json:"refValue,omitempty"`
	Range      string `json:"range,omitempty"`
	Limit      int    `json:"limit,omitempty"`
	IncludeSQL bool   `json:"includeSql,omitempty"`
}

// ProfileBacktestMetric reports compilation and EXPLAIN status for one candidate metric.
type ProfileBacktestMetric struct {
	Key          string `json:"key"`
	Label        string `json:"label"`
	Unit         string `json:"unit,omitempty"`
	SQL          string `json:"sql,omitempty"`
	ExplainOk    bool   `json:"explainOk"`
	ExplainError string `json:"explainError,omitempty"`
}

// ProfileBacktestEntityMetric reports one metric value (and optional live delta) on a sampled entity.
type ProfileBacktestEntityMetric struct {
	Key       string `json:"key"`
	Label     string `json:"label"`
	Value     any    `json:"value,omitempty"`
	LiveValue any    `json:"liveValue,omitempty"`
	Changed   bool   `json:"changed"`
	Error     string `json:"error,omitempty"`
}

// ProfileBacktestEntity describes one sampled entity in a profile backtest.
type ProfileBacktestEntity struct {
	RefValue     string                        `json:"refValue"`
	ProfileID    string                        `json:"profileId,omitempty"`
	ExistsInLive bool                          `json:"existsInLive"`
	Name         string                        `json:"name,omitempty"`
	Metrics      []ProfileBacktestEntityMetric `json:"metrics,omitempty"`
}

// ProfileBacktestResult is returned by ProfileCodeService.TestProfile.
type ProfileBacktestResult struct {
	Slug                string                  `json:"slug"`
	Name                string                  `json:"name"`
	Refs                []string                `json:"refs,omitempty"`
	Range               string                  `json:"range"`
	LiveVersion         *int                    `json:"liveVersion,omitempty"`
	EntitiesMatched     int                     `json:"entitiesMatched"`
	ExistingProfiles    int                     `json:"existingProfiles"`
	WouldCreateProfiles int                     `json:"wouldCreateProfiles"`
	Metrics             []ProfileBacktestMetric `json:"metrics,omitempty"`
	Entities            []ProfileBacktestEntity `json:"entities,omitempty"`
	OverviewValid       bool                    `json:"overviewValid"`
	Warnings            []string                `json:"warnings,omitempty"`
}

// Internal persistence records and store interface.

type profileRecord struct {
	ID            string
	CompanyID     string
	TeamID        string
	TeamName      string
	TeamSlug      string
	TeamIsDefault bool
	TeamDeleted   bool
	Slug          string
	Name          string
	Description   string
	Refs          []string
	Status        string
	LatestVersion int
	LiveVersion   *int
	Source        string
	Compiled      string
	ContentHash   string
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

type profileVersionRecord struct {
	ID            string
	ProfileTypeID string
	CompanyID     string
	Slug          string
	Version       int
	Status        string
	Origin        string
	GitCommit     *string
	Source        string
	Compiled      string
	ContentHash   string
	Manifest      json.RawMessage
	CreatedBy     string
	CreatedAt     time.Time
	PublishedBy   *string
	PublishedAt   *time.Time
}

type compiledProfileMetric struct {
	Spec     profiledef.MetricSpec
	SQL      string
	Params   map[string]any
	HasGroup bool
}

type createProfileParams struct {
	ProfileID       string
	CompanyID       string
	TeamID          string
	ActorID         string
	Source          string
	Compiled        string
	ContentHash     string
	Origin          string
	GitCommit       *string
	Publish         bool
	Manifest        *profiledef.Manifest
	ManifestJSON    json.RawMessage
	CompiledMetrics []compiledProfileMetric
	Now             time.Time
}

type appendProfileVersionParams struct {
	ProfileTypeID   string
	CompanyID       string
	ActorID         string
	NextVersion     int
	Source          string
	Compiled        string
	ContentHash     string
	Origin          string
	GitCommit       *string
	Publish         bool
	Manifest        *profiledef.Manifest
	ManifestJSON    json.RawMessage
	CompiledMetrics []compiledProfileMetric
	Now             time.Time
}

type transitionVersionParams struct {
	ProfileTypeID   string
	CompanyID       string
	ActorID         string
	Version         int
	TargetStatus    string
	Source          string
	Compiled        string
	ContentHash     string
	Manifest        *profiledef.Manifest
	CompiledMetrics []compiledProfileMetric
	Now             time.Time
}

type backtestEntityCandidate struct {
	RefValue     string
	ProfileID    string
	ExistsInLive bool
	Name         string
}

type backtestDiscovery struct {
	EntitiesMatched     int
	ExistingProfiles    int
	WouldCreateProfiles int
	Sampled             []backtestEntityCandidate
}

type liveMetricQuery struct {
	Key        string
	Name       string
	SQL        string
	Params     map[string]any
	HasGroupBy bool
}

type profileCodeStore interface {
	// versionSelector: > 0 loads that exact version; 0 loads live_version; -1 loads latest_version; -2 loads profile only.
	GetProfileAndVersionBySlug(ctx context.Context, companyID, slug string, versionSelector int) (*profileRecord, *profileVersionRecord, error)
	GetProfileWithAllVersionsBySlug(ctx context.Context, companyID, slug string) (*profileRecord, []*profileVersionRecord, error)
	ListProfiles(ctx context.Context, companyID, search string, scope postgres.TeamScope, limit, offset int) ([]*profileRecord, int, error)
	CreateProfileVersion(ctx context.Context, p createProfileParams) (*profileRecord, *profileVersionRecord, error)
	AppendProfileVersion(ctx context.Context, p appendProfileVersionParams) (*profileRecord, *profileVersionRecord, error)
	TransitionVersionStatus(ctx context.Context, p transitionVersionParams) (*profileRecord, *profileVersionRecord, error)
	ResolveTeam(ctx context.Context, companyID, idOrSlug string) (*teams.Team, error)
	ResolveDefaultTeam(ctx context.Context, companyID string) (*teams.Team, error)
	ListActiveTeamIDs(ctx context.Context, companyID string) ([]string, error)
	ExplainSQL(ctx context.Context, sqlQuery string, params map[string]any) error
	DiscoverBacktestEntities(ctx context.Context, companyID, profileTypeID string, refs, teamIDs []string, startTime, endTime time.Time, explicitRef string, limit int) (backtestDiscovery, error)
	LoadLiveMetricsForBacktest(ctx context.Context, profileTypeID string) ([]liveMetricQuery, error)
	EvaluateMetricsBatch(ctx context.Context, refValue string, refKeys []string, queries []postgres.MetricBatchQuery) (map[string][]map[string]any, map[string]error)
	ClearMetricCache()
}

// ProfileCodeService manages versioned code-defined Entity Profiles, including
// sync, draft/live transitions, and read-only backtesting.
type ProfileCodeService struct {
	pool             *pgxpool.Pool
	metricsRepo      *postgres.MetricsRepository
	store            profileCodeStore
	decisionProfiles RulebookProfileResolver
	decisionMetrics  DecisionMetricEvaluator
	decisionTimeout  time.Duration
	now              func() time.Time
	logger           *zap.Logger
}

// NewProfileCodeService constructs a ProfileCodeService backed by PostgreSQL.
func NewProfileCodeService(
	pool *pgxpool.Pool,
	metricsRepo *postgres.MetricsRepository,
	logger *zap.Logger,
) *ProfileCodeService {
	if logger == nil {
		logger = zap.NewNop()
	}
	s := &ProfileCodeService{
		pool:        pool,
		metricsRepo: metricsRepo,
		store: &pgProfileCodeStore{
			pool:        pool,
			metricsRepo: metricsRepo,
		},
		logger: logger,
	}
	if metricsRepo != nil {
		s.decisionMetrics = metricsRepo
	}
	return s
}

func newProfileCodeServiceWithStore(store profileCodeStore, logger *zap.Logger) *ProfileCodeService {
	if logger == nil {
		logger = zap.NewNop()
	}
	return &ProfileCodeService{
		store:  store,
		logger: logger,
	}
}

// Pool exposes the underlying PostgreSQL pool (may be nil in unit tests).
func (s *ProfileCodeService) Pool() *pgxpool.Pool { return s.pool }

// SetDecisionMetricEvaluator configures the batch evaluator used for profile decision value reads.
func (s *ProfileCodeService) SetDecisionMetricEvaluator(eval DecisionMetricEvaluator) {
	if s != nil {
		s.decisionMetrics = eval
	}
}

type profileCodePreparedSync struct {
	source          string
	origin          string
	hash            string
	manifest        *profiledef.Manifest
	manifestJSON    json.RawMessage
	compiledMetrics []compiledProfileMetric
}

// SyncProfile compiles, validates, and versions a code-defined entity profile.
// Drafts do not touch live archiver visibility; publish=true atomically updates
// entity_profile_type, entity_profile_type_metrics, and view_definition.
func (s *ProfileCodeService) SyncProfile(ctx context.Context, actorID, companyID string, req SyncProfileRequest) (int, any) {
	prepared, status, errBody := s.prepareSyncPayload(ctx, req)
	if status != 0 {
		return status, errBody
	}

	existing, latest, err := s.store.GetProfileAndVersionBySlug(ctx, companyID, prepared.manifest.Slug, -1)
	if existing != nil && req.CreateOnly {
		return 409, map[string]string{"message": "A profile with this slug already exists"}
	}
	if err != nil {
		s.logger.Error("lookup profile by slug failed", zap.String("slug", prepared.manifest.Slug), zap.Error(err))
		return 500, map[string]string{"message": "Failed to look up profile definition"}
	}

	if existing == nil {
		return s.createNewProfileVersion(ctx, actorID, companyID, req, prepared)
	}
	return s.syncExistingProfile(ctx, actorID, companyID, req, existing, latest, prepared)
}

func (s *ProfileCodeService) prepareSyncPayload(ctx context.Context, req SyncProfileRequest) (*profileCodePreparedSync, int, any) {
	if s.store == nil {
		return nil, 503, map[string]string{"message": "Profile store is not available"}
	}
	if strings.TrimSpace(req.Compiled) == "" {
		return nil, 400, map[string]string{"message": "compiled JavaScript is required"}
	}

	manifest, err := profiledef.Compile(req.Compiled, profiledef.DefaultLimits)
	if err != nil {
		return nil, 400, map[string]any{
			"message": "Invalid profile definition",
			"errors":  []string{err.Error()},
		}
	}

	compiledMetrics, validationErrs := s.compileAndValidateManifest(ctx, manifest, true)
	if len(validationErrs) > 0 {
		return nil, 400, map[string]any{
			"message": "Profile validation failed",
			"errors":  validationErrs,
		}
	}

	source := req.Source
	if strings.TrimSpace(source) == "" {
		source = req.Compiled
	}
	manifestJSON, err := json.Marshal(manifest)
	if err != nil {
		return nil, 500, map[string]string{"message": "Failed to serialize profile manifest"}
	}

	return &profileCodePreparedSync{
		source:          source,
		origin:          normalizeProfileOrigin(req.Origin),
		hash:            calculateProfileContentHash(source + "\x00" + req.Compiled),
		manifest:        manifest,
		manifestJSON:    manifestJSON,
		compiledMetrics: compiledMetrics,
	}, 0, nil
}

func (s *ProfileCodeService) validateExistingProfileAccess(ctx context.Context, companyID string, existing *profileRecord, reqTeam string) (int, any) {
	if !postgres.TeamScopeFromContext(ctx).AllowsTeam(existing.TeamID) {
		return 403, map[string]string{"message": "Access denied: profile belongs to another team"}
	}
	if teamRef := strings.TrimSpace(reqTeam); teamRef != "" {
		resolvedTeamID, teamStatus, teamErr := s.resolveTeamID(ctx, companyID, teamRef)
		if teamStatus != 0 {
			return teamStatus, teamErr
		}
		if resolvedTeamID != "" && resolvedTeamID != existing.TeamID {
			return 403, map[string]string{"message": "Access denied: profile belongs to another team"}
		}
	}
	return 0, nil
}

func (s *ProfileCodeService) createNewProfileVersion(
	ctx context.Context,
	actorID, companyID string,
	req SyncProfileRequest,
	prepared *profileCodePreparedSync,
) (int, any) {
	teamID, teamStatus, teamErr := s.resolveTeamID(ctx, companyID, req.Team)
	if teamStatus != 0 {
		return teamStatus, teamErr
	}
	rec, verRec, err := s.store.CreateProfileVersion(ctx, createProfileParams{
		ProfileID:       createResourceID(req.CreationID),
		CompanyID:       companyID,
		TeamID:          teamID,
		ActorID:         actorID,
		Source:          prepared.source,
		Compiled:        req.Compiled,
		ContentHash:     prepared.hash,
		Origin:          prepared.origin,
		GitCommit:       req.GitCommit,
		Publish:         req.Publish,
		Manifest:        prepared.manifest,
		ManifestJSON:    prepared.manifestJSON,
		CompiledMetrics: prepared.compiledMetrics,
		Now:             time.Now().UTC(),
	})
	if err != nil {
		if errors.Is(err, errProfileSlugConflict) {
			return 409, map[string]string{"message": "A profile with this slug or reference keys already exists; pull and retry"}
		}
		if status, ok := teams.HTTPStatus(err); ok {
			return status, map[string]string{"message": err.Error()}
		}
		s.logger.Error("create code profile failed", zap.String("slug", prepared.manifest.Slug), zap.Error(err))
		return 500, map[string]string{"message": "Failed to create profile definition"}
	}
	if req.Publish {
		s.store.ClearMetricCache()
	}
	return 201, SyncProfileResponse{
		Profile:   toProfileDefinitionDTO(rec),
		Version:   toProfileVersionDTO(verRec),
		Created:   true,
		Unchanged: false,
	}
}

func (s *ProfileCodeService) syncExistingProfile(
	ctx context.Context,
	actorID, companyID string,
	req SyncProfileRequest,
	existing *profileRecord,
	latest *profileVersionRecord,
	prepared *profileCodePreparedSync,
) (int, any) {
	if status, errBody := s.validateExistingProfileAccess(ctx, companyID, existing, req.Team); status != 0 {
		return status, errBody
	}

	now := time.Now().UTC()

	// Optimistic concurrency check on baseVersion unless --force is set.
	if !req.Force && req.BaseVersion != nil && *req.BaseVersion != existing.LatestVersion {
		return 409, buildProfileConflictResponse(existing, latest, *req.BaseVersion)
	}

	// Idempotent content hash check.
	if latest != nil && latest.ContentHash == prepared.hash {
		return s.syncUnchangedProfileVersion(ctx, actorID, companyID, req.Publish, existing, latest, prepared, now)
	}

	return s.appendNewProfileVersion(ctx, actorID, companyID, req, existing, prepared, now)
}

func buildProfileConflictResponse(
	existing *profileRecord,
	latest *profileVersionRecord,
	expectedBaseVersion int,
) ProfileConflictResponse {
	conflict := ProfileConflictResponse{
		Message:             fmt.Sprintf("Profile %q was updated to v%d since your last pull (v%d). Run `threadify profile pull %s`, merge, and sync again, or pass --force.", existing.Slug, existing.LatestVersion, expectedBaseVersion, existing.Slug),
		ExpectedBaseVersion: expectedBaseVersion,
		RemoteLatestVersion: existing.LatestVersion,
		RemoteLiveVersion:   existing.LiveVersion,
		RemoteStatus:        existing.Status,
		RemoteSource:        existing.Source,
		RemoteContentHash:   existing.ContentHash,
		RemoteOrigin:        ProfileOriginCLI,
	}
	if latest != nil {
		conflict.RemoteSource = latest.Source
		conflict.RemoteContentHash = latest.ContentHash
		conflict.RemoteStatus = latest.Status
		conflict.RemoteOrigin = latest.Origin
		conflict.RemoteCreatedBy = latest.CreatedBy
		conflict.RemoteGitCommit = latest.GitCommit
	}
	return conflict
}

func (s *ProfileCodeService) syncUnchangedProfileVersion(
	ctx context.Context,
	actorID, companyID string,
	publish bool,
	existing *profileRecord,
	latest *profileVersionRecord,
	prepared *profileCodePreparedSync,
	now time.Time,
) (int, any) {
	if publish && latest.Status != ProfileVersionStatusLive {
		updatedRec, updatedVer, err := s.store.TransitionVersionStatus(ctx, transitionVersionParams{
			ProfileTypeID:   existing.ID,
			CompanyID:       companyID,
			ActorID:         actorID,
			Version:         latest.Version,
			TargetStatus:    ProfileVersionStatusLive,
			Source:          latest.Source,
			Compiled:        latest.Compiled,
			ContentHash:     latest.ContentHash,
			Manifest:        prepared.manifest,
			CompiledMetrics: prepared.compiledMetrics,
			Now:             now,
		})
		if err != nil {
			s.logger.Error("promote unchanged draft profile failed", zap.String("slug", existing.Slug), zap.Error(err))
			return 500, map[string]string{"message": "Failed to publish existing draft version"}
		}
		s.store.ClearMetricCache()
		return 200, SyncProfileResponse{
			Profile:   toProfileDefinitionDTO(updatedRec),
			Version:   toProfileVersionDTO(updatedVer),
			Created:   false,
			Unchanged: false,
		}
	}
	return 200, SyncProfileResponse{
		Profile:   toProfileDefinitionDTO(existing),
		Version:   toProfileVersionDTO(latest),
		Created:   false,
		Unchanged: true,
	}
}

func (s *ProfileCodeService) appendNewProfileVersion(
	ctx context.Context,
	actorID, companyID string,
	req SyncProfileRequest,
	existing *profileRecord,
	prepared *profileCodePreparedSync,
	now time.Time,
) (int, any) {
	updatedRec, newVer, err := s.store.AppendProfileVersion(ctx, appendProfileVersionParams{
		ProfileTypeID:   existing.ID,
		CompanyID:       companyID,
		ActorID:         actorID,
		NextVersion:     existing.LatestVersion + 1,
		Source:          prepared.source,
		Compiled:        req.Compiled,
		ContentHash:     prepared.hash,
		Origin:          prepared.origin,
		GitCommit:       req.GitCommit,
		Publish:         req.Publish,
		Manifest:        prepared.manifest,
		ManifestJSON:    prepared.manifestJSON,
		CompiledMetrics: prepared.compiledMetrics,
		Now:             now,
	})
	if err != nil {
		if errors.Is(err, errProfileSlugConflict) {
			return 409, map[string]string{"message": "Profile update conflicted with another version or ref keys; pull and retry"}
		}
		s.logger.Error("append profile version failed", zap.String("slug", existing.Slug), zap.Error(err))
		return 500, map[string]string{"message": "Failed to save new profile version"}
	}
	if req.Publish {
		s.store.ClearMetricCache()
	}

	return 200, SyncProfileResponse{
		Profile:   toProfileDefinitionDTO(updatedRec),
		Version:   toProfileVersionDTO(newVer),
		Created:   false,
		Unchanged: false,
	}
}

func profileCodeValidateTransitionRequest(hasStore bool, version int, targetStatus string) (string, int, any) {
	if !hasStore {
		return "", 503, map[string]string{"message": "Profile store is not available"}
	}
	target := strings.ToLower(strings.TrimSpace(targetStatus))
	if target != ProfileVersionStatusLive && target != ProfileVersionStatusArchived {
		return "", 400, map[string]string{"message": "status must be live or archived"}
	}
	if version <= 0 {
		return "", 400, map[string]string{"message": "version must be a positive integer"}
	}
	return target, 0, nil
}

// TransitionVersionStatus promotes a version to live or archives a non-live version.
func (s *ProfileCodeService) TransitionVersionStatus(ctx context.Context, actorID, companyID, slug string, version int, targetStatus string) (int, any) {
	target, status, errBody := profileCodeValidateTransitionRequest(s.store != nil, version, targetStatus)
	if status != 0 {
		return status, errBody
	}

	rec, verRec, err := s.store.GetProfileAndVersionBySlug(ctx, companyID, strings.TrimSpace(slug), version)
	if err != nil {
		s.logger.Error("lookup profile for status transition failed", zap.String("slug", slug), zap.Error(err))
		return 500, map[string]string{"message": "Failed to load profile definition"}
	}
	if rec == nil {
		return 404, map[string]string{"message": fmt.Sprintf("Profile %q not found", slug)}
	}
	if !postgres.TeamScopeFromContext(ctx).AllowsTeam(rec.TeamID) {
		return 403, map[string]string{"message": "Access denied: profile belongs to another team"}
	}
	if verRec == nil {
		return 404, map[string]string{"message": fmt.Sprintf("Profile %q version %d not found", slug, version)}
	}

	if target == ProfileVersionStatusArchived {
		return s.archiveProfileVersion(ctx, actorID, companyID, slug, version, rec, verRec)
	}
	return s.publishProfileVersion(ctx, actorID, companyID, slug, version, rec, verRec)
}

func (s *ProfileCodeService) archiveProfileVersion(
	ctx context.Context,
	actorID, companyID, slug string,
	version int,
	rec *profileRecord,
	verRec *profileVersionRecord,
) (int, any) {
	if (rec.LiveVersion != nil && *rec.LiveVersion == version) || verRec.Status == ProfileVersionStatusLive {
		return 400, map[string]string{"message": fmt.Sprintf("Version %d is live. Publish another version before archiving it.", version)}
	}
	updatedRec, updatedVer, err := s.store.TransitionVersionStatus(ctx, transitionVersionParams{
		ProfileTypeID: rec.ID,
		CompanyID:     companyID,
		ActorID:       actorID,
		Version:       version,
		TargetStatus:  ProfileVersionStatusArchived,
		Now:           time.Now().UTC(),
	})
	if err != nil {
		s.logger.Error("archive profile version failed", zap.String("slug", slug), zap.Int("version", version), zap.Error(err))
		return 500, map[string]string{"message": "Failed to update profile version status"}
	}
	return 200, ProfileDetailDTO{
		Profile: toProfileDefinitionDTO(updatedRec),
		Version: toProfileVersionDTO(updatedVer),
	}
}

func profileCodeExtractVersionManifest(verRec *profileVersionRecord) (*profiledef.Manifest, int, any) {
	if strings.TrimSpace(verRec.Compiled) != "" {
		manifest, err := profiledef.Compile(verRec.Compiled, profiledef.DefaultLimits)
		if err != nil {
			return nil, 400, map[string]string{"message": fmt.Sprintf("Cannot publish invalid profile version: %v", err)}
		}
		return manifest, 0, nil
	}
	if len(verRec.Manifest) > 0 {
		var m profiledef.Manifest
		if err := json.Unmarshal(verRec.Manifest, &m); err != nil {
			return nil, 400, map[string]string{"message": fmt.Sprintf("Cannot publish corrupted profile manifest: %v", err)}
		}
		return &m, 0, nil
	}
	return nil, 400, map[string]string{"message": "Profile version has no compiled manifest to publish"}
}

func (s *ProfileCodeService) publishProfileVersion(
	ctx context.Context,
	actorID, companyID, slug string,
	version int,
	rec *profileRecord,
	verRec *profileVersionRecord,
) (int, any) {
	// Promote to live: re-extract manifest and compile + validate metrics before atomic apply.
	manifest, status, errBody := profileCodeExtractVersionManifest(verRec)
	if status != 0 {
		return status, errBody
	}

	compiledMetrics, validationErrs := s.compileAndValidateManifest(ctx, manifest, true)
	if len(validationErrs) > 0 {
		return 400, map[string]any{
			"message": "Cannot publish profile version: validation failed",
			"errors":  validationErrs,
		}
	}

	updatedRec, updatedVer, err := s.store.TransitionVersionStatus(ctx, transitionVersionParams{
		ProfileTypeID:   rec.ID,
		CompanyID:       companyID,
		ActorID:         actorID,
		Version:         version,
		TargetStatus:    ProfileVersionStatusLive,
		Source:          verRec.Source,
		Compiled:        verRec.Compiled,
		ContentHash:     verRec.ContentHash,
		Manifest:        manifest,
		CompiledMetrics: compiledMetrics,
		Now:             time.Now().UTC(),
	})
	if err != nil {
		if errors.Is(err, errProfileSlugConflict) {
			return 409, map[string]string{"message": "Cannot publish: reference keys conflict with another active profile in this team"}
		}
		s.logger.Error("publish profile version failed", zap.String("slug", slug), zap.Int("version", version), zap.Error(err))
		return 500, map[string]string{"message": "Failed to publish profile version"}
	}
	s.store.ClearMetricCache()

	return 200, ProfileDetailDTO{
		Profile: toProfileDefinitionDTO(updatedRec),
		Version: toProfileVersionDTO(updatedVer),
	}
}

// ListProfileDefinitions lists non-archived profile definitions scoped to caller team visibility.
func (s *ProfileCodeService) ListProfileDefinitions(ctx context.Context, companyID, search, team string, limit, offset int) (int, any) {
	if s.store == nil {
		return 503, map[string]string{"message": "Profile store is not available"}
	}
	if limit <= 0 {
		limit = defaultProfilePageSize
	}
	if limit > maxProfilePageSize {
		limit = maxProfilePageSize
	}
	if offset < 0 {
		offset = 0
	}

	if teamRef := strings.TrimSpace(team); teamRef != "" {
		var err error
		ctx, err = postgres.ApplyTeamFilter(ctx, s.pool, companyID, &teamRef)
		if err != nil {
			s.logger.Error("apply team filter failed", zap.String("team", teamRef), zap.Error(err))
			return 500, map[string]string{"message": "Failed to resolve team filter"}
		}
	}
	scope := postgres.TeamScopeFromContext(ctx)

	recs, total, err := s.store.ListProfiles(ctx, companyID, strings.TrimSpace(search), scope, limit, offset)
	if err != nil {
		s.logger.Error("list profile definitions failed", zap.Error(err))
		return 500, map[string]string{"message": "Failed to list profile definitions"}
	}
	items := make([]ProfileDefinitionDTO, 0, len(recs))
	for _, rec := range recs {
		items = append(items, toProfileDefinitionDTO(rec))
	}
	return 200, ProfileDefinitionListDTO{
		Items:      items,
		TotalCount: total,
	}
}

func profileCodeVersionSelector(version *int, trimmedStatus string) int {
	switch {
	case version != nil && *version > 0:
		return *version
	case strings.EqualFold(trimmedStatus, ProfileVersionStatusLive):
		return 0
	case trimmedStatus != "":
		return -2
	default:
		return -1
	}
}

// GetProfileDefinition loads one profile definition and a specific, live, or latest version.
func (s *ProfileCodeService) GetProfileDefinition(ctx context.Context, companyID, slug string, version *int, status string) (int, any) {
	if s.store == nil {
		return 503, map[string]string{"message": "Profile store is not available"}
	}
	slug = strings.TrimSpace(slug)
	if slug == "" {
		return 400, map[string]string{"message": "profile slug is required"}
	}

	trimmedStatus := strings.TrimSpace(status)
	versionSelector := profileCodeVersionSelector(version, trimmedStatus)

	rec, verRec, err := s.store.GetProfileAndVersionBySlug(ctx, companyID, slug, versionSelector)
	if err != nil {
		s.logger.Error("get profile definition failed", zap.String("slug", slug), zap.Error(err))
		return 500, map[string]string{"message": "Failed to load profile definition"}
	}
	if rec == nil {
		return 404, map[string]string{"message": fmt.Sprintf("Profile %q not found", slug)}
	}
	if !postgres.TeamScopeFromContext(ctx).AllowsTeam(rec.TeamID) {
		return 403, map[string]string{"message": "Access denied: profile belongs to another team"}
	}

	return resolveProfileDefinitionResponse(rec, verRec, slug, version, trimmedStatus)
}

func resolveProfileDefinitionResponse(
	rec *profileRecord,
	verRec *profileVersionRecord,
	slug string,
	version *int,
	trimmedStatus string,
) (int, any) {
	switch {
	case version != nil && *version > 0:
		if verRec == nil {
			return 404, map[string]string{"message": fmt.Sprintf("Profile %q version %d not found", slug, *version)}
		}
	case strings.EqualFold(trimmedStatus, ProfileVersionStatusLive):
		if rec.LiveVersion == nil || *rec.LiveVersion <= 0 || verRec == nil {
			return 404, map[string]string{"message": fmt.Sprintf("Profile %q has no live published version", slug)}
		}
	case trimmedStatus != "":
		return 400, map[string]string{"message": `status can only be "live"`}
	default:
		if verRec == nil {
			return 404, map[string]string{"message": fmt.Sprintf("Profile %q has no code-defined versions yet", slug)}
		}
	}

	return 200, ProfileDetailDTO{
		Profile: toProfileDefinitionDTO(rec),
		Version: toProfileVersionDTO(verRec),
	}
}

// ListProfileVersions lists a profile definition and all its versions newest-first.
func (s *ProfileCodeService) ListProfileVersions(ctx context.Context, companyID, slug string) (int, any) {
	if s.store == nil {
		return 503, map[string]string{"message": "Profile store is not available"}
	}
	slug = strings.TrimSpace(slug)
	if slug == "" {
		return 400, map[string]string{"message": "profile slug is required"}
	}
	rec, versions, err := s.store.GetProfileWithAllVersionsBySlug(ctx, companyID, slug)
	if err != nil {
		s.logger.Error("lookup profile for versions failed", zap.String("slug", slug), zap.Error(err))
		return 500, map[string]string{"message": "Failed to load profile definition"}
	}
	if rec == nil {
		return 404, map[string]string{"message": fmt.Sprintf("Profile %q not found", slug)}
	}
	if !postgres.TeamScopeFromContext(ctx).AllowsTeam(rec.TeamID) {
		return 403, map[string]string{"message": "Access denied: profile belongs to another team"}
	}

	out := make([]ProfileDefinitionVersionDTO, 0, len(versions))
	for _, v := range versions {
		out = append(out, toProfileVersionDTO(v))
	}
	return 200, ProfileVersionsDTO{
		Profile:  toProfileDefinitionDTO(rec),
		Versions: out,
	}
}

type profileCodeCandidateExec struct {
	spec     profiledef.MetricSpec
	sql      string
	params   map[string]any
	hasGroup bool
	ok       bool
	errMsg   string
}

type profileCodeLiveBaseline struct {
	existingID      string
	liveVersion     *int
	liveRefs        []string
	liveByKey       map[string]liveMetricQuery
	liveByName      map[string]liveMetricQuery
	hasLiveBaseline bool
}

func profileCodeParseBacktestWindow(rangeInput string, limitInput int) (string, int, int, string) {
	rangeVal := strings.TrimSpace(rangeInput)
	if rangeVal == "" {
		rangeVal = "30d"
	}
	var days int
	switch rangeVal {
	case "7d":
		days = 7
	case "30d":
		days = 30
	case "90d":
		days = 90
	default:
		return "", 0, 0, "range must be 7d, 30d, or 90d"
	}

	limit := limitInput
	if limit <= 0 {
		limit = defaultBacktestLimit
	}
	if limit > maxBacktestLimit {
		limit = maxBacktestLimit
	}
	return rangeVal, days, limit, ""
}

func profileCodeCheckOverviewValid(manifest *profiledef.Manifest) (bool, string) {
	if manifest.Overview == nil {
		return true, ""
	}
	if err := validateOverviewSpec(manifest); err != nil {
		return false, fmt.Sprintf("overview: %v", err)
	}
	return true, ""
}

// TestProfile backtests an unsynced compiled profile read-only against historical
// entity-scoped threads without modifying any database state.
func (s *ProfileCodeService) TestProfile(ctx context.Context, companyID string, input ProfileTestInput) (int, any) {
	manifest, rangeVal, days, limit, status, errBody := s.validateBacktestInput(input)
	if status != 0 {
		return status, errBody
	}

	endTime := time.Now().UTC()
	startTime := endTime.AddDate(0, 0, -days)

	metricReports, candidates, warnings := s.prepareBacktestCandidates(ctx, manifest, input.IncludeSQL)
	overviewValid, overviewWarn := profileCodeCheckOverviewValid(manifest)
	if overviewWarn != "" {
		warnings = append(warnings, overviewWarn)
	}

	existing, evalTeamIDs, status, errBody := s.resolveBacktestContext(ctx, companyID, manifest.Slug)
	if status != 0 {
		return status, errBody
	}

	baseline, baselineWarns := s.loadBacktestLiveBaseline(ctx, existing)
	warnings = append(warnings, baselineWarns...)

	discovery, err := s.store.DiscoverBacktestEntities(
		ctx, companyID, baseline.existingID, manifest.Refs, evalTeamIDs,
		startTime, endTime, strings.TrimSpace(input.RefValue), limit,
	)
	if err != nil {
		s.logger.Error("backtest entity discovery failed", zap.Error(err))
		return 500, map[string]string{"message": "Failed to discover matching entities for backtest"}
	}

	evalCtx := postgres.WithMetricTeamIDs(ctx, evalTeamIDs)
	entitiesOut, status, errBody := s.evaluateBacktestEntities(ctx, evalCtx, discovery.Sampled, candidates, manifest.Refs, baseline, startTime, endTime)
	if status != 0 {
		return status, errBody
	}

	return 200, ProfileBacktestResult{
		Slug:                manifest.Slug,
		Name:                manifest.Name,
		Refs:                append([]string{}, manifest.Refs...),
		Range:               rangeVal,
		LiveVersion:         baseline.liveVersion,
		EntitiesMatched:     discovery.EntitiesMatched,
		ExistingProfiles:    discovery.ExistingProfiles,
		WouldCreateProfiles: discovery.WouldCreateProfiles,
		Metrics:             metricReports,
		Entities:            entitiesOut,
		OverviewValid:       overviewValid,
		Warnings:            warnings,
	}
}

func (s *ProfileCodeService) validateBacktestInput(input ProfileTestInput) (*profiledef.Manifest, string, int, int, int, any) {
	if s.store == nil {
		return nil, "", 0, 0, 503, map[string]string{"message": "Profile store is not available"}
	}
	if strings.TrimSpace(input.Compiled) == "" {
		return nil, "", 0, 0, 400, map[string]string{"message": "compiled JavaScript is required"}
	}

	manifest, err := profiledef.Compile(input.Compiled, profiledef.DefaultLimits)
	if err != nil {
		return nil, "", 0, 0, 400, map[string]any{
			"message": "Invalid profile definition",
			"errors":  []string{err.Error()},
		}
	}

	rangeVal, days, limit, rangeErr := profileCodeParseBacktestWindow(input.Range, input.Limit)
	if rangeErr != "" {
		return nil, "", 0, 0, 400, map[string]string{"message": rangeErr}
	}
	return manifest, rangeVal, days, limit, 0, nil
}

func (s *ProfileCodeService) prepareBacktestCandidates(
	ctx context.Context,
	manifest *profiledef.Manifest,
	includeSQL bool,
) ([]ProfileBacktestMetric, []profileCodeCandidateExec, []string) {
	warnings := make([]string, 0)
	metricReports := make([]ProfileBacktestMetric, 0, len(manifest.Metrics))
	candidates := make([]profileCodeCandidateExec, 0, len(manifest.Metrics))

	for _, m := range manifest.Metrics {
		rep, execItem, warn := s.prepareBacktestMetricCandidate(ctx, m, includeSQL)
		if warn != "" {
			warnings = append(warnings, warn)
		}
		metricReports = append(metricReports, rep)
		candidates = append(candidates, execItem)
	}
	return metricReports, candidates, warnings
}

func (s *ProfileCodeService) prepareBacktestMetricCandidate(
	ctx context.Context,
	m profiledef.MetricSpec,
	includeSQL bool,
) (ProfileBacktestMetric, profileCodeCandidateExec, string) {
	rep := ProfileBacktestMetric{
		Key:   m.Key,
		Label: m.Label,
		Unit:  m.Unit,
	}
	execItem := profileCodeCandidateExec{spec: m}
	var warn string
	if len(m.Query) > 0 {
		warn = s.prepareBacktestQueryMetric(ctx, m, includeSQL, &rep, &execItem)
	} else {
		rep.ExplainOk = false
		rep.ExplainError = "metric must define a query"
		warn = fmt.Sprintf("metric %q: %s", m.Key, rep.ExplainError)
	}
	execItem.errMsg = rep.ExplainError
	return rep, execItem, warn
}

func (s *ProfileCodeService) prepareBacktestQueryMetric(
	ctx context.Context,
	m profiledef.MetricSpec,
	includeSQL bool,
	rep *ProfileBacktestMetric,
	execItem *profileCodeCandidateExec,
) string {
	var ast metricbuilder.QueryAST
	if err := json.Unmarshal(m.Query, &ast); err != nil {
		rep.ExplainOk = false
		rep.ExplainError = fmt.Sprintf("invalid query AST: %v", err)
		return fmt.Sprintf("metric %q: %s", m.Key, rep.ExplainError)
	}
	compiled, err := metricbuilder.CompileQueryAST(&ast)
	if err != nil {
		rep.ExplainOk = false
		rep.ExplainError = err.Error()
		return fmt.Sprintf("metric %q: %s", m.Key, rep.ExplainError)
	}
	execItem.sql = compiled.SQL
	execItem.params = compiled.Params
	execItem.hasGroup = len(ast.GroupBy) > 0
	if includeSQL {
		rep.SQL = compiled.SQL
	}
	if err := s.store.ExplainSQL(ctx, compiled.SQL, compiled.Params); err != nil {
		rep.ExplainOk = false
		rep.ExplainError = err.Error()
		return fmt.Sprintf("metric %q EXPLAIN failed: %s", m.Key, rep.ExplainError)
	}
	rep.ExplainOk = true
	execItem.ok = true
	return ""
}

func (s *ProfileCodeService) resolveBacktestContext(
	ctx context.Context,
	companyID, slug string,
) (*profileRecord, []string, int, any) {
	// Check if profile already exists (for live version comparison & team scope).
	existing, _, err := s.store.GetProfileAndVersionBySlug(ctx, companyID, slug, -2)
	if err != nil {
		s.logger.Error("backtest lookup profile failed", zap.String("slug", slug), zap.Error(err))
		return nil, nil, 500, map[string]string{"message": "Failed to look up existing profile"}
	}
	scope := postgres.TeamScopeFromContext(ctx)
	if existing != nil && !scope.AllowsTeam(existing.TeamID) {
		return nil, nil, 403, map[string]string{"message": "Access denied: profile belongs to another team"}
	}

	if existing != nil && existing.TeamID != "" {
		return existing, []string{existing.TeamID}, 0, nil
	}
	if !scope.All {
		return existing, append([]string(nil), scope.TeamIDs...), 0, nil
	}
	teamIDs, err := s.store.ListActiveTeamIDs(ctx, companyID)
	if err != nil {
		s.logger.Error("backtest list active teams failed", zap.Error(err))
		return nil, nil, 500, map[string]string{"message": "Failed to resolve teams for backtest"}
	}
	return existing, teamIDs, 0, nil
}

func (s *ProfileCodeService) loadBacktestLiveBaseline(ctx context.Context, existing *profileRecord) (profileCodeLiveBaseline, []string) {
	baseline := profileCodeLiveBaseline{
		liveByKey:  make(map[string]liveMetricQuery),
		liveByName: make(map[string]liveMetricQuery),
	}
	if existing == nil {
		return baseline, nil
	}
	baseline.existingID = existing.ID
	baseline.liveVersion = existing.LiveVersion
	baseline.liveRefs = existing.Refs
	if existing.Status != "" && existing.Status != ProfileVersionStatusLive && existing.LiveVersion == nil {
		return baseline, nil
	}

	baseline.hasLiveBaseline = true
	liveMetrics, err := s.store.LoadLiveMetricsForBacktest(ctx, existing.ID)
	if err != nil {
		return baseline, []string{fmt.Sprintf("could not load live metrics for diff: %v", err)}
	}
	for _, lm := range liveMetrics {
		if lm.Key != "" {
			baseline.liveByKey[lm.Key] = lm
		}
		if lm.Name != "" {
			baseline.liveByName[strings.ToLower(strings.TrimSpace(lm.Name))] = lm
		}
	}
	return baseline, nil
}

func (s *ProfileCodeService) evaluateBacktestEntities(
	ctx, evalCtx context.Context,
	sampled []backtestEntityCandidate,
	candidates []profileCodeCandidateExec,
	manifestRefs []string,
	baseline profileCodeLiveBaseline,
	startTime, endTime time.Time,
) ([]ProfileBacktestEntity, int, any) {
	entitiesOut := make([]ProfileBacktestEntity, 0, len(sampled))
	refsForLive := baseline.liveRefs
	if len(refsForLive) == 0 {
		refsForLive = manifestRefs
	}
	sameLiveRefs := stringSlicesEqual(refsForLive, manifestRefs)

	for _, ent := range sampled {
		if err := ctx.Err(); err != nil {
			return nil, 499, map[string]string{"message": "Backtest cancelled"}
		}
		entitiesOut = append(entitiesOut, s.evaluateBacktestEntity(
			evalCtx, ent, candidates, manifestRefs, refsForLive, sameLiveRefs, baseline, startTime, endTime,
		))
	}
	return entitiesOut, 0, nil
}

func (s *ProfileCodeService) evaluateBacktestEntity(
	evalCtx context.Context,
	ent backtestEntityCandidate,
	candidates []profileCodeCandidateExec,
	manifestRefs, refsForLive []string,
	sameLiveRefs bool,
	baseline profileCodeLiveBaseline,
	startTime, endTime time.Time,
) ProfileBacktestEntity {
	candBatch, liveBatch, matchedLive, hasMatchedLive := profileCodeBuildBacktestEntityBatches(
		candidates, baseline, sameLiveRefs, startTime, endTime,
	)

	batchRows, batchErrs := s.store.EvaluateMetricsBatch(evalCtx, ent.RefValue, manifestRefs, candBatch)
	if len(liveBatch) > 0 {
		lRows, lErrs := s.store.EvaluateMetricsBatch(evalCtx, ent.RefValue, refsForLive, liveBatch)
		for k, v := range lRows {
			batchRows[k] = v
		}
		for k, v := range lErrs {
			batchErrs[k] = v
		}
	}

	metricsOut := make([]ProfileBacktestEntityMetric, 0, len(candidates))
	for idx, cm := range candidates {
		metricsOut = append(metricsOut, profileCodeBuildBacktestEntityMetric(
			idx, cm, batchRows, batchErrs, baseline.hasLiveBaseline, matchedLive[idx], hasMatchedLive[idx],
		))
	}

	return ProfileBacktestEntity{
		RefValue:     ent.RefValue,
		ProfileID:    ent.ProfileID,
		ExistsInLive: ent.ExistsInLive,
		Name:         ent.Name,
		Metrics:      metricsOut,
	}
}

func profileCodeMatchLiveMetric(spec profiledef.MetricSpec, baseline profileCodeLiveBaseline) (liveMetricQuery, bool) {
	if lm, ok := baseline.liveByKey[spec.Key]; ok {
		return lm, true
	}
	lm, ok := baseline.liveByName[strings.ToLower(strings.TrimSpace(spec.Label))]
	return lm, ok
}

func profileCodeBuildBacktestEntityBatches(
	candidates []profileCodeCandidateExec,
	baseline profileCodeLiveBaseline,
	sameLiveRefs bool,
	startTime, endTime time.Time,
) ([]postgres.MetricBatchQuery, []postgres.MetricBatchQuery, []liveMetricQuery, []bool) {
	candBatch := make([]postgres.MetricBatchQuery, 0, len(candidates)*2)
	var liveBatch []postgres.MetricBatchQuery
	matchedLive := make([]liveMetricQuery, len(candidates))
	hasMatchedLive := make([]bool, len(candidates))

	for idx, cm := range candidates {
		if !cm.ok {
			continue
		}
		candBatch = append(candBatch, postgres.MetricBatchQuery{
			Key:                     fmt.Sprintf("cand:%d", idx),
			SQL:                     cm.sql,
			StartTime:               startTime,
			EndTime:                 endTime,
			Params:                  cm.params,
			SkipTeamScopeValidation: true,
		})
		if !baseline.hasLiveBaseline {
			continue
		}
		lm, matched := profileCodeMatchLiveMetric(cm.spec, baseline)
		if !matched {
			continue
		}
		matchedLive[idx] = lm
		hasMatchedLive[idx] = true
		lq := postgres.MetricBatchQuery{
			Key:       fmt.Sprintf("live:%d", idx),
			SQL:       lm.SQL,
			StartTime: startTime,
			EndTime:   endTime,
			Params:    lm.Params,
		}
		if sameLiveRefs {
			candBatch = append(candBatch, lq)
		} else {
			liveBatch = append(liveBatch, lq)
		}
	}
	return candBatch, liveBatch, matchedLive, hasMatchedLive
}

func profileCodeBuildBacktestEntityMetric(
	idx int,
	cm profileCodeCandidateExec,
	batchRows map[string][]map[string]any,
	batchErrs map[string]error,
	hasLiveBaseline bool,
	liveMetric liveMetricQuery,
	hasMatchedLive bool,
) ProfileBacktestEntityMetric {
	em := ProfileBacktestEntityMetric{
		Key:   cm.spec.Key,
		Label: cm.spec.Label,
	}
	if !cm.ok {
		em.Error = cm.errMsg
		return em
	}
	candKey := fmt.Sprintf("cand:%d", idx)
	if evalErr, failed := batchErrs[candKey]; failed && evalErr != nil {
		em.Error = evalErr.Error()
		return em
	}
	candVal := normalizeMetricRows(batchRows[candKey], cm.hasGroup)
	em.Value = candVal

	if !hasLiveBaseline {
		return em
	}
	if !hasMatchedLive {
		em.Changed = true
		return em
	}
	liveKey := fmt.Sprintf("live:%d", idx)
	if liveErr, failed := batchErrs[liveKey]; !failed || liveErr == nil {
		liveVal := normalizeMetricRows(batchRows[liveKey], liveMetric.HasGroupBy)
		em.LiveValue = liveVal
		em.Changed = !jsonValuesEqual(candVal, liveVal)
	} else {
		em.Changed = true
	}
	return em
}

func (s *ProfileCodeService) compileAndValidateManifest(ctx context.Context, manifest *profiledef.Manifest, runExplain bool) ([]compiledProfileMetric, []string) {
	var errs []string
	compiled := make([]compiledProfileMetric, 0, len(manifest.Metrics))

	for _, m := range manifest.Metrics {
		if len(m.Query) == 0 {
			errs = append(errs, fmt.Sprintf("metric %q: must define a query", m.Key))
			continue
		}
		item, errMsg := s.compileQueryManifestMetric(ctx, m, runExplain)
		if errMsg != "" {
			errs = append(errs, errMsg)
			continue
		}
		compiled = append(compiled, item)
	}

	if manifest.Overview != nil {
		if err := validateOverviewSpec(manifest); err != nil {
			errs = append(errs, fmt.Sprintf("overview: %v", err))
		}
	}

	return compiled, errs
}

func (s *ProfileCodeService) compileQueryManifestMetric(
	ctx context.Context,
	m profiledef.MetricSpec,
	runExplain bool,
) (compiledProfileMetric, string) {
	var ast metricbuilder.QueryAST
	if err := json.Unmarshal(m.Query, &ast); err != nil {
		return compiledProfileMetric{}, fmt.Sprintf("metric %q: invalid query AST: %v", m.Key, err)
	}
	cq, err := metricbuilder.CompileQueryAST(&ast)
	if err != nil {
		return compiledProfileMetric{}, fmt.Sprintf("metric %q: %v", m.Key, err)
	}
	if runExplain && s.store != nil {
		if err := s.store.ExplainSQL(ctx, cq.SQL, cq.Params); err != nil {
			return compiledProfileMetric{}, fmt.Sprintf("metric %q: %v", m.Key, err)
		}
	}
	return compiledProfileMetric{
		Spec:     m,
		SQL:      cq.SQL,
		Params:   cq.Params,
		HasGroup: len(ast.GroupBy) > 0,
	}, ""
}

func validateOverviewSpec(manifest *profiledef.Manifest) error {
	if manifest == nil || manifest.Overview == nil {
		return nil
	}
	metricKeys := make(map[string]string, len(manifest.Metrics))
	for _, m := range manifest.Metrics {
		metricKeys[m.Key] = uuid.NewString()
	}
	viewDef, err := buildProfileViewDefinition(manifest.Overview, metricKeys)
	if err != nil {
		return err
	}
	_, _, err = shareddomain.CompileProfileView(viewDef)
	return err
}

func buildProfileViewDefinition(spec *profiledef.OverviewSpec, metricKeyToID map[string]string) (shareddomain.ProfileViewDefinition, error) {
	blocks := make([]shareddomain.ProfileViewBlock, 0, len(spec.Blocks))
	for _, b := range spec.Blocks {
		block := shareddomain.ProfileViewBlock{
			ID:     b.ID,
			Source: b.Source,
			Title:  b.Title,
		}
		if b.Source == "configuredMetric" {
			metricID, ok := metricKeyToID[b.MetricKey]
			if !ok {
				return shareddomain.ProfileViewDefinition{}, fmt.Errorf("block %q references unknown metric key %q", b.ID, b.MetricKey)
			}
			block.MetricID = metricID
			block.Display = b.Display
		}
		blocks = append(blocks, block)
	}
	return shareddomain.ProfileViewDefinition{
		SchemaVersion: spec.SchemaVersion,
		Title:         spec.Title,
		Description:   spec.Description,
		Range:         spec.Range,
		Columns:       spec.Columns,
		Blocks:        blocks,
	}, nil
}

func (s *ProfileCodeService) resolveTeamID(ctx context.Context, companyID, reqTeam string) (string, int, any) {
	scope := postgres.TeamScopeFromContext(ctx)
	if teamRef := strings.TrimSpace(reqTeam); teamRef != "" {
		return s.resolveExplicitTeamID(ctx, companyID, teamRef, scope)
	}
	return s.resolveImplicitTeamID(ctx, companyID, scope)
}

func (s *ProfileCodeService) resolveExplicitTeamID(ctx context.Context, companyID, teamRef string, scope postgres.TeamScope) (string, int, any) {
	team, err := s.store.ResolveTeam(ctx, companyID, teamRef)
	if err != nil {
		return s.handleResolveTeamError(teamRef, err, scope)
	}
	if !scope.AllowsTeam(team.ID) {
		return "", 403, map[string]string{"message": "Access denied: cannot sync a profile in another team"}
	}
	if team.DeletedAt != nil {
		return "", 400, map[string]string{"message": teams.ErrTeamDeleted.Error()}
	}
	return team.ID, 0, nil
}

func (s *ProfileCodeService) handleResolveTeamError(teamRef string, err error, scope postgres.TeamScope) (string, int, any) {
	if errors.Is(err, teams.ErrTeamDeleted) {
		if !scope.All {
			return "", 403, map[string]string{"message": "Access denied: cannot sync a profile in another team"}
		}
		return "", 400, map[string]string{"message": err.Error()}
	}
	if errors.Is(err, teams.ErrNotFound) {
		if !scope.All {
			return "", 403, map[string]string{"message": "Access denied: cannot sync a profile in another team"}
		}
		return "", 404, map[string]string{"message": err.Error()}
	}
	s.logger.Error("resolve profile team failed", zap.String("team", teamRef), zap.Error(err))
	return "", 500, map[string]string{"message": "Failed to resolve team"}
}

func (s *ProfileCodeService) resolveImplicitTeamID(ctx context.Context, companyID string, scope postgres.TeamScope) (string, int, any) {
	callerTeamID, restricted := sharedauth.CallerTeamScope(ctx)
	if restricted && callerTeamID == "" {
		return "", 403, map[string]string{"message": "Access denied: caller has no assigned team"}
	}
	if !scope.All && !scope.AllowsTeam(callerTeamID) {
		return "", 403, map[string]string{"message": "Access denied: cannot sync a profile in another team"}
	}
	if callerTeamID != "" {
		return callerTeamID, 0, nil
	}

	defTeam, err := s.store.ResolveDefaultTeam(ctx, companyID)
	if err != nil {
		s.logger.Error("resolve default team for profile failed", zap.Error(err))
		return "", 500, map[string]string{"message": "Failed to resolve default team"}
	}
	if defTeam == nil {
		return "", 400, map[string]string{"message": "team is required"}
	}
	return defTeam.ID, 0, nil
}

func normalizeProfileOrigin(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case ProfileOriginCLI:
		return ProfileOriginCLI
	case ProfileOriginUI:
		return ProfileOriginUI
	default:
		return ProfileOriginCLI
	}
}

func calculateProfileContentHash(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func formatTimeRFC3339(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func toProfileDefinitionDTO(rec *profileRecord) ProfileDefinitionDTO {
	if rec == nil {
		return ProfileDefinitionDTO{}
	}
	status := rec.Status
	if status == "" {
		status = ProfileVersionStatusLive
	}
	refs := append([]string{}, rec.Refs...)
	if refs == nil {
		refs = []string{}
	}
	var team *ProfileTeamDTO
	if rec.TeamID != "" {
		team = &ProfileTeamDTO{
			ID:        rec.TeamID,
			Name:      rec.TeamName,
			Slug:      rec.TeamSlug,
			IsDefault: rec.TeamIsDefault,
			Deleted:   rec.TeamDeleted,
		}
	}
	return ProfileDefinitionDTO{
		ID:            rec.ID,
		Slug:          rec.Slug,
		Name:          rec.Name,
		Description:   rec.Description,
		Refs:          refs,
		Status:        status,
		LatestVersion: rec.LatestVersion,
		LiveVersion:   rec.LiveVersion,
		TeamID:        rec.TeamID,
		Team:          team,
		CreatedAt:     formatTimeRFC3339(rec.CreatedAt),
		UpdatedAt:     formatTimeRFC3339(rec.UpdatedAt),
	}
}

func profileCodeExtractManifestDTOFields(manifestRaw json.RawMessage) ([]string, []ProfileMetricDefDTO, json.RawMessage) {
	if len(manifestRaw) == 0 {
		return []string{}, []ProfileMetricDefDTO{}, nil
	}
	var m profiledef.Manifest
	if err := json.Unmarshal(manifestRaw, &m); err != nil {
		return []string{}, []ProfileMetricDefDTO{}, nil
	}
	refs := append([]string{}, m.Refs...)
	if refs == nil {
		refs = []string{}
	}
	metrics := make([]ProfileMetricDefDTO, 0, len(m.Metrics))
	for _, ms := range m.Metrics {
		metrics = append(metrics, ProfileMetricDefDTO{
			Key:      ms.Key,
			Label:    ms.Label,
			Unit:     ms.Unit,
			QueryAst: ms.Query,
		})
	}
	var overview json.RawMessage
	if m.Overview != nil {
		if raw, err := json.Marshal(m.Overview); err == nil {
			overview = raw
		}
	}
	return refs, metrics, overview
}

func toProfileVersionDTO(v *profileVersionRecord) ProfileDefinitionVersionDTO {
	if v == nil {
		return ProfileDefinitionVersionDTO{}
	}
	refs, metrics, overview := profileCodeExtractManifestDTOFields(v.Manifest)

	var pubAt *string
	if v.PublishedAt != nil && !v.PublishedAt.IsZero() {
		s := formatTimeRFC3339(*v.PublishedAt)
		pubAt = &s
	}

	return ProfileDefinitionVersionDTO{
		ID:          v.ID,
		Slug:        v.Slug,
		Version:     v.Version,
		Status:      v.Status,
		Origin:      v.Origin,
		GitCommit:   v.GitCommit,
		Source:      v.Source,
		Compiled:    v.Compiled,
		ContentHash: v.ContentHash,
		Refs:        refs,
		Metrics:     metrics,
		Overview:    overview,
		CreatedAt:   formatTimeRFC3339(v.CreatedAt),
		CreatedBy:   v.CreatedBy,
		PublishedAt: pubAt,
		PublishedBy: v.PublishedBy,
	}
}

func normalizeMetricRows(rows []map[string]any, hasGroupBy bool) any {
	if len(rows) == 0 {
		if hasGroupBy {
			return []any{}
		}
		return 0
	}
	cleaned := make([]map[string]any, len(rows))
	for i, row := range rows {
		m := make(map[string]any, len(row))
		for k, v := range row {
			m[k] = normalizeMetricCell(v)
		}
		cleaned[i] = m
	}
	if len(cleaned) == 1 && !hasGroupBy {
		if len(cleaned[0]) == 1 {
			for _, v := range cleaned[0] {
				return v
			}
		}
		return cleaned[0]
	}
	return cleaned
}

func profileCodeNormalizeNumeric(val pgtype.Numeric) any {
	if !val.Valid {
		return nil
	}
	if f, err := val.Float64Value(); err == nil && f.Valid && !math.IsNaN(f.Float64) && !math.IsInf(f.Float64, 0) {
		return f.Float64
	}
	return nil
}

func normalizeMetricCell(v any) any {
	switch val := v.(type) {
	case pgtype.Numeric:
		return profileCodeNormalizeNumeric(val)
	case *pgtype.Numeric:
		if val == nil {
			return nil
		}
		return profileCodeNormalizeNumeric(*val)
	case time.Time:
		return val.UTC().Format(time.RFC3339)
	case *time.Time:
		if val == nil {
			return nil
		}
		return val.UTC().Format(time.RFC3339)
	default:
		return v
	}
}

func jsonValuesEqual(a, b any) bool {
	ab, errA := json.Marshal(a)
	bb, errB := json.Marshal(b)
	if errA != nil || errB != nil {
		return reflect.DeepEqual(a, b)
	}
	var an, bn any
	if json.Unmarshal(ab, &an) != nil || json.Unmarshal(bb, &bn) != nil {
		return string(ab) == string(bb)
	}
	return reflect.DeepEqual(an, bn)
}

// ---------- PostgreSQL store implementation ----------

type pgProfileCodeStore struct {
	pool        *pgxpool.Pool
	metricsRepo *postgres.MetricsRepository
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == pgerrcode.UniqueViolation
}

const selectProfileRecordCols = `
	ept.id, ept.company_id, ept.team_id, COALESCE(tm.name, ''), COALESCE(tm.slug, ''),
	COALESCE(tm.is_default, false), (tm.id IS NOT NULL AND tm.deleted_at IS NOT NULL),
	COALESCE(ept.slug, ''), ept.name, COALESCE(ept.description, ''), COALESCE(ept.type, '{}'),
	COALESCE(ept.status, 'live'), COALESCE(ept.latest_version, 0), ept.live_version,
	COALESCE(ept.source, ''), COALESCE(ept.compiled, ''), COALESCE(ept.content_hash, ''),
	ept.created_at, ept.updated_at
`

func scanProfileRecord(row pgx.Row) (*profileRecord, error) {
	var rec profileRecord
	err := row.Scan(
		&rec.ID, &rec.CompanyID, &rec.TeamID, &rec.TeamName, &rec.TeamSlug,
		&rec.TeamIsDefault, &rec.TeamDeleted,
		&rec.Slug, &rec.Name, &rec.Description, &rec.Refs,
		&rec.Status, &rec.LatestVersion, &rec.LiveVersion,
		&rec.Source, &rec.Compiled, &rec.ContentHash,
		&rec.CreatedAt, &rec.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return &rec, nil
}

const selectProfileVersionCols = `
	id, profile_type_id, company_id, slug, version, status, COALESCE(origin, 'cli'),
	git_commit, COALESCE(source, ''), COALESCE(compiled, ''), COALESCE(content_hash, ''),
	manifest, COALESCE(created_by, ''), created_at, published_by, published_at
`

func scanProfileVersionRecord(row pgx.Row) (*profileVersionRecord, error) {
	var v profileVersionRecord
	err := row.Scan(
		&v.ID, &v.ProfileTypeID, &v.CompanyID, &v.Slug, &v.Version, &v.Status, &v.Origin,
		&v.GitCommit, &v.Source, &v.Compiled, &v.ContentHash,
		&v.Manifest, &v.CreatedBy, &v.CreatedAt, &v.PublishedBy, &v.PublishedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return &v, nil
}

const selectJoinedProfileVersionCols = `
	v.id, COALESCE(v.profile_type_id, ''), COALESCE(v.company_id, ''), COALESCE(v.slug, ''),
	COALESCE(v.version, 0), COALESCE(v.status, ''), COALESCE(v.origin, 'cli'),
	v.git_commit, COALESCE(v.source, ''), COALESCE(v.compiled, ''), COALESCE(v.content_hash, ''),
	v.manifest, COALESCE(v.created_by, ''), v.created_at, v.published_by, v.published_at
`

func stringSlicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func scanProfileAndOptionalVersion(row pgx.Row) (*profileRecord, *profileVersionRecord, error) {
	var (
		rec        profileRecord
		vID        *string
		v          profileVersionRecord
		vManifest  []byte
		vCreatedAt *time.Time
	)
	err := row.Scan(
		&rec.ID, &rec.CompanyID, &rec.TeamID, &rec.TeamName, &rec.TeamSlug,
		&rec.TeamIsDefault, &rec.TeamDeleted,
		&rec.Slug, &rec.Name, &rec.Description, &rec.Refs,
		&rec.Status, &rec.LatestVersion, &rec.LiveVersion,
		&rec.Source, &rec.Compiled, &rec.ContentHash,
		&rec.CreatedAt, &rec.UpdatedAt,
		&vID, &v.ProfileTypeID, &v.CompanyID, &v.Slug,
		&v.Version, &v.Status, &v.Origin,
		&v.GitCommit, &v.Source, &v.Compiled, &v.ContentHash,
		&vManifest, &v.CreatedBy, &vCreatedAt, &v.PublishedBy, &v.PublishedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil, nil
		}
		return nil, nil, err
	}
	if vID == nil {
		return &rec, nil, nil
	}
	v.ID = *vID
	if vManifest != nil {
		v.Manifest = json.RawMessage(vManifest)
	}
	if vCreatedAt != nil {
		v.CreatedAt = *vCreatedAt
	}
	return &rec, &v, nil
}

func (s *pgProfileCodeStore) GetProfileAndVersionBySlug(
	ctx context.Context,
	companyID, slug string,
	versionSelector int,
) (*profileRecord, *profileVersionRecord, error) {
	if s.pool == nil {
		return nil, nil, errors.New("postgres pool not configured")
	}
	var (
		joinClause string
		args       = []any{companyID, slug}
	)
	switch {
	case versionSelector > 0:
		joinClause = `LEFT JOIN entity_profile_type_versions v ON v.profile_type_id = ept.id AND v.version = $3`
		args = append(args, versionSelector)
	case versionSelector == 0:
		joinClause = `LEFT JOIN entity_profile_type_versions v ON v.profile_type_id = ept.id AND ept.live_version IS NOT NULL AND ept.live_version > 0 AND v.version = ept.live_version`
	case versionSelector == -1:
		joinClause = `LEFT JOIN LATERAL (
			SELECT * FROM entity_profile_type_versions
			WHERE profile_type_id = ept.id
			ORDER BY version DESC
			LIMIT 1
		) v ON COALESCE(ept.latest_version, 0) > 0`
	default:
		joinClause = `LEFT JOIN entity_profile_type_versions v ON FALSE`
	}
	query := `
		SELECT ` + selectProfileRecordCols + `, ` + selectJoinedProfileVersionCols + `
		FROM entity_profile_type ept
		LEFT JOIN teams tm ON tm.id = ept.team_id
		` + joinClause + `
		WHERE ept.company_id = $1 AND ept.slug = $2 AND ept.archived_at IS NULL
	`
	return scanProfileAndOptionalVersion(s.pool.QueryRow(ctx, query, args...))
}

func (s *pgProfileCodeStore) GetProfileWithAllVersionsBySlug(
	ctx context.Context,
	companyID, slug string,
) (*profileRecord, []*profileVersionRecord, error) {
	if s.pool == nil {
		return nil, nil, errors.New("postgres pool not configured")
	}
	rows, err := s.pool.Query(ctx, `
		SELECT `+selectProfileRecordCols+`, `+selectJoinedProfileVersionCols+`
		FROM entity_profile_type ept
		LEFT JOIN teams tm ON tm.id = ept.team_id
		LEFT JOIN entity_profile_type_versions v ON v.profile_type_id = ept.id
		WHERE ept.company_id = $1 AND ept.slug = $2 AND ept.archived_at IS NULL
		ORDER BY v.version DESC NULLS LAST
	`, companyID, slug)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	var (
		profile  *profileRecord
		versions []*profileVersionRecord
	)
	for rows.Next() {
		rec, ver, scanErr := scanProfileAndOptionalVersion(rows)
		if scanErr != nil {
			return nil, nil, scanErr
		}
		if profile == nil && rec != nil {
			profile = rec
		}
		if ver != nil {
			versions = append(versions, ver)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	return profile, versions, nil
}

func profileCodeScanProfilesWithTotal(rows pgx.Rows) ([]*profileRecord, int, error) {
	var total int
	items := make([]*profileRecord, 0)
	for rows.Next() {
		var rec profileRecord
		var rowTotal int
		if err := rows.Scan(
			&rec.ID, &rec.CompanyID, &rec.TeamID, &rec.TeamName, &rec.TeamSlug,
			&rec.TeamIsDefault, &rec.TeamDeleted,
			&rec.Slug, &rec.Name, &rec.Description, &rec.Refs,
			&rec.Status, &rec.LatestVersion, &rec.LiveVersion,
			&rec.Source, &rec.Compiled, &rec.ContentHash,
			&rec.CreatedAt, &rec.UpdatedAt,
			&rowTotal,
		); err != nil {
			return nil, 0, err
		}
		total = rowTotal
		items = append(items, &rec)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return items, total, nil
}

func (s *pgProfileCodeStore) ListProfiles(ctx context.Context, companyID, search string, scope postgres.TeamScope, limit, offset int) ([]*profileRecord, int, error) {
	if s.pool == nil {
		return nil, 0, errors.New("postgres pool not configured")
	}
	where := []string{"ept.company_id = $1", "ept.archived_at IS NULL"}
	args := []any{companyID}
	argIdx := 2

	if clause, arg, ok := scope.RulebookClause("ept", argIdx); ok {
		where = append(where, clause)
		args = append(args, arg)
		argIdx++
	}
	if search != "" {
		where = append(where, fmt.Sprintf("(ept.name ILIKE $%d OR ept.slug ILIKE $%d OR COALESCE(ept.description, '') ILIKE $%d)", argIdx, argIdx, argIdx))
		args = append(args, "%"+search+"%")
		argIdx++
	}
	whereSQL := strings.Join(where, " AND ")

	listSQL := fmt.Sprintf(`
		SELECT %s, COUNT(*) OVER() AS total_count
		FROM entity_profile_type ept
		LEFT JOIN teams tm ON tm.id = ept.team_id
		WHERE %s
		ORDER BY ept.updated_at DESC, ept.slug ASC
		LIMIT $%d OFFSET $%d
	`, selectProfileRecordCols, whereSQL, argIdx, argIdx+1)
	listArgs := append(append([]any{}, args...), limit, offset)

	rows, err := s.pool.Query(ctx, listSQL, listArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	items, total, err := profileCodeScanProfilesWithTotal(rows)
	if err != nil {
		return nil, 0, err
	}
	if len(items) == 0 && offset > 0 {
		if err := s.pool.QueryRow(ctx, "SELECT COUNT(*) FROM entity_profile_type ept WHERE "+whereSQL, args...).Scan(&total); err != nil {
			return nil, 0, err
		}
	}
	return items, total, nil
}

type profileCodeInitialVersionFields struct {
	profileStatus string
	versionStatus string
	liveVersion   *int
	pubBy         *string
	pubAt         *time.Time
	liveSource    *string
	liveCompiled  *string
	liveHash      *string
}

func profileCodeBuildInitialVersionFields(p *createProfileParams) profileCodeInitialVersionFields {
	fields := profileCodeInitialVersionFields{
		profileStatus: ProfileVersionStatusDraft,
		versionStatus: ProfileVersionStatusDraft,
	}
	if p.Publish {
		v1 := 1
		fields.profileStatus = ProfileVersionStatusLive
		fields.versionStatus = ProfileVersionStatusLive
		fields.liveVersion = &v1
		fields.pubBy = &p.ActorID
		fields.pubAt = &p.Now
		fields.liveSource = &p.Source
		fields.liveCompiled = &p.Compiled
		fields.liveHash = &p.ContentHash
	}
	return fields
}

func profileCodeMapWriteErr(err error) error {
	if isUniqueViolation(err) {
		return errProfileSlugConflict
	}
	return err
}

func (s *pgProfileCodeStore) CreateProfileVersion(ctx context.Context, p createProfileParams) (*profileRecord, *profileVersionRecord, error) {
	if s.pool == nil {
		return nil, nil, errors.New("postgres pool not configured")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback(ctx)

	initFields := profileCodeBuildInitialVersionFields(&p)

	_, err = tx.Exec(ctx, `
		INSERT INTO entity_profile_type (
			id, company_id, team_id, name, slug, type, description,
			status, latest_version, live_version, source, compiled, content_hash,
			created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 1, $9, $10, $11, $12, $13, $13)
	`,
		p.ProfileID, p.CompanyID, p.TeamID, p.Manifest.Name, p.Manifest.Slug, p.Manifest.Refs, p.Manifest.Description,
		initFields.profileStatus, initFields.liveVersion, initFields.liveSource, initFields.liveCompiled, initFields.liveHash, p.Now,
	)
	if err != nil {
		return nil, nil, profileCodeMapWriteErr(err)
	}

	verID := uuid.NewString()
	rec, verRec, err := scanProfileAndOptionalVersion(tx.QueryRow(ctx, `
		WITH ins_ver AS (
			INSERT INTO entity_profile_type_versions (
				id, profile_type_id, company_id, slug, version, status, origin, git_commit,
				source, compiled, content_hash, manifest, created_by, created_at, published_by, published_at
			) VALUES ($1, $2, $3, $4, 1, $5, $6, $7, $8, $9, $10, $11::jsonb, $12, $13, $14, $15)
			RETURNING *
		)
		SELECT `+selectProfileRecordCols+`, `+selectJoinedProfileVersionCols+`
		FROM entity_profile_type ept
		LEFT JOIN teams tm ON tm.id = ept.team_id
		CROSS JOIN ins_ver v
		WHERE ept.id = $2
	`,
		verID, p.ProfileID, p.CompanyID, p.Manifest.Slug, initFields.versionStatus, p.Origin, p.GitCommit,
		p.Source, p.Compiled, p.ContentHash, p.ManifestJSON, p.ActorID, p.Now, initFields.pubBy, initFields.pubAt,
	))
	if err != nil {
		return nil, nil, profileCodeMapWriteErr(err)
	}

	if p.Publish {
		if err := applyManifestMetricsAndOverviewTx(ctx, tx, p.ProfileID, p.ActorID, p.Manifest, p.CompiledMetrics); err != nil {
			return nil, nil, err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, nil, err
	}
	return rec, verRec, nil
}

func (s *pgProfileCodeStore) AppendProfileVersion(ctx context.Context, p appendProfileVersionParams) (*profileRecord, *profileVersionRecord, error) {
	if s.pool == nil {
		return nil, nil, errors.New("postgres pool not configured")
	}

	verID := uuid.NewString()
	if !p.Publish {
		rec, verRec, err := scanProfileAndOptionalVersion(s.pool.QueryRow(ctx, `
			WITH ins_ver AS (
				INSERT INTO entity_profile_type_versions (
					id, profile_type_id, company_id, slug, version, status, origin, git_commit,
					source, compiled, content_hash, manifest, created_by, created_at, published_by, published_at
				) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12::jsonb, $13, $14, NULL, NULL)
				RETURNING *
			),
			upd_ept AS (
				UPDATE entity_profile_type
				SET latest_version = $5, updated_at = $14
				WHERE id = $2
				RETURNING *
			)
			SELECT `+selectProfileRecordCols+`, `+selectJoinedProfileVersionCols+`
			FROM upd_ept ept
			LEFT JOIN teams tm ON tm.id = ept.team_id
			CROSS JOIN ins_ver v
		`,
			verID, p.ProfileTypeID, p.CompanyID, p.Manifest.Slug, p.NextVersion, ProfileVersionStatusDraft, p.Origin, p.GitCommit,
			p.Source, p.Compiled, p.ContentHash, p.ManifestJSON, p.ActorID, p.Now,
		))
		if err != nil {
			if isUniqueViolation(err) {
				return nil, nil, errProfileSlugConflict
			}
			return nil, nil, err
		}
		return rec, verRec, nil
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback(ctx)

	rec, verRec, err := scanProfileAndOptionalVersion(tx.QueryRow(ctx, `
		WITH rep_prev AS (
			UPDATE entity_profile_type_versions
			SET status = $15
			WHERE profile_type_id = $2 AND status = $6 AND version <> $5
		),
		ins_ver AS (
			INSERT INTO entity_profile_type_versions (
				id, profile_type_id, company_id, slug, version, status, origin, git_commit,
				source, compiled, content_hash, manifest, created_by, created_at, published_by, published_at
			) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12::jsonb, $13, $14, $13, $14)
			RETURNING *
		),
		upd_ept AS (
			UPDATE entity_profile_type
			SET name = $16, description = $17, type = $18, status = $6,
			    latest_version = $5, live_version = $5,
			    source = $9, compiled = $10, content_hash = $11, updated_at = $14
			WHERE id = $2
			RETURNING *
		)
		SELECT `+selectProfileRecordCols+`, `+selectJoinedProfileVersionCols+`
		FROM upd_ept ept
		LEFT JOIN teams tm ON tm.id = ept.team_id
		CROSS JOIN ins_ver v
	`,
		verID, p.ProfileTypeID, p.CompanyID, p.Manifest.Slug, p.NextVersion, ProfileVersionStatusLive, p.Origin, p.GitCommit,
		p.Source, p.Compiled, p.ContentHash, p.ManifestJSON, p.ActorID, p.Now,
		ProfileVersionStatusReplaced, p.Manifest.Name, p.Manifest.Description, p.Manifest.Refs,
	))
	if err != nil {
		if isUniqueViolation(err) {
			return nil, nil, errProfileSlugConflict
		}
		return nil, nil, err
	}

	if err := applyManifestMetricsAndOverviewTx(ctx, tx, p.ProfileTypeID, p.ActorID, p.Manifest, p.CompiledMetrics); err != nil {
		return nil, nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, nil, err
	}
	return rec, verRec, nil
}

func (s *pgProfileCodeStore) TransitionVersionStatus(ctx context.Context, p transitionVersionParams) (*profileRecord, *profileVersionRecord, error) {
	if s.pool == nil {
		return nil, nil, errors.New("postgres pool not configured")
	}

	if p.TargetStatus != ProfileVersionStatusLive {
		rec, verRec, err := scanProfileAndOptionalVersion(s.pool.QueryRow(ctx, `
			WITH upd_ver AS (
				UPDATE entity_profile_type_versions
				SET status = $1
				WHERE profile_type_id = $2 AND version = $3
				RETURNING *
			)
			SELECT `+selectProfileRecordCols+`, `+selectJoinedProfileVersionCols+`
			FROM entity_profile_type ept
			LEFT JOIN teams tm ON tm.id = ept.team_id
			CROSS JOIN upd_ver v
			WHERE ept.id = $2
		`, p.TargetStatus, p.ProfileTypeID, p.Version))
		if err != nil {
			return nil, nil, err
		}
		return rec, verRec, nil
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback(ctx)

	rec, verRec, err := scanProfileAndOptionalVersion(tx.QueryRow(ctx, `
		WITH rep_prev AS (
			UPDATE entity_profile_type_versions
			SET status = $1
			WHERE profile_type_id = $2 AND status = $3 AND version <> $4
		),
		upd_ver AS (
			UPDATE entity_profile_type_versions
			SET status = $3, published_by = $5, published_at = $6
			WHERE profile_type_id = $2 AND version = $4
			RETURNING *
		),
		upd_ept AS (
			UPDATE entity_profile_type
			SET name = $7, description = $8, type = $9, status = $3,
			    live_version = $4, source = $10, compiled = $11, content_hash = $12, updated_at = $6
			WHERE id = $2
			RETURNING *
		)
		SELECT `+selectProfileRecordCols+`, `+selectJoinedProfileVersionCols+`
		FROM upd_ept ept
		LEFT JOIN teams tm ON tm.id = ept.team_id
		CROSS JOIN upd_ver v
	`,
		ProfileVersionStatusReplaced, p.ProfileTypeID, ProfileVersionStatusLive, p.Version,
		p.ActorID, p.Now, p.Manifest.Name, p.Manifest.Description, p.Manifest.Refs,
		p.Source, p.Compiled, p.ContentHash,
	))
	if err != nil {
		if isUniqueViolation(err) {
			return nil, nil, errProfileSlugConflict
		}
		return nil, nil, err
	}

	if err := applyManifestMetricsAndOverviewTx(ctx, tx, p.ProfileTypeID, p.ActorID, p.Manifest, p.CompiledMetrics); err != nil {
		return nil, nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, nil, err
	}
	return rec, verRec, nil
}

type profileCodeManifestMetricBatches struct {
	compiledSQL  []string
	metricRowIDs []string
	bindNames    []string
	bindParams   []string
	bindKeys     []string
	bindASTs     []string
	bindUnits    []string
}

func profileCodeBuildManifestMetricBatches(compiledMetrics []compiledProfileMetric) (profileCodeManifestMetricBatches, map[string]string, error) {
	metricKeyToID := make(map[string]string, len(compiledMetrics))
	var b profileCodeManifestMetricBatches

	for _, cm := range compiledMetrics {
		metricRowID := uuid.NewString()
		b.compiledSQL = append(b.compiledSQL, cm.SQL)
		params := cm.Params
		if params == nil {
			params = map[string]any{}
		}
		paramsJSON, err := json.Marshal(params)
		if err != nil {
			return profileCodeManifestMetricBatches{}, nil, err
		}
		b.metricRowIDs = append(b.metricRowIDs, metricRowID)
		b.bindNames = append(b.bindNames, cm.Spec.Label)
		b.bindParams = append(b.bindParams, string(paramsJSON))
		b.bindKeys = append(b.bindKeys, cm.Spec.Key)
		b.bindASTs = append(b.bindASTs, string(cm.Spec.Query))
		b.bindUnits = append(b.bindUnits, cm.Spec.Unit)
		metricKeyToID[cm.Spec.Key] = metricRowID
	}

	return b, metricKeyToID, nil
}

func profileCodeMarshalManifestOverview(overview *profiledef.OverviewSpec, metricKeyToID map[string]string) (any, any, error) {
	if overview == nil {
		return nil, nil, nil
	}
	viewDef, err := buildProfileViewDefinition(overview, metricKeyToID)
	if err != nil {
		return nil, nil, err
	}
	normalizedDef, requests, err := shareddomain.CompileProfileView(viewDef)
	if err != nil {
		return nil, nil, err
	}
	defJSON, err := json.Marshal(normalizedDef)
	if err != nil {
		return nil, nil, err
	}
	reqJSON, err := json.Marshal(requests)
	if err != nil {
		return nil, nil, err
	}
	return defJSON, reqJSON, nil
}

func applyManifestMetricsAndOverviewTx(
	ctx context.Context,
	tx pgx.Tx,
	profileTypeID, actorID string,
	manifest *profiledef.Manifest,
	compiledMetrics []compiledProfileMetric,
) error {
	batches, metricKeyToID, err := profileCodeBuildManifestMetricBatches(compiledMetrics)
	if err != nil {
		return err
	}

	defArg, reqArg, err := profileCodeMarshalManifestOverview(manifest.Overview, metricKeyToID)
	if err != nil {
		return err
	}

	// Publish the validated query and its compiler bindings together. Delete in
	// a separate statement so republishing can reuse the same metric keys.
	if _, err := tx.Exec(ctx, "DELETE FROM entity_profile_type_metrics WHERE entity_profile_type_id = $1", profileTypeID); err != nil {
		return err
	}

	// The overview references the newly assigned metric IDs.
	if _, err := tx.Exec(ctx, `
		WITH ins_bindings AS (
			INSERT INTO entity_profile_type_metrics (
				id, entity_profile_type_id, compiled_sql, name,
				bound_params, metric_key, query_ast, unit, created_at
			)
			SELECT u.id::uuid, $1, u.sql, u.name,
			       u.params::jsonb, u.mkey, NULLIF(u.qast, '')::jsonb, NULLIF(u.unit, ''), NOW()
			FROM UNNEST($2::text[], $3::text[], $4::text[], $5::text[], $6::text[], $7::text[], $8::text[])
				AS u(id, sql, name, params, mkey, qast, unit)
		)
		UPDATE entity_profile_type
		SET view_definition = $9::jsonb,
		    view_requests = $10::jsonb,
		    view_revision = view_revision + 1,
		    view_updated_at = NOW(),
		    view_updated_by = $11
		WHERE id = $1
	`, profileTypeID, batches.metricRowIDs, batches.compiledSQL, batches.bindNames, batches.bindParams, batches.bindKeys, batches.bindASTs, batches.bindUnits, defArg, reqArg, actorID); err != nil {
		return err
	}
	return nil
}

func (s *pgProfileCodeStore) ResolveTeam(ctx context.Context, companyID, idOrSlug string) (*teams.Team, error) {
	if s.pool == nil {
		return &teams.Team{ID: idOrSlug}, nil
	}
	return teams.Get(ctx, s.pool, companyID, idOrSlug, true)
}

func (s *pgProfileCodeStore) ResolveDefaultTeam(ctx context.Context, companyID string) (*teams.Team, error) {
	if s.pool == nil {
		return nil, nil
	}
	return teams.ResolveActiveOrDefault(ctx, s.pool, companyID, "", true)
}

func (s *pgProfileCodeStore) ListActiveTeamIDs(ctx context.Context, companyID string) ([]string, error) {
	if s.pool == nil {
		return []string{}, nil
	}
	list, err := teams.List(ctx, s.pool, companyID, false)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(list))
	for _, t := range list {
		ids = append(ids, t.ID)
	}
	return ids, nil
}

func (s *pgProfileCodeStore) ExplainSQL(ctx context.Context, sqlQuery string, params map[string]any) error {
	if s.pool == nil {
		return metricbuilder.ValidateSQLTeamScope(sqlQuery)
	}
	return metricbuilder.ExplainMetricsSQL(ctx, s.pool, sqlQuery, params)
}

func (s *pgProfileCodeStore) discoverExplicitBacktestEntity(
	ctx context.Context,
	companyID, profileTypeID, explicitRef string,
) (backtestDiscovery, error) {
	cand := backtestEntityCandidate{RefValue: explicitRef}
	if profileTypeID != "" {
		var pid, pname string
		err := s.pool.QueryRow(ctx, `
			SELECT id, COALESCE(name, '')
			FROM entity_profile
			WHERE company_id = $1 AND entity_profile_type_id = $2 AND ref_key = $3
		`, companyID, profileTypeID, explicitRef).Scan(&pid, &pname)
		if err == nil {
			cand.ProfileID = pid
			cand.Name = pname
			cand.ExistsInLive = true
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return backtestDiscovery{}, err
		}
	}
	existing := 0
	if cand.ExistsInLive {
		existing = 1
	}
	return backtestDiscovery{
		EntitiesMatched:     1,
		ExistingProfiles:    existing,
		WouldCreateProfiles: 1 - existing,
		Sampled:             []backtestEntityCandidate{cand},
	}, nil
}

func profileCodeParseSampledBacktestEntities(sampledRaw []byte) ([]backtestEntityCandidate, error) {
	var sampledJSON []struct {
		RefValue     string `json:"refValue"`
		ProfileID    string `json:"profileId"`
		Name         string `json:"name"`
		ExistsInLive bool   `json:"existsInLive"`
	}
	if len(sampledRaw) > 0 {
		if err := json.Unmarshal(sampledRaw, &sampledJSON); err != nil {
			return nil, err
		}
	}
	sampled := make([]backtestEntityCandidate, 0, len(sampledJSON))
	for _, item := range sampledJSON {
		sampled = append(sampled, backtestEntityCandidate{
			RefValue:     item.RefValue,
			ProfileID:    item.ProfileID,
			Name:         item.Name,
			ExistsInLive: item.ExistsInLive,
		})
	}
	return sampled, nil
}

func (s *pgProfileCodeStore) DiscoverBacktestEntities(
	ctx context.Context,
	companyID, profileTypeID string,
	refs, teamIDs []string,
	startTime, endTime time.Time,
	explicitRef string,
	limit int,
) (backtestDiscovery, error) {
	if s.pool == nil {
		return backtestDiscovery{}, nil
	}
	if explicitRef != "" {
		return s.discoverExplicitBacktestEntity(ctx, companyID, profileTypeID, explicitRef)
	}
	if len(refs) == 0 || len(teamIDs) == 0 {
		return backtestDiscovery{Sampled: []backtestEntityCandidate{}}, nil
	}

	var matched, existing int
	var sampledRaw []byte
	err := s.pool.QueryRow(ctx, `
		WITH matched_refs AS (
			SELECT
				tr.ref_value,
				MAX(t.created_at) AS last_seen,
				ep.id AS profile_id,
				COALESCE(ep.name, '') AS profile_name
			FROM thread_refs tr
			JOIN threads t ON t.id = tr.thread_id
			LEFT JOIN entity_profile ep
				ON ep.company_id = $1
				AND ep.entity_profile_type_id = $6
				AND ep.ref_key = tr.ref_value
			WHERE t.company_id = $1
			  AND tr.ref_key = ANY($2)
			  AND t.created_at >= $3
			  AND t.created_at <= $4
			  AND EXISTS (
				SELECT 1 FROM thread_teams _tt
				WHERE _tt.thread_id = t.id AND _tt.team_id = ANY($5)
			  )
			GROUP BY tr.ref_value, ep.id, ep.name
		),
		counts AS (
			SELECT
				COUNT(*)::int AS matched_count,
				COUNT(profile_id)::int AS existing_count
			FROM matched_refs
		),
		sampled AS (
			SELECT COALESCE(
				jsonb_agg(
					jsonb_build_object(
						'refValue', s.ref_value,
						'profileId', COALESCE(s.profile_id, ''),
						'name', s.profile_name,
						'existsInLive', (s.profile_id IS NOT NULL)
					) ORDER BY s.last_seen DESC, s.ref_value ASC
				),
				'[]'::jsonb
			) AS items
			FROM (
				SELECT ref_value, last_seen, profile_id, profile_name
				FROM matched_refs
				ORDER BY last_seen DESC, ref_value ASC
				LIMIT $7
			) s
		)
		SELECT c.matched_count, c.existing_count, s.items
		FROM counts c, sampled s
	`, companyID, refs, startTime, endTime, teamIDs, profileTypeID, limit).Scan(&matched, &existing, &sampledRaw)
	if err != nil {
		return backtestDiscovery{}, err
	}

	sampled, err := profileCodeParseSampledBacktestEntities(sampledRaw)
	if err != nil {
		return backtestDiscovery{}, err
	}

	wouldCreate := matched - existing
	if wouldCreate < 0 {
		wouldCreate = 0
	}
	return backtestDiscovery{
		EntitiesMatched:     matched,
		ExistingProfiles:    existing,
		WouldCreateProfiles: wouldCreate,
		Sampled:             sampled,
	}, nil
}

func profileCodeMetricHasGroupBy(astRaw []byte) bool {
	if len(astRaw) == 0 {
		return false
	}
	var ast metricbuilder.QueryAST
	return json.Unmarshal(astRaw, &ast) == nil && len(ast.GroupBy) > 0
}

func (s *pgProfileCodeStore) LoadLiveMetricsForBacktest(ctx context.Context, profileTypeID string) ([]liveMetricQuery, error) {
	if s.pool == nil || profileTypeID == "" {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT m.metric_key, m.name, m.compiled_sql, m.bound_params, m.query_ast
		FROM entity_profile_type_metrics m
		WHERE m.entity_profile_type_id = $1
	`, profileTypeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []liveMetricQuery
	for rows.Next() {
		var item liveMetricQuery
		var astRaw []byte
		if err := rows.Scan(&item.Key, &item.Name, &item.SQL, &item.Params, &astRaw); err != nil {
			return nil, err
		}
		item.HasGroupBy = profileCodeMetricHasGroupBy(astRaw)
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *pgProfileCodeStore) EvaluateMetricsBatch(
	ctx context.Context,
	refValue string,
	refKeys []string,
	queries []postgres.MetricBatchQuery,
) (map[string][]map[string]any, map[string]error) {
	if s.metricsRepo == nil {
		errs := make(map[string]error, len(queries))
		for _, q := range queries {
			errs[q.Key] = errors.New("metrics repository not configured")
		}
		return map[string][]map[string]any{}, errs
	}
	return s.metricsRepo.EvaluateEntityMetricsBatch(ctx, refValue, refKeys, queries)
}

func (s *pgProfileCodeStore) ClearMetricCache() {
	if s.metricsRepo != nil {
		s.metricsRepo.ClearCache()
	}
}
