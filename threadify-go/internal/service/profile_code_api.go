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
	sharedrepo "threadify-go/shared/repository"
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

// ProfileDefinitionVersionDTO describes one stored or synthesized version of a profile.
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

type legacyMetricRecord struct {
	ID               string
	TemplateID       string
	MetricKey        string
	Name             string
	Unit             string
	Parameters       map[string]any
	CustomDefinition *shareddomain.MetricDefinition
	QueryAST         json.RawMessage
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
	GetLegacyProfileState(ctx context.Context, profileTypeID string) ([]legacyMetricRecord, *shareddomain.ProfileViewDefinition, error)
	CreateProfileVersion(ctx context.Context, p createProfileParams) (*profileRecord, *profileVersionRecord, error)
	AppendProfileVersion(ctx context.Context, p appendProfileVersionParams) (*profileRecord, *profileVersionRecord, error)
	TransitionVersionStatus(ctx context.Context, p transitionVersionParams) (*profileRecord, *profileVersionRecord, error)
	ResolveTeam(ctx context.Context, companyID, idOrSlug string) (*teams.Team, error)
	ResolveDefaultTeam(ctx context.Context, companyID string) (*teams.Team, error)
	ListActiveTeamIDs(ctx context.Context, companyID string) ([]string, error)
	GetTemplatesSQL(ctx context.Context, templateIDs []string) (map[string]string, error)
	ExplainSQL(ctx context.Context, sqlQuery string, params map[string]any) error
	DiscoverBacktestEntities(ctx context.Context, companyID, profileTypeID string, refs, teamIDs []string, startTime, endTime time.Time, explicitRef string, limit int) (backtestDiscovery, error)
	LoadLiveMetricsForBacktest(ctx context.Context, profileTypeID string) ([]liveMetricQuery, error)
	EvaluateMetricsBatch(ctx context.Context, refValue string, refKeys []string, queries []postgres.MetricBatchQuery) (map[string][]map[string]any, map[string]error)
	ClearMetricCache()
}

// ProfileCodeService manages versioned code-defined Entity Profiles, including
// sync, draft/live transitions, read-only backtesting, and legacy UI profile synthesis.
type ProfileCodeService struct {
	pool            *pgxpool.Pool
	metricsRepo     *postgres.MetricsRepository
	profileTypeRepo sharedrepo.EntityProfileTypeRepository
	store           profileCodeStore
	logger          *zap.Logger
}

// NewProfileCodeService constructs a ProfileCodeService backed by PostgreSQL.
func NewProfileCodeService(
	pool *pgxpool.Pool,
	metricsRepo *postgres.MetricsRepository,
	profileTypeRepo sharedrepo.EntityProfileTypeRepository,
	logger *zap.Logger,
) *ProfileCodeService {
	if logger == nil {
		logger = zap.NewNop()
	}
	return &ProfileCodeService{
		pool:            pool,
		metricsRepo:     metricsRepo,
		profileTypeRepo: profileTypeRepo,
		store: &pgProfileCodeStore{
			pool:            pool,
			metricsRepo:     metricsRepo,
			profileTypeRepo: profileTypeRepo,
		},
		logger: logger,
	}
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

// SyncProfile compiles, validates, and versions a code-defined entity profile.
// Drafts do not touch live archiver visibility; publish=true atomically updates
// entity_profile_type, metrics_template, entity_profile_type_metrics, and view_definition.
func (s *ProfileCodeService) SyncProfile(ctx context.Context, actorID, companyID string, req SyncProfileRequest) (int, any) {
	if s.store == nil {
		return 503, map[string]string{"message": "Profile store is not available"}
	}
	if strings.TrimSpace(req.Compiled) == "" {
		return 400, map[string]string{"message": "compiled JavaScript is required"}
	}

	manifest, err := profiledef.Compile(req.Compiled, profiledef.DefaultLimits)
	if err != nil {
		return 400, map[string]any{
			"message": "Invalid profile definition",
			"errors":  []string{err.Error()},
		}
	}

	compiledMetrics, validationErrs := s.compileAndValidateManifest(ctx, manifest, true)
	if len(validationErrs) > 0 {
		return 400, map[string]any{
			"message": "Profile validation failed",
			"errors":  validationErrs,
		}
	}

	source := req.Source
	if strings.TrimSpace(source) == "" {
		source = req.Compiled
	}
	origin := normalizeProfileOrigin(req.Origin)
	hash := calculateProfileContentHash(source + "\x00" + req.Compiled)
	manifestJSON, err := json.Marshal(manifest)
	if err != nil {
		return 500, map[string]string{"message": "Failed to serialize profile manifest"}
	}

	existing, latest, err := s.store.GetProfileAndVersionBySlug(ctx, companyID, manifest.Slug, -1)
	if existing != nil && req.CreateOnly {
		return 409, map[string]string{"message": "A profile with this slug already exists"}
	}
	if err != nil {
		s.logger.Error("lookup profile by slug failed", zap.String("slug", manifest.Slug), zap.Error(err))
		return 500, map[string]string{"message": "Failed to look up profile definition"}
	}

	if existing != nil {
		if !postgres.TeamScopeFromContext(ctx).AllowsTeam(existing.TeamID) {
			return 403, map[string]string{"message": "Access denied: profile belongs to another team"}
		}
		if teamRef := strings.TrimSpace(req.Team); teamRef != "" {
			resolvedTeamID, teamStatus, teamErr := s.resolveTeamID(ctx, companyID, teamRef)
			if teamStatus != 0 {
				return teamStatus, teamErr
			}
			if resolvedTeamID != "" && resolvedTeamID != existing.TeamID {
				return 403, map[string]string{"message": "Access denied: profile belongs to another team"}
			}
		}
	}

	now := time.Now().UTC()

	if existing == nil {
		teamID, teamStatus, teamErr := s.resolveTeamID(ctx, companyID, req.Team)
		if teamStatus != 0 {
			return teamStatus, teamErr
		}
		rec, verRec, err := s.store.CreateProfileVersion(ctx, createProfileParams{
			ProfileID:       createResourceID(req.CreationID),
			CompanyID:       companyID,
			TeamID:          teamID,
			ActorID:         actorID,
			Source:          source,
			Compiled:        req.Compiled,
			ContentHash:     hash,
			Origin:          origin,
			GitCommit:       req.GitCommit,
			Publish:         req.Publish,
			Manifest:        manifest,
			ManifestJSON:    manifestJSON,
			CompiledMetrics: compiledMetrics,
			Now:             now,
		})
		if err != nil {
			if errors.Is(err, errProfileSlugConflict) {
				return 409, map[string]string{"message": "A profile with this slug or reference keys already exists; pull and retry"}
			}
			if status, ok := teams.HTTPStatus(err); ok {
				return status, map[string]string{"message": err.Error()}
			}
			s.logger.Error("create code profile failed", zap.String("slug", manifest.Slug), zap.Error(err))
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

	// Optimistic concurrency check on baseVersion unless --force is set.
	if !req.Force && req.BaseVersion != nil && *req.BaseVersion != existing.LatestVersion {
		conflict := ProfileConflictResponse{
			Message:             fmt.Sprintf("Profile %q was updated to v%d since your last pull (v%d). Run `threadify profile pull %s`, merge, and sync again, or pass --force.", existing.Slug, existing.LatestVersion, *req.BaseVersion, existing.Slug),
			ExpectedBaseVersion: *req.BaseVersion,
			RemoteLatestVersion: existing.LatestVersion,
			RemoteLiveVersion:   existing.LiveVersion,
			RemoteStatus:        existing.Status,
			RemoteOrigin:        ProfileOriginUI,
		}
		if latest != nil {
			conflict.RemoteSource = latest.Source
			conflict.RemoteContentHash = latest.ContentHash
			conflict.RemoteStatus = latest.Status
			conflict.RemoteOrigin = latest.Origin
			conflict.RemoteCreatedBy = latest.CreatedBy
			conflict.RemoteGitCommit = latest.GitCommit
		} else {
			synth := s.synthesizeLegacyVersion(ctx, existing)
			conflict.RemoteSource = synth.Source
			conflict.RemoteContentHash = synth.ContentHash
		}
		return 409, conflict
	}

	// Idempotent content hash check.
	if latest != nil && latest.ContentHash == hash {
		if req.Publish && latest.Status != ProfileVersionStatusLive {
			updatedRec, updatedVer, err := s.store.TransitionVersionStatus(ctx, transitionVersionParams{
				ProfileTypeID:   existing.ID,
				CompanyID:       companyID,
				ActorID:         actorID,
				Version:         latest.Version,
				TargetStatus:    ProfileVersionStatusLive,
				Source:          latest.Source,
				Compiled:        latest.Compiled,
				ContentHash:     latest.ContentHash,
				Manifest:        manifest,
				CompiledMetrics: compiledMetrics,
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

	nextVersion := existing.LatestVersion + 1
	updatedRec, newVer, err := s.store.AppendProfileVersion(ctx, appendProfileVersionParams{
		ProfileTypeID:   existing.ID,
		CompanyID:       companyID,
		ActorID:         actorID,
		NextVersion:     nextVersion,
		Source:          source,
		Compiled:        req.Compiled,
		ContentHash:     hash,
		Origin:          origin,
		GitCommit:       req.GitCommit,
		Publish:         req.Publish,
		Manifest:        manifest,
		ManifestJSON:    manifestJSON,
		CompiledMetrics: compiledMetrics,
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

// TransitionVersionStatus promotes a version to live or archives a non-live version.
func (s *ProfileCodeService) TransitionVersionStatus(ctx context.Context, actorID, companyID, slug string, version int, targetStatus string) (int, any) {
	if s.store == nil {
		return 503, map[string]string{"message": "Profile store is not available"}
	}
	target := strings.ToLower(strings.TrimSpace(targetStatus))
	if target != ProfileVersionStatusLive && target != ProfileVersionStatusArchived {
		return 400, map[string]string{"message": "status must be live or archived"}
	}
	if version <= 0 {
		return 400, map[string]string{"message": "version must be a positive integer"}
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

	// Promote to live: re-extract manifest and compile + validate metrics before atomic apply.
	var manifest *profiledef.Manifest
	if strings.TrimSpace(verRec.Compiled) != "" {
		manifest, err = profiledef.Compile(verRec.Compiled, profiledef.DefaultLimits)
		if err != nil {
			return 400, map[string]string{"message": fmt.Sprintf("Cannot publish invalid profile version: %v", err)}
		}
	} else if len(verRec.Manifest) > 0 {
		var m profiledef.Manifest
		if err := json.Unmarshal(verRec.Manifest, &m); err != nil {
			return 400, map[string]string{"message": fmt.Sprintf("Cannot publish corrupted profile manifest: %v", err)}
		}
		manifest = &m
	} else {
		return 400, map[string]string{"message": "Profile version has no compiled manifest to publish"}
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

// GetProfileDefinition loads one profile definition and a specific, live, or latest version.
// For legacy UI-created profile types with no stored versions, synthesizes version 0 with TypeScript source.
func (s *ProfileCodeService) GetProfileDefinition(ctx context.Context, companyID, slug string, version *int, status string) (int, any) {
	if s.store == nil {
		return 503, map[string]string{"message": "Profile store is not available"}
	}
	slug = strings.TrimSpace(slug)
	if slug == "" {
		return 400, map[string]string{"message": "profile slug is required"}
	}

	trimmedStatus := strings.TrimSpace(status)
	versionSelector := -1
	switch {
	case version != nil && *version > 0:
		versionSelector = *version
	case strings.EqualFold(trimmedStatus, ProfileVersionStatusLive):
		versionSelector = 0
	case trimmedStatus != "":
		versionSelector = -2
	}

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

	switch {
	case version != nil && *version > 0:
		if verRec == nil {
			return 404, map[string]string{"message": fmt.Sprintf("Profile %q version %d not found", slug, *version)}
		}
	case strings.EqualFold(trimmedStatus, ProfileVersionStatusLive):
		if rec.LiveVersion != nil && *rec.LiveVersion > 0 {
			if verRec == nil {
				return 404, map[string]string{"message": fmt.Sprintf("Profile %q has no live published version", slug)}
			}
		} else if rec.LatestVersion == 0 && (rec.Status == "" || rec.Status == ProfileVersionStatusLive) {
			return 200, ProfileDetailDTO{
				Profile: toProfileDefinitionDTO(rec),
				Version: s.synthesizeLegacyVersion(ctx, rec),
			}
		} else {
			return 404, map[string]string{"message": fmt.Sprintf("Profile %q has no live published version", slug)}
		}
	case trimmedStatus != "":
		return 400, map[string]string{"message": `status can only be "live"`}
	default:
		if verRec == nil {
			return 200, ProfileDetailDTO{
				Profile: toProfileDefinitionDTO(rec),
				Version: s.synthesizeLegacyVersion(ctx, rec),
			}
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

// TestProfile backtests an unsynced compiled profile read-only against historical
// entity-scoped threads without modifying any database state.
func (s *ProfileCodeService) TestProfile(ctx context.Context, companyID string, input ProfileTestInput) (int, any) {
	if s.store == nil {
		return 503, map[string]string{"message": "Profile store is not available"}
	}
	if strings.TrimSpace(input.Compiled) == "" {
		return 400, map[string]string{"message": "compiled JavaScript is required"}
	}

	manifest, err := profiledef.Compile(input.Compiled, profiledef.DefaultLimits)
	if err != nil {
		return 400, map[string]any{
			"message": "Invalid profile definition",
			"errors":  []string{err.Error()},
		}
	}

	rangeVal := strings.TrimSpace(input.Range)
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
		return 400, map[string]string{"message": "range must be 7d, 30d, or 90d"}
	}

	limit := input.Limit
	if limit <= 0 {
		limit = defaultBacktestLimit
	}
	if limit > maxBacktestLimit {
		limit = maxBacktestLimit
	}

	endTime := time.Now().UTC()
	startTime := endTime.AddDate(0, 0, -days)

	warnings := make([]string, 0)
	metricReports := make([]ProfileBacktestMetric, 0, len(manifest.Metrics))
	type candidateExec struct {
		spec     profiledef.MetricSpec
		sql      string
		params   map[string]any
		hasGroup bool
		ok       bool
		errMsg   string
	}
	candidates := make([]candidateExec, 0, len(manifest.Metrics))
	tmplSQLMap, tmplBatchErr := s.resolveTemplateSQLMap(ctx, manifest.Metrics)

	for _, m := range manifest.Metrics {
		rep := ProfileBacktestMetric{
			Key:   m.Key,
			Label: m.Label,
			Unit:  m.Unit,
		}
		execItem := candidateExec{spec: m}
		if len(m.Query) > 0 {
			var ast metricbuilder.QueryAST
			if err := json.Unmarshal(m.Query, &ast); err != nil {
				rep.ExplainOk = false
				rep.ExplainError = fmt.Sprintf("invalid query AST: %v", err)
				warnings = append(warnings, fmt.Sprintf("metric %q: %s", m.Key, rep.ExplainError))
			} else {
				compiled, err := metricbuilder.CompileQueryAST(&ast)
				if err != nil {
					rep.ExplainOk = false
					rep.ExplainError = err.Error()
					warnings = append(warnings, fmt.Sprintf("metric %q: %s", m.Key, rep.ExplainError))
				} else {
					execItem.sql = compiled.SQL
					execItem.params = compiled.Params
					execItem.hasGroup = len(ast.GroupBy) > 0
					if input.IncludeSQL {
						rep.SQL = compiled.SQL
					}
					if err := s.store.ExplainSQL(ctx, compiled.SQL, compiled.Params); err != nil {
						rep.ExplainOk = false
						rep.ExplainError = err.Error()
						warnings = append(warnings, fmt.Sprintf("metric %q EXPLAIN failed: %s", m.Key, rep.ExplainError))
					} else {
						rep.ExplainOk = true
						execItem.ok = true
					}
				}
			}
		} else if m.TemplateID != "" {
			sqlContent, found, err := s.lookupTemplateSQL(ctx, m.TemplateID, tmplSQLMap, tmplBatchErr)
			if err != nil {
				rep.ExplainOk = false
				rep.ExplainError = fmt.Sprintf("template lookup failed: %v", err)
				warnings = append(warnings, fmt.Sprintf("metric %q: %s", m.Key, rep.ExplainError))
			} else if !found {
				rep.ExplainOk = false
				rep.ExplainError = fmt.Sprintf("metrics template %q not found", m.TemplateID)
				warnings = append(warnings, fmt.Sprintf("metric %q: %s", m.Key, rep.ExplainError))
			} else {
				execItem.sql = sqlContent
				execItem.params = m.Parameters
				if input.IncludeSQL {
					rep.SQL = sqlContent
				}
				if err := s.store.ExplainSQL(ctx, sqlContent, m.Parameters); err != nil {
					rep.ExplainOk = false
					rep.ExplainError = err.Error()
					warnings = append(warnings, fmt.Sprintf("metric %q EXPLAIN failed: %s", m.Key, rep.ExplainError))
				} else {
					rep.ExplainOk = true
					execItem.ok = true
				}
			}
		} else {
			rep.ExplainOk = false
			rep.ExplainError = "metric must define either query or templateId"
			warnings = append(warnings, fmt.Sprintf("metric %q: %s", m.Key, rep.ExplainError))
		}
		execItem.errMsg = rep.ExplainError
		metricReports = append(metricReports, rep)
		candidates = append(candidates, execItem)
	}

	overviewValid := true
	if manifest.Overview != nil {
		if err := validateOverviewSpec(manifest); err != nil {
			overviewValid = false
			warnings = append(warnings, fmt.Sprintf("overview: %v", err))
		}
	}

	// Check if profile already exists (for live version comparison & team scope).
	existing, _, err := s.store.GetProfileAndVersionBySlug(ctx, companyID, manifest.Slug, -2)
	if err != nil {
		s.logger.Error("backtest lookup profile failed", zap.String("slug", manifest.Slug), zap.Error(err))
		return 500, map[string]string{"message": "Failed to look up existing profile"}
	}
	scope := postgres.TeamScopeFromContext(ctx)
	if existing != nil && !scope.AllowsTeam(existing.TeamID) {
		return 403, map[string]string{"message": "Access denied: profile belongs to another team"}
	}

	var evalTeamIDs []string
	if existing != nil && existing.TeamID != "" {
		evalTeamIDs = []string{existing.TeamID}
	} else if !scope.All {
		evalTeamIDs = append([]string(nil), scope.TeamIDs...)
	} else {
		teamIDs, err := s.store.ListActiveTeamIDs(ctx, companyID)
		if err != nil {
			s.logger.Error("backtest list active teams failed", zap.Error(err))
			return 500, map[string]string{"message": "Failed to resolve teams for backtest"}
		}
		evalTeamIDs = teamIDs
	}

	var existingID string
	var liveVersion *int
	var liveRefs []string
	liveByKey := make(map[string]liveMetricQuery)
	liveByName := make(map[string]liveMetricQuery)
	hasLiveBaseline := false
	if existing != nil {
		existingID = existing.ID
		liveVersion = existing.LiveVersion
		liveRefs = existing.Refs
		if existing.Status == "" || existing.Status == ProfileVersionStatusLive || existing.LiveVersion != nil {
			hasLiveBaseline = true
			liveMetrics, err := s.store.LoadLiveMetricsForBacktest(ctx, existing.ID)
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("could not load live metrics for diff: %v", err))
			} else {
				for _, lm := range liveMetrics {
					if lm.Key != "" {
						liveByKey[lm.Key] = lm
					}
					if lm.Name != "" {
						liveByName[strings.ToLower(strings.TrimSpace(lm.Name))] = lm
					}
				}
			}
		}
	}

	discovery, err := s.store.DiscoverBacktestEntities(
		ctx, companyID, existingID, manifest.Refs, evalTeamIDs,
		startTime, endTime, strings.TrimSpace(input.RefValue), limit,
	)
	if err != nil {
		s.logger.Error("backtest entity discovery failed", zap.Error(err))
		return 500, map[string]string{"message": "Failed to discover matching entities for backtest"}
	}

	evalCtx := postgres.WithMetricTeamIDs(ctx, evalTeamIDs)
	entitiesOut := make([]ProfileBacktestEntity, 0, len(discovery.Sampled))

	refsForLive := liveRefs
	if len(refsForLive) == 0 {
		refsForLive = manifest.Refs
	}
	sameLiveRefs := stringSlicesEqual(refsForLive, manifest.Refs)

	for _, ent := range discovery.Sampled {
		if err := ctx.Err(); err != nil {
			return 499, map[string]string{"message": "Backtest cancelled"}
		}
		entRes := ProfileBacktestEntity{
			RefValue:     ent.RefValue,
			ProfileID:    ent.ProfileID,
			ExistsInLive: ent.ExistsInLive,
			Name:         ent.Name,
			Metrics:      make([]ProfileBacktestEntityMetric, 0, len(candidates)),
		}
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
			if hasLiveBaseline {
				lm, matched := liveByKey[cm.spec.Key]
				if !matched {
					lm, matched = liveByName[strings.ToLower(strings.TrimSpace(cm.spec.Label))]
				}
				if matched {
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
			}
		}

		batchRows, batchErrs := s.store.EvaluateMetricsBatch(evalCtx, ent.RefValue, manifest.Refs, candBatch)
		if len(liveBatch) > 0 {
			lRows, lErrs := s.store.EvaluateMetricsBatch(evalCtx, ent.RefValue, refsForLive, liveBatch)
			for k, v := range lRows {
				batchRows[k] = v
			}
			for k, v := range lErrs {
				batchErrs[k] = v
			}
		}

		for idx, cm := range candidates {
			em := ProfileBacktestEntityMetric{
				Key:   cm.spec.Key,
				Label: cm.spec.Label,
			}
			if !cm.ok {
				em.Error = cm.errMsg
				entRes.Metrics = append(entRes.Metrics, em)
				continue
			}
			candKey := fmt.Sprintf("cand:%d", idx)
			if evalErr, failed := batchErrs[candKey]; failed && evalErr != nil {
				em.Error = evalErr.Error()
				entRes.Metrics = append(entRes.Metrics, em)
				continue
			}
			candVal := normalizeMetricRows(batchRows[candKey], cm.hasGroup)
			em.Value = candVal

			if hasLiveBaseline {
				if hasMatchedLive[idx] {
					liveKey := fmt.Sprintf("live:%d", idx)
					if liveErr, failed := batchErrs[liveKey]; !failed || liveErr == nil {
						liveVal := normalizeMetricRows(batchRows[liveKey], matchedLive[idx].HasGroupBy)
						em.LiveValue = liveVal
						em.Changed = !jsonValuesEqual(candVal, liveVal)
					} else {
						em.Changed = true
					}
				} else {
					em.Changed = true
				}
			}
			entRes.Metrics = append(entRes.Metrics, em)
		}
		entitiesOut = append(entitiesOut, entRes)
	}

	return 200, ProfileBacktestResult{
		Slug:                manifest.Slug,
		Name:                manifest.Name,
		Refs:                append([]string{}, manifest.Refs...),
		Range:               rangeVal,
		LiveVersion:         liveVersion,
		EntitiesMatched:     discovery.EntitiesMatched,
		ExistingProfiles:    discovery.ExistingProfiles,
		WouldCreateProfiles: discovery.WouldCreateProfiles,
		Metrics:             metricReports,
		Entities:            entitiesOut,
		OverviewValid:       overviewValid,
		Warnings:            warnings,
	}
}

func (s *ProfileCodeService) compileAndValidateManifest(ctx context.Context, manifest *profiledef.Manifest, runExplain bool) ([]compiledProfileMetric, []string) {
	var errs []string
	compiled := make([]compiledProfileMetric, 0, len(manifest.Metrics))
	tmplSQLMap, tmplBatchErr := s.resolveTemplateSQLMap(ctx, manifest.Metrics)

	for _, m := range manifest.Metrics {
		item := compiledProfileMetric{Spec: m}
		if len(m.Query) > 0 {
			var ast metricbuilder.QueryAST
			if err := json.Unmarshal(m.Query, &ast); err != nil {
				errs = append(errs, fmt.Sprintf("metric %q: invalid query AST: %v", m.Key, err))
				continue
			}
			cq, err := metricbuilder.CompileQueryAST(&ast)
			if err != nil {
				errs = append(errs, fmt.Sprintf("metric %q: %v", m.Key, err))
				continue
			}
			if runExplain && s.store != nil {
				if err := s.store.ExplainSQL(ctx, cq.SQL, cq.Params); err != nil {
					errs = append(errs, fmt.Sprintf("metric %q: %v", m.Key, err))
					continue
				}
			}
			item.SQL = cq.SQL
			item.Params = cq.Params
			item.HasGroup = len(ast.GroupBy) > 0
		} else if m.TemplateID != "" {
			if s.store != nil {
				sqlContent, found, err := s.lookupTemplateSQL(ctx, m.TemplateID, tmplSQLMap, tmplBatchErr)
				if err != nil {
					errs = append(errs, fmt.Sprintf("metric %q: failed to look up template %q: %v", m.Key, m.TemplateID, err))
					continue
				}
				if !found {
					errs = append(errs, fmt.Sprintf("metric %q: template %q not found", m.Key, m.TemplateID))
					continue
				}
				item.SQL = sqlContent
				item.Params = m.Parameters
			}
		} else {
			errs = append(errs, fmt.Sprintf("metric %q: must define either query or templateId", m.Key))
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
		team, err := s.store.ResolveTeam(ctx, companyID, teamRef)
		if err != nil {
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
		if !scope.AllowsTeam(team.ID) {
			return "", 403, map[string]string{"message": "Access denied: cannot sync a profile in another team"}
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

// synthesizeLegacyVersion constructs a virtual version 0 response and generated
// TypeScript source for a legacy UI-created entity_profile_type that has no rows
// in entity_profile_type_versions yet.
func (s *ProfileCodeService) synthesizeLegacyVersion(ctx context.Context, rec *profileRecord) ProfileDefinitionVersionDTO {
	metrics, viewDef, err := s.store.GetLegacyProfileState(ctx, rec.ID)
	if err != nil {
		s.logger.Warn("load legacy profile state failed", zap.String("profile_id", rec.ID), zap.Error(err))
	}
	source, metricDTOs, overviewJSON := SynthesizeLegacyProfileTS(rec.Slug, rec.Name, rec.Description, rec.Refs, metrics, viewDef)
	status := rec.Status
	if status == "" {
		status = ProfileVersionStatusLive
	}
	return ProfileDefinitionVersionDTO{
		ID:          "legacy-" + rec.ID,
		Slug:        rec.Slug,
		Version:     0,
		Status:      status,
		Origin:      ProfileOriginUI,
		Source:      source,
		ContentHash: calculateProfileContentHash(source),
		Refs:        append([]string{}, rec.Refs...),
		Metrics:     metricDTOs,
		Overview:    overviewJSON,
		CreatedAt:   formatTimeRFC3339(rec.CreatedAt),
	}
}

// SynthesizeLegacyProfileTS generates clean `@threadify/profiles` TypeScript source
// from a legacy UI-created entity profile type, its metrics, and its Overview layout.
func SynthesizeLegacyProfileTS(
	slug, name, description string,
	refs []string,
	metrics []legacyMetricRecord,
	viewDef *shareddomain.ProfileViewDefinition,
) (string, []ProfileMetricDefDTO, json.RawMessage) {
	imports := map[string]bool{"profile": true}
	metricDTOs := make([]ProfileMetricDefDTO, 0, len(metrics))
	metricIDToKey := make(map[string]string, len(metrics))
	usedKeys := make(map[string]int)

	type renderedMetric struct {
		key  string
		body string
	}
	renderedMetrics := make([]renderedMetric, 0, len(metrics))

	for idx, m := range metrics {
		baseKey := m.MetricKey
		if baseKey == "" {
			baseKey = toSafeMetricKey(m.Name, idx+1)
		}
		key := baseKey
		if count := usedKeys[baseKey]; count > 0 {
			key = fmt.Sprintf("%s_%d", baseKey, count+1)
		}
		usedKeys[baseKey]++
		if m.ID != "" {
			metricIDToKey[m.ID] = key
		}

		label := m.Name
		if label == "" {
			label = key
		}
		metricDTOs = append(metricDTOs, ProfileMetricDefDTO{
			Key:      key,
			Label:    label,
			Unit:     m.Unit,
			QueryAst: m.QueryAST,
		})

		if m.CustomDefinition != nil {
			queryExpr, used := synthesizeCustomDefQuery(m.CustomDefinition)
			for imp := range used {
				imports[imp] = true
			}
			var mb strings.Builder
			mb.WriteString("    ")
			mb.WriteString(key)
			mb.WriteString(": {\n")
			mb.WriteString(fmt.Sprintf("      label: %s,\n", tsString(label)))
			if m.Unit != "" {
				mb.WriteString(fmt.Sprintf("      unit: %s,\n", tsString(m.Unit)))
			}
			mb.WriteString("      query: ")
			mb.WriteString(queryExpr)
			mb.WriteString(",\n    }")
			renderedMetrics = append(renderedMetrics, renderedMetric{key: key, body: mb.String()})
		} else if m.TemplateID != "" {
			var mb strings.Builder
			mb.WriteString("    ")
			mb.WriteString(key)
			mb.WriteString(": {\n")
			mb.WriteString(fmt.Sprintf("      label: %s,\n", tsString(label)))
			if m.Unit != "" {
				mb.WriteString(fmt.Sprintf("      unit: %s,\n", tsString(m.Unit)))
			}
			mb.WriteString(fmt.Sprintf("      templateId: %s,\n", tsString(m.TemplateID)))
			if len(m.Parameters) > 0 {
				if rawParams, err := json.Marshal(m.Parameters); err == nil {
					mb.WriteString(fmt.Sprintf("      parameters: %s,\n", string(rawParams)))
				}
			}
			mb.WriteString("    }")
			renderedMetrics = append(renderedMetrics, renderedMetric{key: key, body: mb.String()})
		}
	}

	var overviewJSON json.RawMessage
	var overviewBlockTS string
	if viewDef != nil && len(viewDef.Blocks) > 0 {
		ovSpec := &profiledef.OverviewSpec{
			SchemaVersion: viewDef.SchemaVersion,
			Title:         viewDef.Title,
			Description:   viewDef.Description,
			Range:         viewDef.Range,
			Columns:       viewDef.Columns,
			Blocks:        make([]profiledef.OverviewBlockSpec, 0, len(viewDef.Blocks)),
		}
		var blockLines []string
		for _, b := range viewDef.Blocks {
			if b.Source == "configuredMetric" {
				mk, ok := metricIDToKey[b.MetricID]
				if !ok {
					continue
				}
				display := b.Display
				if display == "" {
					display = "card"
				}
				ovSpec.Blocks = append(ovSpec.Blocks, profiledef.OverviewBlockSpec{
					ID:        b.ID,
					Source:    b.Source,
					Title:     b.Title,
					MetricKey: mk,
					Display:   display,
				})
				blockLines = append(blockLines, fmt.Sprintf("      { metric: %s, display: %s, title: %s },", tsString(mk), tsString(display), tsString(b.Title)))
			} else {
				ovSpec.Blocks = append(ovSpec.Blocks, profiledef.OverviewBlockSpec{
					ID:     b.ID,
					Source: b.Source,
					Title:  b.Title,
				})
				blockLines = append(blockLines, fmt.Sprintf("      { source: %s, title: %s },", tsString(b.Source), tsString(b.Title)))
			}
		}
		if len(ovSpec.Blocks) > 0 {
			imports["view"] = true
			if raw, err := json.Marshal(ovSpec); err == nil {
				overviewJSON = raw
			}
			var ob strings.Builder
			ob.WriteString("  overview: view({\n")
			ob.WriteString(fmt.Sprintf("    title: %s,\n", tsString(viewDef.Title)))
			if viewDef.Description != "" {
				ob.WriteString(fmt.Sprintf("    description: %s,\n", tsString(viewDef.Description)))
			}
			rng := viewDef.Range
			if rng == "" {
				rng = "30d"
			}
			cols := viewDef.Columns
			if cols != 1 && cols != 2 {
				cols = 2
			}
			ob.WriteString(fmt.Sprintf("    range: %s,\n", tsString(rng)))
			ob.WriteString(fmt.Sprintf("    columns: %d,\n", cols))
			ob.WriteString("    blocks: [\n")
			for _, line := range blockLines {
				ob.WriteString(line)
				ob.WriteString("\n")
			}
			ob.WriteString("    ],\n")
			ob.WriteString("  }),\n")
			overviewBlockTS = ob.String()
		}
	}

	importOrder := []string{"profile", "query", "col", "agg", "and", "or", "hasTag", "hasViolation", "view"}
	var importNames []string
	for _, name := range importOrder {
		if imports[name] {
			importNames = append(importNames, name)
		}
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf("import { %s } from \"@threadify/profiles\";\n\n", strings.Join(importNames, ", ")))
	b.WriteString(fmt.Sprintf("export default profile(%s, {\n", tsString(slug)))
	b.WriteString(fmt.Sprintf("  name: %s,\n", tsString(name)))
	if strings.TrimSpace(description) != "" {
		b.WriteString(fmt.Sprintf("  description: %s,\n", tsString(description)))
	}
	quotedRefs := make([]string, len(refs))
	for i, r := range refs {
		quotedRefs[i] = tsString(r)
	}
	b.WriteString(fmt.Sprintf("  refs: [%s],\n", strings.Join(quotedRefs, ", ")))
	if len(renderedMetrics) > 0 {
		b.WriteString("  metrics: {\n")
		for _, rm := range renderedMetrics {
			b.WriteString(rm.body)
			b.WriteString(",\n")
		}
		b.WriteString("  },\n")
	}
	if overviewBlockTS != "" {
		b.WriteString(overviewBlockTS)
	}
	b.WriteString("});\n")

	return b.String(), metricDTOs, overviewJSON
}

func synthesizeCustomDefQuery(def *shareddomain.MetricDefinition) (string, map[string]bool) {
	used := map[string]bool{"query": true, "agg": true}
	var root string
	if def.Target == "step" {
		if def.StepName != "" {
			root = fmt.Sprintf("query.steps(%s)", tsString(def.StepName))
		} else {
			root = "query.steps()"
		}
	} else if def.Field == "violations" && def.Operation != "RATE" {
		root = "query.violations()"
	} else {
		root = "query.threads()"
	}

	var preds []string
	for _, f := range def.Filters {
		k := strings.ToLower(strings.TrimSpace(f.Key))
		v := strings.TrimSpace(f.Value)
		if k == "" || v == "" {
			continue
		}
		switch k {
		case "step name":
			used["col"] = true
			preds = append(preds, fmt.Sprintf("col.stepName.eq(%s)", tsString(v)))
		case "step outcome":
			used["col"] = true
			preds = append(preds, fmt.Sprintf("col.status.eq(%s)", tsString(v)))
		case "thread outcome":
			used["col"] = true
			if def.Target == "step" {
				preds = append(preds, fmt.Sprintf("col.thread.status.eq(%s)", tsString(v)))
			} else {
				preds = append(preds, fmt.Sprintf("col.status.eq(%s)", tsString(v)))
			}
		case "process type":
			used["col"] = true
			if def.Target == "step" {
				preds = append(preds, fmt.Sprintf("col.thread.rulebook.eq(%s)", tsString(v)))
			} else {
				preds = append(preds, fmt.Sprintf("col.rulebook.eq(%s)", tsString(v)))
			}
		case "actor":
			used["col"] = true
			preds = append(preds, fmt.Sprintf("col.actor.eq(%s)", tsString(v)))
		case "actor service":
			used["col"] = true
			preds = append(preds, fmt.Sprintf("col.service.eq(%s)", tsString(v)))
		case "validation severity":
			if strings.HasPrefix(root, "query.violations") {
				used["col"] = true
				preds = append(preds, fmt.Sprintf("col.severity.eq(%s)", tsString(v)))
			} else {
				used["hasViolation"] = true
				preds = append(preds, fmt.Sprintf("hasViolation(%s)", tsString(v)))
			}
		case "violation type":
			if strings.HasPrefix(root, "query.violations") {
				used["col"] = true
				preds = append(preds, fmt.Sprintf("col.violationType.eq(%s)", tsString(v)))
			}
		case "tags":
			tags := strings.Split(v, ",")
			var tagPreds []string
			for _, t := range tags {
				if tt := strings.TrimSpace(t); tt != "" {
					used["hasTag"] = true
					tagPreds = append(tagPreds, fmt.Sprintf("hasTag(%s)", tsString(tt)))
				}
			}
			if len(tagPreds) == 1 {
				preds = append(preds, tagPreds[0])
			} else if len(tagPreds) > 1 {
				used["or"] = true
				preds = append(preds, fmt.Sprintf("or(%s)", strings.Join(tagPreds, ", ")))
			}
		}
	}

	var valueExpr string
	switch def.Operation {
	case "AVG":
		used["col"] = true
		if def.Field == "retries" {
			valueExpr = "agg.avg(col.retries)"
		} else {
			valueExpr = "agg.avg(col.durationMs)"
		}
	case "SUM":
		used["col"] = true
		if def.Field == "retries" {
			valueExpr = "agg.sum(col.retries)"
		} else if def.Field == "duration" {
			valueExpr = "agg.sum(col.durationMs)"
		} else {
			valueExpr = "agg.count()"
		}
	case "MIN":
		used["col"] = true
		valueExpr = "agg.min(col.durationMs)"
	case "MAX":
		used["col"] = true
		if def.Field == "retries" {
			valueExpr = "agg.max(col.retries)"
		} else {
			valueExpr = "agg.max(col.durationMs)"
		}
	case "RATE":
		if def.Field == "violations" {
			used["hasViolation"] = true
			valueExpr = "agg.rate(hasViolation())"
		} else {
			used["col"] = true
			if def.Target == "step" {
				valueExpr = `agg.rate(col.status.eq("success"))`
			} else {
				valueExpr = `agg.rate(col.status.eq("completed"))`
			}
		}
	default:
		valueExpr = "agg.count()"
	}

	var selectFields []string
	var groupBy string
	var orderBy string
	switch def.GroupBy {
	case "period":
		used["col"] = true
		gran := def.Granularity
		if gran == "" {
			gran = "day"
		}
		tsCol := "col.createdAt"
		if def.Target == "step" {
			tsCol = "col.thread.createdAt"
		} else if strings.HasPrefix(root, "query.violations") {
			tsCol = "col.timestamp"
		}
		selectFields = append(selectFields, fmt.Sprintf("period: %s.bucket(%s)", tsCol, tsString(gran)))
		groupBy = "period"
		orderBy = `.orderBy("period", "asc")`
	case "outcome":
		used["col"] = true
		selectFields = append(selectFields, "label: col.status")
		groupBy = "label"
	case "step name":
		used["col"] = true
		selectFields = append(selectFields, "label: col.stepName")
		groupBy = "label"
	case "process type":
		used["col"] = true
		if def.Target == "step" {
			selectFields = append(selectFields, "label: col.thread.rulebook")
		} else {
			selectFields = append(selectFields, "label: col.rulebook")
		}
		groupBy = "label"
	case "actor":
		used["col"] = true
		selectFields = append(selectFields, "label: col.actor")
		groupBy = "label"
	case "actor service":
		used["col"] = true
		selectFields = append(selectFields, "label: col.service")
		groupBy = "label"
	}
	selectFields = append(selectFields, "value: "+valueExpr)

	var q strings.Builder
	q.WriteString(root)
	if len(preds) == 1 {
		q.WriteString(".where(")
		q.WriteString(preds[0])
		q.WriteString(")")
	} else if len(preds) > 1 {
		used["and"] = true
		q.WriteString(".where(and(")
		q.WriteString(strings.Join(preds, ", "))
		q.WriteString("))")
	}
	q.WriteString(fmt.Sprintf(".select({ %s })", strings.Join(selectFields, ", ")))
	if groupBy != "" {
		q.WriteString(fmt.Sprintf(".groupBy(%s)", tsString(groupBy)))
	}
	if orderBy != "" {
		q.WriteString(orderBy)
	}
	return q.String(), used
}

func toSafeMetricKey(name string, fallbackIdx int) string {
	lower := strings.ToLower(strings.TrimSpace(name))
	var b strings.Builder
	prevUnderscore := false
	for _, r := range lower {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevUnderscore = false
		} else if !prevUnderscore {
			b.WriteRune('_')
			prevUnderscore = true
		}
	}
	out := strings.Trim(b.String(), "_")
	if out == "" {
		return fmt.Sprintf("metric_%d", fallbackIdx)
	}
	if out[0] >= '0' && out[0] <= '9' {
		out = "m_" + out
	}
	if len(out) > 60 {
		out = out[:60]
	}
	return out
}

func tsString(s string) string {
	raw, _ := json.Marshal(s)
	return string(raw)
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

func toProfileVersionDTO(v *profileVersionRecord) ProfileDefinitionVersionDTO {
	if v == nil {
		return ProfileDefinitionVersionDTO{}
	}
	var refs []string
	var metrics []ProfileMetricDefDTO
	var overview json.RawMessage

	if len(v.Manifest) > 0 {
		var m profiledef.Manifest
		if err := json.Unmarshal(v.Manifest, &m); err == nil {
			refs = append([]string{}, m.Refs...)
			metrics = make([]ProfileMetricDefDTO, 0, len(m.Metrics))
			for _, ms := range m.Metrics {
				metrics = append(metrics, ProfileMetricDefDTO{
					Key:      ms.Key,
					Label:    ms.Label,
					Unit:     ms.Unit,
					QueryAst: ms.Query,
				})
			}
			if m.Overview != nil {
				if raw, err := json.Marshal(m.Overview); err == nil {
					overview = raw
				}
			}
		}
	}
	if refs == nil {
		refs = []string{}
	}
	if metrics == nil {
		metrics = []ProfileMetricDefDTO{}
	}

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

func normalizeMetricCell(v any) any {
	switch val := v.(type) {
	case pgtype.Numeric:
		if !val.Valid {
			return nil
		}
		if f, err := val.Float64Value(); err == nil && f.Valid && !math.IsNaN(f.Float64) && !math.IsInf(f.Float64, 0) {
			return f.Float64
		}
		return nil
	case *pgtype.Numeric:
		if val == nil || !val.Valid {
			return nil
		}
		if f, err := val.Float64Value(); err == nil && f.Valid && !math.IsNaN(f.Float64) && !math.IsInf(f.Float64, 0) {
			return f.Float64
		}
		return nil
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
	pool            *pgxpool.Pool
	metricsRepo     *postgres.MetricsRepository
	profileTypeRepo sharedrepo.EntityProfileTypeRepository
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
	if len(items) == 0 && offset > 0 {
		if err := s.pool.QueryRow(ctx, "SELECT COUNT(*) FROM entity_profile_type ept WHERE "+whereSQL, args...).Scan(&total); err != nil {
			return nil, 0, err
		}
	}
	return items, total, nil
}

func (s *pgProfileCodeStore) GetLegacyProfileState(ctx context.Context, profileTypeID string) ([]legacyMetricRecord, *shareddomain.ProfileViewDefinition, error) {
	if s.pool == nil {
		return nil, nil, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT ept.view_definition,
		       m.id::text, COALESCE(m.metrics_template_id, ''), COALESCE(m.metric_key, ''),
		       COALESCE(NULLIF(m.name, ''), COALESCE(t.metrics_name, '')), COALESCE(m.unit, ''),
		       m.parameters, m.custom_definition, m.query_ast
		FROM entity_profile_type ept
		LEFT JOIN entity_profile_type_metrics m ON m.entity_profile_type_id = ept.id
		LEFT JOIN metrics_template t ON t.id = m.metrics_template_id
		WHERE ept.id = $1
		ORDER BY m.created_at ASC
	`, profileTypeID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	var (
		metrics    []legacyMetricRecord
		viewDef    *shareddomain.ProfileViewDefinition
		parsedView bool
	)
	for rows.Next() {
		var (
			viewRaw           []byte
			metricID          *string
			m                 legacyMetricRecord
			customRaw, astRaw []byte
		)
		if err := rows.Scan(&viewRaw, &metricID, &m.TemplateID, &m.MetricKey, &m.Name, &m.Unit, &m.Parameters, &customRaw, &astRaw); err != nil {
			return nil, nil, err
		}
		if !parsedView {
			parsedView = true
			if len(viewRaw) > 0 {
				var vd shareddomain.ProfileViewDefinition
				if json.Unmarshal(viewRaw, &vd) == nil {
					viewDef = &vd
				}
			}
		}
		if metricID == nil {
			continue
		}
		m.ID = *metricID
		if len(customRaw) > 0 {
			var cd shareddomain.MetricDefinition
			if json.Unmarshal(customRaw, &cd) == nil {
				m.CustomDefinition = &cd
			}
		}
		if len(astRaw) > 0 {
			m.QueryAST = json.RawMessage(astRaw)
		}
		metrics = append(metrics, m)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	return metrics, viewDef, nil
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

	profileStatus := ProfileVersionStatusDraft
	versionStatus := ProfileVersionStatusDraft
	var liveVersion *int
	var pubBy *string
	var pubAt *time.Time
	var liveSource, liveCompiled, liveHash *string
	if p.Publish {
		profileStatus = ProfileVersionStatusLive
		versionStatus = ProfileVersionStatusLive
		v1 := 1
		liveVersion = &v1
		pubBy = &p.ActorID
		pubAt = &p.Now
		liveSource = &p.Source
		liveCompiled = &p.Compiled
		liveHash = &p.ContentHash
	}

	_, err = tx.Exec(ctx, `
		INSERT INTO entity_profile_type (
			id, company_id, team_id, name, slug, type, description,
			status, latest_version, live_version, source, compiled, content_hash,
			created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 1, $9, $10, $11, $12, $13, $13)
	`,
		p.ProfileID, p.CompanyID, p.TeamID, p.Manifest.Name, p.Manifest.Slug, p.Manifest.Refs, p.Manifest.Description,
		profileStatus, liveVersion, liveSource, liveCompiled, liveHash, p.Now,
	)
	if err != nil {
		if isUniqueViolation(err) {
			return nil, nil, errProfileSlugConflict
		}
		return nil, nil, err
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
		verID, p.ProfileID, p.CompanyID, p.Manifest.Slug, versionStatus, p.Origin, p.GitCommit,
		p.Source, p.Compiled, p.ContentHash, p.ManifestJSON, p.ActorID, p.Now, pubBy, pubAt,
	))
	if err != nil {
		if isUniqueViolation(err) {
			return nil, nil, errProfileSlugConflict
		}
		return nil, nil, err
	}

	if p.Publish {
		if err := applyManifestMetricsAndOverviewTx(ctx, tx, p.CompanyID, p.ProfileID, p.ActorID, p.Manifest, p.CompiledMetrics); err != nil {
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

	if err := applyManifestMetricsAndOverviewTx(ctx, tx, p.CompanyID, p.ProfileTypeID, p.ActorID, p.Manifest, p.CompiledMetrics); err != nil {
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

	if err := applyManifestMetricsAndOverviewTx(ctx, tx, p.CompanyID, p.ProfileTypeID, p.ActorID, p.Manifest, p.CompiledMetrics); err != nil {
		return nil, nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, nil, err
	}
	return rec, verRec, nil
}

func applyManifestMetricsAndOverviewTx(
	ctx context.Context,
	tx pgx.Tx,
	companyID, profileTypeID, actorID string,
	manifest *profiledef.Manifest,
	compiledMetrics []compiledProfileMetric,
) error {
	metricKeyToID := make(map[string]string, len(compiledMetrics))

	var (
		newTplIDs   []string
		newTplNames []string
		newTplSQLs  []string
		newTplDescs []string

		metricRowIDs []string
		bindTplIDs   []string
		bindNames    []string
		bindParams   []string
		bindKeys     []string
		bindASTs     []string
		bindUnits    []string
	)

	for _, cm := range compiledMetrics {
		metricRowID := uuid.NewString()
		var templateID string
		var params map[string]any
		var queryASTStr string

		if len(cm.Spec.Query) > 0 {
			templateID = "code_" + uuid.NewString()
			newTplIDs = append(newTplIDs, templateID)
			newTplNames = append(newTplNames, cm.Spec.Label)
			newTplSQLs = append(newTplSQLs, cm.SQL)
			newTplDescs = append(newTplDescs, cm.Spec.Description)
			params = cm.Params
			queryASTStr = string(cm.Spec.Query)
		} else {
			templateID = cm.Spec.TemplateID
			params = cm.Spec.Parameters
		}
		if params == nil {
			params = map[string]any{}
		}
		paramsJSON, err := json.Marshal(params)
		if err != nil {
			return err
		}
		metricRowIDs = append(metricRowIDs, metricRowID)
		bindTplIDs = append(bindTplIDs, templateID)
		bindNames = append(bindNames, cm.Spec.Label)
		bindParams = append(bindParams, string(paramsJSON))
		bindKeys = append(bindKeys, cm.Spec.Key)
		bindASTs = append(bindASTs, queryASTStr)
		bindUnits = append(bindUnits, cm.Spec.Unit)
		metricKeyToID[cm.Spec.Key] = metricRowID
	}

	var defJSON, reqJSON []byte
	if manifest.Overview != nil {
		viewDef, err := buildProfileViewDefinition(manifest.Overview, metricKeyToID)
		if err != nil {
			return err
		}
		normalizedDef, requests, err := shareddomain.CompileProfileView(viewDef)
		if err != nil {
			return err
		}
		defJSON, err = json.Marshal(normalizedDef)
		if err != nil {
			return err
		}
		reqJSON, err = json.Marshal(requests)
		if err != nil {
			return err
		}
	}

	// Statement 1: Delete previous bindings, prune unreferenced generated templates,
	// and batch-insert all newly generated metrics_template rows so Statement 2's FK checks see them.
	if _, err := tx.Exec(ctx, `
		WITH del_bindings AS (
			DELETE FROM entity_profile_type_metrics
			WHERE entity_profile_type_id = $1
			RETURNING metrics_template_id
		),
		del_templates AS (
			DELETE FROM metrics_template mt
			USING (
				SELECT DISTINCT metrics_template_id
				FROM del_bindings
				WHERE metrics_template_id LIKE 'code_%' OR metrics_template_id LIKE 'custom_%'
			) old_tpl
			WHERE mt.id = old_tpl.metrics_template_id
			  AND NOT EXISTS (
				SELECT 1
				FROM entity_profile_type_metrics m
				WHERE m.metrics_template_id = mt.id
				  AND m.entity_profile_type_id <> $1
			  )
		)
		INSERT INTO metrics_template (id, company_id, metrics_name, sql_content, description, is_system, created_at, updated_at)
		SELECT u.id, $2, u.name, u.sql_content, u.description, true, NOW(), NOW()
		FROM UNNEST($3::text[], $4::text[], $5::text[], $6::text[]) AS u(id, name, sql_content, description)
	`, profileTypeID, companyID, newTplIDs, newTplNames, newTplSQLs, newTplDescs); err != nil {
		return err
	}

	// Statement 2: Batch-insert all entity_profile_type_metrics bindings and update overview view columns in 1 CTE.
	var defArg, reqArg any
	if manifest.Overview != nil {
		defArg = defJSON
		reqArg = reqJSON
	}
	if _, err := tx.Exec(ctx, `
		WITH ins_bindings AS (
			INSERT INTO entity_profile_type_metrics (
				id, entity_profile_type_id, metrics_template_id, name,
				parameters, metric_key, query_ast, unit, created_at
			)
			SELECT u.id::uuid, $1, u.tpl_id, u.name,
			       u.params::jsonb, u.mkey, NULLIF(u.qast, '')::jsonb, NULLIF(u.unit, ''), NOW()
			FROM UNNEST($2::text[], $3::text[], $4::text[], $5::text[], $6::text[], $7::text[], $8::text[])
				AS u(id, tpl_id, name, params, mkey, qast, unit)
		)
		UPDATE entity_profile_type
		SET view_definition = $9::jsonb,
		    view_requests = $10::jsonb,
		    view_revision = view_revision + 1,
		    view_updated_at = NOW(),
		    view_updated_by = $11
		WHERE id = $1
	`, profileTypeID, metricRowIDs, bindTplIDs, bindNames, bindParams, bindKeys, bindASTs, bindUnits, defArg, reqArg, actorID); err != nil {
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

func (s *ProfileCodeService) resolveTemplateSQLMap(ctx context.Context, specs []profiledef.MetricSpec) (map[string]string, error) {
	seen := make(map[string]struct{})
	ids := make([]string, 0)
	for _, m := range specs {
		if len(m.Query) == 0 && m.TemplateID != "" {
			if _, exists := seen[m.TemplateID]; !exists {
				seen[m.TemplateID] = struct{}{}
				ids = append(ids, m.TemplateID)
			}
		}
	}
	if len(ids) == 0 {
		return map[string]string{}, nil
	}
	return s.store.GetTemplatesSQL(ctx, ids)
}

func (s *ProfileCodeService) lookupTemplateSQL(ctx context.Context, templateID string, preloaded map[string]string, batchErr error) (string, bool, error) {
	if batchErr != nil {
		return "", false, batchErr
	}
	if preloaded != nil {
		sqlContent, ok := preloaded[templateID]
		return sqlContent, ok, nil
	}
	m, err := s.store.GetTemplatesSQL(ctx, []string{templateID})
	if err != nil {
		return "", false, err
	}
	sqlContent, ok := m[templateID]
	return sqlContent, ok, nil
}

func (s *pgProfileCodeStore) GetTemplatesSQL(ctx context.Context, templateIDs []string) (map[string]string, error) {
	if len(templateIDs) == 0 {
		return map[string]string{}, nil
	}
	if s.metricsRepo != nil && s.pool != nil {
		tmpls, err := s.metricsRepo.GetMetricsTemplatesByIDs(ctx, templateIDs)
		if err != nil {
			return nil, err
		}
		out := make(map[string]string, len(tmpls))
		for _, t := range tmpls {
			out[t.ID] = t.SQLContent
		}
		return out, nil
	}
	out := make(map[string]string, len(templateIDs))
	if s.profileTypeRepo == nil {
		return out, nil
	}
	for _, id := range templateIDs {
		tmpl, err := s.profileTypeRepo.GetMetricsTemplate(ctx, id)
		if err != nil {
			if strings.Contains(strings.ToLower(err.Error()), "not found") {
				continue
			}
			return nil, err
		}
		if tmpl != nil {
			out[id] = tmpl.SQLContent
		}
	}
	return out, nil
}

func (s *pgProfileCodeStore) ExplainSQL(ctx context.Context, sqlQuery string, params map[string]any) error {
	if s.pool == nil {
		return metricbuilder.ValidateSQLTeamScope(sqlQuery)
	}
	return metricbuilder.ExplainMetricsSQL(ctx, s.pool, sqlQuery, params)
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

	var sampledJSON []struct {
		RefValue     string `json:"refValue"`
		ProfileID    string `json:"profileId"`
		Name         string `json:"name"`
		ExistsInLive bool   `json:"existsInLive"`
	}
	if len(sampledRaw) > 0 {
		if err := json.Unmarshal(sampledRaw, &sampledJSON); err != nil {
			return backtestDiscovery{}, err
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

func (s *pgProfileCodeStore) LoadLiveMetricsForBacktest(ctx context.Context, profileTypeID string) ([]liveMetricQuery, error) {
	if s.pool == nil || profileTypeID == "" {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT COALESCE(m.metric_key, ''), COALESCE(NULLIF(m.name, ''), COALESCE(t.metrics_name, '')),
		       t.sql_content, m.parameters, m.query_ast, m.custom_definition
		FROM entity_profile_type_metrics m
		JOIN metrics_template t ON t.id = m.metrics_template_id
		WHERE m.entity_profile_type_id = $1
	`, profileTypeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []liveMetricQuery
	for rows.Next() {
		var item liveMetricQuery
		var astRaw, customRaw []byte
		if err := rows.Scan(&item.Key, &item.Name, &item.SQL, &item.Params, &astRaw, &customRaw); err != nil {
			return nil, err
		}
		if len(astRaw) > 0 {
			var ast metricbuilder.QueryAST
			if json.Unmarshal(astRaw, &ast) == nil && len(ast.GroupBy) > 0 {
				item.HasGroupBy = true
			}
		} else if len(customRaw) > 0 {
			var cd shareddomain.MetricDefinition
			if json.Unmarshal(customRaw, &cd) == nil && cd.GroupBy != "" && cd.GroupBy != "none" {
				item.HasGroupBy = true
			}
		}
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
