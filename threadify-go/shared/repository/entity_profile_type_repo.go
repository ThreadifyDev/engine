package repository

import (
	"context"
	"errors"
	"fmt"
	"strings"
	sharedauth "threadify-go/shared/auth"
	"threadify-go/shared/domain"
	serror "threadify-go/shared/errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type EntityProfileTypeRepo struct {
	pool *pgxpool.Pool
}

func NewEntityProfileTypeRepository(pool *pgxpool.Pool) *EntityProfileTypeRepo {
	return &EntityProfileTypeRepo{pool: pool}
}

func (r *EntityProfileTypeRepo) GetProfileTypesByCompanyID(ctx context.Context, companyID string) ([]*domain.EntityProfileType, error) {
	teamID, scoped := sharedauth.CallerTeamScope(ctx)
	query := `
		SELECT ept.id, ept.company_id, ept.team_id, ept.name, COALESCE(ept.slug, ''), ept.type,
		       COALESCE(ept.description, '') AS description, ept.archived_at, ept.created_at, ept.updated_at,
		       COALESCE(tm.name, ''), COALESCE(tm.slug, ''), COALESCE(tm.is_default, false), (tm.deleted_at IS NOT NULL)
		FROM entity_profile_type ept
		LEFT JOIN teams tm ON tm.id = ept.team_id
		WHERE ept.company_id = $1 AND ept.archived_at IS NULL
	`
	args := []any{companyID}
	if scoped {
		query += ` AND ept.team_id = $2`
		args = append(args, teamID)
	}
	query += ` ORDER BY ept.created_at ASC`

	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("get entity profile types: %w", err)
	}
	defer rows.Close()

	var profileTypes []*domain.EntityProfileType
	for rows.Next() {
		var pt domain.EntityProfileType
		if err := rows.Scan(
			&pt.ID,
			&pt.CompanyID,
			&pt.TeamID,
			&pt.Name,
			&pt.Slug,
			&pt.Type,
			&pt.Description,
			&pt.ArchivedAt,
			&pt.CreatedAt,
			&pt.UpdatedAt,
			&pt.TeamName,
			&pt.TeamSlug,
			&pt.TeamIsDefault,
			&pt.TeamDeleted,
		); err != nil {
			return nil, fmt.Errorf("get entity profile types: scan: %w", err)
		}
		profileTypes = append(profileTypes, &pt)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get entity profile types: rows: %w", err)
	}
	return profileTypes, nil
}

func (r *EntityProfileTypeRepo) GetProfileTypeByID(ctx context.Context, profileTypeID string) (*domain.EntityProfileType, error) {
	teamID, scoped := sharedauth.CallerTeamScope(ctx)
	query := `
		SELECT ept.id, ept.company_id, ept.team_id, ept.name, COALESCE(ept.slug, ''), ept.type,
		       COALESCE(ept.description, '') AS description, ept.archived_at, ept.created_at, ept.updated_at,
		       COALESCE(tm.name, ''), COALESCE(tm.slug, ''), COALESCE(tm.is_default, false), (tm.deleted_at IS NOT NULL)
		FROM entity_profile_type ept
		LEFT JOIN teams tm ON tm.id = ept.team_id
		WHERE ept.id = $1 AND ept.archived_at IS NULL
	`
	args := []any{profileTypeID}
	if scoped {
		query += ` AND ept.team_id = $2`
		args = append(args, teamID)
	}
	var pt domain.EntityProfileType
	if err := r.pool.QueryRow(ctx, query, args...).Scan(
		&pt.ID,
		&pt.CompanyID,
		&pt.TeamID,
		&pt.Name,
		&pt.Slug,
		&pt.Type,
		&pt.Description,
		&pt.ArchivedAt,
		&pt.CreatedAt,
		&pt.UpdatedAt,
		&pt.TeamName,
		&pt.TeamSlug,
		&pt.TeamIsDefault,
		&pt.TeamDeleted,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, serror.ErrEntityProfileTypeNotFound
		}
		return nil, fmt.Errorf("get entity profile type by id: %w", err)
	}
	return &pt, nil
}

func (r *EntityProfileTypeRepo) ArchiveProfileTypeBySlug(ctx context.Context, companyID, slug string) (bool, error) {
	callerTeam, restricted := sharedauth.CallerTeamScope(ctx)
	callerTeam = strings.TrimSpace(callerTeam)
	var found, updated bool
	err := r.pool.QueryRow(ctx, `
		WITH target AS (
			SELECT id, COALESCE(BTRIM(team_id), '') AS team_id
			  FROM entity_profile_type
			 WHERE company_id = $1 AND slug = $2 AND archived_at IS NULL
		),
		upd AS (
			UPDATE entity_profile_type ept
			   SET archived_at = NOW(),
			       updated_at = NOW()
			  FROM target t
			 WHERE ept.id = t.id
			   AND (NOT $3::boolean OR ($4::text <> '' AND t.team_id <> '' AND t.team_id = $4))
			RETURNING ept.id
		)
		SELECT EXISTS(SELECT 1 FROM target), EXISTS(SELECT 1 FROM upd)`,
		companyID, slug, restricted, callerTeam,
	).Scan(&found, &updated)
	if err != nil {
		return false, fmt.Errorf("archive entity profile type: %w", err)
	}
	if !found {
		return false, serror.ErrEntityProfileTypeNotFound
	}
	return updated, nil
}
