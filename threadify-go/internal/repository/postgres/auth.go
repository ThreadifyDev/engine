package postgres

import (
	"context"
	sharedauth "threadify-go/shared/auth"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/threadify/engine/internal/domain"
)

type AuthRepository struct {
	db *pgxpool.Pool
}

func NewAuthRepository(db *pgxpool.Pool) *AuthRepository {
	return &AuthRepository{db: db}
}

// FindSessionUser resolves tenant identity from the verified provider subject,
// not from user-editable JWT metadata.
func (r *AuthRepository) FindSessionUser(ctx context.Context, subject string) (*sharedauth.TokenClaims, error) {
	var user sharedauth.TokenClaims
	err := r.db.QueryRow(ctx, `SELECT id, company_id, email, email_verified FROM users WHERE auth_user_id = $1`, subject).
		Scan(&user.UserID, &user.CompanyID, &user.Email, &user.EmailVerified)
	if err != nil {
		return nil, err
	}
	return &user, nil
}

// ValidateAPIKey retrieves API key information with service account, team, and role details in 1 SQL query.
func (r *AuthRepository) ValidateAPIKey(ctx context.Context, keyHash string) (*domain.AuthInfo, error) {
	query := `
		SELECT
			sa.id AS owner_id,
			sa.company_id,
			ak.is_active,
			ak.expires_at,
			tm.id,
			tm.is_default,
			ARRAY(
				SELECT role_name
				  FROM user_roles
				 WHERE principal_id = sa.id AND principal_type = 'service_account'
			)
		FROM api_keys ak
		JOIN service_accounts sa ON ak.service_account_id = sa.id
		JOIN teams tm ON tm.id = sa.team_id AND tm.deleted_at IS NULL
		WHERE ak.key_hash = $1
		  AND ak.is_active = true
		  AND sa.is_active = true
		LIMIT 1
	`

	var info domain.AuthInfo
	var isActive bool
	var roles []string

	err := r.db.QueryRow(ctx, query, keyHash).Scan(
		&info.OwnerID,
		&info.CompanyID,
		&isActive,
		&info.ExpiresAt,
		&info.TeamID,
		&info.IsDefaultTeam,
		&roles,
	)
	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, nil // Not found
		}
		return nil, err
	}

	info.Roles = roles
	if len(roles) > 0 {
		info.Role = roles[0]
	}
	info.IsActive = isActive
	return &info, nil
}

// GetUserRoles retrieves roles for a principal (user or service account)
func (r *AuthRepository) GetUserRoles(ctx context.Context, principalID string, principalType string) ([]string, error) {
	query := `
		SELECT role_name
		FROM user_roles
		WHERE principal_id = $1 AND principal_type = $2
	`

	rows, err := r.db.Query(ctx, query, principalID, principalType)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var roles []string
	for rows.Next() {
		var role string
		if err := rows.Scan(&role); err != nil {
			return nil, err
		}
		roles = append(roles, role)
	}

	return roles, rows.Err()
}
