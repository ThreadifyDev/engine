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

// ThreadCreatorNames resolves the names for threads the caller can already read.
// If the account was removed, use the service recorded at creation on that
// specific thread. The same account can run steps for many different services.
func (r *ActorRepository) ThreadCreatorNames(ctx context.Context, companyID string, threadIDs []string) (map[string]string, error) {
	names := make(map[string]string, len(threadIDs))
	if companyID == "" || len(threadIDs) == 0 {
		return names, nil
	}
	rows, err := r.db.Query(ctx, `
		SELECT t.id, COALESCE(NULLIF(BTRIM(u.full_name), ''), NULLIF(BTRIM(u.email), ''),
			NULLIF(BTRIM(sa.name), ''), (
				SELECT NULLIF(BTRIM(a.actor_service), '')
				FROM thread_activities a
				WHERE a.thread_id = t.id AND a.actor = t.owner_id AND a.activity_type = 'thread_created'
				ORDER BY a.recorded_at LIMIT 1
			), '')
		FROM threads t
		LEFT JOIN users u ON u.id = t.owner_id AND u.company_id = t.company_id
		LEFT JOIN service_accounts sa ON sa.id = t.owner_id AND sa.company_id = t.company_id
		WHERE t.company_id = $1 AND t.id = ANY($2)`, companyID, threadIDs)
	if err != nil {
		return nil, fmt.Errorf("resolve thread creators: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		if name != "" {
			names[id] = name
		}
	}
	return names, rows.Err()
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
