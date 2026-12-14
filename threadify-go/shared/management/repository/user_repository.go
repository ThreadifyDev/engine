package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	serror "threadify-go/shared/errors"
	"threadify-go/shared/management/domain"
	"threadify-go/shared/management/ports"
	"threadify-go/shared/teams"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type userRepository struct {
	pool *pgxpool.Pool
}

func NewUserRepository(pool *pgxpool.Pool) domain.UserRepository {
	return &userRepository{pool: pool}
}

func (r *userRepository) CreateTx(ctx context.Context, tx domain.ExecContext, user *domain.User) error {
	execer, ok := tx.(ports.SQLExecutor)
	if !ok {
		return fmt.Errorf("invalid execer type: expected ports.SQLExecutor, got %T", tx)
	}
	defaultTeamID, err := teams.EnsureDefault(ctx, execer, user.CompanyID)
	if err != nil {
		return fmt.Errorf("ensure default team: %w", err)
	}
	const query = `
        INSERT INTO users (id, company_id, team_id, email, auth_user_id, full_name, job_role,
            email_verified, onboarding_completed, first_instrumentation_done, created_at, updated_at)
        VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, NOW(), NOW())
    `
	_, err = execer.Exec(ctx, query,
		user.ID, user.CompanyID, defaultTeamID, user.Email, user.AuthUserID,
		user.FullName, user.JobRole, user.EmailVerified,
		user.OnboardingCompleted, user.FirstInstrumentationDone,
	)
	if err != nil {
		return fmt.Errorf("create user: %w", err)
	}
	return nil
}

func (r *userRepository) FindByEmail(ctx context.Context, email string) (*domain.User, error) {
	user := &domain.User{}
	const query = `
        SELECT id, company_id, email, auth_user_id, full_name, job_role,
            email_verified, onboarding_completed, first_instrumentation_done,
            created_at, updated_at, last_login_at
        FROM users WHERE email = $1
    `
	err := r.pool.QueryRow(ctx, query, email).Scan(
		&user.ID, &user.CompanyID, &user.Email, &user.AuthUserID,
		&user.FullName, &user.JobRole, &user.EmailVerified,
		&user.OnboardingCompleted, &user.FirstInstrumentationDone,
		&user.CreatedAt, &user.UpdatedAt, &user.LastLoginAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, serror.ErrUserNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("find user by email: %w", err)
	}
	return user, nil
}

func (r *userRepository) ListTeamMembersByCompanyID(ctx context.Context, companyID string) ([]*domain.TeamMember, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT u.id,
		       u.email,
		       u.full_name,
		       u.job_role,
		       COALESCE((
		           SELECT ur.role_name
		             FROM user_roles ur
		            WHERE ur.principal_id = u.id AND ur.principal_type = 'user'
		            LIMIT 1
		       ), 'member') AS role_name,
		       u.created_at
		  FROM users u
		 WHERE u.company_id = $1
		 ORDER BY u.created_at ASC`,
		companyID,
	)
	if err != nil {
		return nil, fmt.Errorf("list team members by company: %w", err)
	}
	defer rows.Close()

	var members []*domain.TeamMember
	for rows.Next() {
		m := &domain.TeamMember{}
		if err := rows.Scan(&m.ID, &m.Email, &m.FullName, &m.JobRole, &m.Role, &m.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan team member: %w", err)
		}
		members = append(members, m)
	}
	return members, rows.Err()
}

func (r *userRepository) FindProfileWithCompany(ctx context.Context, userID, companyID string) (*domain.UserProfile, error) {
	u := &domain.User{}
	c := &domain.Company{}
	err := r.pool.QueryRow(ctx, `
		SELECT u.id, u.company_id, u.email, u.auth_user_id, u.full_name, u.job_role,
		       u.email_verified, u.onboarding_completed, u.first_instrumentation_done,
		       u.created_at, u.updated_at, u.last_login_at,
		       c.id, c.name, c.industry, c.size, c.use_case, c.thread_retention_days,
		       c.created_at, c.updated_at, c.external_customer_id
		  FROM users u
		  JOIN companies c ON c.id = $2
		 WHERE u.id = $1`,
		userID, companyID,
	).Scan(
		&u.ID, &u.CompanyID, &u.Email, &u.AuthUserID, &u.FullName, &u.JobRole,
		&u.EmailVerified, &u.OnboardingCompleted, &u.FirstInstrumentationDone,
		&u.CreatedAt, &u.UpdatedAt, &u.LastLoginAt,
		&c.ID, &c.Name, &c.Industry, &c.Size, &c.UseCase, &c.ThreadRetentionDays,
		&c.CreatedAt, &c.UpdatedAt, &c.ExternalCustomerID,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, serror.ErrUserNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("find user profile with company: %w", err)
	}
	return &domain.UserProfile{User: u, Company: c}, nil
}

func (r *userRepository) FindByID(ctx context.Context, id string) (*domain.User, error) {
	user := &domain.User{}
	const query = `
        SELECT id, company_id, email, auth_user_id, full_name, job_role,
            email_verified, onboarding_completed, first_instrumentation_done,
            created_at, updated_at, last_login_at
        FROM users WHERE id = $1
    `
	err := r.pool.QueryRow(ctx, query, id).Scan(
		&user.ID, &user.CompanyID, &user.Email, &user.AuthUserID,
		&user.FullName, &user.JobRole, &user.EmailVerified,
		&user.OnboardingCompleted, &user.FirstInstrumentationDone,
		&user.CreatedAt, &user.UpdatedAt, &user.LastLoginAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, serror.ErrUserNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("find user by id: %w", err)
	}
	return user, nil
}

func (r *userRepository) FindByAuthUserID(ctx context.Context, authUserID string) (*domain.User, error) {
	user := &domain.User{}
	const query = `
        SELECT id, company_id, email, auth_user_id, full_name, job_role,
            email_verified, onboarding_completed, first_instrumentation_done,
            created_at, updated_at, last_login_at
        FROM users WHERE auth_user_id = $1
    `
	err := r.pool.QueryRow(ctx, query, authUserID).Scan(
		&user.ID, &user.CompanyID, &user.Email, &user.AuthUserID,
		&user.FullName, &user.JobRole, &user.EmailVerified,
		&user.OnboardingCompleted, &user.FirstInstrumentationDone,
		&user.CreatedAt, &user.UpdatedAt, &user.LastLoginAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, serror.ErrUserNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("find user by auth user id: %w", err)
	}
	return user, nil
}

func (r *userRepository) UpdateAuthUserID(ctx context.Context, id, authUserID string) error {
	_, err := r.pool.Exec(ctx, `UPDATE users SET auth_user_id = $1, updated_at = NOW() WHERE id = $2`, authUserID, id)
	if err != nil {
		return fmt.Errorf("update auth user id: %w", err)
	}
	return nil
}

func (r *userRepository) UpdateEmailVerified(ctx context.Context, id string, verified bool) error {
	_, err := r.pool.Exec(ctx, `UPDATE users SET email_verified = $1, updated_at = NOW() WHERE id = $2`, verified, id)
	if err != nil {
		return fmt.Errorf("update email verified: %w", err)
	}
	return nil
}

func (r *userRepository) UpdateLastLogin(ctx context.Context, id string) error {
	_, err := r.pool.Exec(ctx, `UPDATE users SET last_login_at = NOW(), updated_at = NOW() WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("update last login: %w", err)
	}
	return nil
}

func (r *userRepository) MarkFirstInstrumentationDoneReturning(ctx context.Context, id string) (*domain.User, error) {
	user := &domain.User{}
	err := r.pool.QueryRow(ctx, `
		UPDATE users
		   SET first_instrumentation_done = true, updated_at = NOW()
		 WHERE id = $1
		RETURNING id, company_id, email, auth_user_id, full_name, job_role,
		          email_verified, onboarding_completed, first_instrumentation_done,
		          created_at, updated_at, last_login_at`,
		id,
	).Scan(
		&user.ID, &user.CompanyID, &user.Email, &user.AuthUserID, &user.FullName, &user.JobRole,
		&user.EmailVerified, &user.OnboardingCompleted, &user.FirstInstrumentationDone,
		&user.CreatedAt, &user.UpdatedAt, &user.LastLoginAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, serror.ErrUserNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("mark first instrumentation done: %w", err)
	}
	return user, nil
}

func (r *userRepository) GetPasswordChangedAt(ctx context.Context, id string) (*time.Time, error) {
	var changedAt *time.Time
	err := r.pool.QueryRow(ctx, `SELECT password_changed_at FROM users WHERE id = $1`, id).Scan(&changedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, serror.ErrUserNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get password changed at: %w", err)
	}
	return changedAt, nil
}

func (r *userRepository) GetPasswordHash(ctx context.Context, email string) (string, error) {
	var passwordHash string
	err := r.pool.QueryRow(ctx, `SELECT password_hash FROM users WHERE email = $1`, email).Scan(&passwordHash)
	if errors.Is(err, sql.ErrNoRows) {
		return "", serror.ErrUserNotFound
	}
	if err != nil {
		return "", fmt.Errorf("get password hash: %w", err)
	}
	return passwordHash, nil
}

func (r *userRepository) ClearPasswordHash(ctx context.Context, userID string) error {
	_, err := r.pool.Exec(ctx, `UPDATE users SET password_hash = NULL WHERE id = $1`, userID)
	if err != nil {
		return fmt.Errorf("clear password hash: %w", err)
	}
	return nil
}

func (r *userRepository) ArchiveUser(ctx context.Context, userID, archivedEmail string) error {
	_, err := r.pool.Exec(ctx, `
		WITH del_roles AS (
			DELETE FROM user_roles WHERE principal_id = $2 AND principal_type = 'user'
		)
		UPDATE users
		   SET email = $1, company_id = NULL, password_hash = NULL,
		       auth_user_id = NULL, updated_at = NOW()
		 WHERE id = $2`,
		archivedEmail, userID,
	)
	if err != nil {
		return fmt.Errorf("archive user record: %w", err)
	}
	return nil
}

// FindByIDWithRoles loads a user and their assigned roles in a single SQL query.
func (r *userRepository) FindByIDWithRoles(ctx context.Context, id string) (*domain.User, []string, error) {
	user := &domain.User{}
	var roles []string
	err := r.pool.QueryRow(ctx, `
		SELECT u.id, u.company_id, u.email, u.auth_user_id, u.full_name, u.job_role,
		       u.email_verified, u.onboarding_completed, u.first_instrumentation_done,
		       u.created_at, u.updated_at, u.last_login_at,
		       ARRAY(
		           SELECT ur.role_name
		             FROM user_roles ur
		            WHERE ur.principal_id = u.id AND ur.principal_type = 'user'
		       )
		  FROM users u
		 WHERE u.id = $1`,
		id,
	).Scan(
		&user.ID, &user.CompanyID, &user.Email, &user.AuthUserID,
		&user.FullName, &user.JobRole, &user.EmailVerified,
		&user.OnboardingCompleted, &user.FirstInstrumentationDone,
		&user.CreatedAt, &user.UpdatedAt, &user.LastLoginAt,
		&roles,
	)
	if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, sql.ErrNoRows) {
		return nil, nil, serror.ErrUserNotFound
	}
	if err != nil {
		return nil, nil, fmt.Errorf("find user with roles: %w", err)
	}
	return user, roles, nil
}

type companyProfileUpdateParams struct {
	detailsProvided bool
	hasName         bool
	nameVal         string
	hasRetention    bool
	retentionVal    int
}

func extractCompanyProfileUpdateParams(req *domain.UpdateProfileCmd) companyProfileUpdateParams {
	p := companyProfileUpdateParams{
		detailsProvided: hasNonEmptyString(req.Industry) || hasNonEmptyString(req.CompanySize) || hasNonEmptyString(req.UseCase),
		hasName:         hasNonEmptyString(req.CompanyName),
		hasRetention:    req.ThreadRetentionDays != nil,
	}
	if p.hasName {
		p.nameVal = *req.CompanyName
	}
	if p.hasRetention {
		p.retentionVal = *req.ThreadRetentionDays
	}
	return p
}

func hasNonEmptyString(s *string) bool {
	return s != nil && *s != ""
}

// UpdateProfileAndCompany updates user profile fields, optional company details/name/retention,
// and default team name sync in a single atomic SQL CTE round-trip.
func (r *userRepository) UpdateProfileAndCompany(
	ctx context.Context,
	userID, companyID string,
	req *domain.UpdateProfileCmd,
) (*domain.User, error) {
	params := extractCompanyProfileUpdateParams(req)

	var (
		userFound    bool
		companyFound bool
		u            domain.User
		createdAt    *time.Time
		updatedAt    *time.Time
	)
	err := r.pool.QueryRow(ctx, `
		WITH target_u AS (
			SELECT id FROM users WHERE id = $1 FOR UPDATE
		),
		target_c AS (
			SELECT id, COALESCE(BTRIM(name), '') AS old_name
			  FROM companies
			 WHERE id = $2
			 FOR UPDATE
		),
		both_ok AS (
			SELECT tu.id AS uid, tc.id AS cid, tc.old_name
			  FROM target_u tu, target_c tc
		),
		upd_u AS (
			UPDATE users usr
			   SET full_name = COALESCE($3, usr.full_name),
			       job_role = COALESCE($4, usr.job_role),
			       onboarding_completed = true,
			       updated_at = NOW()
			  FROM both_ok b
			 WHERE usr.id = b.uid
			RETURNING usr.id, usr.company_id, usr.email, usr.auth_user_id, usr.full_name, usr.job_role,
			          usr.email_verified, usr.onboarding_completed, usr.first_instrumentation_done,
			          usr.created_at, usr.updated_at, usr.last_login_at
		),
		upd_c AS (
			UPDATE companies c
			   SET industry = CASE WHEN $5::boolean THEN COALESCE($6, c.industry) ELSE c.industry END,
			       size = CASE WHEN $5::boolean THEN COALESCE($7, c.size) ELSE c.size END,
			       use_case = CASE WHEN $5::boolean THEN COALESCE($8, c.use_case) ELSE c.use_case END,
			       name = CASE WHEN $9::boolean THEN $10 ELSE c.name END,
			       thread_retention_days = CASE WHEN $11::boolean THEN $12 ELSE c.thread_retention_days END,
			       updated_at = CASE WHEN ($5::boolean OR $9::boolean OR $11::boolean) THEN NOW() ELSE c.updated_at END
			  FROM both_ok b
			 WHERE c.id = b.cid
			   AND ($5::boolean OR $9::boolean OR $11::boolean)
		),
		upd_tm AS (
			UPDATE teams tm
			   SET name = $13, updated_at = NOW()
			  FROM both_ok b
			 WHERE $9::boolean
			   AND tm.company_id = b.cid
			   AND tm.is_default = true
			   AND BTRIM($10) <> ''
			   AND tm.name <> $13
			   AND (tm.name = 'Default' OR (b.old_name <> '' AND tm.name = b.old_name))
		)
		SELECT EXISTS(SELECT 1 FROM target_u),
		       EXISTS(SELECT 1 FROM target_c),
		       COALESCE((SELECT id FROM upd_u), ''),
		       COALESCE((SELECT company_id FROM upd_u), ''),
		       COALESCE((SELECT email FROM upd_u), ''),
		       (SELECT auth_user_id FROM upd_u),
		       (SELECT full_name FROM upd_u),
		       (SELECT job_role FROM upd_u),
		       COALESCE((SELECT email_verified FROM upd_u), false),
		       COALESCE((SELECT onboarding_completed FROM upd_u), false),
		       COALESCE((SELECT first_instrumentation_done FROM upd_u), false),
		       (SELECT created_at FROM upd_u),
		       (SELECT updated_at FROM upd_u),
		       (SELECT last_login_at FROM upd_u)`,
		userID, companyID, req.FullName, req.JobRole,
		params.detailsProvided, req.Industry, req.CompanySize, req.UseCase,
		params.hasName, params.nameVal,
		params.hasRetention, params.retentionVal, teams.DefaultName(params.nameVal),
	).Scan(
		&userFound, &companyFound,
		&u.ID, &u.CompanyID, &u.Email, &u.AuthUserID, &u.FullName, &u.JobRole,
		&u.EmailVerified, &u.OnboardingCompleted, &u.FirstInstrumentationDone,
		&createdAt, &updatedAt, &u.LastLoginAt,
	)
	if err != nil {
		return nil, fmt.Errorf("update profile and company: %w", err)
	}
	if !userFound {
		return nil, serror.ErrUserNotFound
	}
	if createdAt != nil {
		u.CreatedAt = *createdAt
	}
	if updatedAt != nil {
		u.UpdatedAt = *updatedAt
	}
	if !companyFound {
		return r.updateUserProfileOnly(ctx, userID, req)
	}
	return &u, nil
}

// updateUserProfileOnly matches prior behavior where companyRepository.FindByID returned (nil, nil)
// on a missing company and updating the user row still succeeded.
func (r *userRepository) updateUserProfileOnly(
	ctx context.Context,
	userID string,
	req *domain.UpdateProfileCmd,
) (*domain.User, error) {
	var u domain.User
	err := r.pool.QueryRow(ctx, `
		UPDATE users
		   SET full_name = COALESCE($1, full_name),
		       job_role = COALESCE($2, job_role),
		       onboarding_completed = true,
		       updated_at = NOW()
		 WHERE id = $3
		RETURNING id, company_id, email, auth_user_id, full_name, job_role,
		          email_verified, onboarding_completed, first_instrumentation_done,
		          created_at, updated_at, last_login_at`,
		req.FullName, req.JobRole, userID,
	).Scan(
		&u.ID, &u.CompanyID, &u.Email, &u.AuthUserID, &u.FullName, &u.JobRole,
		&u.EmailVerified, &u.OnboardingCompleted, &u.FirstInstrumentationDone,
		&u.CreatedAt, &u.UpdatedAt, &u.LastLoginAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, serror.ErrUserNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("update profile: %w", err)
	}
	return &u, nil
}

func (r *userRepository) Delete(ctx context.Context, id string) error {
	return r.DeleteTx(ctx, r.pool, id)
}

func (r *userRepository) DeleteTx(ctx context.Context, tx domain.ExecContext, id string) error {
	execer, ok := tx.(ports.SQLExecutor)
	if !ok {
		return fmt.Errorf("invalid execer type: expected ports.SQLExecutor, got %T", tx)
	}
	_, err := execer.Exec(ctx, `DELETE FROM users WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("delete user: %w", err)
	}
	return nil
}
