package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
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
const versionCols = `id, version, content, source, content_hash, contract_id, created_by, graph, expected_duration_ms, status, origin, git_commit, published_at, published_by, is_deleted, created_at, updated_at`

const (
	constrContractNameActive        = "idx_contracts_name_active"
	constrContractNameCompanyActive = "idx_contracts_name_company_active"
	constrUniqueContractName        = "unique_contract_name"
)

type ContractRepository struct {
	pool *pgxpool.Pool
}

func NewContractRepository(pool *pgxpool.Pool) *ContractRepository {
	return &ContractRepository{pool: pool}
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
	for _, imp := range imports {
		_, err := tx.Exec(ctx, `
			INSERT INTO rulebook_imports (id, company_id, importer_contract_id, importer_version, target_name, pinned_version)
			VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT (importer_contract_id, importer_version, target_name) DO UPDATE SET pinned_version = EXCLUDED.pinned_version`,
			uuid.New().String(), companyID, contractID, version, imp.TargetName, imp.PinnedVersion,
		)
		if err != nil {
			return fmt.Errorf("insert rulebook import %q: %w", imp.TargetName, err)
		}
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

func (r *ContractRepository) Create(ctx context.Context, contract *domain.Contract) error {
	team, err := teams.ResolveActiveOrDefault(ctx, r.pool, contract.CompanyID, contract.TeamID, false)
	if err != nil {
		return err
	}
	contract.TeamID = team.ID

	query := `INSERT INTO contracts (` + contractCols + `)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)
		RETURNING ` + contractCols

	return contractErr(scanContract(r.pool.QueryRow(ctx, query,
		contract.ID, contract.Name, contract.CompanyID, contract.TeamID, contract.Description, contract.ContentHash,
		contract.LatestVersion, contract.LiveVersion, contract.OwnerID, contract.IsPublic, contract.IsDeleted,
		contract.CreatedAt, contract.UpdatedAt,
	), contract))
}

// CreateContractWithVersion atomically creates both contract and initial version in a single transaction
func (r *ContractRepository) CreateContractWithVersion(ctx context.Context, contract *domain.Contract, version *domain.ContractVersion) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer tx.Rollback(ctx)

	team, err := teams.ResolveActiveOrDefault(ctx, tx, contract.CompanyID, contract.TeamID, true)
	if err != nil {
		return err
	}
	contract.TeamID = team.ID

	status, origin := defaultVersionMeta(version)
	liveVersion := contract.LiveVersion
	if liveVersion == nil && status == domain.ContractVersionStatusLive {
		v := contract.LatestVersion
		liveVersion = &v
	}

	// Insert contract
	contractQuery := `INSERT INTO contracts (` + contractCols + `)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)
		RETURNING ` + contractCols

	if err := contractErr(scanContract(tx.QueryRow(ctx, contractQuery,
		contract.ID, contract.Name, contract.CompanyID, contract.TeamID, contract.Description, contract.ContentHash,
		contract.LatestVersion, liveVersion, contract.OwnerID, contract.IsPublic, contract.IsDeleted,
		contract.CreatedAt, contract.UpdatedAt,
	), contract)); err != nil {
		return err
	}

	// Insert version
	versionQuery := `INSERT INTO contract_versions (` + versionCols + `)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17)
		RETURNING ` + versionCols

	if err := versionErr(scanVersion(tx.QueryRow(ctx, versionQuery,
		version.ID, version.Version, version.Content, version.Source, version.ContentHash,
		version.ContractID, version.CreatedBy, version.Graph, version.ExpectedDurationMs,
		status, origin, version.GitCommit, version.PublishedAt, version.PublishedBy,
		version.IsDeleted, version.CreatedAt, version.UpdatedAt,
	), version)); err != nil {
		return err
	}

	if err := insertRulebookImportsTx(ctx, tx, contract.CompanyID, contract.ID, version.Version, version.Imports); err != nil {
		return err
	}

	return tx.Commit(ctx)
}

func (r *ContractRepository) Update(ctx context.Context, params domain.UpdateContractParams) (*domain.Contract, error) {
	query := `UPDATE contracts
		SET description=$1, content_hash=$2, latest_version=$3, live_version=COALESCE($4, live_version), updated_at=$5
		WHERE id=$6 AND latest_version=$7 AND is_deleted=false
		RETURNING ` + contractCols

	var c domain.Contract
	if err := scanContract(r.pool.QueryRow(ctx, query,
		params.Description, params.ContentHash, params.LatestVersion, params.LiveVersion, params.UpdatedAt,
		params.ContractID, params.ExpectedVersion,
	), &c); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			var exists bool
			r.pool.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM contracts WHERE id=$1)", params.ContractID).Scan(&exists)
			if exists {
				return nil, fmt.Errorf("concurrent update detected: version mismatch")
			}
		}
		return nil, contractErr(err)
	}
	return &c, nil
}

func (r *ContractRepository) GetByNameAndCompany(ctx context.Context, name, companyID string) (*domain.Contract, error) {
	var c domain.Contract
	if err := scanContract(r.pool.QueryRow(ctx,
		`SELECT `+contractCols+` FROM contracts WHERE name=$1 AND company_id=$2 AND is_deleted=false`,
		name, companyID,
	), &c); err != nil {
		return nil, contractErr(err)
	}
	return &c, nil
}

func (r *ContractRepository) GetByIDAndCompany(ctx context.Context, contractID, companyID string) (*domain.Contract, error) {
	var c domain.Contract
	if err := scanContract(r.pool.QueryRow(ctx,
		`SELECT `+contractCols+` FROM contracts WHERE id=$1 AND company_id=$2 AND is_deleted=false`,
		contractID, companyID,
	), &c); err != nil {
		return nil, contractErr(err)
	}
	return &c, nil
}

func (r *ContractRepository) GetByID(ctx context.Context, contractID string) (*domain.Contract, error) {
	var c domain.Contract
	if err := scanContract(r.pool.QueryRow(ctx,
		`SELECT `+contractCols+` FROM contracts WHERE id=$1 AND is_deleted=false`, contractID,
	), &c); err != nil {
		return nil, contractErr(err)
	}
	return &c, nil
}

func (r *ContractRepository) GetByName(ctx context.Context, name string) (*domain.Contract, error) {
	var c domain.Contract
	if err := scanContract(r.pool.QueryRow(ctx,
		`SELECT `+contractCols+` FROM contracts WHERE name=$1 AND is_deleted=false`, name,
	), &c); err != nil {
		return nil, contractErr(err)
	}
	return &c, nil
}

// GetByNameSummary returns a partially-populated Contract (id, name, latest_version, owner_id, team_id).
// Do not use where a full Contract is expected.
func (r *ContractRepository) GetByNameSummary(ctx context.Context, name string) (*domain.Contract, error) {
	var c domain.Contract
	if err := r.pool.QueryRow(ctx,
		`SELECT id, name, latest_version, owner_id, team_id FROM contracts WHERE name=$1 AND is_deleted=false`, name,
	).Scan(&c.ID, &c.Name, &c.LatestVersion, &c.OwnerID, &c.TeamID); err != nil {
		return nil, contractErr(err)
	}
	return &c, nil
}

func (r *ContractRepository) SoftDelete(ctx context.Context, contractID string) error {
	_, err := r.pool.Exec(ctx,
		`UPDATE contracts SET is_deleted=true, updated_at=$1 WHERE id=$2`,
		time.Now(), contractID,
	)
	return contractErr(err)
}

func (r *ContractRepository) GetAllByCompany(ctx context.Context, companyID string, opts domain.ContractListOptions) (domain.ContractListResult, error) {
	query := `SELECT ` + contractCols + ` FROM contracts WHERE company_id=$1 AND is_deleted=false`
	countQuery := `SELECT COUNT(*) FROM contracts WHERE company_id=$1 AND is_deleted=false`
	args := []interface{}{companyID}

	if clause, arg, ok := TeamScopeFromContext(ctx).ContractClause("", len(args)+1); ok {
		filter := " AND " + clause
		query += filter
		countQuery += filter
		args = append(args, arg)
	}

	if opts.Search != "" {
		filter := " AND name ILIKE $" + fmt.Sprint(len(args)+1)
		query += filter
		countQuery += filter
		args = append(args, "%"+opts.Search+"%")
	}

	var total int
	if err := r.pool.QueryRow(ctx, countQuery, args...).Scan(&total); err != nil {
		return domain.ContractListResult{}, fmt.Errorf("count contracts by company: %w", err)
	}

	query += ` ORDER BY created_at DESC`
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
	for rows.Next() {
		var c domain.Contract
		if err := scanContract(rows, &c); err != nil {
			return domain.ContractListResult{}, fmt.Errorf("scan contract: %w", err)
		}
		contracts = append(contracts, &c)
	}
	if err := rows.Err(); err != nil {
		return domain.ContractListResult{}, fmt.Errorf("iterate contracts: %w", err)
	}
	return domain.ContractListResult{Contracts: contracts, TotalCount: total}, nil
}

func (r *ContractRepository) CountByCompany(ctx context.Context, companyID string) (int, error) {
	query := `SELECT COUNT(*) FROM contracts WHERE company_id=$1 AND is_deleted=false`
	args := []interface{}{companyID}
	if clause, arg, ok := TeamScopeFromContext(ctx).ContractClause("", len(args)+1); ok {
		query += " AND " + clause
		args = append(args, arg)
	}
	var count int
	if err := r.pool.QueryRow(ctx, query, args...).Scan(&count); err != nil {
		return 0, fmt.Errorf("count contracts by company: %w", err)
	}
	return count, nil
}

func (r *ContractRepository) CreateVersion(ctx context.Context, v *domain.ContractVersion) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer tx.Rollback(ctx)

	status, origin := defaultVersionMeta(v)
	query := `INSERT INTO contract_versions (` + versionCols + `)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17)
		RETURNING ` + versionCols

	if err := versionErr(scanVersion(tx.QueryRow(ctx, query,
		v.ID, v.Version, v.Content, v.Source, v.ContentHash,
		v.ContractID, v.CreatedBy, v.Graph, v.ExpectedDurationMs,
		status, origin, v.GitCommit, v.PublishedAt, v.PublishedBy,
		v.IsDeleted, v.CreatedAt, v.UpdatedAt,
	), v)); err != nil {
		return err
	}

	if len(v.Imports) > 0 {
		var companyID string
		if err := tx.QueryRow(ctx, `SELECT company_id FROM contracts WHERE id=$1`, v.ContractID).Scan(&companyID); err != nil {
			return fmt.Errorf("lookup contract company for imports: %w", err)
		}
		if err := insertRulebookImportsTx(ctx, tx, companyID, v.ContractID, v.Version, v.Imports); err != nil {
			return err
		}
	}

	return tx.Commit(ctx)
}

// SetVersionStatus transitions a version's lifecycle status and optionally advances contracts.live_version.
func (r *ContractRepository) SetVersionStatus(
	ctx context.Context,
	contractID string,
	version int,
	status string,
	publishedBy *string,
	publishedAt *time.Time,
	setLive bool,
) (*domain.Contract, *domain.ContractVersion, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("begin transaction: %w", err)
	}
	defer tx.Rollback(ctx)

	now := time.Now()
	var v domain.ContractVersion
	err = scanVersion(tx.QueryRow(ctx, `
		UPDATE contract_versions
		SET status=$1, published_by=COALESCE($2, published_by), published_at=COALESCE($3, published_at), updated_at=$4
		WHERE contract_id=$5 AND version=$6 AND is_deleted=false
		RETURNING `+versionCols,
		status, publishedBy, publishedAt, now, contractID, version,
	), &v)
	if err != nil {
		return nil, nil, versionErr(err)
	}

	var c domain.Contract
	if setLive {
		err = scanContract(tx.QueryRow(ctx, `
			UPDATE contracts
			SET live_version=$1, updated_at=$2
			WHERE id=$3 AND is_deleted=false
			RETURNING `+contractCols,
			version, now, contractID,
		), &c)
	} else {
		err = scanContract(tx.QueryRow(ctx, `
			SELECT `+contractCols+` FROM contracts WHERE id=$1 AND is_deleted=false`,
			contractID,
		), &c)
	}
	if err != nil {
		return nil, nil, contractErr(err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, nil, fmt.Errorf("commit status transition: %w", err)
	}
	return &c, &v, nil
}

// GetImporters returns all active rulebooks in the company visible to the caller's TeamScope
// whose live (or latest) version imports targetName, separated into latest-followers and
// version-pinned importers, plus the count of importers hidden by team visibility.
func (r *ContractRepository) GetImporters(ctx context.Context, companyID, targetName string) (*domain.RulebookReach, error) {
	scope := TeamScopeFromContext(ctx)
	query := `
		SELECT c.name, cv.version, cv.status, ri.pinned_version
		FROM rulebook_imports ri
		JOIN contracts c ON c.id = ri.importer_contract_id AND c.is_deleted = false
		JOIN contract_versions cv ON cv.contract_id = c.id
			AND cv.version = COALESCE(c.live_version, c.latest_version)
			AND cv.is_deleted = false
			AND ri.importer_version = cv.version
		WHERE ri.company_id = $1 AND ri.target_name = $2`
	args := []interface{}{companyID, targetName}
	if clause, arg, ok := scope.ContractClause("c", len(args)+1); ok {
		query += " AND " + clause
		args = append(args, arg)
	}
	query += ` ORDER BY c.name ASC`

	rows, err := r.pool.Query(ctx, query, args...)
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
		if err := rows.Scan(&imp.Name, &imp.Version, &imp.Status, &imp.PinnedVersion); err != nil {
			return nil, fmt.Errorf("scan rulebook importer: %w", err)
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
	if !scope.All {
		hidden, err := r.CountHiddenImporters(ctx, companyID, targetName)
		if err != nil {
			return nil, err
		}
		reach.HiddenImporters = hidden
	}
	return reach, nil
}

// CountHiddenImporters returns the number of active rulebooks importing targetName
// that belong to teams outside the caller's TeamScope.
func (r *ContractRepository) CountHiddenImporters(ctx context.Context, companyID, targetName string) (int, error) {
	scope := TeamScopeFromContext(ctx)
	if scope.All {
		return 0, nil
	}
	teamIDs := scope.TeamIDs
	if teamIDs == nil {
		teamIDs = []string{}
	}
	var count int
	err := r.pool.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM rulebook_imports ri
		JOIN contracts c ON c.id = ri.importer_contract_id AND c.is_deleted = false
		JOIN contract_versions cv ON cv.contract_id = c.id
			AND cv.version = COALESCE(c.live_version, c.latest_version)
			AND cv.is_deleted = false
			AND ri.importer_version = cv.version
		WHERE ri.company_id = $1 AND ri.target_name = $2
		  AND NOT (COALESCE(c.team_id, '') = ANY($3))`,
		companyID, targetName, teamIDs,
	).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("count hidden rulebook importers: %w", err)
	}
	return count, nil
}

func (r *ContractRepository) GetVersion(ctx context.Context, contractID string, version int) (*domain.ContractVersion, error) {
	var v domain.ContractVersion
	if err := scanVersion(r.pool.QueryRow(ctx,
		`SELECT `+versionCols+` FROM contract_versions WHERE contract_id=$1 AND version=$2 AND is_deleted=false`,
		contractID, version,
	), &v); err != nil {
		return nil, versionErr(err)
	}
	return &v, nil
}

func (r *ContractRepository) GetLatestVersion(ctx context.Context, contractID string) (*domain.ContractVersion, error) {
	var v domain.ContractVersion
	if err := scanVersion(r.pool.QueryRow(ctx,
		`SELECT `+versionCols+` FROM contract_versions WHERE contract_id=$1 AND is_deleted=false ORDER BY version DESC LIMIT 1`,
		contractID,
	), &v); err != nil {
		return nil, versionErr(err)
	}
	return &v, nil
}

func (r *ContractRepository) GetAllVersions(ctx context.Context, contractID string) ([]*domain.ContractVersion, error) {
	rows, err := r.pool.Query(ctx,
		`SELECT `+versionCols+` FROM contract_versions WHERE contract_id=$1 AND is_deleted=false ORDER BY version DESC`,
		contractID,
	)
	if err != nil {
		return nil, fmt.Errorf("query contract versions: %w", err)
	}
	defer rows.Close()

	var versions []*domain.ContractVersion
	for rows.Next() {
		var v domain.ContractVersion
		if err := scanVersion(rows, &v); err != nil {
			return nil, fmt.Errorf("scan contract version: %w", err)
		}
		versions = append(versions, &v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate versions: %w", err)
	}
	return versions, nil
}

func (r *ContractRepository) SoftDeleteVersion(ctx context.Context, contractID string, version int) error {
	_, err := r.pool.Exec(ctx,
		`UPDATE contract_versions SET is_deleted=true, updated_at=$1 WHERE contract_id=$2 AND version=$3`,
		time.Now(), contractID, version,
	)
	if err != nil {
		return fmt.Errorf("soft delete version: %w", err)
	}
	return nil
}
