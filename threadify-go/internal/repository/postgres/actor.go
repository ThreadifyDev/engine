package postgres

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/threadify/engine/internal/domain"
)

type ActorRepository struct {
	db *pgxpool.Pool
}

func NewActorRepository(db *pgxpool.Pool) *ActorRepository {
	return &ActorRepository{db: db}
}

// ResolveActors fetches account information and resolves connector attribution labels.
func (r *ActorRepository) ResolveActors(ctx context.Context, ids []string) ([]*domain.ActorInfo, error) {
	return r.ResolveActorsInCompany(ctx, "", ids)
}

// ResolveActorsInCompany fetches user and service account information by IDs,
// scoped to companyID when non-empty.
func (r *ActorRepository) ResolveActorsInCompany(ctx context.Context, companyID string, ids []string) ([]*domain.ActorInfo, error) {
	if len(ids) == 0 {
		return []*domain.ActorInfo{}, nil
	}

	query := `
		SELECT u.id, COALESCE(NULLIF(BTRIM(u.full_name), ''), u.email), 'user' as type, c.name as company_name
		FROM users u
		LEFT JOIN companies c ON u.company_id = c.id
		WHERE u.id = ANY($1) AND ($2 = '' OR u.company_id = $2)
		UNION ALL
		SELECT sa.id, sa.name, 'service_account' as type, c.name as company_name
		FROM service_accounts sa
		LEFT JOIN companies c ON sa.company_id = c.id
		WHERE sa.id = ANY($1) AND ($2 = '' OR sa.company_id = $2)
	`

	rows, err := r.db.Query(ctx, query, ids, companyID)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve actors: %w", err)
	}
	defer rows.Close()

	actors := make([]*domain.ActorInfo, 0, len(ids))
	for rows.Next() {
		var id, name, actorType string
		var companyName *string
		if err := rows.Scan(&id, &name, &actorType, &companyName); err != nil {
			continue // Skip invalid rows
		}
		actors = append(actors, &domain.ActorInfo{
			ID:          id,
			Name:        name,
			Type:        actorType,
			CompanyName: companyName,
		})
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating actor rows: %w", err)
	}

	resolved := make(map[string]bool, len(actors))
	for _, actor := range actors {
		resolved[actor.ID] = true
	}
	for _, id := range ids {
		if !resolved[id] {
			if actor := domain.ResolveConnectorActor(id); actor != nil {
				actors = append(actors, actor)
				resolved[id] = true
			}
		}
	}
	return actors, nil
}
