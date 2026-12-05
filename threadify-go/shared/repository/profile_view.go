package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	sharedauth "threadify-go/shared/auth"
	"threadify-go/shared/domain"
	serror "threadify-go/shared/errors"
)

type ProfileViewRepository struct{ pool *pgxpool.Pool }

func NewProfileViewRepository(pool *pgxpool.Pool) *ProfileViewRepository {
	return &ProfileViewRepository{pool: pool}
}

const profileViewColumns = `id, view_definition, view_requests, view_revision, view_updated_at, COALESCE(view_updated_by, '')`

func scanProfileView(row pgx.Row) (*domain.SavedProfileView, error) {
	var out domain.SavedProfileView
	var definition, requests []byte
	if err := row.Scan(&out.ProfileTypeID, &definition, &requests, &out.Revision, &out.UpdatedAt, &out.UpdatedBy); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, serror.ErrEntityProfileTypeNotFound
		}
		return nil, err
	}
	out.Requests = []domain.ProfileViewRequest{}
	if len(definition) > 0 {
		if err := json.Unmarshal(definition, &out.Definition); err != nil {
			return nil, err
		}
		if err := out.Definition.Validate(); err != nil {
			return nil, fmt.Errorf("invalid saved profile view: %w", err)
		}
		if err := json.Unmarshal(requests, &out.Requests); err != nil {
			return nil, err
		}
	}
	return &out, nil
}
func (r *ProfileViewRepository) Get(ctx context.Context, companyID, typeID string) (*domain.SavedProfileView, error) {
	teamID, scoped := sharedauth.CallerTeamScope(ctx)
	query := `SELECT ` + profileViewColumns + ` FROM entity_profile_type WHERE company_id=$1 AND id=$2 AND archived_at IS NULL`
	args := []any{companyID, typeID}
	if scoped {
		query += ` AND team_id=$3`
		args = append(args, teamID)
	}
	return scanProfileView(r.pool.QueryRow(ctx, query, args...))
}
