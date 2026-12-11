package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/threadify/engine/internal/domain"
)

// Team lookup and thread correlation use the same queries as the Fused connector.
type NangoRepository struct {
	*FusedRepository
}

func NewNangoRepository(pool *pgxpool.Pool) *NangoRepository {
	return &NangoRepository{FusedRepository: NewFusedRepository(pool)}
}

var _ domain.NangoStore = (*NangoRepository)(nil)

type nangoQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

func getNangoConnection(ctx context.Context, q nangoQuerier, companyID, teamID string) (*domain.NangoConnection, error) {
	c := &domain.NangoConnection{CompanyID: companyID, TeamID: teamID}
	err := q.QueryRow(ctx, `SELECT base_url, secret_key_ciphertext, webhook_signing_key_ciphertext, webhooks_enabled
 FROM nango_connections WHERE company_id = $1 AND team_id = $2`, companyID, teamID).
		Scan(&c.BaseURL, &c.SecretKeyCiphertext, &c.WebhookSigningKeyCiphertext, &c.WebhooksEnabled)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrNangoConnectionNotFound
	}
	return c, err
}

func (r *NangoRepository) GetConnection(ctx context.Context, companyID, teamID string) (*domain.NangoConnection, error) {
	return getNangoConnection(ctx, r.pool, companyID, teamID)
}

func upsertNangoConnection(ctx context.Context, q nangoQuerier, c *domain.NangoConnection, actorID string) error {
	_, err := q.Exec(ctx, `INSERT INTO nango_connections
 (company_id, team_id, base_url, secret_key_ciphertext, webhook_signing_key_ciphertext, webhooks_enabled, updated_by)
 VALUES ($1, $2, $3, $4, $5, $6, $7)
 ON CONFLICT (company_id, team_id) DO UPDATE SET base_url = EXCLUDED.base_url,
 secret_key_ciphertext = EXCLUDED.secret_key_ciphertext,
 webhook_signing_key_ciphertext = EXCLUDED.webhook_signing_key_ciphertext,
 webhooks_enabled = EXCLUDED.webhooks_enabled,
 updated_by = COALESCE(NULLIF(EXCLUDED.updated_by, ''), nango_connections.updated_by), updated_at = NOW()`,
		c.CompanyID, c.TeamID, c.BaseURL, c.SecretKeyCiphertext, c.WebhookSigningKeyCiphertext, c.WebhooksEnabled, actorID)
	return err
}

func (r *NangoRepository) connectionTransaction(ctx context.Context, companyID, teamID string, fn func(pgx.Tx) error) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	// Lock absent rows too so saves and disconnects cannot race.
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "nango:"+companyID+":"+teamID); err != nil {
		return err
	}
	if err = fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *NangoRepository) UpsertConnection(ctx context.Context, c *domain.NangoConnection, actorID string) error {
	return r.connectionTransaction(ctx, c.CompanyID, c.TeamID, func(tx pgx.Tx) error { return upsertNangoConnection(ctx, tx, c, actorID) })
}

func (r *NangoRepository) UpdateConnection(ctx context.Context, companyID, teamID, actorID string, update func(*domain.NangoConnection) error) error {
	return r.connectionTransaction(ctx, companyID, teamID, func(tx pgx.Tx) error {
		c, err := getNangoConnection(ctx, tx, companyID, teamID)
		if errors.Is(err, domain.ErrNangoConnectionNotFound) {
			c = &domain.NangoConnection{CompanyID: companyID, TeamID: teamID}
		} else if err != nil {
			return err
		}
		if err = update(c); err != nil {
			return err
		}
		return upsertNangoConnection(ctx, tx, c, actorID)
	})
}

func (r *NangoRepository) DeleteConnection(ctx context.Context, companyID, teamID string) error {
	return r.connectionTransaction(ctx, companyID, teamID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `DELETE FROM nango_connections WHERE company_id = $1 AND team_id = $2`, companyID, teamID)
		return err
	})
}

func (r *NangoRepository) WithWebhookDelivery(ctx context.Context, companyID, teamID, digest string, ingest func(string) error) (bool, error) {
	// Reserve an ID outside the processing transaction so a crash or failed
	// handler keeps the same ID for replay, even across the deduplication window.
	_, err := r.pool.Exec(ctx, `INSERT INTO nango_webhook_deliveries (company_id, team_id, digest)
		VALUES ($1, $2, $3) ON CONFLICT (company_id, team_id, digest) DO UPDATE
		SET delivery_id = gen_random_uuid(), completed = false, received_at = NOW()
		WHERE nango_webhook_deliveries.completed AND nango_webhook_deliveries.received_at < NOW() - INTERVAL '5 minutes'`, companyID, teamID, digest)
	if err != nil {
		return false, err
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	var id string
	var completed bool
	err = tx.QueryRow(ctx, `SELECT delivery_id::text, completed FROM nango_webhook_deliveries
		WHERE company_id = $1 AND team_id = $2 AND digest = $3 FOR UPDATE`, companyID, teamID, digest).Scan(&id, &completed)
	if err != nil {
		return false, err
	}
	if completed {
		return true, nil
	}
	if err = ingest(id); err != nil {
		return false, err
	}
	_, err = tx.Exec(ctx, `UPDATE nango_webhook_deliveries SET completed = true, received_at = NOW()
		WHERE company_id = $1 AND team_id = $2 AND digest = $3`, companyID, teamID, digest)
	if err != nil {
		return false, err
	}
	return false, tx.Commit(ctx)
}
