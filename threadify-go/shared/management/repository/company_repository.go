package repository

import (
	"context"
	"fmt"

	"threadify-go/shared/management/domain"
	"threadify-go/shared/management/ports"
	"threadify-go/shared/teams"

	"github.com/jackc/pgx/v5/pgxpool"
)

type companyRepository struct {
	pool *pgxpool.Pool
}

func NewCompanyRepository(pool *pgxpool.Pool) domain.CompanyRepository {
	return &companyRepository{pool: pool}
}

func (r *companyRepository) CreateTx(ctx context.Context, tx domain.ExecContext, company *domain.Company) error {
	execer, ok := tx.(ports.SQLExecutor)
	if !ok {
		return fmt.Errorf("invalid execer type: expected ports.SQLExecutor, got %T", tx)
	}
	const query = `
        INSERT INTO companies (id, name, industry, size, use_case, created_at, updated_at)
        VALUES ($1, $2, NULLIF($3, ''), NULLIF($4, ''), NULLIF($5, ''), NOW(), NOW())
    `
	_, err := execer.Exec(ctx, query, company.ID, company.Name, company.Industry, company.Size, company.UseCase)
	if err != nil {
		return fmt.Errorf("create company: %w", err)
	}
	if _, err := teams.EnsureDefault(ctx, execer, company.ID); err != nil {
		return fmt.Errorf("create default team: %w", err)
	}
	return nil
}

func (r *companyRepository) FindByID(ctx context.Context, id string) (*domain.Company, error) {
	company := &domain.Company{}
	const query = `
		SELECT id, name, industry, size, use_case, thread_retention_days, created_at, updated_at
        FROM companies WHERE id = $1
    `
	err := r.pool.QueryRow(ctx, query, id).Scan(
		&company.ID, &company.Name, &company.Industry, &company.Size,
		&company.UseCase, &company.ThreadRetentionDays, &company.CreatedAt, &company.UpdatedAt,
	)
	if err != nil {
		if err.Error() == "no rows in result set" {
			return nil, nil
		}
		return nil, fmt.Errorf("find company by id: %w", err)
	}
	return company, nil
}
func (r *companyRepository) UpdateRetention(ctx context.Context, id string, days int) error {
	_, err := r.pool.Exec(ctx, `UPDATE companies SET thread_retention_days=$1,updated_at=NOW() WHERE id=$2`, days, id)
	if err != nil {
		return fmt.Errorf("update company retention: %w", err)
	}
	return nil
}

func (r *companyRepository) UpdateDetails(ctx context.Context, id string, industry, size, useCase *string) error {
	const query = `
        UPDATE companies
        SET industry = COALESCE($1, industry),
            size = COALESCE($2, size),
            use_case = COALESCE($3, use_case),
            updated_at = NOW()
        WHERE id = $4
    `
	_, err := r.pool.Exec(ctx, query, industry, size, useCase, id)
	if err != nil {
		return fmt.Errorf("update company details: %w", err)
	}
	return nil
}

// UpdateName renames the company. The Engine also uses this name in the dashboard
// and keeps the default team's name in sync unless an administrator renamed it separately.
func (r *companyRepository) UpdateName(ctx context.Context, id, name string) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin company rename: %w", err)
	}
	defer tx.Rollback(ctx)

	var oldName string
	_ = tx.QueryRow(ctx, `SELECT name FROM companies WHERE id = $1 FOR UPDATE`, id).Scan(&oldName)
	if _, err := tx.Exec(ctx, `UPDATE companies SET name = $1, updated_at = NOW() WHERE id = $2`, name, id); err != nil {
		return fmt.Errorf("update company name: %w", err)
	}
	var hasTeams bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass('teams') IS NOT NULL`).Scan(&hasTeams); err == nil && hasTeams {
		if err := teams.SyncDefaultName(ctx, tx, id, name, "Default", oldName); err != nil {
			return fmt.Errorf("sync default team name: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit company rename: %w", err)
	}
	return nil
}

func (r *companyRepository) Delete(ctx context.Context, id string) error {
	return r.DeleteTx(ctx, r.pool, id)
}

func (r *companyRepository) DeleteTx(ctx context.Context, tx domain.ExecContext, id string) error {
	execer, ok := tx.(ports.SQLExecutor)
	if !ok {
		return fmt.Errorf("invalid execer type: expected ports.SQLExecutor, got %T", tx)
	}
	_, err := execer.Exec(ctx, `DELETE FROM companies WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("delete company: %w", err)
	}
	return nil
}
