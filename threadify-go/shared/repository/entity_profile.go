package repository

import (
	"context"
	"errors"
	"fmt"
	sharedauth "threadify-go/shared/auth"
	"threadify-go/shared/domain"
	serror "threadify-go/shared/errors"
	"threadify-go/shared/registry"
	"threadify-go/shared/slug"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type EntityProfileRepo struct {
	pool *pgxpool.Pool
}

func NewEntityProfileRepo(pool *pgxpool.Pool) *EntityProfileRepo {
	return &EntityProfileRepo{pool: pool}
}

type upsertNamedProfileRow struct {
	typeExists bool
	upserted   bool
	profile    domain.EntityProfile
	createdAt  *time.Time
	activeAt   *time.Time
}

func resolveProfileLimit(companyID string) (int64, error) {
	licensed := registry.Default()
	if licensed == nil {
		return -1, nil
	}
	if err := licensed.CheckCompany(companyID); err != nil {
		return 0, err
	}
	snapshot, err := licensed.Snapshot()
	if err != nil {
		return 0, err
	}
	return snapshot.Entitlements.EntityProfileLimit, nil
}

func (r *EntityProfileRepo) upsertNamedProfileUnbounded(
	ctx context.Context,
	candidateID, companyID, profileTypeID, refKey, name string,
	scoped bool,
	teamID string,
) (upsertNamedProfileRow, error) {
	var row upsertNamedProfileRow
	err := r.pool.QueryRow(ctx, `
		WITH valid_type AS (
			SELECT id
			  FROM entity_profile_type
			 WHERE id = $3
			   AND company_id = $2
			   AND archived_at IS NULL
			   AND (NOT $6::boolean OR team_id = $7)
		),
		ins AS (
			INSERT INTO entity_profile (id, company_id, entity_profile_type_id, name, ref_key)
			SELECT $1, $2, $3, $4, $5
			  FROM valid_type
			ON CONFLICT (entity_profile_type_id, ref_key) DO UPDATE SET
				name = EXCLUDED.name,
				last_active_at = NOW()
			RETURNING id, company_id, entity_profile_type_id, name, ref_key, created_at, last_active_at
		)
		SELECT
			EXISTS (SELECT 1 FROM valid_type),
			EXISTS (SELECT 1 FROM ins),
			COALESCE((SELECT id FROM ins), ''),
			COALESCE((SELECT company_id FROM ins), ''),
			COALESCE((SELECT entity_profile_type_id FROM ins), ''),
			COALESCE((SELECT name FROM ins), ''),
			COALESCE((SELECT ref_key FROM ins), ''),
			(SELECT created_at FROM ins),
			(SELECT last_active_at FROM ins)`,
		candidateID, companyID, profileTypeID, name, refKey, scoped, teamID,
	).Scan(
		&row.typeExists, &row.upserted,
		&row.profile.ID, &row.profile.CompanyID, &row.profile.ProfileTypeID,
		&row.profile.Name, &row.profile.RefKey, &row.createdAt, &row.activeAt,
	)
	return row, err
}

func (r *EntityProfileRepo) upsertNamedProfileWithLimit(
	ctx context.Context,
	candidateID, companyID, profileTypeID, refKey, name string,
	limit int64,
	scoped bool,
	teamID string,
) (upsertNamedProfileRow, error) {
	var row upsertNamedProfileRow
	conn, err := r.pool.Acquire(ctx)
	if err != nil {
		return row, err
	}
	defer releaseConnWithRollback(conn)

	batch := &pgx.Batch{}
	batch.Queue("BEGIN")
	batch.Queue(`SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "threadify:profiles:"+companyID)
	batch.Queue(`
		WITH valid_type AS (
			SELECT id
			  FROM entity_profile_type
			 WHERE id = $3
			   AND company_id = $2
			   AND archived_at IS NULL
			   AND (NOT $7::boolean OR team_id = $8)
		),
		existing AS (
			SELECT 1 AS hit
			  FROM entity_profile, valid_type
			 WHERE company_id = $2
			   AND entity_profile_type_id = $3
			   AND ref_key = $5
		),
		allowed AS (
			SELECT 1 AS ok
			  FROM valid_type
			 WHERE EXISTS (SELECT 1 FROM existing)
			    OR (SELECT COUNT(*) FROM entity_profile WHERE company_id = $2) < $6::bigint
		),
		ins AS (
			INSERT INTO entity_profile (id, company_id, entity_profile_type_id, name, ref_key)
			SELECT $1, $2, $3, $4, $5
			  FROM allowed
			ON CONFLICT (entity_profile_type_id, ref_key) DO UPDATE SET
				name = EXCLUDED.name,
				last_active_at = NOW()
			RETURNING id, company_id, entity_profile_type_id, name, ref_key, created_at, last_active_at
		)
		SELECT
			EXISTS (SELECT 1 FROM valid_type),
			EXISTS (SELECT 1 FROM ins),
			COALESCE((SELECT id FROM ins), ''),
			COALESCE((SELECT company_id FROM ins), ''),
			COALESCE((SELECT entity_profile_type_id FROM ins), ''),
			COALESCE((SELECT name FROM ins), ''),
			COALESCE((SELECT ref_key FROM ins), ''),
			(SELECT created_at FROM ins),
			(SELECT last_active_at FROM ins)`,
		candidateID, companyID, profileTypeID, name, refKey, limit, scoped, teamID,
	)
	batch.Queue("COMMIT")

	br := conn.SendBatch(ctx, batch)
	_, errBegin := br.Exec()
	_, errLock := br.Exec()
	errUpsert := br.QueryRow().Scan(
		&row.typeExists, &row.upserted,
		&row.profile.ID, &row.profile.CompanyID, &row.profile.ProfileTypeID,
		&row.profile.Name, &row.profile.RefKey, &row.createdAt, &row.activeAt,
	)
	_, errCommit := br.Exec()
	errClose := br.Close()

	return row, firstErr(errBegin, errLock, errUpsert, errCommit, errClose)
}

func releaseConnWithRollback(conn *pgxpool.Conn) {
	if conn.Conn().PgConn().TxStatus() != 'I' {
		rbCtx, rbCancel := context.WithTimeout(context.Background(), 3*time.Second)
		_, _ = conn.Exec(rbCtx, "ROLLBACK")
		rbCancel()
	}
	conn.Release()
}

func firstErr(errs ...error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}

// UpsertNamedProfile validates that profileTypeID exists, belongs to companyID (and CallerTeamScope),
// and is not archived, enforces the Registry EntityProfileLimit under company advisory lock, and
// upserts + returns the resulting EntityProfile in a single network round-trip.
func (r *EntityProfileRepo) UpsertNamedProfile(ctx context.Context, candidateID, companyID, profileTypeID, refKey, name string) (*domain.EntityProfile, error) {
	limit, err := resolveProfileLimit(companyID)
	if err != nil {
		return nil, err
	}

	teamID, scoped := sharedauth.CallerTeamScope(ctx)
	var row upsertNamedProfileRow
	if limit == -1 {
		row, err = r.upsertNamedProfileUnbounded(ctx, candidateID, companyID, profileTypeID, refKey, name, scoped, teamID)
	} else {
		row, err = r.upsertNamedProfileWithLimit(ctx, candidateID, companyID, profileTypeID, refKey, name, limit, scoped, teamID)
	}
	if err != nil {
		return nil, err
	}

	if !row.typeExists {
		return nil, serror.ErrEntityProfileTypeNotFound
	}
	if !row.upserted {
		return nil, registry.ErrLimit
	}
	if row.createdAt != nil {
		row.profile.CreatedAt = *row.createdAt
	}
	if row.activeAt != nil {
		row.profile.LastActiveAt = *row.activeAt
	}
	return &row.profile, nil
}

// GetProfileWithTypeByID loads an entity profile together with its non-archived profile type,
// metrics config, and owning team in a single SQL JOIN round-trip.
func (r *EntityProfileRepo) GetProfileWithTypeByID(ctx context.Context, companyID, profileID string) (*domain.EntityProfile, *domain.EntityProfileType, error) {
	teamID, scoped := sharedauth.CallerTeamScope(ctx)
	query := `
		SELECT
			ep.id, ep.company_id, ep.entity_profile_type_id, ep.name, ep.ref_key, ep.created_at, ep.last_active_at,
			ept.id, ept.company_id, ept.team_id, ept.name, ept.slug, ept.type,
			COALESCE(ept.description, ''), ept.archived_at, ept.created_at, ept.updated_at,
			COALESCE(tm.name, ''), COALESCE(tm.slug, ''), COALESCE(tm.is_default, false), (tm.deleted_at IS NOT NULL),
			` + eptMetricsSubquery + `
		FROM entity_profile ep
		JOIN entity_profile_type ept ON ept.id = ep.entity_profile_type_id AND ept.archived_at IS NULL
		LEFT JOIN teams tm ON tm.id = ept.team_id
		WHERE ep.company_id = $1 AND ep.id = $2`
	args := []any{companyID, profileID}
	if scoped {
		query += ` AND ept.team_id = $3`
		args = append(args, teamID)
	}

	var p domain.EntityProfile
	var pt domain.EntityProfileType
	var metricsRaw []byte
	if err := r.pool.QueryRow(ctx, query, args...).Scan(
		&p.ID, &p.CompanyID, &p.ProfileTypeID, &p.Name, &p.RefKey, &p.CreatedAt, &p.LastActiveAt,
		&pt.ID, &pt.CompanyID, &pt.TeamID, &pt.Name, &pt.Slug, &pt.Type,
		&pt.Description, &pt.ArchivedAt, &pt.CreatedAt, &pt.UpdatedAt,
		&pt.TeamName, &pt.TeamSlug, &pt.TeamIsDefault, &pt.TeamDeleted,
		&metricsRaw,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil, nil
		}
		return nil, nil, err
	}
	metrics, err := decodeEPTMetrics(metricsRaw)
	if err != nil {
		return nil, nil, err
	}
	pt.Metrics = metrics
	return &p, &pt, nil
}

// GetProfileWithTypeByTypeName loads an entity profile by type slug + refKey together with its
// profile type, metrics config, and owning team in a single SQL JOIN round-trip.
func (r *EntityProfileRepo) GetProfileWithTypeByTypeName(ctx context.Context, companyID, typeSlug, refKey string) (*domain.EntityProfile, *domain.EntityProfileType, error) {
	teamID, scoped := sharedauth.CallerTeamScope(ctx)
	query := `
		SELECT
			ep.id, ep.company_id, ep.entity_profile_type_id, ep.name, ep.ref_key, ep.created_at, ep.last_active_at,
			(ept.archived_at IS NULL) AS type_active,
			ept.id, ept.company_id, ept.team_id, ept.name, ept.slug, ept.type,
			COALESCE(ept.description, ''), ept.archived_at, ept.created_at, ept.updated_at,
			COALESCE(tm.name, ''), COALESCE(tm.slug, ''), COALESCE(tm.is_default, false), (tm.deleted_at IS NOT NULL),
			` + eptMetricsSubquery + `
		FROM entity_profile ep
		JOIN entity_profile_type ept ON ept.id = ep.entity_profile_type_id
		LEFT JOIN teams tm ON tm.id = ept.team_id
		WHERE ep.company_id = $1 AND ept.slug IN ($2, $4) AND ep.ref_key = $3`
	args := []any{companyID, typeSlug, refKey, slug.ToSlug(typeSlug)}
	if scoped {
		query += ` AND ept.team_id = $5`
		args = append(args, teamID)
	}

	var p domain.EntityProfile
	var pt domain.EntityProfileType
	var typeActive bool
	var metricsRaw []byte
	if err := r.pool.QueryRow(ctx, query, args...).Scan(
		&p.ID, &p.CompanyID, &p.ProfileTypeID, &p.Name, &p.RefKey, &p.CreatedAt, &p.LastActiveAt,
		&typeActive,
		&pt.ID, &pt.CompanyID, &pt.TeamID, &pt.Name, &pt.Slug, &pt.Type,
		&pt.Description, &pt.ArchivedAt, &pt.CreatedAt, &pt.UpdatedAt,
		&pt.TeamName, &pt.TeamSlug, &pt.TeamIsDefault, &pt.TeamDeleted,
		&metricsRaw,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil, nil
		}
		return nil, nil, err
	}
	if !typeActive {
		return &p, nil, nil
	}
	metrics, err := decodeEPTMetrics(metricsRaw)
	if err != nil {
		return &p, nil, nil
	}
	pt.Metrics = metrics
	return &p, &pt, nil
}

// ListProfilesWithType loads paginated entity profiles for a type slug AND the profile type metadata
// (including metrics config and owning team) in a single SQL CTE round-trip (even when 0 profiles exist).
func (r *EntityProfileRepo) ListProfilesWithType(ctx context.Context, companyID, typeName, search string, limit, offset int) ([]*domain.EntityProfile, int, *domain.EntityProfileType, error) {
	teamID, scoped := sharedauth.CallerTeamScope(ctx)
	hasSearch := search != ""
	var searchPattern string
	if hasSearch {
		searchPattern = "%" + search + "%"
	}

	teamClause := ""
	args := []any{companyID, typeName, hasSearch, searchPattern, limit, offset, slug.ToSlug(typeName)}
	if scoped {
		teamClause = ` AND ept.team_id = $8`
		args = append(args, teamID)
	}

	query := `
		WITH target_type AS (
			SELECT ept.id, ept.company_id, ept.team_id, ept.name, ept.slug, ept.type,
			       COALESCE(ept.description, '') AS description, ept.archived_at, ept.created_at, ept.updated_at,
			       COALESCE(tm.name, '') AS team_name, COALESCE(tm.slug, '') AS team_slug,
			       COALESCE(tm.is_default, false) AS team_is_default, (tm.deleted_at IS NOT NULL) AS team_deleted,
			       ` + eptMetricsSubquery + `
			FROM entity_profile_type ept
			LEFT JOIN teams tm ON tm.id = ept.team_id
			WHERE ept.company_id = $1 AND ept.slug IN ($2, $7) AND ept.archived_at IS NULL` + teamClause + `
			LIMIT 1
		),
		matched_profiles AS (
			SELECT ep.id, ep.company_id, ep.entity_profile_type_id, ep.name, ep.ref_key, ep.created_at, ep.last_active_at,
			       COUNT(*) OVER() AS total_count
			FROM entity_profile ep
			JOIN target_type tt ON tt.id = ep.entity_profile_type_id
			WHERE ep.company_id = $1
			  AND (NOT $3 OR ep.name ILIKE $4 OR ep.ref_key ILIKE $4)
			ORDER BY ep.last_active_at DESC
			LIMIT $5 OFFSET $6
		),
		total_when_empty AS (
			SELECT CASE
				WHEN $6::int > 0 AND NOT EXISTS (SELECT 1 FROM matched_profiles)
				THEN (
					SELECT COUNT(*)
					FROM entity_profile ep
					JOIN target_type tt ON tt.id = ep.entity_profile_type_id
					WHERE ep.company_id = $1
					  AND (NOT $3 OR ep.name ILIKE $4 OR ep.ref_key ILIKE $4)
				)
				ELSE 0
			END AS cnt
		)
		SELECT
			tt.id, tt.company_id, tt.team_id, tt.name, tt.slug, tt.type,
			tt.description, tt.archived_at, tt.created_at, tt.updated_at,
			tt.team_name, tt.team_slug, tt.team_is_default, tt.team_deleted, tt.metrics_json,
			mp.id, mp.company_id, mp.entity_profile_type_id, mp.name, mp.ref_key, mp.created_at, mp.last_active_at,
			COALESCE(mp.total_count, (SELECT cnt FROM total_when_empty))::int
		FROM target_type tt
		LEFT JOIN matched_profiles mp ON true
		ORDER BY mp.last_active_at DESC NULLS LAST`

	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, 0, nil, fmt.Errorf("list profiles with type: %w", err)
	}
	defer rows.Close()

	var (
		pt      *domain.EntityProfileType
		results []*domain.EntityProfile
		total   int
	)
	for rows.Next() {
		curPT, metricsRaw, profile, rowTotal, err := scanProfileWithTypeRow(rows)
		if err != nil {
			return nil, 0, nil, err
		}
		if pt == nil {
			metrics, err := decodeEPTMetrics(metricsRaw)
			if err != nil {
				return nil, 0, nil, err
			}
			curPT.Metrics = metrics
			pt = &curPT
		}
		total = rowTotal
		if profile != nil {
			results = append(results, profile)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, 0, nil, fmt.Errorf("iterate profiles with type: %w", err)
	}
	return results, total, pt, nil
}

func scanProfileWithTypeRow(rows pgx.Rows) (domain.EntityProfileType, []byte, *domain.EntityProfile, int, error) {
	var (
		curPT                                 domain.EntityProfileType
		metricsRaw                            []byte
		pID, pCompID, pTypeID, pName, pRefKey *string
		pCreatedAt, pLastActiveAt             *time.Time
		rowTotal                              int
	)
	if err := rows.Scan(
		&curPT.ID, &curPT.CompanyID, &curPT.TeamID, &curPT.Name, &curPT.Slug, &curPT.Type,
		&curPT.Description, &curPT.ArchivedAt, &curPT.CreatedAt, &curPT.UpdatedAt,
		&curPT.TeamName, &curPT.TeamSlug, &curPT.TeamIsDefault, &curPT.TeamDeleted, &metricsRaw,
		&pID, &pCompID, &pTypeID, &pName, &pRefKey, &pCreatedAt, &pLastActiveAt,
		&rowTotal,
	); err != nil {
		return curPT, nil, nil, 0, fmt.Errorf("scan profiles with type: %w", err)
	}
	if pID == nil {
		return curPT, metricsRaw, nil, rowTotal, nil
	}
	profile := &domain.EntityProfile{
		ID:            *pID,
		CompanyID:     derefString(pCompID),
		ProfileTypeID: derefString(pTypeID),
		Name:          derefString(pName),
		RefKey:        derefString(pRefKey),
		CreatedAt:     *pCreatedAt,
		LastActiveAt:  *pLastActiveAt,
	}
	return curPT, metricsRaw, profile, rowTotal, nil
}

func derefString(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
