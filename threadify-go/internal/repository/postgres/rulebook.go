package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	shderrors "threadify-go/shared/errors"
	"threadify-go/shared/teams"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/threadify/engine/internal/domain"
)

// rulebookCols and versionCols are the canonical SELECT column lists,
// kept in sync with the Scan calls in scanRulebook and scanVersion.
const rulebookSharedTeamIDsExpr = `CASE WHEN c.sharing = 'teams' THEN COALESCE((SELECT array_agg(cs.team_id ORDER BY cs.team_id) FROM rulebook_shares cs WHERE cs.rulebook_id = c.id), '{}'::text[]) ELSE '{}'::text[] END`
const rulebookDeprecationCols = `c.deprecated_at, c.deprecated_by, c.deprecation_message, to_char(c.deprecation_date, 'YYYY-MM-DD')`
const rulebookCols = `id, name, company_id, team_id, description, content_hash, latest_version, live_version, owner_id, is_public, sharing, is_deleted, created_at, updated_at`
const rulebookWithTeamCols = `c.id, c.name, c.company_id, c.team_id, c.description, c.content_hash, c.latest_version, c.live_version, c.owner_id, c.is_public, c.sharing, ` + rulebookSharedTeamIDsExpr + `, ` + rulebookDeprecationCols + `, c.is_deleted, c.created_at, c.updated_at, COALESCE(tm.name, ''), COALESCE(tm.slug, ''), COALESCE(tm.is_default, false), (tm.deleted_at IS NOT NULL)`
const versionCols = `id, version, content, source, content_hash, rulebook_id, created_by, graph, expected_duration_ms, status, origin, git_commit, published_at, published_by, is_deleted, created_at, updated_at`

const (
	constrRulebookNameActive        = "idx_rulebooks_name_active"
	constrRulebookNameCompanyActive = "idx_rulebooks_name_company_active"
	constrUniqueRulebookName        = "unique_rulebook_name"
)

type RulebookRepository struct {
	pool       *pgxpool.Pool
	mutateMu   sync.RWMutex
	onMutateFn []func()
}

func NewRulebookRepository(pool *pgxpool.Pool) *RulebookRepository {
	return &RulebookRepository{pool: pool}
}

// OnMutate registers a callback invoked whenever rulebooks or rulebook_versions
// are mutated through this repository so local in-memory live-version caches
// can invalidate immediately.
func (r *RulebookRepository) OnMutate(fn func()) {
	if r == nil || fn == nil {
		return
	}
	r.mutateMu.Lock()
	r.onMutateFn = append(r.onMutateFn, fn)
	r.mutateMu.Unlock()
}

func (r *RulebookRepository) notifyMutate() {
	if r == nil {
		return
	}
	r.mutateMu.RLock()
	fns := append(([]func())(nil), r.onMutateFn...)
	r.mutateMu.RUnlock()
	for _, fn := range fns {
		fn()
	}
}

// Pool exposes the underlying PostgreSQL pool for auxiliary lookups such as team resolution.
func (r *RulebookRepository) Pool() *pgxpool.Pool {
	return r.pool
}

// scanRulebook scans a standard rulebook row.
func scanRulebook(row pgx.Row, c *domain.StoredRulebook) error {
	return row.Scan(
		&c.ID, &c.Name, &c.CompanyID, &c.TeamID, &c.Description, &c.ContentHash,
		&c.LatestVersion, &c.LiveVersion, &c.OwnerID, &c.IsPublic, &c.Sharing, &c.IsDeleted,
		&c.CreatedAt, &c.UpdatedAt,
	)
}

func scanRulebookWithTeam(row pgx.Row, c *domain.StoredRulebook) error {
	return row.Scan(
		&c.ID, &c.Name, &c.CompanyID, &c.TeamID, &c.Description, &c.ContentHash,
		&c.LatestVersion, &c.LiveVersion, &c.OwnerID, &c.IsPublic, &c.Sharing, &c.SharedTeamIDs,
		&c.DeprecatedAt, &c.DeprecatedBy, &c.DeprecationMessage, &c.DeprecationDate,
		&c.IsDeleted, &c.CreatedAt, &c.UpdatedAt,
		&c.TeamName, &c.TeamSlug, &c.TeamIsDefault, &c.TeamDeleted,
	)
}

// scanVersion scans a standard rulebook version row.
func scanVersion(row pgx.Row, v *domain.StoredRulebookVersion) error {
	return row.Scan(
		&v.ID, &v.Version, &v.Content, &v.Source, &v.ContentHash,
		&v.RulebookID, &v.CreatedBy, &v.Graph, &v.ExpectedDurationMs,
		&v.Status, &v.Origin, &v.GitCommit, &v.PublishedAt, &v.PublishedBy,
		&v.IsDeleted, &v.CreatedAt, &v.UpdatedAt,
	)
}

func defaultVersionMeta(v *domain.StoredRulebookVersion) (string, string) {
	status := v.Status
	if status == "" {
		status = domain.RulebookVersionStatusLive
	}
	origin := v.Origin
	if origin == "" {
		origin = domain.RulebookVersionOriginDashboard
	}
	return status, origin
}

func insertRulebookImportsTx(ctx context.Context, tx pgx.Tx, companyID, rulebookID string, version int, imports []domain.RulebookImport) error {
	if len(imports) == 0 {
		return nil
	}
	ids := make([]string, len(imports))
	targets := make([]string, len(imports))
	pinned := make([]*int, len(imports))
	for i, imp := range imports {
		ids[i] = uuid.New().String()
		targets[i] = imp.TargetName
		pinned[i] = imp.PinnedVersion
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO rulebook_imports (id, company_id, importer_rulebook_id, importer_version, target_name, pinned_version)
		SELECT u.id::uuid, $1, $2::uuid, $3, u.target_name, u.pinned_version
		FROM UNNEST($4::text[], $5::text[], $6::int[]) AS u(id, target_name, pinned_version)
		ON CONFLICT (importer_rulebook_id, importer_version, target_name) DO UPDATE
		SET pinned_version = EXCLUDED.pinned_version`,
		companyID, rulebookID, version, ids, targets, pinned,
	)
	if err != nil {
		return fmt.Errorf("insert rulebook imports: %w", err)
	}
	return nil
}

func rulebookErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return shderrors.ErrRulebookNotFound
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == pgerrcode.UniqueViolation {
		if strings.Contains(pgErr.ConstraintName, constrRulebookNameActive) ||
			strings.Contains(pgErr.ConstraintName, constrRulebookNameCompanyActive) ||
			strings.Contains(pgErr.ConstraintName, constrUniqueRulebookName) ||
			strings.Contains(pgErr.Message, constrRulebookNameActive) ||
			strings.Contains(pgErr.Message, constrRulebookNameCompanyActive) {
			return shderrors.ErrRulebookAlreadyExists
		}
	}
	return fmt.Errorf("rulebook repo: %w", err)
}

func versionErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return shderrors.ErrRulebookNotFound
	}
	return fmt.Errorf("version repo: %w", err)
}

// CreateRulebookWithVersion atomically creates both rulebook, initial version, and rulebook_imports
// in a single pipelined pgx.Batch round-trip.
func (r *RulebookRepository) CreateRulebookWithVersion(ctx context.Context, rulebook *domain.StoredRulebook, version *domain.StoredRulebookVersion) error {
	status, origin := defaultVersionMeta(version)
	liveVersion := rulebook.LiveVersion
	if liveVersion == nil && status == domain.RulebookVersionStatusLive {
		v := rulebook.LatestVersion
		liveVersion = &v
	}
	rulebook.LiveVersion = liveVersion
	version.Status = status
	version.Origin = origin

	impIDs, impTargets, impPinned := prepareRulebookImportArrays(version.Imports)

	conn, err := r.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire rulebook create conn: %w", err)
	}
	defer releaseRulebookConn(conn)

	batch := &pgx.Batch{}
	batch.Queue("BEGIN")
	batch.Queue(`
		WITH chosen_team AS (
			SELECT id, name, slug, is_default, (deleted_at IS NOT NULL) AS deleted
			  FROM teams
			 WHERE company_id = $3
			   AND (
			       ($4::varchar <> '' AND id = $4)
			       OR ($4::varchar = '' AND is_default = true AND deleted_at IS NULL)
			   )
			 LIMIT 1
		),
		ins AS (
			INSERT INTO rulebooks (`+rulebookCols+`)
			SELECT $1::uuid, $2, $3, ct.id, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14
			  FROM chosen_team ct
			 WHERE NOT ct.deleted
			RETURNING team_id
		)
		SELECT
			EXISTS (SELECT 1 FROM chosen_team),
			COALESCE((SELECT deleted FROM chosen_team), false),
			COALESCE((SELECT id FROM chosen_team), ''),
			COALESCE((SELECT name FROM chosen_team), ''),
			COALESCE((SELECT slug FROM chosen_team), ''),
			COALESCE((SELECT is_default FROM chosen_team), false)`,
		rulebook.ID, rulebook.Name, rulebook.CompanyID, rulebook.TeamID, rulebook.Description, rulebook.ContentHash,
		rulebook.LatestVersion, liveVersion, rulebook.OwnerID, rulebook.IsPublic, rulebook.EffectiveSharing(), rulebook.IsDeleted,
		rulebook.CreatedAt, rulebook.UpdatedAt,
	)
	batch.Queue(`
		WITH ins_ver AS (
			INSERT INTO rulebook_versions (`+versionCols+`)
			SELECT $1::uuid, $2, $3, $4, $5, $6::uuid, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17
			 WHERE EXISTS (SELECT 1 FROM rulebooks WHERE id = $6::uuid)
			RETURNING version
		)
		INSERT INTO rulebook_imports (id, company_id, importer_rulebook_id, importer_version, target_name, pinned_version)
		SELECT u.id::uuid, $18, $6::uuid, $2, u.target_name, u.pinned_version
		  FROM UNNEST($19::text[], $20::text[], $21::int[]) AS u(id, target_name, pinned_version)
		 WHERE EXISTS (SELECT 1 FROM ins_ver)
		ON CONFLICT (importer_rulebook_id, importer_version, target_name) DO UPDATE
		SET pinned_version = EXCLUDED.pinned_version`,
		version.ID, version.Version, version.Content, version.Source, version.ContentHash,
		version.RulebookID, version.CreatedBy, version.Graph, version.ExpectedDurationMs,
		status, origin, version.GitCommit, version.PublishedAt, version.PublishedBy,
		version.IsDeleted, version.CreatedAt, version.UpdatedAt,
		rulebook.CompanyID, impIDs, impTargets, impPinned,
	)
	batch.Queue("COMMIT")

	br := conn.SendBatch(ctx, batch)
	_, errBegin := br.Exec()
	var (
		teamFound     bool
		teamDeleted   bool
		teamID        string
		teamName      string
		teamSlug      string
		teamIsDefault bool
	)
	errCon := br.QueryRow().Scan(&teamFound, &teamDeleted, &teamID, &teamName, &teamSlug, &teamIsDefault)
	_, errVer := br.Exec()
	_, errCommit := br.Exec()
	errClose := br.Close()

	if err := validateCreateRulebookBatchResult(errBegin, errCon, teamFound, teamDeleted, errVer, errCommit, errClose); err != nil {
		return err
	}
	rulebook.Sharing = rulebook.EffectiveSharing()
	rulebook.TeamID = teamID
	rulebook.TeamName = teamName
	rulebook.TeamSlug = teamSlug
	rulebook.TeamIsDefault = teamIsDefault
	rulebook.TeamDeleted = false
	r.notifyMutate()
	return nil
}

func prepareRulebookImportArrays(imports []domain.RulebookImport) ([]string, []string, []*int) {
	impIDs := make([]string, len(imports))
	impTargets := make([]string, len(imports))
	impPinned := make([]*int, len(imports))
	for i, imp := range imports {
		impIDs[i] = uuid.New().String()
		impTargets[i] = imp.TargetName
		impPinned[i] = imp.PinnedVersion
	}
	return impIDs, impTargets, impPinned
}

func releaseRulebookConn(conn *pgxpool.Conn) {
	if conn.Conn().PgConn().TxStatus() != 'I' {
		rbCtx, rbCancel := context.WithTimeout(context.Background(), 3*time.Second)
		_, _ = conn.Exec(rbCtx, "ROLLBACK")
		rbCancel()
	}
	conn.Release()
}

func validateCreateRulebookBatchResult(errBegin, errCon error, teamFound, teamDeleted bool, errVer, errCommit, errClose error) error {
	if errBegin != nil {
		return fmt.Errorf("begin transaction: %w", errBegin)
	}
	if errCon != nil {
		return rulebookErr(errCon)
	}
	if !teamFound {
		return teams.ErrNotFound
	}
	if teamDeleted {
		return teams.ErrTeamDeleted
	}
	if errVer != nil {
		return versionErr(errVer)
	}
	if errCommit != nil {
		return errCommit
	}
	return errClose
}

// UpdateAndCreateVersion atomically updates the rulebook's latest/live version metadata,
// optionally marks any previously live version as 'replaced', inserts the new rulebook_version,
// and upserts rulebook_imports in a single autocommit SQL CTE round-trip.
func (r *RulebookRepository) UpdateAndCreateVersion(
	ctx context.Context,
	params domain.UpdateRulebookParams,
	v *domain.StoredRulebookVersion,
	replacePrevLive bool,
) (*domain.StoredRulebook, error) {
	status, origin := defaultVersionMeta(v)
	v.Status = status
	v.Origin = origin

	impIDs := make([]string, len(v.Imports))
	impTargets := make([]string, len(v.Imports))
	impPinned := make([]*int, len(v.Imports))
	for i, imp := range v.Imports {
		impIDs[i] = uuid.New().String()
		impTargets[i] = imp.TargetName
		impPinned[i] = imp.PinnedVersion
	}

	var (
		exists  bool
		updated bool
		c       domain.StoredRulebook
	)
	err := r.pool.QueryRow(ctx, `
		WITH cur AS (
			SELECT id FROM rulebooks WHERE id = $6::uuid
		),
		upd AS (
			UPDATE rulebooks
			SET description = $1, content_hash = $2, latest_version = $3, live_version = COALESCE($4, live_version), updated_at = $5
			WHERE id = $6::uuid AND latest_version = $7 AND is_deleted = false
			RETURNING `+rulebookCols+`, deprecated_at, deprecated_by, deprecation_message, to_char(deprecation_date, 'YYYY-MM-DD') AS deprecation_date_str
		),
		rep_live AS (
			UPDATE rulebook_versions
			SET status = 'replaced', updated_at = $5
			WHERE $22::boolean
			  AND EXISTS (SELECT 1 FROM upd)
			  AND rulebook_id = $6::uuid
			  AND status = 'live'
			  AND version <> $9
			  AND is_deleted = false
		),
		ins_ver AS (
			INSERT INTO rulebook_versions (`+versionCols+`)
			SELECT $8::uuid, $9, $10, $11, $12, $6::uuid, $13, $14, $15, $16, $17, $18, $19, $20, $21, $5, $5
			  FROM upd
			RETURNING version
		),
		ins_imp AS (
			INSERT INTO rulebook_imports (id, company_id, importer_rulebook_id, importer_version, target_name, pinned_version)
			SELECT u.id::uuid, upd.company_id, $6::uuid, $9, u.target_name, u.pinned_version
			  FROM upd, UNNEST($23::text[], $24::text[], $25::int[]) AS u(id, target_name, pinned_version)
			 WHERE EXISTS (SELECT 1 FROM ins_ver)
			ON CONFLICT (importer_rulebook_id, importer_version, target_name) DO UPDATE
			SET pinned_version = EXCLUDED.pinned_version
		)
		SELECT
			EXISTS (SELECT 1 FROM cur),
			EXISTS (SELECT 1 FROM upd),
			COALESCE(u.id::text, ''),
			COALESCE(u.name, ''),
			COALESCE(u.company_id, ''),
			COALESCE(u.team_id, ''),
			COALESCE(u.description, ''),
			u.content_hash,
			COALESCE(u.latest_version, 0),
			u.live_version,
			COALESCE(u.owner_id, ''),
			COALESCE(u.is_public, false),
			COALESCE(u.sharing, 'private'),
			CASE WHEN u.sharing = 'teams' THEN COALESCE((SELECT array_agg(cs.team_id ORDER BY cs.team_id) FROM rulebook_shares cs WHERE cs.rulebook_id = u.id), '{}'::text[]) ELSE '{}'::text[] END,
			u.deprecated_at,
			u.deprecated_by,
			u.deprecation_message,
			u.deprecation_date_str,
			COALESCE(u.is_deleted, false),
			COALESCE(u.created_at, $5),
			COALESCE(u.updated_at, $5),
			COALESCE(tm.name, ''),
			COALESCE(tm.slug, ''),
			COALESCE(tm.is_default, false),
			COALESCE(tm.deleted_at IS NOT NULL, false)
		FROM (SELECT 1) dummy
		LEFT JOIN upd u ON true
		LEFT JOIN teams tm ON tm.id = u.team_id`,
		params.Description, params.ContentHash, params.LatestVersion, params.LiveVersion, params.UpdatedAt,
		params.RulebookID, params.ExpectedVersion,
		v.ID, v.Version, v.Content, v.Source, v.ContentHash,
		v.CreatedBy, v.Graph, v.ExpectedDurationMs, status, origin,
		v.GitCommit, v.PublishedAt, v.PublishedBy, v.IsDeleted,
		replacePrevLive, impIDs, impTargets, impPinned,
	).Scan(
		&exists, &updated,
		&c.ID, &c.Name, &c.CompanyID, &c.TeamID, &c.Description, &c.ContentHash,
		&c.LatestVersion, &c.LiveVersion, &c.OwnerID, &c.IsPublic, &c.Sharing, &c.SharedTeamIDs,
		&c.DeprecatedAt, &c.DeprecatedBy, &c.DeprecationMessage, &c.DeprecationDate,
		&c.IsDeleted, &c.CreatedAt, &c.UpdatedAt,
		&c.TeamName, &c.TeamSlug, &c.TeamIsDefault, &c.TeamDeleted,
	)
	if err != nil {
		return nil, rulebookErr(err)
	}
	if !updated {
		if exists {
			return nil, fmt.Errorf("concurrent update detected: version mismatch")
		}
		return nil, shderrors.ErrRulebookNotFound
	}
	r.notifyMutate()
	return &c, nil
}

// GetRulebookAndVersionByName loads both a rulebook (with owning team) and a requested version
// (or its live/latest version when version == 0, or latest version when version == -1) in a single SQL JOIN round-trip.
// If the rulebook exists but the version does not, (&c, nil, ErrRulebookNotFound) is returned.
func (r *RulebookRepository) GetRulebookAndVersionByName(ctx context.Context, name, companyID string, version int) (*domain.StoredRulebook, *domain.StoredRulebookVersion, error) {
	var c domain.StoredRulebook
	var v domain.StoredRulebookVersion
	var cvID *string

	err := r.pool.QueryRow(ctx, `
		SELECT
			`+rulebookWithTeamCols+`,
			cv.id::text, COALESCE(cv.version, 0), COALESCE(cv.content, ''), COALESCE(cv.source, ''),
			COALESCE(cv.content_hash, ''), COALESCE(cv.rulebook_id::text, ''), COALESCE(cv.created_by, ''),
			cv.graph, cv.expected_duration_ms, COALESCE(cv.status, ''), COALESCE(cv.origin, ''),
			cv.git_commit, cv.published_at, cv.published_by, COALESCE(cv.is_deleted, false),
			COALESCE(cv.created_at, c.created_at), COALESCE(cv.updated_at, c.updated_at)
		FROM rulebooks c
		LEFT JOIN teams tm ON tm.id = c.team_id
		LEFT JOIN rulebook_versions cv
			ON cv.rulebook_id = c.id
			AND cv.is_deleted = false
			AND cv.version = CASE
				WHEN $3 > 0 THEN $3
				WHEN $3 = -1 THEN c.latest_version
				ELSE COALESCE(c.live_version, c.latest_version)
			END
		WHERE c.name = $1 AND c.company_id = $2 AND c.is_deleted = false`,
		name, companyID, version,
	).Scan(
		&c.ID, &c.Name, &c.CompanyID, &c.TeamID, &c.Description, &c.ContentHash,
		&c.LatestVersion, &c.LiveVersion, &c.OwnerID, &c.IsPublic, &c.Sharing, &c.SharedTeamIDs,
		&c.DeprecatedAt, &c.DeprecatedBy, &c.DeprecationMessage, &c.DeprecationDate,
		&c.IsDeleted, &c.CreatedAt, &c.UpdatedAt,
		&c.TeamName, &c.TeamSlug, &c.TeamIsDefault, &c.TeamDeleted,
		&cvID, &v.Version, &v.Content, &v.Source,
		&v.ContentHash, &v.RulebookID, &v.CreatedBy,
		&v.Graph, &v.ExpectedDurationMs, &v.Status, &v.Origin,
		&v.GitCommit, &v.PublishedAt, &v.PublishedBy, &v.IsDeleted,
		&v.CreatedAt, &v.UpdatedAt,
	)
	if err != nil {
		return nil, nil, rulebookErr(err)
	}
	if cvID == nil {
		return &c, nil, shderrors.ErrRulebookNotFound
	}
	v.ID = *cvID
	return &c, &v, nil
}

// GetRulebookAndVersionByID loads both a rulebook (with owning team) and a requested version
// (or latest version when version == -1) by rulebook ID in a single SQL JOIN round-trip.
func (r *RulebookRepository) GetRulebookAndVersionByID(ctx context.Context, rulebookID string, version int) (*domain.StoredRulebook, *domain.StoredRulebookVersion, error) {
	var c domain.StoredRulebook
	var v domain.StoredRulebookVersion
	var cvID *string

	err := r.pool.QueryRow(ctx, `
		SELECT
			`+rulebookWithTeamCols+`,
			cv.id::text, COALESCE(cv.version, 0), COALESCE(cv.content, ''), COALESCE(cv.source, ''),
			COALESCE(cv.content_hash, ''), COALESCE(cv.rulebook_id::text, ''), COALESCE(cv.created_by, ''),
			cv.graph, cv.expected_duration_ms, COALESCE(cv.status, ''), COALESCE(cv.origin, ''),
			cv.git_commit, cv.published_at, cv.published_by, COALESCE(cv.is_deleted, false),
			COALESCE(cv.created_at, c.created_at), COALESCE(cv.updated_at, c.updated_at)
		FROM rulebooks c
		LEFT JOIN teams tm ON tm.id = c.team_id
		LEFT JOIN rulebook_versions cv
			ON cv.rulebook_id = c.id
			AND cv.is_deleted = false
			AND cv.version = CASE
				WHEN $2 > 0 THEN $2
				WHEN $2 = -1 THEN c.latest_version
				ELSE COALESCE(c.live_version, c.latest_version)
			END
		WHERE c.id = $1::uuid AND c.is_deleted = false`,
		rulebookID, version,
	).Scan(
		&c.ID, &c.Name, &c.CompanyID, &c.TeamID, &c.Description, &c.ContentHash,
		&c.LatestVersion, &c.LiveVersion, &c.OwnerID, &c.IsPublic, &c.Sharing, &c.SharedTeamIDs,
		&c.DeprecatedAt, &c.DeprecatedBy, &c.DeprecationMessage, &c.DeprecationDate,
		&c.IsDeleted, &c.CreatedAt, &c.UpdatedAt,
		&c.TeamName, &c.TeamSlug, &c.TeamIsDefault, &c.TeamDeleted,
		&cvID, &v.Version, &v.Content, &v.Source,
		&v.ContentHash, &v.RulebookID, &v.CreatedBy,
		&v.Graph, &v.ExpectedDurationMs, &v.Status, &v.Origin,
		&v.GitCommit, &v.PublishedAt, &v.PublishedBy, &v.IsDeleted,
		&v.CreatedAt, &v.UpdatedAt,
	)
	if err != nil {
		return nil, nil, rulebookErr(err)
	}
	if cvID == nil {
		return &c, nil, shderrors.ErrRulebookNotFound
	}
	v.ID = *cvID
	return &c, &v, nil
}

func (r *RulebookRepository) GetByNameAndCompany(ctx context.Context, name, companyID string) (*domain.StoredRulebook, error) {
	var c domain.StoredRulebook
	if err := scanRulebookWithTeam(r.pool.QueryRow(ctx,
		`SELECT `+rulebookWithTeamCols+` FROM rulebooks c LEFT JOIN teams tm ON tm.id = c.team_id WHERE c.name=$1 AND c.company_id=$2 AND c.is_deleted=false`,
		name, companyID,
	), &c); err != nil {
		return nil, rulebookErr(err)
	}
	return &c, nil
}

func (r *RulebookRepository) GetByIDAndCompany(ctx context.Context, rulebookID, companyID string) (*domain.StoredRulebook, error) {
	var c domain.StoredRulebook
	if err := scanRulebookWithTeam(r.pool.QueryRow(ctx,
		`SELECT `+rulebookWithTeamCols+` FROM rulebooks c LEFT JOIN teams tm ON tm.id = c.team_id WHERE c.id=$1 AND c.company_id=$2 AND c.is_deleted=false`,
		rulebookID, companyID,
	), &c); err != nil {
		return nil, rulebookErr(err)
	}
	return &c, nil
}

func (r *RulebookRepository) GetByID(ctx context.Context, rulebookID string) (*domain.StoredRulebook, error) {
	var c domain.StoredRulebook
	if err := scanRulebookWithTeam(r.pool.QueryRow(ctx,
		`SELECT `+rulebookWithTeamCols+` FROM rulebooks c LEFT JOIN teams tm ON tm.id = c.team_id WHERE c.id=$1 AND c.is_deleted=false`, rulebookID,
	), &c); err != nil {
		return nil, rulebookErr(err)
	}
	return &c, nil
}

// RulebookWithSelectedVersion aliases domain.RulebookWithSelectedVersion.
type RulebookWithSelectedVersion = domain.RulebookWithSelectedVersion

// ListForFlowGraph loads rulebooks and their selected version's graph in one
// query. The graph already contains the rule metadata, so omit both code blobs.
func (r *RulebookRepository) ListForFlowGraph(ctx context.Context, companyID, rulebookFilter string, includeDrafts bool, limit int) ([]RulebookWithSelectedVersion, error) {
	if limit <= 0 {
		limit = 200
	}
	where := `WHERE c.company_id = $1 AND c.is_deleted = false`
	args := []any{companyID}
	if clause, arg, ok := TeamScopeFromContext(ctx).RulebookReadClause("c", len(args)+1); ok {
		where += " AND " + clause
		args = append(args, arg)
	}
	if rulebookFilter != "" {
		where += fmt.Sprintf(" AND c.name = $%d", len(args)+1)
		args = append(args, rulebookFilter)
	}
	verJoin := `c.live_version`
	if includeDrafts {
		verJoin = `c.latest_version`
	}
	args = append(args, limit)
	query := fmt.Sprintf(`
		SELECT
			c.id, c.name, c.company_id, c.team_id, c.description, c.content_hash,
			c.latest_version, c.live_version, c.owner_id, c.is_public, c.sharing, `+rulebookSharedTeamIDsExpr+`, c.is_deleted,
			c.created_at, c.updated_at,
			cv.id, cv.version, cv.content_hash,
			cv.rulebook_id, cv.created_by, cv.graph, cv.expected_duration_ms,
			cv.status, cv.origin, cv.git_commit, cv.published_at, cv.published_by,
			cv.is_deleted, cv.created_at, cv.updated_at
		FROM rulebooks c
		JOIN rulebook_versions cv
			ON cv.rulebook_id = c.id
			AND cv.version = %s
			AND cv.version > 0
			AND cv.is_deleted = false
		%s
		ORDER BY c.created_at DESC
		LIMIT $%d`,
		verJoin, where, len(args),
	)

	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list rulebooks for flow graph: %w", err)
	}
	defer rows.Close()

	var out []RulebookWithSelectedVersion
	for rows.Next() {
		var item RulebookWithSelectedVersion
		if err := rows.Scan(
			&item.Rulebook.ID, &item.Rulebook.Name, &item.Rulebook.CompanyID, &item.Rulebook.TeamID,
			&item.Rulebook.Description, &item.Rulebook.ContentHash, &item.Rulebook.LatestVersion,
			&item.Rulebook.LiveVersion, &item.Rulebook.OwnerID, &item.Rulebook.IsPublic,
			&item.Rulebook.Sharing, &item.Rulebook.SharedTeamIDs,
			&item.Rulebook.IsDeleted, &item.Rulebook.CreatedAt, &item.Rulebook.UpdatedAt,
			&item.Version.ID, &item.Version.Version,
			&item.Version.ContentHash, &item.Version.RulebookID, &item.Version.CreatedBy,
			&item.Version.Graph, &item.Version.ExpectedDurationMs, &item.Version.Status,
			&item.Version.Origin, &item.Version.GitCommit, &item.Version.PublishedAt,
			&item.Version.PublishedBy, &item.Version.IsDeleted, &item.Version.CreatedAt,
			&item.Version.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan flow graph rulebook+version: %w", err)
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// GetRulebooksAndVersionsBatch loads multiple rulebooks and their requested versions
// (versions[i] > 0 for pinned, versions[i] == 0 for COALESCE(live_version, latest_version),
// versions[i] == -1 for live_version only) in a single UNNEST SQL query.
func (r *RulebookRepository) GetRulebooksAndVersionsBatch(
	ctx context.Context,
	companyID string,
	names []string,
	versions []int,
) (map[string]RulebookWithSelectedVersion, map[string]*domain.StoredRulebook, error) {
	withVer := make(map[string]RulebookWithSelectedVersion, len(names))
	rulebooksByName := make(map[string]*domain.StoredRulebook, len(names))
	if len(names) == 0 {
		return withVer, rulebooksByName, nil
	}
	rows, err := r.pool.Query(ctx, `
		SELECT
			req.req_name,
			req.req_ver,
			c.id::text, c.name, c.company_id, c.team_id, c.description, c.content_hash,
			c.latest_version, c.live_version, c.owner_id, c.is_public, c.sharing, `+rulebookSharedTeamIDsExpr+`, `+rulebookDeprecationCols+`, c.is_deleted,
			c.created_at, c.updated_at,
			COALESCE(tm.name, ''), COALESCE(tm.slug, ''),
			cv.id::text, COALESCE(cv.version, 0), COALESCE(cv.content, ''), COALESCE(cv.source, ''),
			COALESCE(cv.content_hash, ''), COALESCE(cv.rulebook_id::text, ''), COALESCE(cv.created_by, ''),
			cv.graph, cv.expected_duration_ms, COALESCE(cv.status, ''), COALESCE(cv.origin, ''),
			cv.git_commit, cv.published_at, cv.published_by, COALESCE(cv.is_deleted, false),
			COALESCE(cv.created_at, c.created_at), COALESCE(cv.updated_at, c.updated_at)
		FROM unnest($2::text[], $3::int[]) AS req(req_name, req_ver)
		JOIN rulebooks c ON c.company_id = $1 AND c.name = req.req_name AND c.is_deleted = false
		LEFT JOIN teams tm ON tm.id = c.team_id
		LEFT JOIN rulebook_versions cv
			ON cv.rulebook_id = c.id
			AND cv.is_deleted = false
			AND cv.version = CASE
				WHEN req.req_ver > 0 THEN req.req_ver
				WHEN req.req_ver = -1 THEN c.live_version
				ELSE COALESCE(c.live_version, c.latest_version)
			END`,
		companyID, names, versions,
	)
	if err != nil {
		return nil, nil, fmt.Errorf("batch query rulebooks and versions: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			reqName string
			reqVer  int
			item    RulebookWithSelectedVersion
			cvID    *string
		)
		if err := rows.Scan(
			&reqName, &reqVer,
			&item.Rulebook.ID, &item.Rulebook.Name, &item.Rulebook.CompanyID, &item.Rulebook.TeamID,
			&item.Rulebook.Description, &item.Rulebook.ContentHash, &item.Rulebook.LatestVersion,
			&item.Rulebook.LiveVersion, &item.Rulebook.OwnerID, &item.Rulebook.IsPublic,
			&item.Rulebook.Sharing, &item.Rulebook.SharedTeamIDs,
			&item.Rulebook.DeprecatedAt, &item.Rulebook.DeprecatedBy, &item.Rulebook.DeprecationMessage, &item.Rulebook.DeprecationDate,
			&item.Rulebook.IsDeleted, &item.Rulebook.CreatedAt, &item.Rulebook.UpdatedAt,
			&item.Rulebook.TeamName, &item.Rulebook.TeamSlug,
			&cvID, &item.Version.Version, &item.Version.Content, &item.Version.Source,
			&item.Version.ContentHash, &item.Version.RulebookID, &item.Version.CreatedBy,
			&item.Version.Graph, &item.Version.ExpectedDurationMs, &item.Version.Status,
			&item.Version.Origin, &item.Version.GitCommit, &item.Version.PublishedAt,
			&item.Version.PublishedBy, &item.Version.IsDeleted, &item.Version.CreatedAt,
			&item.Version.UpdatedAt,
		); err != nil {
			return nil, nil, fmt.Errorf("scan batch rulebook+version: %w", err)
		}
		cCopy := item.Rulebook
		rulebooksByName[reqName] = &cCopy
		if cvID != nil {
			item.Version.ID = *cvID
			key := fmt.Sprintf("%s@%d", reqName, reqVer)
			withVer[key] = item
		}
	}
	return withVer, rulebooksByName, rows.Err()
}

// SoftDeleteScoped checks rulebook ownership, TeamScope, and active importers
// in a single transaction, refusing with 409 + *domain.RulebookHasImportersError
// while any active importer (live, testing, or draft) references this rulebook.
// Returns (statusCode: 200, 403, 404, 409).
func (r *RulebookRepository) SoftDeleteScoped(ctx context.Context, rulebookID, companyID string) (int, error) {
	// A malformed ID can't match a rulebook, so report it as missing rather than fail the UUID cast.
	if _, err := uuid.Parse(rulebookID); err != nil {
		return 404, nil
	}
	scope := TeamScopeFromContext(ctx)
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return 500, fmt.Errorf("begin soft delete rulebook tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var (
		name   string
		teamID string
	)
	err = tx.QueryRow(ctx, `
		SELECT name, COALESCE(team_id, '')
		  FROM rulebooks
		 WHERE id = $1::uuid AND company_id = $2 AND is_deleted = false
		 FOR UPDATE`,
		rulebookID, companyID,
	).Scan(&name, &teamID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 404, nil
		}
		return 500, rulebookErr(err)
	}
	if !scope.AllowsTeam(teamID) {
		return 403, nil
	}

	importers, err := queryActiveImporters(ctx, tx, companyID, name, domain.ActiveImportersFilter{})
	if err != nil {
		return 500, err
	}
	if len(importers) > 0 {
		return 409, &domain.RulebookHasImportersError{Importers: importers}
	}

	if _, err := tx.Exec(ctx, `
		UPDATE rulebooks
		   SET is_deleted = true, updated_at = NOW()
		 WHERE id = $1::uuid AND is_deleted = false`,
		rulebookID,
	); err != nil {
		return 500, rulebookErr(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 500, fmt.Errorf("commit soft delete rulebook tx: %w", err)
	}
	r.notifyMutate()
	return 200, nil
}

// SoftDeleteVersionScoped checks rulebook ownership, TeamScope, version existence,
// and active importers (any active importer pinning this version, or following live
// when this is the live version) in a single transaction.
// Returns (statusCode: 200, 403, 404, 409).
func (r *RulebookRepository) SoftDeleteVersionScoped(ctx context.Context, rulebookID string, version int, companyID string) (int, string, error) {
	if _, err := uuid.Parse(rulebookID); err != nil {
		return 404, "rulebook_not_found", nil
	}
	scope := TeamScopeFromContext(ctx)
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return 500, "", fmt.Errorf("begin soft delete version tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	name, liveVersion, statusCode, reason, err := lockRulebookForVersionDeleteTx(ctx, tx, rulebookID, companyID, scope)
	if statusCode != 200 {
		return statusCode, reason, err
	}

	verID, verStatus, statusCode, reason, err := lockRulebookVersionForDeleteTx(ctx, tx, rulebookID, version)
	if statusCode != 200 {
		return statusCode, reason, err
	}

	verCopy := version
	importers, err := queryActiveImporters(ctx, tx, companyID, name, domain.ActiveImportersFilter{
		PinnedVersion:        &verCopy,
		IncludeFollowingLive: isVersionLive(liveVersion, version, verStatus),
	})
	if err != nil {
		return 500, "", err
	}
	if len(importers) > 0 {
		return 409, "rulebook_has_importers", &domain.RulebookHasImportersError{Importers: importers}
	}

	if _, err := tx.Exec(ctx, `
		UPDATE rulebook_versions
		   SET is_deleted = true, updated_at = NOW()
		 WHERE id = $1::uuid AND is_deleted = false`,
		verID,
	); err != nil {
		return 500, "", versionErr(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 500, "", fmt.Errorf("commit soft delete version tx: %w", err)
	}
	r.notifyMutate()
	return 200, verID, nil
}

func lockRulebookForVersionDeleteTx(
	ctx context.Context,
	tx pgx.Tx,
	rulebookID, companyID string,
	scope TeamScope,
) (name string, liveVersion *int, statusCode int, reason string, err error) {
	var teamID string
	err = tx.QueryRow(ctx, `
		SELECT name, COALESCE(team_id, ''), live_version
		  FROM rulebooks
		 WHERE id = $1::uuid AND company_id = $2 AND is_deleted = false
		 FOR UPDATE`,
		rulebookID, companyID,
	).Scan(&name, &teamID, &liveVersion)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil, 404, "rulebook_not_found", nil
		}
		return "", nil, 500, "", versionErr(err)
	}
	if !scope.AllowsTeam(teamID) {
		return "", nil, 403, "forbidden", nil
	}
	return name, liveVersion, 200, "", nil
}

func lockRulebookVersionForDeleteTx(
	ctx context.Context,
	tx pgx.Tx,
	rulebookID string,
	version int,
) (verID, verStatus string, statusCode int, reason string, err error) {
	err = tx.QueryRow(ctx, `
		SELECT id::text, status
		  FROM rulebook_versions
		 WHERE rulebook_id = $1::uuid AND version = $2 AND is_deleted = false
		 FOR UPDATE`,
		rulebookID, version,
	).Scan(&verID, &verStatus)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", "", 404, "version_not_found", nil
		}
		return "", "", 500, "", versionErr(err)
	}
	return verID, verStatus, 200, "", nil
}

func isVersionLive(liveVersion *int, version int, verStatus string) bool {
	return (liveVersion != nil && *liveVersion == version) || verStatus == domain.RulebookVersionStatusLive
}

func (r *RulebookRepository) GetAllByCompany(ctx context.Context, companyID string, opts domain.RulebookListOptions) (domain.RulebookListResult, error) {
	query, where, args := buildCompanyRulebooksQuery(ctx, companyID, opts)

	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return domain.RulebookListResult{}, fmt.Errorf("query rulebooks by company: %w", err)
	}
	defer rows.Close()

	var rulebooks []*domain.StoredRulebook
	var total int
	for rows.Next() {
		c, rowTotal, err := scanRulebookWithTeamAndTotal(rows)
		if err != nil {
			return domain.RulebookListResult{}, err
		}
		total = rowTotal
		rulebooks = append(rulebooks, c)
	}
	if err := rows.Err(); err != nil {
		return domain.RulebookListResult{}, fmt.Errorf("iterate rulebooks: %w", err)
	}
	if len(rulebooks) == 0 && opts.Offset > 0 {
		if err := r.pool.QueryRow(ctx, `SELECT COUNT(*) FROM rulebooks c `+where, args...).Scan(&total); err != nil {
			return domain.RulebookListResult{}, fmt.Errorf("count rulebooks by company: %w", err)
		}
	}
	return domain.RulebookListResult{Rulebooks: rulebooks, TotalCount: total}, nil
}

func buildCompanyRulebooksQuery(ctx context.Context, companyID string, opts domain.RulebookListOptions) (query, where string, args []interface{}) {
	where = `WHERE c.company_id=$1 AND c.is_deleted=false`
	args = []interface{}{companyID}

	if clause, arg, ok := TeamScopeFromContext(ctx).RulebookReadClause("c", len(args)+1); ok {
		where += " AND " + clause
		args = append(args, arg)
	}
	if opts.Search != "" {
		where += " AND c.name ILIKE $" + fmt.Sprint(len(args)+1)
		args = append(args, "%"+opts.Search+"%")
	}

	query = `SELECT ` + rulebookWithTeamCols + `, COUNT(*) OVER() AS total_count FROM rulebooks c LEFT JOIN teams tm ON tm.id = c.team_id ` + where + ` ORDER BY c.created_at DESC`
	if opts.Limit > 0 {
		query += fmt.Sprintf(" LIMIT %d", opts.Limit)
	}
	if opts.Offset > 0 {
		query += fmt.Sprintf(" OFFSET %d", opts.Offset)
	}
	return query, where, args
}

func scanRulebookWithTeamAndTotal(rows pgx.Rows) (*domain.StoredRulebook, int, error) {
	var c domain.StoredRulebook
	var total int
	if err := rows.Scan(
		&c.ID, &c.Name, &c.CompanyID, &c.TeamID, &c.Description, &c.ContentHash,
		&c.LatestVersion, &c.LiveVersion, &c.OwnerID, &c.IsPublic, &c.Sharing, &c.SharedTeamIDs,
		&c.DeprecatedAt, &c.DeprecatedBy, &c.DeprecationMessage, &c.DeprecationDate,
		&c.IsDeleted, &c.CreatedAt, &c.UpdatedAt,
		&c.TeamName, &c.TeamSlug, &c.TeamIsDefault, &c.TeamDeleted,
		&total,
	); err != nil {
		return nil, 0, fmt.Errorf("scan rulebook: %w", err)
	}
	return &c, total, nil
}

// SetVersionStatus transitions a version's lifecycle status, marks any previous live version
// as 'replaced' when setLive is true, and advances rulebooks.live_version in a single CTE.
func (r *RulebookRepository) SetVersionStatus(
	ctx context.Context,
	rulebookID string,
	version int,
	status string,
	publishedBy *string,
	publishedAt *time.Time,
	setLive bool,
) (*domain.StoredRulebook, *domain.StoredRulebookVersion, error) {
	return r.SetVersionStatusWithGraph(ctx, rulebookID, version, status, publishedBy, publishedAt, setLive, nil)
}

// SetVersionStatusWithGraph transitions a version's lifecycle status and optionally
// replaces rulebook_versions.graph atomically in the same CTE (used when publishing
// pins profile dependency versions onto the version's graph metadata).
func (r *RulebookRepository) SetVersionStatusWithGraph(
	ctx context.Context,
	rulebookID string,
	version int,
	status string,
	publishedBy *string,
	publishedAt *time.Time,
	setLive bool,
	graph json.RawMessage,
) (*domain.StoredRulebook, *domain.StoredRulebookVersion, error) {
	now := time.Now()
	var c domain.StoredRulebook
	var v domain.StoredRulebookVersion
	var graphParam *string
	if len(graph) > 0 {
		s := string(graph)
		graphParam = &s
	}

	var query string
	if setLive {
		query = `
			WITH upd_ver AS (
				UPDATE rulebook_versions
				SET status=$1, published_by=COALESCE($2, published_by), published_at=COALESCE($3, published_at),
				    graph=COALESCE($7::jsonb, graph), updated_at=$4
				WHERE rulebook_id=$5 AND version=$6 AND is_deleted=false
				RETURNING ` + versionCols + `
			),
			rep_prev AS (
				UPDATE rulebook_versions
				SET status='replaced', updated_at=$4
				WHERE EXISTS (SELECT 1 FROM upd_ver)
				  AND rulebook_id=$5
				  AND status='live'
				  AND version<>$6
				  AND is_deleted=false
			),
			upd_con AS (
				UPDATE rulebooks
				SET live_version=$6, updated_at=$4
				WHERE id=$5 AND is_deleted=false AND EXISTS (SELECT 1 FROM upd_ver)
				RETURNING ` + rulebookCols + `, deprecated_at, deprecated_by, deprecation_message, to_char(deprecation_date, 'YYYY-MM-DD') AS deprecation_date_str
			)
			SELECT
				c.id, c.name, c.company_id, c.team_id, c.description, c.content_hash,
				c.latest_version, c.live_version, c.owner_id, c.is_public, c.sharing, ` + rulebookSharedTeamIDsExpr + `,
				c.deprecated_at, c.deprecated_by, c.deprecation_message, c.deprecation_date_str, c.is_deleted,
				c.created_at, c.updated_at,
				v.id, v.version, v.content, v.source, v.content_hash,
				v.rulebook_id, v.created_by, v.graph, v.expected_duration_ms,
				v.status, v.origin, v.git_commit, v.published_at, v.published_by,
				v.is_deleted, v.created_at, v.updated_at
			FROM upd_con c, upd_ver v`
	} else {
		query = `
			WITH upd_ver AS (
				UPDATE rulebook_versions
				SET status=$1, published_by=COALESCE($2, published_by), published_at=COALESCE($3, published_at),
				    graph=COALESCE($7::jsonb, graph), updated_at=$4
				WHERE rulebook_id=$5 AND version=$6 AND is_deleted=false
				RETURNING ` + versionCols + `
			)
			SELECT
				c.id, c.name, c.company_id, c.team_id, c.description, c.content_hash,
				c.latest_version, c.live_version, c.owner_id, c.is_public, c.sharing, ` + rulebookSharedTeamIDsExpr + `,
				` + rulebookDeprecationCols + `, c.is_deleted,
				c.created_at, c.updated_at,
				v.id, v.version, v.content, v.source, v.content_hash,
				v.rulebook_id, v.created_by, v.graph, v.expected_duration_ms,
				v.status, v.origin, v.git_commit, v.published_at, v.published_by,
				v.is_deleted, v.created_at, v.updated_at
			FROM rulebooks c, upd_ver v
			WHERE c.id=$5 AND c.is_deleted=false`
	}

	err := r.pool.QueryRow(ctx, query, status, publishedBy, publishedAt, now, rulebookID, version, graphParam).Scan(
		&c.ID, &c.Name, &c.CompanyID, &c.TeamID, &c.Description, &c.ContentHash,
		&c.LatestVersion, &c.LiveVersion, &c.OwnerID, &c.IsPublic, &c.Sharing, &c.SharedTeamIDs,
		&c.DeprecatedAt, &c.DeprecatedBy, &c.DeprecationMessage, &c.DeprecationDate,
		&c.IsDeleted, &c.CreatedAt, &c.UpdatedAt,
		&v.ID, &v.Version, &v.Content, &v.Source, &v.ContentHash,
		&v.RulebookID, &v.CreatedBy, &v.Graph, &v.ExpectedDurationMs,
		&v.Status, &v.Origin, &v.GitCommit, &v.PublishedAt, &v.PublishedBy,
		&v.IsDeleted, &v.CreatedAt, &v.UpdatedAt,
	)
	if err != nil {
		return nil, nil, versionErr(err)
	}
	r.notifyMutate()
	return &c, &v, nil
}

// GetImporters returns all active rulebooks in the company visible to the caller's TeamScope
// whose live (or latest) version imports targetName, separated into latest-followers and
// version-pinned importers, plus the count of importers hidden by team visibility.
// The owning team of targetName (and admins) see every importer by name with its team;
// other callers only see their own team's importers and a hidden count for other teams.
func (r *RulebookRepository) GetImporters(ctx context.Context, companyID, targetName string) (*domain.RulebookReach, error) {
	scope := TeamScopeFromContext(ctx)
	teamIDs := scope.TeamIDs
	if teamIDs == nil {
		teamIDs = []string{}
	}
	rows, err := r.pool.Query(ctx, `
		WITH target_owner AS (
			SELECT COALESCE(team_id, '') AS team_id
			  FROM rulebooks
			 WHERE company_id = $1 AND name = $2 AND is_deleted = false
			 LIMIT 1
		),
		all_imp AS (
			SELECT c.name,
			       cv.version,
			       cv.status,
			       ri.pinned_version,
			       COALESCE(c.team_id, '') AS team_id,
			       COALESCE(itm.name, '') AS team_name,
			       COALESCE(itm.slug, '') AS team_slug,
			       COALESCE(itm.is_default, false) AS team_is_default,
			       (itm.deleted_at IS NOT NULL) AS team_deleted,
			       ($3::boolean
			         OR EXISTS (SELECT 1 FROM target_owner _to WHERE _to.team_id = ANY($4::text[]))
			         OR COALESCE(c.team_id, '') = ANY($4::text[])) AS visible
			FROM rulebook_imports ri
			JOIN rulebooks c ON c.id = ri.importer_rulebook_id AND c.is_deleted = false
			JOIN rulebook_versions cv ON cv.rulebook_id = c.id
				AND cv.version = COALESCE(c.live_version, c.latest_version)
				AND cv.is_deleted = false
				AND ri.importer_version = cv.version
			LEFT JOIN teams itm ON itm.id = c.team_id
			WHERE ri.company_id = $1 AND ri.target_name = $2
		),
		hidden_cnt AS (
			SELECT COUNT(*)::int AS cnt FROM all_imp WHERE NOT visible
		)
		SELECT COALESCE(v.name, ''),
		       COALESCE(v.version, 0),
		       COALESCE(v.status, ''),
		       v.pinned_version,
		       COALESCE(v.team_id, ''),
		       COALESCE(v.team_name, ''),
		       COALESCE(v.team_slug, ''),
		       COALESCE(v.team_is_default, false),
		       COALESCE(v.team_deleted, false),
		       (v.name IS NOT NULL) AS has_row,
		       hc.cnt
		FROM hidden_cnt hc
		LEFT JOIN (SELECT * FROM all_imp WHERE visible ORDER BY name ASC) v ON true`,
		companyID, targetName, scope.All, teamIDs,
	)
	if err != nil {
		return nil, fmt.Errorf("query rulebook importers: %w", err)
	}
	defer rows.Close()

	reach := &domain.RulebookReach{
		FollowingLatest: []domain.RulebookImporter{},
		Pinned:          []domain.RulebookImporter{},
	}
	for rows.Next() {
		var imp domain.RulebookImporter
		var hasRow bool
		var hidden int
		if err := rows.Scan(
			&imp.Name, &imp.Version, &imp.Status, &imp.PinnedVersion,
			&imp.TeamID, &imp.TeamName, &imp.TeamSlug, &imp.TeamIsDefault, &imp.TeamDeleted,
			&hasRow, &hidden,
		); err != nil {
			return nil, fmt.Errorf("scan rulebook importer: %w", err)
		}
		reach.HiddenImporters = hidden
		if !hasRow {
			continue
		}
		if imp.PinnedVersion == nil {
			reach.FollowingLatest = append(reach.FollowingLatest, imp)
		} else {
			reach.Pinned = append(reach.Pinned, imp)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate rulebook importers: %w", err)
	}
	return reach, nil
}

// GetRulebookReachByName verifies target rulebook existence (returning the target Rulebook)
// AND loads visible importers + hidden importer count in a single SQL CTE round-trip.
// The owning team and admins see every importer by name with its team.
func (r *RulebookRepository) GetRulebookReachByName(ctx context.Context, companyID, targetName string) (*domain.StoredRulebook, *domain.RulebookReach, error) {
	scope := TeamScopeFromContext(ctx)
	teamIDs := scope.TeamIDs
	if teamIDs == nil {
		teamIDs = []string{}
	}
	rows, err := r.pool.Query(ctx, `
		WITH target AS (
			SELECT c.id, c.name, c.company_id, c.team_id, c.description, c.content_hash,
			       c.latest_version, c.live_version, c.owner_id, c.is_public, c.sharing, `+rulebookSharedTeamIDsExpr+` AS shared_team_ids,
			       c.deprecated_at, c.deprecated_by, c.deprecation_message, to_char(c.deprecation_date, 'YYYY-MM-DD') AS deprecation_date_str,
			       c.is_deleted, c.created_at, c.updated_at,
			       COALESCE(tm.name, '') AS team_name, COALESCE(tm.slug, '') AS team_slug,
			       COALESCE(tm.is_default, false) AS team_is_default, (tm.deleted_at IS NOT NULL) AS team_deleted
			FROM rulebooks c
			LEFT JOIN teams tm ON tm.id = c.team_id
			WHERE c.name = $2 AND c.company_id = $1 AND c.is_deleted = false
		),
		all_imp AS (
			SELECT ic.name,
			       cv.version,
			       cv.status,
			       ri.pinned_version,
			       COALESCE(ic.team_id, '') AS team_id,
			       COALESCE(itm.name, '') AS team_name,
			       COALESCE(itm.slug, '') AS team_slug,
			       COALESCE(itm.is_default, false) AS team_is_default,
			       (itm.deleted_at IS NOT NULL) AS team_deleted,
			       ($3::boolean OR COALESCE(t.team_id, '') = ANY($4::text[]) OR COALESCE(ic.team_id, '') = ANY($4::text[])) AS visible
			FROM target t
			JOIN rulebook_imports ri ON ri.company_id = $1 AND ri.target_name = t.name
			JOIN rulebooks ic ON ic.id = ri.importer_rulebook_id AND ic.is_deleted = false
			JOIN rulebook_versions cv ON cv.rulebook_id = ic.id
				AND cv.version = COALESCE(ic.live_version, ic.latest_version)
				AND cv.is_deleted = false
				AND ri.importer_version = cv.version
			LEFT JOIN teams itm ON itm.id = ic.team_id
		),
		hidden_cnt AS (
			SELECT COUNT(*)::int AS cnt FROM all_imp WHERE NOT visible
		)
		SELECT
			t.id, t.name, t.company_id, t.team_id, t.description, t.content_hash,
			t.latest_version, t.live_version, t.owner_id, t.is_public, t.sharing, t.shared_team_ids,
			t.deprecated_at, t.deprecated_by, t.deprecation_message, t.deprecation_date_str,
			t.is_deleted, t.created_at, t.updated_at,
			t.team_name, t.team_slug, t.team_is_default, t.team_deleted,
			COALESCE(v.name, ''), COALESCE(v.version, 0), COALESCE(v.status, ''),
			v.pinned_version,
			COALESCE(v.team_id, ''), COALESCE(v.team_name, ''), COALESCE(v.team_slug, ''),
			COALESCE(v.team_is_default, false), COALESCE(v.team_deleted, false),
			(v.name IS NOT NULL) AS has_imp, hc.cnt
		FROM target t
		CROSS JOIN hidden_cnt hc
		LEFT JOIN (SELECT * FROM all_imp WHERE visible ORDER BY name ASC) v ON true`,
		companyID, targetName, scope.All, teamIDs,
	)
	if err != nil {
		return nil, nil, fmt.Errorf("query rulebook reach by name: %w", err)
	}
	defer rows.Close()

	var target *domain.StoredRulebook
	reach := &domain.RulebookReach{
		FollowingLatest: []domain.RulebookImporter{},
		Pinned:          []domain.RulebookImporter{},
	}
	for rows.Next() {
		var c domain.StoredRulebook
		var imp domain.RulebookImporter
		var hasImp bool
		var hidden int
		if err := rows.Scan(
			&c.ID, &c.Name, &c.CompanyID, &c.TeamID, &c.Description, &c.ContentHash,
			&c.LatestVersion, &c.LiveVersion, &c.OwnerID, &c.IsPublic, &c.Sharing, &c.SharedTeamIDs,
			&c.DeprecatedAt, &c.DeprecatedBy, &c.DeprecationMessage, &c.DeprecationDate,
			&c.IsDeleted, &c.CreatedAt, &c.UpdatedAt,
			&c.TeamName, &c.TeamSlug, &c.TeamIsDefault, &c.TeamDeleted,
			&imp.Name, &imp.Version, &imp.Status, &imp.PinnedVersion,
			&imp.TeamID, &imp.TeamName, &imp.TeamSlug, &imp.TeamIsDefault, &imp.TeamDeleted,
			&hasImp, &hidden,
		); err != nil {
			return nil, nil, fmt.Errorf("scan rulebook reach by name: %w", err)
		}
		if target == nil {
			cCopy := c
			target = &cCopy
		}
		reach.HiddenImporters = hidden
		if !hasImp {
			continue
		}
		if imp.PinnedVersion == nil {
			reach.FollowingLatest = append(reach.FollowingLatest, imp)
		} else {
			reach.Pinned = append(reach.Pinned, imp)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("iterate rulebook reach by name: %w", err)
	}
	if target == nil {
		return nil, nil, shderrors.ErrRulebookNotFound
	}
	return target, reach, nil
}

// GetRulebookWithAllVersions loads a rulebook (with owning team), all of its non-deleted versions,
// and optionally its importer reach in a single SQL query round-trip.
func (r *RulebookRepository) GetRulebookWithAllVersions(
	ctx context.Context,
	companyID string,
	rulebookID, name *string,
	includeReach bool,
) (*domain.StoredRulebook, []*domain.StoredRulebookVersion, *domain.RulebookReach, error) {
	scope := TeamScopeFromContext(ctx)
	teamIDs := scope.TeamIDs
	if teamIDs == nil {
		teamIDs = []string{}
	}

	targetWhere, targetArg, ok := resolveRulebookLookupTarget(rulebookID, name)
	if !ok {
		return nil, nil, nil, shderrors.ErrRulebookNotFound
	}

	var (
		c            domain.StoredRulebook
		reachRaw     []byte
		hiddenCount  int
		versionsJSON []byte
	)
	err := r.pool.QueryRow(ctx, `
		WITH target AS (
			SELECT
				c.id, c.name, c.company_id, c.team_id, c.description, c.content_hash,
				c.latest_version, c.live_version, c.owner_id, c.is_public, c.sharing, `+rulebookSharedTeamIDsExpr+` AS shared_team_ids,
				c.deprecated_at, c.deprecated_by, c.deprecation_message, to_char(c.deprecation_date, 'YYYY-MM-DD') AS deprecation_date_str,
				c.is_deleted, c.created_at, c.updated_at,
				COALESCE(tm.name, '') AS team_name, COALESCE(tm.slug, '') AS team_slug,
				COALESCE(tm.is_default, false) AS team_is_default, (tm.deleted_at IS NOT NULL) AS team_deleted
			FROM rulebooks c
			LEFT JOIN teams tm ON tm.id = c.team_id
			WHERE `+targetWhere+`
		),
		all_imp AS (
			SELECT ic.name,
			       cv.version,
			       cv.status,
			       ri.pinned_version,
			       COALESCE(ic.team_id, '') AS team_id,
			       COALESCE(itm.name, '') AS team_name,
			       COALESCE(itm.slug, '') AS team_slug,
			       COALESCE(itm.is_default, false) AS team_is_default,
			       (itm.deleted_at IS NOT NULL) AS team_deleted,
			       ($3::boolean OR COALESCE(t.team_id, '') = ANY($4::text[]) OR COALESCE(ic.team_id, '') = ANY($4::text[])) AS visible
			FROM target t
			JOIN rulebook_imports ri ON $5::boolean AND ri.company_id = $1 AND ri.target_name = t.name
			JOIN rulebooks ic ON ic.id = ri.importer_rulebook_id AND ic.is_deleted = false
			JOIN rulebook_versions cv ON cv.rulebook_id = ic.id
				AND cv.version = COALESCE(ic.live_version, ic.latest_version)
				AND cv.is_deleted = false
				AND ri.importer_version = cv.version
			LEFT JOIN teams itm ON itm.id = ic.team_id
		)
		SELECT
			t.id::text, t.name, t.company_id, t.team_id, t.description, t.content_hash,
			t.latest_version, t.live_version, t.owner_id, t.is_public, t.sharing, t.shared_team_ids,
			t.deprecated_at, t.deprecated_by, t.deprecation_message, t.deprecation_date_str,
			t.is_deleted, t.created_at, t.updated_at,
			t.team_name, t.team_slug, t.team_is_default, t.team_deleted,
			COALESCE((
				SELECT jsonb_agg(jsonb_build_object(
					'id', cv.id::text,
					'version', cv.version,
					'content', cv.content,
					'source', cv.source,
					'content_hash', cv.content_hash,
					'rulebook_id', cv.rulebook_id::text,
					'created_by', cv.created_by,
					'graph', cv.graph,
					'expected_duration_ms', cv.expected_duration_ms,
					'status', cv.status,
					'origin', cv.origin,
					'git_commit', cv.git_commit,
					'published_at', (cv.published_at AT TIME ZONE 'UTC'),
					'published_by', cv.published_by,
					'is_deleted', cv.is_deleted,
					'created_at', (cv.created_at AT TIME ZONE 'UTC'),
					'updated_at', (cv.updated_at AT TIME ZONE 'UTC')
				) ORDER BY cv.version DESC)
				FROM rulebook_versions cv
				WHERE cv.rulebook_id = t.id AND cv.is_deleted = false
			), '[]'::jsonb),
			COALESCE((
				SELECT jsonb_agg(jsonb_build_object(
					'name', ai.name,
					'version', ai.version,
					'status', ai.status,
					'pinned_version', ai.pinned_version,
					'team_id', ai.team_id,
					'team_name', ai.team_name,
					'team_slug', ai.team_slug,
					'team_is_default', ai.team_is_default,
					'team_deleted', ai.team_deleted
				) ORDER BY ai.name ASC)
				FROM all_imp ai
				WHERE ai.visible
			), '[]'::jsonb),
			COALESCE((SELECT COUNT(*)::int FROM all_imp ai WHERE NOT ai.visible), 0)
		FROM target t`,
		companyID, targetArg, scope.All, teamIDs, includeReach,
	).Scan(
		&c.ID, &c.Name, &c.CompanyID, &c.TeamID, &c.Description, &c.ContentHash,
		&c.LatestVersion, &c.LiveVersion, &c.OwnerID, &c.IsPublic, &c.Sharing, &c.SharedTeamIDs,
		&c.DeprecatedAt, &c.DeprecatedBy, &c.DeprecationMessage, &c.DeprecationDate,
		&c.IsDeleted, &c.CreatedAt, &c.UpdatedAt,
		&c.TeamName, &c.TeamSlug, &c.TeamIsDefault, &c.TeamDeleted,
		&versionsJSON, &reachRaw, &hiddenCount,
	)
	if err != nil {
		return nil, nil, nil, rulebookErr(err)
	}

	versions, err := decodeEncodedRulebookVersions(versionsJSON)
	if err != nil {
		return nil, nil, nil, err
	}

	var reach *domain.RulebookReach
	if includeReach {
		reach = decodeEncodedRulebookReach(reachRaw, hiddenCount)
	}

	return &c, versions, reach, nil
}

func resolveRulebookLookupTarget(rulebookID, name *string) (targetWhere, targetArg string, ok bool) {
	if rulebookID != nil && strings.TrimSpace(*rulebookID) != "" {
		return `c.id = $2::uuid AND c.is_deleted = false`, strings.TrimSpace(*rulebookID), true
	}
	if name != nil && strings.TrimSpace(*name) != "" {
		return `c.name = $2 AND c.company_id = $1 AND c.is_deleted = false`, strings.TrimSpace(*name), true
	}
	return "", "", false
}

func decodeEncodedRulebookVersions(versionsJSON []byte) ([]*domain.StoredRulebookVersion, error) {
	type encodedVer struct {
		ID                 string          `json:"id"`
		Version            int             `json:"version"`
		Content            string          `json:"content"`
		Source             string          `json:"source"`
		ContentHash        string          `json:"content_hash"`
		RulebookID         string          `json:"rulebook_id"`
		CreatedBy          string          `json:"created_by"`
		Graph              json.RawMessage `json:"graph"`
		ExpectedDurationMs *int64          `json:"expected_duration_ms"`
		Status             string          `json:"status"`
		Origin             string          `json:"origin"`
		GitCommit          *string         `json:"git_commit"`
		PublishedAt        *time.Time      `json:"published_at"`
		PublishedBy        *string         `json:"published_by"`
		IsDeleted          bool            `json:"is_deleted"`
		CreatedAt          time.Time       `json:"created_at"`
		UpdatedAt          time.Time       `json:"updated_at"`
	}
	var rawVers []encodedVer
	if len(versionsJSON) > 0 {
		if err := json.Unmarshal(versionsJSON, &rawVers); err != nil {
			return nil, fmt.Errorf("decode rulebook versions: %w", err)
		}
	}
	versions := make([]*domain.StoredRulebookVersion, 0, len(rawVers))
	for _, rv := range rawVers {
		versions = append(versions, &domain.StoredRulebookVersion{
			ID:                 rv.ID,
			Version:            rv.Version,
			Content:            rv.Content,
			Source:             rv.Source,
			ContentHash:        rv.ContentHash,
			RulebookID:         rv.RulebookID,
			CreatedBy:          rv.CreatedBy,
			Graph:              rv.Graph,
			ExpectedDurationMs: rv.ExpectedDurationMs,
			Status:             rv.Status,
			Origin:             rv.Origin,
			GitCommit:          rv.GitCommit,
			PublishedAt:        rv.PublishedAt,
			PublishedBy:        rv.PublishedBy,
			IsDeleted:          rv.IsDeleted,
			CreatedAt:          rv.CreatedAt,
			UpdatedAt:          rv.UpdatedAt,
		})
	}
	return versions, nil
}

func decodeEncodedRulebookReach(reachRaw []byte, hiddenCount int) *domain.RulebookReach {
	reach := &domain.RulebookReach{
		FollowingLatest: []domain.RulebookImporter{},
		Pinned:          []domain.RulebookImporter{},
		HiddenImporters: hiddenCount,
	}
	type encodedImp struct {
		Name          string `json:"name"`
		Version       int    `json:"version"`
		Status        string `json:"status"`
		PinnedVersion *int   `json:"pinned_version"`
		TeamID        string `json:"team_id"`
		TeamName      string `json:"team_name"`
		TeamSlug      string `json:"team_slug"`
		TeamIsDefault bool   `json:"team_is_default"`
		TeamDeleted   bool   `json:"team_deleted"`
	}
	var rawImps []encodedImp
	if len(reachRaw) > 0 {
		_ = json.Unmarshal(reachRaw, &rawImps)
	}
	for _, ri := range rawImps {
		imp := domain.RulebookImporter{
			Name:          ri.Name,
			Version:       ri.Version,
			Status:        ri.Status,
			PinnedVersion: ri.PinnedVersion,
			TeamID:        ri.TeamID,
			TeamName:      ri.TeamName,
			TeamSlug:      ri.TeamSlug,
			TeamIsDefault: ri.TeamIsDefault,
			TeamDeleted:   ri.TeamDeleted,
		}
		if ri.PinnedVersion == nil {
			reach.FollowingLatest = append(reach.FollowingLatest, imp)
		} else {
			reach.Pinned = append(reach.Pinned, imp)
		}
	}
	return reach
}

func (r *RulebookRepository) GetVersionsPage(ctx context.Context, rulebookID string, limit, offset int) ([]*domain.StoredRulebookVersion, int, error) {
	query := `SELECT ` + versionCols + `, COUNT(*) OVER() AS total_count FROM rulebook_versions WHERE rulebook_id=$1 AND is_deleted=false ORDER BY version DESC`
	args := []any{rulebookID}
	if limit > 0 {
		query += fmt.Sprintf(" LIMIT $%d", len(args)+1)
		args = append(args, limit)
	}
	if offset > 0 {
		query += fmt.Sprintf(" OFFSET $%d", len(args)+1)
		args = append(args, offset)
	}

	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("query rulebook versions page: %w", err)
	}
	defer rows.Close()

	var versions []*domain.StoredRulebookVersion
	var total int
	for rows.Next() {
		var v domain.StoredRulebookVersion
		if err := rows.Scan(
			&v.ID, &v.Version, &v.Content, &v.Source, &v.ContentHash,
			&v.RulebookID, &v.CreatedBy, &v.Graph, &v.ExpectedDurationMs,
			&v.Status, &v.Origin, &v.GitCommit, &v.PublishedAt, &v.PublishedBy,
			&v.IsDeleted, &v.CreatedAt, &v.UpdatedAt, &total,
		); err != nil {
			return nil, 0, fmt.Errorf("scan rulebook version: %w", err)
		}
		versions = append(versions, &v)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("iterate versions: %w", err)
	}
	if len(versions) == 0 && offset > 0 {
		if err := r.pool.QueryRow(ctx,
			`SELECT COUNT(*) FROM rulebook_versions WHERE rulebook_id=$1 AND is_deleted=false`,
			rulebookID,
		).Scan(&total); err != nil {
			return nil, 0, fmt.Errorf("count rulebook versions: %w", err)
		}
	}
	return versions, total, nil
}

type pgQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func queryActiveImporters(
	ctx context.Context,
	q pgQuerier,
	companyID, targetName string,
	filter domain.ActiveImportersFilter,
) ([]domain.RulebookImporter, error) {
	where := `WHERE ri.company_id = $1 AND ri.target_name = $2`
	args := []any{companyID, targetName}

	if len(filter.OnlyTeamIDs) > 0 {
		where += fmt.Sprintf(" AND COALESCE(ic.team_id, '') = ANY($%d::text[])", len(args)+1)
		args = append(args, filter.OnlyTeamIDs)
	}
	if len(filter.ExcludeTeamIDs) > 0 {
		where += fmt.Sprintf(" AND NOT (COALESCE(ic.team_id, '') = ANY($%d::text[]))", len(args)+1)
		args = append(args, filter.ExcludeTeamIDs)
	}
	if filter.PinnedVersion != nil {
		if filter.IncludeFollowingLive {
			where += fmt.Sprintf(" AND (ri.pinned_version = $%d OR ri.pinned_version IS NULL)", len(args)+1)
		} else {
			where += fmt.Sprintf(" AND ri.pinned_version = $%d", len(args)+1)
		}
		args = append(args, *filter.PinnedVersion)
	} else if filter.IncludeFollowingLive {
		where += " AND ri.pinned_version IS NULL"
	}

	query := `
		SELECT
			ic.name,
			cv.version,
			cv.status,
			ri.pinned_version,
			COALESCE(ic.team_id, ''),
			COALESCE(tm.name, ''),
			COALESCE(tm.slug, ''),
			COALESCE(tm.is_default, false),
			(tm.deleted_at IS NOT NULL)
		FROM rulebook_imports ri
		JOIN rulebooks ic ON ic.id = ri.importer_rulebook_id AND ic.is_deleted = false
		JOIN rulebook_versions cv ON cv.rulebook_id = ic.id
			AND cv.version = ri.importer_version
			AND cv.is_deleted = false
			AND cv.status IN ('live', 'testing', 'draft')
		LEFT JOIN teams tm ON tm.id = ic.team_id
		` + where + `
		ORDER BY ic.name ASC, cv.version DESC`

	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query active rulebook importers: %w", err)
	}
	defer rows.Close()

	out := []domain.RulebookImporter{}
	for rows.Next() {
		var imp domain.RulebookImporter
		if err := rows.Scan(
			&imp.Name, &imp.Version, &imp.Status, &imp.PinnedVersion,
			&imp.TeamID, &imp.TeamName, &imp.TeamSlug, &imp.TeamIsDefault, &imp.TeamDeleted,
		); err != nil {
			return nil, fmt.Errorf("scan active rulebook importer: %w", err)
		}
		out = append(out, imp)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate active rulebook importers: %w", err)
	}
	return out, nil
}

// ActiveImporters returns all active (live, testing, or draft) importer versions
// referencing targetName in companyID, optionally filtered by team or version.
func (r *RulebookRepository) ActiveImporters(
	ctx context.Context,
	companyID, targetName string,
	filter domain.ActiveImportersFilter,
) ([]domain.RulebookImporter, error) {
	return queryActiveImporters(ctx, r.pool, companyID, targetName, filter)
}

// GetRulebookSharing returns the lightweight sharing state for a rulebook,
// used to populate the thread-start sharing cache without loading version blobs.
func (r *RulebookRepository) GetRulebookSharing(ctx context.Context, companyID, name string) (domain.RulebookSharingState, error) {
	var st domain.RulebookSharingState
	err := r.pool.QueryRow(ctx, `
		SELECT
			COALESCE(c.team_id, ''),
			COALESCE(tm.name, ''),
			COALESCE(tm.slug, ''),
			c.sharing,
			`+rulebookSharedTeamIDsExpr+`
		FROM rulebooks c
		LEFT JOIN teams tm ON tm.id = c.team_id
		WHERE c.company_id = $1 AND c.name = $2 AND c.is_deleted = false`,
		companyID, name,
	).Scan(&st.TeamID, &st.TeamName, &st.TeamSlug, &st.Sharing, &st.SharedTeamIDs)
	if err != nil {
		return domain.RulebookSharingState{}, rulebookErr(err)
	}
	return st, nil
}

// UpdateRulebookSharing atomically updates a rulebook's sharing mode and explicit team shares,
// returning the updated rulebook and any active importers that lose access because of the change.
func (r *RulebookRepository) UpdateRulebookSharing(
	ctx context.Context,
	companyID, rulebookID, sharing string,
	teamIDs []string,
	actorID string,
) (*domain.StoredRulebook, []domain.RulebookImporter, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("begin update rulebook sharing tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var c domain.StoredRulebook
	err = tx.QueryRow(ctx, `
		SELECT `+rulebookWithTeamCols+`
		  FROM rulebooks c
		  LEFT JOIN teams tm ON tm.id = c.team_id
		 WHERE c.id = $1::uuid AND c.company_id = $2 AND c.is_deleted = false
		 FOR UPDATE OF c`,
		rulebookID, companyID,
	).Scan(
		&c.ID, &c.Name, &c.CompanyID, &c.TeamID, &c.Description, &c.ContentHash,
		&c.LatestVersion, &c.LiveVersion, &c.OwnerID, &c.IsPublic, &c.Sharing, &c.SharedTeamIDs,
		&c.DeprecatedAt, &c.DeprecatedBy, &c.DeprecationMessage, &c.DeprecationDate,
		&c.IsDeleted, &c.CreatedAt, &c.UpdatedAt,
		&c.TeamName, &c.TeamSlug, &c.TeamIsDefault, &c.TeamDeleted,
	)
	if err != nil {
		return nil, nil, rulebookErr(err)
	}
	oldState := domain.RulebookSharingState{
		TeamID:        c.TeamID,
		Sharing:       c.EffectiveSharing(),
		SharedTeamIDs: append([]string(nil), c.SharedTeamIDs...),
	}
	cleanedTeams := cleanSharedTeamIDs(sharing, c.TeamID, teamIDs)

	now := time.Now()
	if err := replaceRulebookSharesTx(ctx, tx, rulebookID, sharing, actorID, cleanedTeams, now); err != nil {
		return nil, nil, err
	}

	allActive, err := queryActiveImporters(ctx, tx, companyID, c.Name, domain.ActiveImportersFilter{})
	if err != nil {
		return nil, nil, err
	}
	newState := domain.RulebookSharingState{
		TeamID:        c.TeamID,
		Sharing:       sharing,
		SharedTeamIDs: cleanedTeams,
	}
	affected := filterAffectedImporters(allActive, oldState, newState)

	if err := tx.Commit(ctx); err != nil {
		return nil, nil, fmt.Errorf("commit update rulebook sharing tx: %w", err)
	}
	c.Sharing = sharing
	if cleanedTeams == nil {
		cleanedTeams = []string{}
	}
	c.SharedTeamIDs = cleanedTeams
	c.UpdatedAt = now
	r.notifyMutate()
	return &c, affected, nil
}

func cleanSharedTeamIDs(sharing, ownerTeamID string, teamIDs []string) []string {
	if sharing != domain.RulebookSharingTeams {
		return nil
	}
	var cleaned []string
	seen := make(map[string]struct{}, len(teamIDs))
	for _, tid := range teamIDs {
		tid = strings.TrimSpace(tid)
		if tid == "" || tid == ownerTeamID {
			continue
		}
		if _, ok := seen[tid]; ok {
			continue
		}
		seen[tid] = struct{}{}
		cleaned = append(cleaned, tid)
	}
	return cleaned
}

func replaceRulebookSharesTx(
	ctx context.Context,
	tx pgx.Tx,
	rulebookID, sharing, actorID string,
	cleanedTeams []string,
	now time.Time,
) error {
	if _, err := tx.Exec(ctx, `
		UPDATE rulebooks
		   SET sharing = $2, updated_at = $3
		 WHERE id = $1::uuid AND is_deleted = false`,
		rulebookID, sharing, now,
	); err != nil {
		return rulebookErr(err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM rulebook_shares WHERE rulebook_id = $1::uuid`, rulebookID); err != nil {
		return fmt.Errorf("clear rulebook shares: %w", err)
	}
	if sharing == domain.RulebookSharingTeams && len(cleanedTeams) > 0 {
		if _, err := tx.Exec(ctx, `
			INSERT INTO rulebook_shares (rulebook_id, team_id, shared_by)
			SELECT $1::uuid, u.team_id, $2
			  FROM UNNEST($3::text[]) AS u(team_id)
			ON CONFLICT (rulebook_id, team_id) DO NOTHING`,
			rulebookID, actorID, cleanedTeams,
		); err != nil {
			return fmt.Errorf("insert rulebook shares: %w", err)
		}
	}
	return nil
}

func filterAffectedImporters(
	allActive []domain.RulebookImporter,
	oldState, newState domain.RulebookSharingState,
) []domain.RulebookImporter {
	affected := []domain.RulebookImporter{}
	for _, imp := range allActive {
		if oldState.AllowsTeamImport(imp.TeamID) && !newState.AllowsTeamImport(imp.TeamID) {
			affected = append(affected, imp)
		}
	}
	return affected
}

// SetRulebookDeprecation sets (or updates) a deprecation notice on a rulebook.
func (r *RulebookRepository) SetRulebookDeprecation(
	ctx context.Context,
	companyID, rulebookID, message string,
	date *string,
	actorID string,
) (*domain.StoredRulebook, error) {
	now := time.Now().UTC()
	var c domain.StoredRulebook
	err := r.pool.QueryRow(ctx, `
		WITH upd AS (
			UPDATE rulebooks
			   SET deprecated_at = $3,
			       deprecated_by = $4,
			       deprecation_message = $5,
			       deprecation_date = $6::date,
			       updated_at = $3
			 WHERE id = $1::uuid AND company_id = $2 AND is_deleted = false
			RETURNING `+rulebookCols+`, deprecated_at, deprecated_by, deprecation_message, to_char(deprecation_date, 'YYYY-MM-DD') AS deprecation_date_str
		)
		SELECT
			c.id, c.name, c.company_id, c.team_id, c.description, c.content_hash,
			c.latest_version, c.live_version, c.owner_id, c.is_public, c.sharing, `+rulebookSharedTeamIDsExpr+`,
			c.deprecated_at, c.deprecated_by, c.deprecation_message, c.deprecation_date_str,
			c.is_deleted, c.created_at, c.updated_at,
			COALESCE(tm.name, ''), COALESCE(tm.slug, ''), COALESCE(tm.is_default, false), (tm.deleted_at IS NOT NULL)
		  FROM upd c
		  LEFT JOIN teams tm ON tm.id = c.team_id`,
		rulebookID, companyID, now, actorID, message, date,
	).Scan(
		&c.ID, &c.Name, &c.CompanyID, &c.TeamID, &c.Description, &c.ContentHash,
		&c.LatestVersion, &c.LiveVersion, &c.OwnerID, &c.IsPublic, &c.Sharing, &c.SharedTeamIDs,
		&c.DeprecatedAt, &c.DeprecatedBy, &c.DeprecationMessage, &c.DeprecationDate,
		&c.IsDeleted, &c.CreatedAt, &c.UpdatedAt,
		&c.TeamName, &c.TeamSlug, &c.TeamIsDefault, &c.TeamDeleted,
	)
	if err != nil {
		return nil, rulebookErr(err)
	}
	r.notifyMutate()
	return &c, nil
}

// ClearRulebookDeprecation removes a deprecation notice from a rulebook.
func (r *RulebookRepository) ClearRulebookDeprecation(ctx context.Context, companyID, rulebookID string) (*domain.StoredRulebook, error) {
	now := time.Now().UTC()
	var c domain.StoredRulebook
	err := r.pool.QueryRow(ctx, `
		WITH upd AS (
			UPDATE rulebooks
			   SET deprecated_at = NULL,
			       deprecated_by = NULL,
			       deprecation_message = NULL,
			       deprecation_date = NULL,
			       updated_at = $3
			 WHERE id = $1::uuid AND company_id = $2 AND is_deleted = false
			RETURNING `+rulebookCols+`, deprecated_at, deprecated_by, deprecation_message, to_char(deprecation_date, 'YYYY-MM-DD') AS deprecation_date_str
		)
		SELECT
			c.id, c.name, c.company_id, c.team_id, c.description, c.content_hash,
			c.latest_version, c.live_version, c.owner_id, c.is_public, c.sharing, `+rulebookSharedTeamIDsExpr+`,
			c.deprecated_at, c.deprecated_by, c.deprecation_message, c.deprecation_date_str,
			c.is_deleted, c.created_at, c.updated_at,
			COALESCE(tm.name, ''), COALESCE(tm.slug, ''), COALESCE(tm.is_default, false), (tm.deleted_at IS NOT NULL)
		  FROM upd c
		  LEFT JOIN teams tm ON tm.id = c.team_id`,
		rulebookID, companyID, now,
	).Scan(
		&c.ID, &c.Name, &c.CompanyID, &c.TeamID, &c.Description, &c.ContentHash,
		&c.LatestVersion, &c.LiveVersion, &c.OwnerID, &c.IsPublic, &c.Sharing, &c.SharedTeamIDs,
		&c.DeprecatedAt, &c.DeprecatedBy, &c.DeprecationMessage, &c.DeprecationDate,
		&c.IsDeleted, &c.CreatedAt, &c.UpdatedAt,
		&c.TeamName, &c.TeamSlug, &c.TeamIsDefault, &c.TeamDeleted,
	)
	if err != nil {
		return nil, rulebookErr(err)
	}
	r.notifyMutate()
	return &c, nil
}

// GetImportStatusesBatch returns deprecated and unshared imports (direct and transitive)
// for a batch of rulebook IDs (evaluating each rulebook's live or latest version) in one query.
func (r *RulebookRepository) GetImportStatusesBatch(
	ctx context.Context,
	companyID string,
	rulebookIDs []string,
) (map[string]domain.RulebookImportStatuses, error) {
	out := make(map[string]domain.RulebookImportStatuses, len(rulebookIDs))
	if len(rulebookIDs) == 0 {
		return out, nil
	}
	rows, err := r.pool.Query(ctx, `
		WITH RECURSIVE edges AS (
			SELECT ic.id::text AS root_id,
			       COALESCE(ic.team_id, '') AS parent_team_id,
			       ri.target_name,
			       ri.pinned_version,
			       1 AS depth,
			       ARRAY[ic.name, ri.target_name]::text[] AS path
			  FROM rulebooks ic
			  JOIN rulebook_imports ri
			    ON ri.importer_rulebook_id = ic.id
			   AND ri.importer_version = COALESCE(ic.live_version, ic.latest_version)
			 WHERE ic.company_id = $1
			   AND ic.id = ANY($2::uuid[])
			   AND ic.is_deleted = false
			UNION ALL
			SELECT e.root_id,
			       COALESCE(tc.team_id, '') AS parent_team_id,
			       ri2.target_name,
			       ri2.pinned_version,
			       e.depth + 1,
			       e.path || ri2.target_name
			  FROM edges e
			  JOIN rulebooks tc
			    ON tc.company_id = $1 AND tc.name = e.target_name AND tc.is_deleted = false
			  JOIN rulebook_imports ri2
			    ON ri2.importer_rulebook_id = tc.id
			   AND ri2.importer_version = COALESCE(e.pinned_version, tc.live_version, tc.latest_version)
			 WHERE e.depth < 8
			   AND NOT (ri2.target_name = ANY(e.path))
		),
		evaluated AS (
			SELECT e.root_id,
			       e.target_name,
			       e.pinned_version,
			       tc.deprecated_at,
			       tc.deprecated_by,
			       tc.deprecation_message,
			       to_char(tc.deprecation_date, 'YYYY-MM-DD') AS deprecation_date_str,
			       (tc.id IS NOT NULL AND NOT (
			           COALESCE(tc.team_id, '') = e.parent_team_id
			           OR tc.sharing = 'engine'
			           OR (tc.sharing = 'teams' AND EXISTS (
			               SELECT 1 FROM rulebook_shares cs
			                WHERE cs.rulebook_id = tc.id AND cs.team_id = e.parent_team_id
			           ))
			       )) AS is_unshared
			  FROM edges e
			  LEFT JOIN rulebooks tc
			    ON tc.company_id = $1 AND tc.name = e.target_name AND tc.is_deleted = false
		)
		SELECT root_id,
		       target_name,
		       pinned_version,
		       deprecated_at,
		       deprecated_by,
		       deprecation_message,
		       deprecation_date_str,
		       is_unshared
		  FROM evaluated
		 WHERE deprecated_at IS NOT NULL OR is_unshared
		 ORDER BY root_id, target_name ASC`,
		companyID, rulebookIDs,
	)
	if err != nil {
		return nil, fmt.Errorf("query rulebook import statuses: %w", err)
	}
	defer rows.Close()

	seenDep := map[string]map[string]bool{}
	seenUnshared := map[string]map[string]bool{}
	for rows.Next() {
		if err := scanImportStatusRow(rows, out, seenDep, seenUnshared); err != nil {
			return nil, err
		}
	}
	return out, rows.Err()
}

func scanImportStatusRow(
	rows pgx.Rows,
	out map[string]domain.RulebookImportStatuses,
	seenDep, seenUnshared map[string]map[string]bool,
) error {
	var (
		rootID, targetName string
		pinnedVer          *int
		depAt              *time.Time
		depBy              *string
		depMsg             *string
		depDate            *string
		isUnshared         bool
	)
	if err := rows.Scan(&rootID, &targetName, &pinnedVer, &depAt, &depBy, &depMsg, &depDate, &isUnshared); err != nil {
		return fmt.Errorf("scan rulebook import status: %w", err)
	}
	st := out[rootID]
	if depAt != nil && markImportSeen(seenDep, rootID, targetName) {
		st.Deprecated = append(st.Deprecated, domain.DeprecatedImportWarning{
			Name:    targetName,
			Version: pinnedVer,
			Deprecation: domain.RulebookDeprecation{
				Message:      derefString(depMsg),
				Date:         depDate,
				DeprecatedAt: *depAt,
				DeprecatedBy: depBy,
			},
		})
	}
	if isUnshared && markImportSeen(seenUnshared, rootID, targetName) {
		st.Unshared = append(st.Unshared, domain.UnsharedImportWarning{
			Name:    targetName,
			Version: pinnedVer,
		})
	}
	out[rootID] = st
	return nil
}

func markImportSeen(seen map[string]map[string]bool, rootID, targetName string) bool {
	if seen[rootID] == nil {
		seen[rootID] = map[string]bool{}
	}
	if seen[rootID][targetName] {
		return false
	}
	seen[rootID][targetName] = true
	return true
}
