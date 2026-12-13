package repository

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	serror "threadify-go/shared/errors"
	"threadify-go/shared/management/domain"
	"threadify-go/shared/teams"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

type serviceAccountRepository struct {
	pool *pgxpool.Pool
}

func NewServiceAccountRepository(pool *pgxpool.Pool) domain.ServiceAccountRepository {
	return &serviceAccountRepository{pool: pool}
}

// CreateWithRole resolves the active/default team, inserts the service account, and assigns its
// API-level role in a single atomic SQL CTE round-trip.
func (r *serviceAccountRepository) CreateWithRole(ctx context.Context, sa *domain.ServiceAccount, roleName, assignedBy string) error {
	teamRef := strings.TrimSpace(sa.TeamID)
	var (
		teamFound      bool
		teamDeleted    bool
		resolvedTeamID string
	)
	err := r.pool.QueryRow(ctx, `
		WITH resolved_team AS (
			SELECT id, (deleted_at IS NOT NULL) AS deleted
			  FROM teams
			 WHERE (
			     ($2::text <> '' AND company_id = $1 AND (id = $2 OR slug = $2))
			     OR ($2::text = '' AND is_default = true AND ($1::text = '' OR company_id = $1))
			 )
			 ORDER BY (id = $2) DESC, (deleted_at IS NULL) DESC, deleted_at DESC NULLS FIRST
			 LIMIT 1
			 FOR KEY SHARE
		),
		ins_sa AS (
			INSERT INTO service_accounts (id, company_id, team_id, name, description, is_active, created_by, created_at, updated_at)
			SELECT $3, $1, rt.id, $4, $5, $6, $7, $8, $9
			  FROM resolved_team rt
			 WHERE NOT rt.deleted
			RETURNING id, team_id
		),
		ins_role AS (
			INSERT INTO user_roles (principal_id, principal_type, role_name, assigned_by)
			SELECT s.id, 'service_account', $10, $11
			  FROM ins_sa s
			ON CONFLICT (principal_id, role_name) DO NOTHING
		)
		SELECT EXISTS(SELECT 1 FROM resolved_team),
		       COALESCE((SELECT deleted FROM resolved_team), false),
		       COALESCE((SELECT team_id FROM ins_sa), '')`,
		sa.CompanyID, teamRef,
		sa.ID, sa.Name, sa.Description, sa.IsActive, sa.CreatedBy, sa.CreatedAt, sa.UpdatedAt,
		roleName, assignedBy,
	).Scan(&teamFound, &teamDeleted, &resolvedTeamID)
	if err != nil {
		return err
	}
	if !teamFound {
		return teams.ErrNotFound
	}
	if teamDeleted {
		return teams.ErrTeamDeleted
	}
	sa.TeamID = resolvedTeamID
	return nil
}

func (r *serviceAccountRepository) FindByID(ctx context.Context, id string) (*domain.ServiceAccount, error) {
	query := `
		SELECT id, company_id, team_id, name, description, is_active, created_by, last_used_at, created_at, updated_at
		FROM service_accounts
		WHERE id = $1
	`
	var sa domain.ServiceAccount
	err := r.pool.QueryRow(ctx, query, id).Scan(
		&sa.ID, &sa.CompanyID, &sa.TeamID, &sa.Name, &sa.Description, &sa.IsActive, &sa.CreatedBy, &sa.LastUsedAt, &sa.CreatedAt, &sa.UpdatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, serror.ErrServiceAccountNotFound
		}
		return nil, err
	}
	return &sa, nil
}

func (r *serviceAccountRepository) FindByCompanyID(ctx context.Context, companyID string) ([]*domain.ServiceAccount, error) {
	query := `
		SELECT id, company_id, team_id, name, description, is_active, created_by, last_used_at, created_at, updated_at
		FROM service_accounts
		WHERE company_id = $1
		ORDER BY created_at DESC
	`
	rows, err := r.pool.Query(ctx, query, companyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var accounts []*domain.ServiceAccount
	for rows.Next() {
		var sa domain.ServiceAccount
		if err := rows.Scan(&sa.ID, &sa.CompanyID, &sa.TeamID, &sa.Name, &sa.Description, &sa.IsActive, &sa.CreatedBy, &sa.LastUsedAt, &sa.CreatedAt, &sa.UpdatedAt); err != nil {
			return nil, err
		}
		accounts = append(accounts, &sa)
	}
	return accounts, rows.Err()
}

func (r *serviceAccountRepository) FindByCompanyAndTeamID(ctx context.Context, companyID, teamID string) ([]*domain.ServiceAccount, error) {
	if teamID == "" {
		return []*domain.ServiceAccount{}, nil
	}
	query := `
		SELECT id, company_id, team_id, name, description, is_active, created_by, last_used_at, created_at, updated_at
		FROM service_accounts
		WHERE company_id = $1 AND team_id = $2
		ORDER BY created_at DESC
	`
	rows, err := r.pool.Query(ctx, query, companyID, teamID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var accounts []*domain.ServiceAccount
	for rows.Next() {
		var sa domain.ServiceAccount
		if err := rows.Scan(&sa.ID, &sa.CompanyID, &sa.TeamID, &sa.Name, &sa.Description, &sa.IsActive, &sa.CreatedBy, &sa.LastUsedAt, &sa.CreatedAt, &sa.UpdatedAt); err != nil {
			return nil, err
		}
		accounts = append(accounts, &sa)
	}
	return accounts, rows.Err()
}

type saUpdateScopedOutcome struct {
	curFound        bool
	curComp         string
	curTeam         string
	destFound       bool
	destDeleted     bool
	updated         bool
	companyID       string
	restricted      bool
	callerTeam      string
	invalidName     bool
	teamMoveDenied  bool
	requestedTeamID string
}

func (o saUpdateScopedOutcome) validate() error {
	if !o.curFound {
		return serror.ErrServiceAccountNotFound
	}
	if o.curComp != o.companyID {
		return serror.ErrUnauthorized
	}
	if o.restricted && (o.callerTeam == "" || o.curTeam == "" || o.curTeam != o.callerTeam) {
		return serror.ErrForbidden
	}
	return o.validateMutation()
}

func (o saUpdateScopedOutcome) validateMutation() error {
	if o.invalidName {
		return serror.ErrServiceAccountNameRequired
	}
	if o.teamMoveDenied {
		return serror.ErrForbidden
	}
	if o.requestedTeamID != "" {
		if !o.destFound {
			return teams.ErrNotFound
		}
		if o.destDeleted {
			return teams.ErrTeamDeleted
		}
	}
	if !o.updated {
		return serror.ErrServiceAccountNotFound
	}
	return nil
}

// UpdateScoped validates existence, company ownership, caller team access, and optional target team
// resolution, then updates and returns the service account in a single SQL CTE round-trip.
func (r *serviceAccountRepository) UpdateScoped(
	ctx context.Context,
	id, companyID, name string,
	description *string,
	isActive bool,
	requestedTeamID string,
	updatedAt time.Time,
	restricted bool,
	callerTeam string,
) (*domain.ServiceAccount, error) {
	requestedTeamID = strings.TrimSpace(requestedTeamID)
	callerTeam = strings.TrimSpace(callerTeam)
	invalidName := name == ""
	teamMoveDenied := requestedTeamID != "" && restricted && (callerTeam == "" || requestedTeamID != callerTeam)

	outcome := saUpdateScopedOutcome{
		companyID:       companyID,
		restricted:      restricted,
		callerTeam:      callerTeam,
		invalidName:     invalidName,
		teamMoveDenied:  teamMoveDenied,
		requestedTeamID: requestedTeamID,
	}
	var (
		sa           domain.ServiceAccount
		createdAtPtr *time.Time
		updatedAtPtr *time.Time
	)
	err := r.pool.QueryRow(ctx, `
		WITH cur AS (
			SELECT id, company_id, COALESCE(BTRIM(team_id), '') AS team_id
			  FROM service_accounts
			 WHERE id = $1
			 FOR UPDATE
		),
		auth_cur AS (
			SELECT id, team_id
			  FROM cur
			 WHERE company_id = $2
			   AND (NOT $3::boolean OR ($4::text <> '' AND team_id <> '' AND team_id = $4))
			   AND NOT $5::boolean
			   AND NOT $6::boolean
		),
		dest_team AS (
			SELECT tm.id, (tm.deleted_at IS NOT NULL) AS deleted
			  FROM teams tm
			 WHERE EXISTS (SELECT 1 FROM auth_cur)
			   AND $7::text <> ''
			   AND tm.company_id = $2
			   AND (tm.id = $7 OR tm.slug = $7)
			 ORDER BY (tm.id = $7) DESC, (tm.deleted_at IS NULL) DESC, tm.deleted_at DESC NULLS FIRST
			 LIMIT 1
			 FOR KEY SHARE
		),
		upd AS (
			UPDATE service_accounts s
			   SET name = $8,
			       description = $9,
			       is_active = $10,
			       team_id = CASE WHEN $7::text <> '' THEN (SELECT id FROM dest_team) ELSE s.team_id END,
			       updated_at = $11
			  FROM auth_cur ac
			 WHERE s.id = ac.id
			   AND ($7::text = '' OR (EXISTS (SELECT 1 FROM dest_team) AND NOT COALESCE((SELECT deleted FROM dest_team), false)))
			RETURNING s.id, s.company_id, s.team_id, s.name, s.description, s.is_active, s.created_by, s.last_used_at, s.created_at, s.updated_at
		)
		SELECT EXISTS(SELECT 1 FROM cur),
		       COALESCE((SELECT company_id FROM cur), ''),
		       COALESCE((SELECT team_id FROM cur), ''),
		       EXISTS(SELECT 1 FROM dest_team),
		       COALESCE((SELECT deleted FROM dest_team), false),
		       EXISTS(SELECT 1 FROM upd),
		       COALESCE((SELECT id FROM upd), ''),
		       COALESCE((SELECT company_id FROM upd), ''),
		       COALESCE((SELECT team_id FROM upd), ''),
		       COALESCE((SELECT name FROM upd), ''),
		       (SELECT description FROM upd),
		       COALESCE((SELECT is_active FROM upd), false),
		       (SELECT created_by FROM upd),
		       (SELECT last_used_at FROM upd),
		       (SELECT created_at FROM upd),
		       (SELECT updated_at FROM upd)`,
		id, companyID, restricted, callerTeam, invalidName, teamMoveDenied,
		requestedTeamID, name, description, isActive, updatedAt,
	).Scan(
		&outcome.curFound, &outcome.curComp, &outcome.curTeam,
		&outcome.destFound, &outcome.destDeleted, &outcome.updated,
		&sa.ID, &sa.CompanyID, &sa.TeamID, &sa.Name, &sa.Description, &sa.IsActive,
		&sa.CreatedBy, &sa.LastUsedAt, &createdAtPtr, &updatedAtPtr,
	)
	if err != nil {
		return nil, err
	}
	if err := outcome.validate(); err != nil {
		return nil, err
	}
	if createdAtPtr != nil {
		sa.CreatedAt = *createdAtPtr
	}
	if updatedAtPtr != nil {
		sa.UpdatedAt = *updatedAtPtr
	}
	return &sa, nil
}

// DeleteScoped validates existence, company ownership, and caller team access, then deletes the
// service account in a single SQL CTE round-trip.
func (r *serviceAccountRepository) DeleteScoped(ctx context.Context, id, companyID string, restricted bool, callerTeam string) error {
	callerTeam = strings.TrimSpace(callerTeam)
	var (
		curFound bool
		curComp  string
		curTeam  string
		deleted  bool
	)
	err := r.pool.QueryRow(ctx, `
		WITH cur AS (
			SELECT id, company_id, COALESCE(BTRIM(team_id), '') AS team_id
			  FROM service_accounts
			 WHERE id = $1
		),
		del AS (
			DELETE FROM service_accounts s
			 USING cur c
			 WHERE s.id = c.id
			   AND c.company_id = $2
			   AND (NOT $3::boolean OR ($4::text <> '' AND c.team_id <> '' AND c.team_id = $4))
			RETURNING s.id
		)
		SELECT EXISTS(SELECT 1 FROM cur),
		       COALESCE((SELECT company_id FROM cur), ''),
		       COALESCE((SELECT team_id FROM cur), ''),
		       EXISTS(SELECT 1 FROM del)`,
		id, companyID, restricted, callerTeam,
	).Scan(&curFound, &curComp, &curTeam, &deleted)
	if err != nil {
		return err
	}
	if !curFound {
		return serror.ErrServiceAccountNotFound
	}
	if curComp != companyID {
		return serror.ErrUnauthorized
	}
	if !deleted {
		return serror.ErrForbidden
	}
	return nil
}

func (r *serviceAccountRepository) UpdateLastUsed(ctx context.Context, id string) error {
	query := `UPDATE service_accounts SET last_used_at = NOW() WHERE id = $1`
	_, err := r.pool.Exec(ctx, query, id)
	return err
}

// IsServiceAccountActive checks if a service account exists and is active
func (r *serviceAccountRepository) IsServiceAccountActive(ctx context.Context, id string) (bool, error) {
	query := `SELECT is_active FROM service_accounts WHERE id = $1`
	var isActive bool
	err := r.pool.QueryRow(ctx, query, id).Scan(&isActive)
	if errors.Is(err, sql.ErrNoRows) {
		return false, serror.ErrServiceAccountNotFound
	}
	if err != nil {
		return false, err
	}
	return isActive, nil
}
