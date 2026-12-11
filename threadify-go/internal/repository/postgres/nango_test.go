package postgres_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/internal/database"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/repository/postgres"
)

func TestNangoPostgresCredentialsAndDeliveryRetries(t *testing.T) {
	dsn := os.Getenv("THREADIFY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set THREADIFY_TEST_DATABASE_URL to test real PostgreSQL")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, dsn)
	require.NoError(t, err)
	defer admin.Close()
	schema := fmt.Sprintf("nango_test_%d", time.Now().UnixNano())
	_, err = admin.Exec(ctx, "CREATE SCHEMA "+schema)
	require.NoError(t, err)
	defer func() { _, _ = admin.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE") }()
	config, err := pgxpool.ParseConfig(dsn)
	require.NoError(t, err)
	config.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, config)
	require.NoError(t, err)
	defer pool.Close()
	db := &database.PostgresDB{Pool: pool}
	require.NoError(t, db.InitSchema(ctx))
	_, err = pool.Exec(ctx, `INSERT INTO companies (id, name) VALUES ('nango-co', 'Nango test')`)
	require.NoError(t, err)
	require.NoError(t, db.InitSchema(ctx))
	repo := postgres.NewNangoRepository(pool)
	team, err := repo.ResolveTeam(ctx, "nango-co", "")
	require.NoError(t, err)
	conn := &domain.NangoConnection{CompanyID: team.CompanyID, TeamID: team.ID, BaseURL: "https://api.nango.dev", SecretKeyCiphertext: "encrypted-key", WebhookSigningKeyCiphertext: "encrypted-signature", WebhooksEnabled: true}
	require.NoError(t, repo.UpsertConnection(ctx, conn, "admin"))
	loaded, err := repo.GetConnection(ctx, team.CompanyID, team.ID)
	require.NoError(t, err)
	require.Equal(t, conn, loaded)
	_, err = repo.GetConnection(ctx, "another-company", team.ID)
	require.ErrorIs(t, err, domain.ErrNangoConnectionNotFound)

	// Concurrent settings edits must preserve each other's credential changes.
	var updates sync.WaitGroup
	updateErrors := make(chan error, 8)
	for range 8 {
		updates.Add(1)
		go func() {
			defer updates.Done()
			updateErrors <- repo.UpdateConnection(ctx, team.CompanyID, team.ID, "admin", func(c *domain.NangoConnection) error {
				c.SecretKeyCiphertext += "x"
				return nil
			})
		}()
	}
	updates.Wait()
	close(updateErrors)
	for err := range updateErrors {
		require.NoError(t, err)
	}
	loaded, err = repo.GetConnection(ctx, team.CompanyID, team.ID)
	require.NoError(t, err)
	require.Equal(t, "encrypted-keyxxxxxxxx", loaded.SecretKeyCiphertext)
	err = repo.UpdateConnection(ctx, team.CompanyID, team.ID, "admin", func(c *domain.NangoConnection) error {
		c.SecretKeyCiphertext = "rejected"
		return errors.New("invalid settings")
	})
	require.ErrorContains(t, err, "invalid settings")
	unchanged, err := repo.GetConnection(ctx, team.CompanyID, team.ID)
	require.NoError(t, err)
	require.Equal(t, loaded, unchanged)

	var firstID string
	duplicate, err := repo.WithWebhookDelivery(ctx, team.CompanyID, team.ID, "retry", func(id string) error {
		firstID = id
		return errors.New("temporary write failure")
	})
	require.ErrorContains(t, err, "temporary")
	require.False(t, duplicate)
	// Failed processing does not expire or change its ID, even after five minutes.
	_, err = pool.Exec(ctx, `UPDATE nango_webhook_deliveries SET received_at = NOW() - INTERVAL '10 minutes' WHERE digest = 'retry'`)
	require.NoError(t, err)
	duplicate, err = repo.WithWebhookDelivery(ctx, team.CompanyID, team.ID, "retry", func(id string) error { require.Equal(t, firstID, id); return nil })
	require.NoError(t, err)
	require.False(t, duplicate)
	duplicate, err = repo.WithWebhookDelivery(ctx, team.CompanyID, team.ID, "retry", func(string) error { t.Fatal("duplicate executed"); return nil })
	require.NoError(t, err)
	require.True(t, duplicate)
	_, err = pool.Exec(ctx, `UPDATE nango_webhook_deliveries SET received_at = NOW() - INTERVAL '10 minutes' WHERE digest = 'retry'`)
	require.NoError(t, err)
	duplicate, err = repo.WithWebhookDelivery(ctx, team.CompanyID, team.ID, "retry", func(id string) error { require.NotEqual(t, firstID, id); return nil })
	require.NoError(t, err)
	require.False(t, duplicate)

	var executions atomic.Int32
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := repo.WithWebhookDelivery(ctx, team.CompanyID, team.ID, "concurrent", func(string) error { executions.Add(1); return nil })
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	require.Equal(t, int32(1), executions.Load())
	require.NoError(t, repo.DeleteConnection(ctx, team.CompanyID, team.ID))
	_, err = repo.GetConnection(ctx, team.CompanyID, team.ID)
	require.ErrorIs(t, err, domain.ErrNangoConnectionNotFound)
}
