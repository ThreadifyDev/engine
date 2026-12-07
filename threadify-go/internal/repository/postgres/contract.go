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

// contractCols and versionCols are the canonical SELECT column lists,
// kept in sync with the Scan calls in scanContract and scanVersion.
const contractCols = `id, name, company_id, team_id, description, content_hash, latest_version, live_version, owner_id, is_public, is_deleted, created_at, updated_at`
const contractWithTeamCols = `c.id, c.name, c.company_id, c.team_id, c.description, c.content_hash, c.latest_version, c.live_version, c.owner_id, c.is_public, c.is_deleted, c.created_at, c.updated_at, COALESCE(tm.name, ''), COALESCE(tm.slug, ''), COALESCE(tm.is_default, false), (tm.deleted_at IS NOT NULL)`
const versionCols = `id, version, content, source, content_hash, contract_id, created_by, graph, expected_duration_ms, status, origin, git_commit, published_at, published_by, is_deleted, created_at, updated_at`

const (
	constrContractNameActive        = "idx_contracts_name_active"
	constrContractNameCompanyActive = "idx_contracts_name_company_active"
	constrUniqueContractName        = "unique_contract_name"
)

type ContractRepository struct {
	pool       *pgxpool.Pool
	mutateMu   sync.RWMutex
	onMutateFn []func()
}

func NewContractRepository(pool *pgxpool.Pool) *ContractRepository {
	return &ContractRepository{pool: pool}
}

// OnMutate registers a callback invoked whenever contracts or contract_versions
// are mutated through this repository so local in-memory live-version caches
// can invalidate immediately.
func (r *ContractRepository) OnMutate(fn func()) {
	if r == nil || fn == nil {
		return
	}
	r.mutateMu.Lock()
	r.onMutateFn = append(r.onMutateFn, fn)
	r.mutateMu.Unlock()
}

func (r *ContractRepository) notifyMutate() {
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
func (r *ContractRepository) Pool() *pgxpool.Pool {
	return r.pool
}

// scanContract scans a standard contract row.
func scanContract(row pgx.Row, c *domain.Contract) error {
	return row.Scan(
		&c.ID, &c.Name, &c.CompanyID, &c.TeamID, &c.Description, &c.ContentHash,
		&c.LatestVersion, &c.LiveVersion, &c.OwnerID, &c.IsPublic, &c.IsDeleted,
		&c.CreatedAt, &c.UpdatedAt,
	)
}

func scanContractWithTeam(row pgx.Row, c *domain.Contract) error {
	return row.Scan(
		&c.ID, &c.Name, &c.CompanyID, &c.TeamID, &c.Description, &c.ContentHash,
		&c.LatestVersion, &c.LiveVersion, &c.OwnerID, &c.IsPublic, &c.IsDeleted,
		&c.CreatedAt, &c.UpdatedAt,
		&c.TeamName, &c.TeamSlug, &c.TeamIsDefault, &c.TeamDeleted,
	)
}

// scanVersion scans a standard contract version row.
func scanVersion(row pgx.Row, v *domain.ContractVersion) error {
	return row.Scan(
		&v.ID, &v.Version, &v.Content, &v.Source, &v.ContentHash,
		&v.ContractID, &v.CreatedBy, &v.Graph, &v.ExpectedDurationMs,
		&v.Status, &v.Origin, &v.GitCommit, &v.PublishedAt, &v.PublishedBy,
		&v.IsDeleted, &v.CreatedAt, &v.UpdatedAt,
	)
}

func defaultVersionMeta(v *domain.ContractVersion) (string, string) {
	status := v.Status
	if status == "" {
		status = domain.ContractVersionStatusLive
	}
	origin := v.Origin
	if origin == "" {
		origin = domain.ContractVersionOriginDashboard
	}
	return status, origin
}

func insertRulebookImportsTx(ctx context.Context, tx pgx.Tx, companyID, contractID string, version int, imports []domain.RulebookImport) error {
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
		INSERT INTO rulebook_imports (id, company_id, importer_contract_id, importer_version, target_name, pinned_version)
		SELECT u.id::uuid, $1, $2::uuid, $3, u.target_name, u.pinned_version
		FROM UNNEST($4::text[], $5::text[], $6::int[]) AS u(id, target_name, pinned_version)
		ON CONFLICT (importer_contract_id, importer_version, target_name) DO UPDATE
		SET pinned_version = EXCLUDED.pinned_version`,
		companyID, contractID, version, ids, targets, pinned,
	)
	if err != nil {
		return fmt.Errorf("insert rulebook imports: %w", err)
	}
	return nil
}

func contractErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return shderrors.ErrContractNotFound
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == pgerrcode.UniqueViolation {
		if strings.Contains(pgErr.ConstraintName, constrContractNameActive) ||
			strings.Contains(pgErr.ConstraintName, constrContractNameCompanyActive) ||
			strings.Contains(pgErr.ConstraintName, constrUniqueContractName) ||
			strings.Contains(pgErr.Message, constrContractNameActive) ||
			strings.Contains(pgErr.Message, constrContractNameCompanyActive) {
			return shderrors.ErrContractAlreadyExists
		}
	}
	return fmt.Errorf("contract repo: %w", err)
}

func versionErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return shderrors.ErrContractNotFound
	}
	return fmt.Errorf("version repo: %w", err)
}

// CreateContractWithVersion atomically creates both contract, initial version, and rulebook_imports
// in a single pipelined pgx.Batch round-trip.
func (r *ContractRepository) CreateContractWithVersion(ctx context.Context, contract *domain.Contract, version *domain.ContractVersion) error {
	status, origin := defaultVersionMeta(version)
	liveVersion := contract.LiveVersion
	if liveVersion == nil && status == domain.ContractVersionStatusLive {
		v := contract.LatestVersion
		liveVersion = &v
	}
	contract.LiveVersion = liveVersion
	version.Status = status
	version.Origin = origin

	impIDs := make([]string, len(version.Imports))
	impTargets := make([]string, len(version.Imports))
	impPinned := make([]*int, len(version.Imports))
	for i, imp := range version.Imports {
		impIDs[i] = uuid.New().String()
		impTargets[i] = imp.TargetName
		impPinned[i] = imp.PinnedVersion
	}

	conn, err := r.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire contract create conn: %w", err)
	}
	defer func() {
		if conn.Conn().PgConn().TxStatus() != 'I' {
			rbCtx, rbCancel := context.WithTimeout(context.Background(), 3*time.Second)
			_, _ = conn.Exec(rbCtx, "ROLLBACK")
			rbCancel()
		}
		conn.Release()
	}()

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
			INSERT INTO contracts (`+contractCols+`)
			SELECT $1::uuid, $2, $3, ct.id, $5, $6, $7, $8, $9, $10, $11, $12, $13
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
		contract.ID, contract.Name, contract.CompanyID, contract.TeamID, contract.Description, contract.ContentHash,
		contract.LatestVersion, liveVersion, contract.OwnerID, contract.IsPublic, contract.IsDeleted,
		contract.CreatedAt, contract.UpdatedAt,
	)
	batch.Queue(`
		WITH ins_ver AS (
			INSERT INTO contract_versions (`+versionCols+`)
			SELECT $1::uuid, $2, $3, $4, $5, $6::uuid, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17
			 WHERE EXISTS (SELECT 1 FROM contracts WHERE id = $6::uuid)
			RETURNING version
		)
		INSERT INTO rulebook_imports (id, company_id, importer_contract_id, importer_version, target_name, pinned_version)
		SELECT u.id::uuid, $18, $6::uuid, $2, u.target_name, u.pinned_version
		  FROM UNNEST($19::text[], $20::text[], $21::int[]) AS u(id, target_name, pinned_version)
		 WHERE EXISTS (SELECT 1 FROM ins_ver)
		ON CONFLICT (importer_contract_id, importer_version, target_name) DO UPDATE
		SET pinned_version = EXCLUDED.pinned_version`,
		version.ID, version.Version, version.Content, version.Source, version.ContentHash,
		version.ContractID, version.CreatedBy, version.Graph, version.ExpectedDurationMs,
		status, origin, version.GitCommit, version.PublishedAt, version.PublishedBy,
		version.IsDeleted, version.CreatedAt, version.UpdatedAt,
		contract.CompanyID, impIDs, impTargets, impPinned,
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

	if errBegin != nil {
		return fmt.Errorf("begin transaction: %w", errBegin)
	}
	if errCon != nil {
		return contractErr(errCon)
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
	if errClose != nil {
		return errClose
	}
	contract.TeamID = teamID
	contract.TeamName = teamName
	contract.TeamSlug = teamSlug
	contract.TeamIsDefault = teamIsDefault
	contract.TeamDeleted = false
	r.notifyMutate()
	return nil
}

// UpdateAndCreateVersion atomically updates the contract's latest/live version metadata,
// optionally marks any previously live version as 'replaced', inserts the new contract_version,
// and upserts rulebook_imports in a single autocommit SQL CTE round-trip.
func (r *ContractRepository) UpdateAndCreateVersion(
	ctx context.Context,
	params domain.UpdateContractParams,
	v *domain.ContractVersion,
	replacePrevLive bool,
) (*domain.Contract, error) {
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
		c       domain.Contract
	)
	err := r.pool.QueryRow(ctx, `
		WITH cur AS (
			SELECT id FROM contracts WHERE id = $6::uuid
		),
		upd AS (
			UPDATE contracts
			SET description = $1, content_hash = $2, latest_version = $3, live_version = COALESCE($4, live_version), updated_at = $5
			WHERE id = $6::uuid AND latest_version = $7 AND is_deleted = false
			RETURNING `+contractCols+`
		),
		rep_live AS (
			UPDATE contract_versions
			SET status = 'replaced', updated_at = $5
			WHERE $22::boolean
			  AND EXISTS (SELECT 1 FROM upd)
			  AND contract_id = $6::uuid
			  AND status = 'live'
			  AND version <> $9
			  AND is_deleted = false
		),
		ins_ver AS (
			INSERT INTO contract_versions (`+versionCols+`)
			SELECT $8::uuid, $9, $10, $11, $12, $6::uuid, $13, $14, $15, $16, $17, $18, $19, $20, $21, $5, $5
			  FROM upd
			RETURNING version
		),
		ins_imp AS (
			INSERT INTO rulebook_imports (id, company_id, importer_contract_id, importer_version, target_name, pinned_version)
			SELECT u.id::uuid, upd.company_id, $6::uuid, $9, u.target_name, u.pinned_version
			  FROM upd, UNNEST($23::text[], $24::text[], $25::int[]) AS u(id, target_name, pinned_version)
			 WHERE EXISTS (SELECT 1 FROM ins_ver)
			ON CONFLICT (importer_contract_id, importer_version, target_name) DO UPDATE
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
		params.ContractID, params.ExpectedVersion,
		v.ID, v.Version, v.Content, v.Source, v.ContentHash,
		v.CreatedBy, v.Graph, v.ExpectedDurationMs, status, origin,
		v.GitCommit, v.PublishedAt, v.PublishedBy, v.IsDeleted,
		replacePrevLive, impIDs, impTargets, impPinned,
	).Scan(
		&exists, &updated,
		&c.ID, &c.Name, &c.CompanyID, &c.TeamID, &c.Description, &c.ContentHash,
		&c.LatestVersion, &c.LiveVersion, &c.OwnerID, &c.IsPublic, &c.IsDeleted,
		&c.CreatedAt, &c.UpdatedAt,
		&c.TeamName, &c.TeamSlug, &c.TeamIsDefault, &c.TeamDeleted,
	)
	if err != nil {
		return nil, contractErr(err)
	}
	if !updated {
		if exists {
			return nil, fmt.Errorf("concurrent update detected: version mismatch")
		}
		return nil, shderrors.ErrContractNotFound
	}
	r.notifyMutate()
	return &c, nil
}

// GetContractAndVersionByName loads both a contract (with owning team) and a requested version
// (or its live/latest version when version == 0, or latest version when version == -1) in a single SQL JOIN round-trip.
// If the contract exists but the version does not, (&c, nil, ErrContractNotFound) is returned.
func (r *ContractRepository) GetContractAndVersionByName(ctx context.Context, name, companyID string, version int) (*domain.Contract, *domain.ContractVersion, error) {
	var c domain.Contract
	var v domain.ContractVersion
	var cvID *string

	err := r.pool.QueryRow(ctx, `
		SELECT
			`+contractWithTeamCols+`,
			cv.id::text, COALESCE(cv.version, 0), COALESCE(cv.content, ''), COALESCE(cv.source, ''),
			COALESCE(cv.content_hash, ''), COALESCE(cv.contract_id::text, ''), COALESCE(cv.created_by, ''),
			cv.graph, cv.expected_duration_ms, COALESCE(cv.status, ''), COALESCE(cv.origin, ''),
			cv.git_commit, cv.published_at, cv.published_by, COALESCE(cv.is_deleted, false),
			COALESCE(cv.created_at, c.created_at), COALESCE(cv.updated_at, c.updated_at)
		FROM contracts c
		LEFT JOIN teams tm ON tm.id = c.team_id
		LEFT JOIN contract_versions cv
			ON cv.contract_id = c.id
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
		&c.LatestVersion, &c.LiveVersion, &c.OwnerID, &c.IsPublic, &c.IsDeleted,
		&c.CreatedAt, &c.UpdatedAt,
		&c.TeamName, &c.TeamSlug, &c.TeamIsDefault, &c.TeamDeleted,
		&cvID, &v.Version, &v.Content, &v.Source,
		&v.ContentHash, &v.ContractID, &v.CreatedBy,
		&v.Graph, &v.ExpectedDurationMs, &v.Status, &v.Origin,
		&v.GitCommit, &v.PublishedAt, &v.PublishedBy, &v.IsDeleted,
		&v.CreatedAt, &v.UpdatedAt,
	)
	if err != nil {
		return nil, nil, contractErr(err)
	}
	if cvID == nil {
		return &c, nil, shderrors.ErrContractNotFound
	}
	v.ID = *cvID
	return &c, &v, nil
}

// GetContractAndVersionByID loads both a contract (with owning team) and a requested version
// (or latest version when version == -1) by contract ID in a single SQL JOIN round-trip.
func (r *ContractRepository) GetContractAndVersionByID(ctx context.Context, contractID string, version int) (*domain.Contract, *domain.ContractVersion, error) {
	var c domain.Contract
	var v domain.ContractVersion
	var cvID *string

	err := r.pool.QueryRow(ctx, `
		SELECT
			`+contractWithTeamCols+`,
			cv.id::text, COALESCE(cv.version, 0), COALESCE(cv.content, ''), COALESCE(cv.source, ''),
			COALESCE(cv.content_hash, ''), COALESCE(cv.contract_id::text, ''), COALESCE(cv.created_by, ''),
			cv.graph, cv.expected_duration_ms, COALESCE(cv.status, ''), COALESCE(cv.origin, ''),
			cv.git_commit, cv.published_at, cv.published_by, COALESCE(cv.is_deleted, false),
			COALESCE(cv.created_at, c.created_at), COALESCE(cv.updated_at, c.updated_at)
		FROM contracts c
		LEFT JOIN teams tm ON tm.id = c.team_id
		LEFT JOIN contract_versions cv
			ON cv.contract_id = c.id
			AND cv.is_deleted = false
			AND cv.version = CASE
				WHEN $2 > 0 THEN $2
				WHEN $2 = -1 THEN c.latest_version
				ELSE COALESCE(c.live_version, c.latest_version)
			END
		WHERE c.id = $1::uuid AND c.is_deleted = false`,
		contractID, version,
	).Scan(
		&c.ID, &c.Name, &c.CompanyID, &c.TeamID, &c.Description, &c.ContentHash,
		&c.LatestVersion, &c.LiveVersion, &c.OwnerID, &c.IsPublic, &c.IsDeleted,
		&c.CreatedAt, &c.UpdatedAt,
		&c.TeamName, &c.TeamSlug, &c.TeamIsDefault, &c.TeamDeleted,
		&cvID, &v.Version, &v.Content, &v.Source,
		&v.ContentHash, &v.ContractID, &v.CreatedBy,
		&v.Graph, &v.ExpectedDurationMs, &v.Status, &v.Origin,
		&v.GitCommit, &v.PublishedAt, &v.PublishedBy, &v.IsDeleted,
		&v.CreatedAt, &v.UpdatedAt,
	)
	if err != nil {
		return nil, nil, contractErr(err)
	}
	if cvID == nil {
		return &c, nil, shderrors.ErrContractNotFound
	}
	v.ID = *cvID
	return &c, &v, nil
}

func (r *ContractRepository) GetByNameAndCompany(ctx context.Context, name, companyID string) (*domain.Contract, error) {
	var c domain.Contract
	if err := scanContractWithTeam(r.pool.QueryRow(ctx,
		`SELECT `+contractWithTeamCols+` FROM contracts c LEFT JOIN teams tm ON tm.id = c.team_id WHERE c.name=$1 AND c.company_id=$2 AND c.is_deleted=false`,
		name, companyID,
	), &c); err != nil {
		return nil, contractErr(err)
	}
	return &c, nil
}

func (r *ContractRepository) GetByIDAndCompany(ctx context.Context, contractID, companyID string) (*domain.Contract, error) {
	var c domain.Contract
	if err := scanContractWithTeam(r.pool.QueryRow(ctx,
		`SELECT `+contractWithTeamCols+` FROM contracts c LEFT JOIN teams tm ON tm.id = c.team_id WHERE c.id=$1 AND c.company_id=$2 AND c.is_deleted=false`,
		contractID, companyID,
	), &c); err != nil {
		return nil, contractErr(err)
	}
	return &c, nil
}

func (r *ContractRepository) GetByID(ctx context.Context, contractID string) (*domain.Contract, error) {
	var c domain.Contract
	if err := scanContractWithTeam(r.pool.QueryRow(ctx,
		`SELECT `+contractWithTeamCols+` FROM contracts c LEFT JOIN teams tm ON tm.id = c.team_id WHERE c.id=$1 AND c.is_deleted=false`, contractID,
	), &c); err != nil {
		return nil, contractErr(err)
	}
	return &c, nil
}

// ContractWithSelectedVersion aliases domain.ContractWithSelectedVersion.
type ContractWithSelectedVersion = domain.ContractWithSelectedVersion

// ListForFlowGraph loads contracts and their active (live or latest) version in 1 SQL JOIN
// instead of 1 + N GetVersion queries.
func (r *ContractRepository) ListForFlowGraph(ctx context.Context, companyID, contractFilter string, includeDrafts bool, limit int) ([]ContractWithSelectedVersion, error) {
	if limit <= 0 {
		limit = 200
	}
	where := `WHERE c.company_id = $1 AND c.is_deleted = false`
	args := []any{companyID}
	if clause, arg, ok := TeamScopeFromContext(ctx).ContractClause("c", len(args)+1); ok {
		where += " AND " + clause
		args = append(args, arg)
	}
	if contractFilter != "" {
		where += fmt.Sprintf(" AND c.name = $%d", len(args)+1)
		args = append(args, contractFilter)
	}
	verJoin := `c.live_version`
	if includeDrafts {
		verJoin = `c.latest_version`
	}
	args = append(args, limit)
	query := fmt.Sprintf(`
		SELECT
			c.id, c.name, c.company_id, c.team_id, c.description, c.content_hash,
			c.latest_version, c.live_version, c.owner_id, c.is_public, c.is_deleted,
			c.created_at, c.updated_at,
			cv.id, cv.version, cv.content, cv.source, cv.content_hash,
			cv.contract_id, cv.created_by, cv.graph, cv.expected_duration_ms,
			cv.status, cv.origin, cv.git_commit, cv.published_at, cv.published_by,
			cv.is_deleted, cv.created_at, cv.updated_at
		FROM contracts c
		JOIN contract_versions cv
			ON cv.contract_id = c.id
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
		return nil, fmt.Errorf("list contracts for flow graph: %w", err)
	}
	defer rows.Close()

	var out []ContractWithSelectedVersion
	for rows.Next() {
		var item ContractWithSelectedVersion
		if err := rows.Scan(
			&item.Contract.ID, &item.Contract.Name, &item.Contract.CompanyID, &item.Contract.TeamID,
			&item.Contract.Description, &item.Contract.ContentHash, &item.Contract.LatestVersion,
			&item.Contract.LiveVersion, &item.Contract.OwnerID, &item.Contract.IsPublic,
			&item.Contract.IsDeleted, &item.Contract.CreatedAt, &item.Contract.UpdatedAt,
			&item.Version.ID, &item.Version.Version, &item.Version.Content, &item.Version.Source,
			&item.Version.ContentHash, &item.Version.ContractID, &item.Version.CreatedBy,
			&item.Version.Graph, &item.Version.ExpectedDurationMs, &item.Version.Status,
			&item.Version.Origin, &item.Version.GitCommit, &item.Version.PublishedAt,
			&item.Version.PublishedBy, &item.Version.IsDeleted, &item.Version.CreatedAt,
			&item.Version.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan flow graph contract+version: %w", err)
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// GetContractsAndVersionsBatch loads multiple contracts and their requested versions
// (versions[i] > 0 for pinned, versions[i] == 0 for COALESCE(live_version, latest_version),
// versions[i] == -1 for live_version only) in a single UNNEST SQL query.
func (r *ContractRepository) GetContractsAndVersionsBatch(
	ctx context.Context,
	companyID string,
	names []string,
	versions []int,
) (map[string]ContractWithSelectedVersion, map[string]*domain.Contract, error) {
	withVer := make(map[string]ContractWithSelectedVersion, len(names))
	contractsByName := make(map[string]*domain.Contract, len(names))
	if len(names) == 0 {
		return withVer, contractsByName, nil
	}
	rows, err := r.pool.Query(ctx, `
		SELECT
			req.req_name,
			req.req_ver,
			c.id::text, c.name, c.company_id, c.team_id, c.description, c.content_hash,
			c.latest_version, c.live_version, c.owner_id, c.is_public, c.is_deleted,
			c.created_at, c.updated_at,
			cv.id::text, COALESCE(cv.version, 0), COALESCE(cv.content, ''), COALESCE(cv.source, ''),
			COALESCE(cv.content_hash, ''), COALESCE(cv.contract_id::text, ''), COALESCE(cv.created_by, ''),
			cv.graph, cv.expected_duration_ms, COALESCE(cv.status, ''), COALESCE(cv.origin, ''),
			cv.git_commit, cv.published_at, cv.published_by, COALESCE(cv.is_deleted, false),
			COALESCE(cv.created_at, c.created_at), COALESCE(cv.updated_at, c.updated_at)
		FROM unnest($2::text[], $3::int[]) AS req(req_name, req_ver)
		JOIN contracts c ON c.company_id = $1 AND c.name = req.req_name AND c.is_deleted = false
		LEFT JOIN contract_versions cv
			ON cv.contract_id = c.id
			AND cv.is_deleted = false
			AND cv.version = CASE
				WHEN req.req_ver > 0 THEN req.req_ver
				WHEN req.req_ver = -1 THEN c.live_version
				ELSE COALESCE(c.live_version, c.latest_version)
			END`,
		companyID, names, versions,
	)
	if err != nil {
		return nil, nil, fmt.Errorf("batch query contracts and versions: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			reqName string
			reqVer  int
			item    ContractWithSelectedVersion
			cvID    *string
		)
		if err := rows.Scan(
			&reqName, &reqVer,
			&item.Contract.ID, &item.Contract.Name, &item.Contract.CompanyID, &item.Contract.TeamID,
			&item.Contract.Description, &item.Contract.ContentHash, &item.Contract.LatestVersion,
			&item.Contract.LiveVersion, &item.Contract.OwnerID, &item.Contract.IsPublic,
			&item.Contract.IsDeleted, &item.Contract.CreatedAt, &item.Contract.UpdatedAt,
			&cvID, &item.Version.Version, &item.Version.Content, &item.Version.Source,
			&item.Version.ContentHash, &item.Version.ContractID, &item.Version.CreatedBy,
			&item.Version.Graph, &item.Version.ExpectedDurationMs, &item.Version.Status,
			&item.Version.Origin, &item.Version.GitCommit, &item.Version.PublishedAt,
			&item.Version.PublishedBy, &item.Version.IsDeleted, &item.Version.CreatedAt,
			&item.Version.UpdatedAt,
		); err != nil {
			return nil, nil, fmt.Errorf("scan batch contract+version: %w", err)
		}
		cCopy := item.Contract
		contractsByName[reqName] = &cCopy
		if cvID != nil {
			item.Version.ID = *cvID
			key := fmt.Sprintf("%s@%d", reqName, reqVer)
			withVer[key] = item
		}
	}
	return withVer, contractsByName, rows.Err()
}

// SoftDeleteScoped checks contract ownership + TeamScope and soft-deletes in 1 SQL CTE.
// Returns (statusCode: 200, 403, 404).
func (r *ContractRepository) SoftDeleteScoped(ctx context.Context, contractID, companyID string) (int, error) {
	scope := TeamScopeFromContext(ctx)
	teamIDs := scope.TeamIDs
	if teamIDs == nil {
		teamIDs = []string{}
	}
	var (
		found   bool
		allowed bool
		deleted bool
	)
	err := r.pool.QueryRow(ctx, `
		WITH cur AS (
			SELECT id, COALESCE(team_id, '') AS team_id
			  FROM contracts
			 WHERE id = $1::uuid AND company_id = $2 AND is_deleted = false
		),
		upd AS (
			UPDATE contracts
			   SET is_deleted = true, updated_at = NOW()
			  FROM cur
			 WHERE contracts.id = cur.id
			   AND ($3::boolean OR cur.team_id = ANY($4::text[]))
			RETURNING contracts.id
		)
		SELECT
			EXISTS (SELECT 1 FROM cur),
			EXISTS (SELECT 1 FROM cur WHERE $3::boolean OR cur.team_id = ANY($4::text[])),
			EXISTS (SELECT 1 FROM upd)`,
		contractID, companyID, scope.All, teamIDs,
	).Scan(&found, &allowed, &deleted)
	if err != nil {
		return 500, contractErr(err)
	}
	if !found {
		return 404, nil
	}
	if !allowed {
		return 403, nil
	}
	if deleted {
		r.notifyMutate()
	}
	return 200, nil
}

// SoftDeleteVersionScoped checks contract ownership + TeamScope + version existence and soft-deletes
// the version in 1 single SQL CTE round-trip.
func (r *ContractRepository) SoftDeleteVersionScoped(ctx context.Context, contractID string, version int, companyID string) (int, string, error) {
	scope := TeamScopeFromContext(ctx)
	teamIDs := scope.TeamIDs
	if teamIDs == nil {
		teamIDs = []string{}
	}
	var (
		conFound bool
		allowed  bool
		verID    string
	)
	err := r.pool.QueryRow(ctx, `
		WITH cur AS (
			SELECT id, COALESCE(team_id, '') AS team_id
			  FROM contracts
			 WHERE id = $1::uuid AND company_id = $2 AND is_deleted = false
		),
		upd AS (
			UPDATE contract_versions cv
			   SET is_deleted = true, updated_at = NOW()
			  FROM cur
			 WHERE cv.contract_id = cur.id
			   AND cv.version = $3
			   AND cv.is_deleted = false
			   AND ($4::boolean OR cur.team_id = ANY($5::text[]))
			RETURNING cv.id::text
		)
		SELECT
			EXISTS (SELECT 1 FROM cur),
			EXISTS (SELECT 1 FROM cur WHERE $4::boolean OR cur.team_id = ANY($5::text[])),
			COALESCE((SELECT id FROM upd), '')`,
		contractID, companyID, version, scope.All, teamIDs,
	).Scan(&conFound, &allowed, &verID)
	if err != nil {
		return 500, "", versionErr(err)
	}
	if !conFound {
		return 404, "contract_not_found", nil
	}
	if !allowed {
		return 403, "forbidden", nil
	}
	if verID == "" {
		return 404, "version_not_found", nil
	}
	r.notifyMutate()
	return 200, verID, nil
}

func (r *ContractRepository) GetAllByCompany(ctx context.Context, companyID string, opts domain.ContractListOptions) (domain.ContractListResult, error) {
	where := `WHERE c.company_id=$1 AND c.is_deleted=false`
	args := []interface{}{companyID}

	if clause, arg, ok := TeamScopeFromContext(ctx).ContractClause("c", len(args)+1); ok {
		where += " AND " + clause
		args = append(args, arg)
	}

	if opts.Search != "" {
		where += " AND c.name ILIKE $" + fmt.Sprint(len(args)+1)
		args = append(args, "%"+opts.Search+"%")
	}

	query := `SELECT ` + contractWithTeamCols + `, COUNT(*) OVER() AS total_count FROM contracts c LEFT JOIN teams tm ON tm.id = c.team_id ` + where + ` ORDER BY c.created_at DESC`
	if opts.Limit > 0 {
		query += fmt.Sprintf(" LIMIT %d", opts.Limit)
	}
	if opts.Offset > 0 {
		query += fmt.Sprintf(" OFFSET %d", opts.Offset)
	}

	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return domain.ContractListResult{}, fmt.Errorf("query contracts by company: %w", err)
	}
	defer rows.Close()

	var contracts []*domain.Contract
	var total int
	for rows.Next() {
		var c domain.Contract
		if err := rows.Scan(
			&c.ID, &c.Name, &c.CompanyID, &c.TeamID, &c.Description, &c.ContentHash,
			&c.LatestVersion, &c.LiveVersion, &c.OwnerID, &c.IsPublic, &c.IsDeleted,
			&c.CreatedAt, &c.UpdatedAt,
			&c.TeamName, &c.TeamSlug, &c.TeamIsDefault, &c.TeamDeleted,
			&total,
		); err != nil {
			return domain.ContractListResult{}, fmt.Errorf("scan contract: %w", err)
		}
		contracts = append(contracts, &c)
	}
	if err := rows.Err(); err != nil {
		return domain.ContractListResult{}, fmt.Errorf("iterate contracts: %w", err)
	}
	if len(contracts) == 0 && opts.Offset > 0 {
		if err := r.pool.QueryRow(ctx, `SELECT COUNT(*) FROM contracts c `+where, args...).Scan(&total); err != nil {
			return domain.ContractListResult{}, fmt.Errorf("count contracts by company: %w", err)
		}
	}
	return domain.ContractListResult{Contracts: contracts, TotalCount: total}, nil
}

// SetVersionStatus transitions a version's lifecycle status, marks any previous live version
// as 'replaced' when setLive is true, and advances contracts.live_version in a single CTE.
func (r *ContractRepository) SetVersionStatus(
	ctx context.Context,
	contractID string,
	version int,
	status string,
	publishedBy *string,
	publishedAt *time.Time,
	setLive bool,
) (*domain.Contract, *domain.ContractVersion, error) {
	now := time.Now()
	var c domain.Contract
	var v domain.ContractVersion

	var query string
	if setLive {
		query = `
			WITH upd_ver AS (
				UPDATE contract_versions
				SET status=$1, published_by=COALESCE($2, published_by), published_at=COALESCE($3, published_at), updated_at=$4
				WHERE contract_id=$5 AND version=$6 AND is_deleted=false
				RETURNING ` + versionCols + `
			),
			rep_prev AS (
				UPDATE contract_versions
				SET status='replaced', updated_at=$4
				WHERE EXISTS (SELECT 1 FROM upd_ver)
				  AND contract_id=$5
				  AND status='live'
				  AND version<>$6
				  AND is_deleted=false
			),
			upd_con AS (
				UPDATE contracts
				SET live_version=$6, updated_at=$4
				WHERE id=$5 AND is_deleted=false AND EXISTS (SELECT 1 FROM upd_ver)
				RETURNING ` + contractCols + `
			)
			SELECT
				c.id, c.name, c.company_id, c.team_id, c.description, c.content_hash,
				c.latest_version, c.live_version, c.owner_id, c.is_public, c.is_deleted,
				c.created_at, c.updated_at,
				v.id, v.version, v.content, v.source, v.content_hash,
				v.contract_id, v.created_by, v.graph, v.expected_duration_ms,
				v.status, v.origin, v.git_commit, v.published_at, v.published_by,
				v.is_deleted, v.created_at, v.updated_at
			FROM upd_con c, upd_ver v`
	} else {
		query = `
			WITH upd_ver AS (
				UPDATE contract_versions
				SET status=$1, published_by=COALESCE($2, published_by), published_at=COALESCE($3, published_at), updated_at=$4
				WHERE contract_id=$5 AND version=$6 AND is_deleted=false
				RETURNING ` + versionCols + `
			)
			SELECT
				c.id, c.name, c.company_id, c.team_id, c.description, c.content_hash,
				c.latest_version, c.live_version, c.owner_id, c.is_public, c.is_deleted,
				c.created_at, c.updated_at,
				v.id, v.version, v.content, v.source, v.content_hash,
				v.contract_id, v.created_by, v.graph, v.expected_duration_ms,
				v.status, v.origin, v.git_commit, v.published_at, v.published_by,
				v.is_deleted, v.created_at, v.updated_at
			FROM contracts c, upd_ver v
			WHERE c.id=$5 AND c.is_deleted=false`
	}

	err := r.pool.QueryRow(ctx, query, status, publishedBy, publishedAt, now, contractID, version).Scan(
		&c.ID, &c.Name, &c.CompanyID, &c.TeamID, &c.Description, &c.ContentHash,
		&c.LatestVersion, &c.LiveVersion, &c.OwnerID, &c.IsPublic, &c.IsDeleted,
		&c.CreatedAt, &c.UpdatedAt,
		&v.ID, &v.Version, &v.Content, &v.Source, &v.ContentHash,
		&v.ContractID, &v.CreatedBy, &v.Graph, &v.ExpectedDurationMs,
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
// version-pinned importers, plus the count of importers hidden by team visibility,
// pushing hidden-importer filtering and counting directly into SQL.
func (r *ContractRepository) GetImporters(ctx context.Context, companyID, targetName string) (*domain.RulebookReach, error) {
	scope := TeamScopeFromContext(ctx)
	teamIDs := scope.TeamIDs
	if teamIDs == nil {
		teamIDs = []string{}
	}
	rows, err := r.pool.Query(ctx, `
		WITH all_imp AS (
			SELECT c.name,
			       cv.version,
			       cv.status,
			       ri.pinned_version,
			       ($3::boolean OR COALESCE(c.team_id, '') = ANY($4::text[])) AS visible
			FROM rulebook_imports ri
			JOIN contracts c ON c.id = ri.importer_contract_id AND c.is_deleted = false
			JOIN contract_versions cv ON cv.contract_id = c.id
				AND cv.version = COALESCE(c.live_version, c.latest_version)
				AND cv.is_deleted = false
				AND ri.importer_version = cv.version
			WHERE ri.company_id = $1 AND ri.target_name = $2
		),
		hidden_cnt AS (
			SELECT COUNT(*)::int AS cnt FROM all_imp WHERE NOT visible
		)
		SELECT COALESCE(v.name, ''),
		       COALESCE(v.version, 0),
		       COALESCE(v.status, ''),
		       v.pinned_version,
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
		if err := rows.Scan(&imp.Name, &imp.Version, &imp.Status, &imp.PinnedVersion, &hasRow, &hidden); err != nil {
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

// GetRulebookReachByName verifies target rulebook existence (returning the target Contract)
// AND loads visible importers + hidden importer count in a single SQL CTE round-trip.
func (r *ContractRepository) GetRulebookReachByName(ctx context.Context, companyID, targetName string) (*domain.Contract, *domain.RulebookReach, error) {
	scope := TeamScopeFromContext(ctx)
	teamIDs := scope.TeamIDs
	if teamIDs == nil {
		teamIDs = []string{}
	}
	rows, err := r.pool.Query(ctx, `
		WITH target AS (
			SELECT `+contractWithTeamCols+`
			FROM contracts c
			LEFT JOIN teams tm ON tm.id = c.team_id
			WHERE c.name = $2 AND c.company_id = $1 AND c.is_deleted = false
		),
		all_imp AS (
			SELECT ic.name,
			       cv.version,
			       cv.status,
			       ri.pinned_version,
			       ($3::boolean OR COALESCE(ic.team_id, '') = ANY($4::text[])) AS visible
			FROM target t
			JOIN rulebook_imports ri ON ri.company_id = $1 AND ri.target_name = t.name
			JOIN contracts ic ON ic.id = ri.importer_contract_id AND ic.is_deleted = false
			JOIN contract_versions cv ON cv.contract_id = ic.id
				AND cv.version = COALESCE(ic.live_version, ic.latest_version)
				AND cv.is_deleted = false
				AND ri.importer_version = cv.version
		),
		hidden_cnt AS (
			SELECT COUNT(*)::int AS cnt FROM all_imp WHERE NOT visible
		)
		SELECT
			t.id, t.name, t.company_id, t.team_id, t.description, t.content_hash,
			t.latest_version, t.live_version, t.owner_id, t.is_public, t.is_deleted,
			t.created_at, t.updated_at,
			t.name_1, t.slug, t.is_default, t.deleted,
			COALESCE(v.name, ''), COALESCE(v.version, 0), COALESCE(v.status, ''),
			v.pinned_version, (v.name IS NOT NULL) AS has_imp, hc.cnt
		FROM (
			SELECT c.id, c.name, c.company_id, c.team_id, c.description, c.content_hash,
			       c.latest_version, c.live_version, c.owner_id, c.is_public, c.is_deleted,
			       c.created_at, c.updated_at,
			       COALESCE(tm.name, '') AS name_1, COALESCE(tm.slug, '') AS slug,
			       COALESCE(tm.is_default, false) AS is_default, (tm.deleted_at IS NOT NULL) AS deleted
			FROM contracts c
			LEFT JOIN teams tm ON tm.id = c.team_id
			WHERE c.name = $2 AND c.company_id = $1 AND c.is_deleted = false
		) t
		CROSS JOIN hidden_cnt hc
		LEFT JOIN (SELECT * FROM all_imp WHERE visible ORDER BY name ASC) v ON true`,
		companyID, targetName, scope.All, teamIDs,
	)
	if err != nil {
		return nil, nil, fmt.Errorf("query rulebook reach by name: %w", err)
	}
	defer rows.Close()

	var target *domain.Contract
	reach := &domain.RulebookReach{
		FollowingLatest: []domain.RulebookImporter{},
		Pinned:          []domain.RulebookImporter{},
	}
	for rows.Next() {
		var c domain.Contract
		var imp domain.RulebookImporter
		var hasImp bool
		var hidden int
		if err := rows.Scan(
			&c.ID, &c.Name, &c.CompanyID, &c.TeamID, &c.Description, &c.ContentHash,
			&c.LatestVersion, &c.LiveVersion, &c.OwnerID, &c.IsPublic, &c.IsDeleted,
			&c.CreatedAt, &c.UpdatedAt,
			&c.TeamName, &c.TeamSlug, &c.TeamIsDefault, &c.TeamDeleted,
			&imp.Name, &imp.Version, &imp.Status, &imp.PinnedVersion, &hasImp, &hidden,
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
		return nil, nil, shderrors.ErrContractNotFound
	}
	return target, reach, nil
}

// GetContractWithAllVersions loads a contract (with owning team), all of its non-deleted versions,
// and optionally its importer reach in a single SQL query round-trip.
func (r *ContractRepository) GetContractWithAllVersions(
	ctx context.Context,
	companyID string,
	contractID, name *string,
	includeReach bool,
) (*domain.Contract, []*domain.ContractVersion, *domain.RulebookReach, error) {
	scope := TeamScopeFromContext(ctx)
	teamIDs := scope.TeamIDs
	if teamIDs == nil {
		teamIDs = []string{}
	}

	var targetWhere string
	var targetArg string
	if contractID != nil && strings.TrimSpace(*contractID) != "" {
		targetWhere = `c.id = $2::uuid AND c.is_deleted = false`
		targetArg = strings.TrimSpace(*contractID)
	} else if name != nil && strings.TrimSpace(*name) != "" {
		targetWhere = `c.name = $2 AND c.company_id = $1 AND c.is_deleted = false`
		targetArg = strings.TrimSpace(*name)
	} else {
		return nil, nil, nil, shderrors.ErrContractNotFound
	}

	var (
		c            domain.Contract
		reachRaw     []byte
		hiddenCount  int
		versionsJSON []byte
	)
	err := r.pool.QueryRow(ctx, `
		WITH target AS (
			SELECT
				c.id, c.name, c.company_id, c.team_id, c.description, c.content_hash,
				c.latest_version, c.live_version, c.owner_id, c.is_public, c.is_deleted,
				c.created_at, c.updated_at,
				COALESCE(tm.name, '') AS team_name, COALESCE(tm.slug, '') AS team_slug,
				COALESCE(tm.is_default, false) AS team_is_default, (tm.deleted_at IS NOT NULL) AS team_deleted
			FROM contracts c
			LEFT JOIN teams tm ON tm.id = c.team_id
			WHERE `+targetWhere+`
		),
		all_imp AS (
			SELECT ic.name,
			       cv.version,
			       cv.status,
			       ri.pinned_version,
			       ($3::boolean OR COALESCE(ic.team_id, '') = ANY($4::text[])) AS visible
			FROM target t
			JOIN rulebook_imports ri ON $5::boolean AND ri.company_id = $1 AND ri.target_name = t.name
			JOIN contracts ic ON ic.id = ri.importer_contract_id AND ic.is_deleted = false
			JOIN contract_versions cv ON cv.contract_id = ic.id
				AND cv.version = COALESCE(ic.live_version, ic.latest_version)
				AND cv.is_deleted = false
				AND ri.importer_version = cv.version
		)
		SELECT
			t.id::text, t.name, t.company_id, t.team_id, t.description, t.content_hash,
			t.latest_version, t.live_version, t.owner_id, t.is_public, t.is_deleted,
			t.created_at, t.updated_at,
			t.team_name, t.team_slug, t.team_is_default, t.team_deleted,
			COALESCE((
				SELECT jsonb_agg(jsonb_build_object(
					'id', cv.id::text,
					'version', cv.version,
					'content', cv.content,
					'source', cv.source,
					'content_hash', cv.content_hash,
					'contract_id', cv.contract_id::text,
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
				FROM contract_versions cv
				WHERE cv.contract_id = t.id AND cv.is_deleted = false
			), '[]'::jsonb),
			COALESCE((
				SELECT jsonb_agg(jsonb_build_object(
					'name', ai.name,
					'version', ai.version,
					'status', ai.status,
					'pinned_version', ai.pinned_version
				) ORDER BY ai.name ASC)
				FROM all_imp ai
				WHERE ai.visible
			), '[]'::jsonb),
			COALESCE((SELECT COUNT(*)::int FROM all_imp ai WHERE NOT ai.visible), 0)
		FROM target t`,
		companyID, targetArg, scope.All, teamIDs, includeReach,
	).Scan(
		&c.ID, &c.Name, &c.CompanyID, &c.TeamID, &c.Description, &c.ContentHash,
		&c.LatestVersion, &c.LiveVersion, &c.OwnerID, &c.IsPublic, &c.IsDeleted,
		&c.CreatedAt, &c.UpdatedAt,
		&c.TeamName, &c.TeamSlug, &c.TeamIsDefault, &c.TeamDeleted,
		&versionsJSON, &reachRaw, &hiddenCount,
	)
	if err != nil {
		return nil, nil, nil, contractErr(err)
	}

	type encodedVer struct {
		ID                 string          `json:"id"`
		Version            int             `json:"version"`
		Content            string          `json:"content"`
		Source             string          `json:"source"`
		ContentHash        string          `json:"content_hash"`
		ContractID         string          `json:"contract_id"`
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
			return nil, nil, nil, fmt.Errorf("decode contract versions: %w", err)
		}
	}
	versions := make([]*domain.ContractVersion, 0, len(rawVers))
	for _, rv := range rawVers {
		versions = append(versions, &domain.ContractVersion{
			ID:                 rv.ID,
			Version:            rv.Version,
			Content:            rv.Content,
			Source:             rv.Source,
			ContentHash:        rv.ContentHash,
			ContractID:         rv.ContractID,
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

	var reach *domain.RulebookReach
	if includeReach {
		reach = &domain.RulebookReach{
			FollowingLatest: []domain.RulebookImporter{},
			Pinned:          []domain.RulebookImporter{},
			HiddenImporters: hiddenCount,
		}
		type encodedImp struct {
			Name          string `json:"name"`
			Version       int    `json:"version"`
			Status        string `json:"status"`
			PinnedVersion *int   `json:"pinned_version"`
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
			}
			if ri.PinnedVersion == nil {
				reach.FollowingLatest = append(reach.FollowingLatest, imp)
			} else {
				reach.Pinned = append(reach.Pinned, imp)
			}
		}
	}

	return &c, versions, reach, nil
}

func (r *ContractRepository) GetVersionsPage(ctx context.Context, contractID string, limit, offset int) ([]*domain.ContractVersion, int, error) {
	query := `SELECT ` + versionCols + `, COUNT(*) OVER() AS total_count FROM contract_versions WHERE contract_id=$1 AND is_deleted=false ORDER BY version DESC`
	args := []any{contractID}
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
		return nil, 0, fmt.Errorf("query contract versions page: %w", err)
	}
	defer rows.Close()

	var versions []*domain.ContractVersion
	var total int
	for rows.Next() {
		var v domain.ContractVersion
		if err := rows.Scan(
			&v.ID, &v.Version, &v.Content, &v.Source, &v.ContentHash,
			&v.ContractID, &v.CreatedBy, &v.Graph, &v.ExpectedDurationMs,
			&v.Status, &v.Origin, &v.GitCommit, &v.PublishedAt, &v.PublishedBy,
			&v.IsDeleted, &v.CreatedAt, &v.UpdatedAt, &total,
		); err != nil {
			return nil, 0, fmt.Errorf("scan contract version: %w", err)
		}
		versions = append(versions, &v)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("iterate versions: %w", err)
	}
	if len(versions) == 0 && offset > 0 {
		if err := r.pool.QueryRow(ctx,
			`SELECT COUNT(*) FROM contract_versions WHERE contract_id=$1 AND is_deleted=false`,
			contractID,
		).Scan(&total); err != nil {
			return nil, 0, fmt.Errorf("count contract versions: %w", err)
		}
	}
	return versions, total, nil
}
