package repository

import (
	"context"
	"fmt"
	sharedauth "threadify-go/shared/auth"
	"threadify-go/shared/domain"
	"threadify-go/shared/registry"

	"github.com/jackc/pgx/v5/pgxpool"
)

type EntityProfileRepo struct {
	pool *pgxpool.Pool
}

func NewEntityProfileRepo(pool *pgxpool.Pool) *EntityProfileRepo {
	return &EntityProfileRepo{pool: pool}
}

func (r *EntityProfileRepo) CreateProfile(ctx context.Context, profile *domain.EntityProfile) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := registry.GuardProfileCreation(ctx, tx, profile.CompanyID, 0); err != nil {
		return err
	}
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM entity_profile WHERE company_id=$1 AND entity_profile_type_id=$2 AND ref_key=$3)`, profile.CompanyID, profile.ProfileTypeID, profile.RefKey).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		if err := registry.GuardProfileCreation(ctx, tx, profile.CompanyID, 1); err != nil {
			return err
		}
	}

	query := `
		INSERT INTO entity_profile (id, company_id, entity_profile_type_id, name, ref_key)
		VALUES ($1, $2, $3, $4, $5) ON CONFLICT (entity_profile_type_id, ref_key) DO UPDATE SET
			name = EXCLUDED.name,
			last_active_at = NOW()
	`
	_, err = tx.Exec(ctx, query, profile.ID, profile.CompanyID, profile.ProfileTypeID, profile.Name, profile.RefKey)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *EntityProfileRepo) GetProfileByRefKey(ctx context.Context, companyID, profileTypeID, refKey string) (*domain.EntityProfile, error) {
	teamID, scoped := sharedauth.CallerTeamScope(ctx)
	query := `
		SELECT ep.id, ep.company_id, ep.entity_profile_type_id, ep.name, ep.ref_key, ep.created_at, ep.last_active_at
		FROM entity_profile ep
		JOIN entity_profile_type ept ON ept.id = ep.entity_profile_type_id
		WHERE ep.company_id = $1 AND ep.entity_profile_type_id = $2 AND ep.ref_key = $3
	`
	args := []any{companyID, profileTypeID, refKey}
	if scoped {
		query += ` AND ept.team_id = $4`
		args = append(args, teamID)
	}
	row := r.pool.QueryRow(ctx, query, args...)
	var profile domain.EntityProfile
	err := row.Scan(&profile.ID, &profile.CompanyID, &profile.ProfileTypeID, &profile.Name, &profile.RefKey, &profile.CreatedAt, &profile.LastActiveAt)
	return &profile, err
}

func (r *EntityProfileRepo) GetProfileByID(ctx context.Context, companyID, profileID string) (*domain.EntityProfile, error) {
	teamID, scoped := sharedauth.CallerTeamScope(ctx)
	query := `
		SELECT ep.id, ep.company_id, ep.entity_profile_type_id, ep.name, ep.ref_key, ep.created_at, ep.last_active_at
		FROM entity_profile ep
		JOIN entity_profile_type ept ON ept.id = ep.entity_profile_type_id
		WHERE ep.company_id = $1 AND ep.id = $2
	`
	args := []any{companyID, profileID}
	if scoped {
		query += ` AND ept.team_id = $3`
		args = append(args, teamID)
	}
	row := r.pool.QueryRow(ctx, query, args...)
	var profile domain.EntityProfile
	err := row.Scan(&profile.ID, &profile.CompanyID, &profile.ProfileTypeID, &profile.Name, &profile.RefKey, &profile.CreatedAt, &profile.LastActiveAt)
	return &profile, err
}

func (r *EntityProfileRepo) GetProfileByTypeName(ctx context.Context, companyID, typeSlug, refKey string) (*domain.EntityProfile, error) {
	teamID, scoped := sharedauth.CallerTeamScope(ctx)
	query := `
		SELECT ep.id, ep.company_id, ep.entity_profile_type_id, ep.name, ep.ref_key, ep.created_at, ep.last_active_at
		FROM entity_profile ep
		JOIN entity_profile_type ept ON ept.id = ep.entity_profile_type_id
		WHERE ep.company_id = $1 AND ept.slug = $2 AND ep.ref_key = $3
	`
	args := []any{companyID, typeSlug, refKey}
	if scoped {
		query += ` AND ept.team_id = $4`
		args = append(args, teamID)
	}
	row := r.pool.QueryRow(ctx, query, args...)
	var profile domain.EntityProfile
	err := row.Scan(&profile.ID, &profile.CompanyID, &profile.ProfileTypeID, &profile.Name, &profile.RefKey, &profile.CreatedAt, &profile.LastActiveAt)
	return &profile, err
}

func (r *EntityProfileRepo) ListProfilesByType(ctx context.Context, companyID, typeName, search string, limit, offset int) ([]*domain.EntityProfile, int, error) {
	teamID, scoped := sharedauth.CallerTeamScope(ctx)
	query := `
			SELECT
	    ep.id, ep.company_id, ep.entity_profile_type_id, ep.name, ep.ref_key, ep.created_at, ep.last_active_at,
	    COUNT(*) OVER() AS total_count
			FROM entity_profile ep
			JOIN entity_profile_type ept ON ept.id = ep.entity_profile_type_id
			WHERE ep.company_id = $1
			AND ept.slug = $2
			AND ept.archived_at IS NULL
			AND (NOT $3 OR ep.name ILIKE $4 OR ep.ref_key ILIKE $4)
	`

	hasSearch := search != ""
	var searchPattern string
	if hasSearch {
		searchPattern = "%" + search + "%"
	}

	args := []any{
		companyID,
		typeName,
		hasSearch,
		searchPattern,
	}
	if scoped {
		query += ` AND ept.team_id = $5 ORDER BY ep.last_active_at DESC LIMIT $6 OFFSET $7`
		args = append(args, teamID, limit, offset)
	} else {
		query += ` ORDER BY ep.last_active_at DESC LIMIT $5 OFFSET $6`
		args = append(args, limit, offset)
	}

	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("list profiles by type: query: %w", err)
	}
	defer rows.Close()

	var (
		results []*domain.EntityProfile
		total   int
	)
	for rows.Next() {
		var p domain.EntityProfile

		if err := rows.Scan(
			&p.ID, &p.CompanyID, &p.ProfileTypeID, &p.Name, &p.RefKey, &p.CreatedAt, &p.LastActiveAt,
			&total,
		); err != nil {
			return nil, 0, fmt.Errorf("list profiles by type: %w", err)
		}

		results = append(results, &p)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("list profiles by type: rows: %w", err)
	}
	return results, total, nil
}
