package nats

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/internal/broker"
	"github.com/threadify/engine/internal/config"
	"go.uber.org/zap"
)

// TestHostedEnvironmentCreatesAllStreams exercises Hostlier's limits from environment loading through real JetStream startup.
func TestHostedEnvironmentCreatesAllStreams(t *testing.T) {
	for _, tier := range []struct {
		name                                       string
		memory, store, archival, notification, dlq int64
		pgMax, pgIdle                              int
	}{
		{"starter", 16 << 20, 125 << 20, 8 << 20, 32 << 20, 16 << 20, 10, 2},
		{"scale", 64 << 20, 512 << 20, 32 << 20, 128 << 20, 64 << 20, 25, 5},
	} {
		// Both paid tiers must create every stream within their actual embedded store ceiling.
		t.Run(tier.name, func(t *testing.T) {
			for name, value := range map[string]int64{
				"NATS_MAX_MEMORY_BYTES":         tier.memory,
				"NATS_MAX_STORE_BYTES":          tier.store,
				"NATS_ARCHIVAL_MAX_BYTES":       tier.archival,
				"NATS_NOTIFICATIONS_MAX_BYTES":  tier.notification,
				"NATS_DLQ_MAX_BYTES":            tier.dlq,
				"POSTGRES_MAX_CONNECTIONS":      int64(tier.pgMax),
				"POSTGRES_MAX_IDLE_CONNECTIONS": int64(tier.pgIdle),
			} {
				t.Setenv(name, strconv.FormatInt(value, 10))
			}
			t.Setenv("NATS_MODE", "embedded")
			t.Setenv("NATS_STORE_DIR", t.TempDir())
			cfg, err := config.LoadFromViper(viper.New())
			require.NoError(t, err)
			require.Equal(t, tier.pgMax, cfg.Postgres.MaxConnections)
			require.Equal(t, tier.pgIdle, cfg.Postgres.MaxIdleConnections)

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			runtime, err := broker.Start(ctx, broker.Options{
				Mode: cfg.NATS.Mode, StoreDir: cfg.NATS.StoreDir,
				MaxMemoryBytes: cfg.NATS.MaxMemoryBytes, MaxStoreBytes: cfg.NATS.MaxStoreBytes,
			})
			require.NoError(t, err)
			// Register broker cleanup first so client cleanup runs before its server is stopped.
			t.Cleanup(func() {
				closeCtx, closeCancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer closeCancel()
				require.NoError(t, runtime.Close(closeCtx))
			})
			client := testClient(t, runtime, &cfg.NATS)
			require.NoError(t, client.InitStreams(ctx))
			require.True(t, runtime.IsHealthy())

			account, err := client.js.AccountInfo(ctx)
			require.NoError(t, err)
			require.EqualValues(t, 9, account.Streams)
			// Account limits are unlimited; admission probes below verify the actual server ceilings.
			require.Equal(t, tier.store, cfg.NATS.MaxStoreBytes)
			require.Equal(t, tier.memory, cfg.NATS.MaxMemoryBytes)
			_, err = client.js.CreateStream(ctx, jetstream.StreamConfig{
				Name: "OVER_STORE_BUDGET", Subjects: []string{"probe.store"},
				Storage: jetstream.FileStorage, MaxBytes: tier.store,
			})
			require.ErrorContains(t, err, "insufficient storage resources available")
			_, err = client.js.CreateStream(ctx, jetstream.StreamConfig{
				Name: "OVER_MEMORY_BUDGET", Subjects: []string{"probe.memory"},
				Storage: jetstream.MemoryStorage, MaxBytes: tier.memory + 1,
			})
			require.ErrorContains(t, err, "insufficient memory resources available")
			for _, name := range []string{StreamActivityLog, StreamThreadMetadata, StreamThreadAccess, StreamThreadValidations, StreamThreadNotifications, StreamStepState} {
				stream, err := client.js.Stream(ctx, name)
				require.NoError(t, err)
				require.Equal(t, tier.archival, stream.CachedInfo().Config.MaxBytes, name)
				require.Equal(t, jetstream.WorkQueuePolicy, stream.CachedInfo().Config.Retention, name)
			}
			for name, limit := range map[string]int64{cfg.NATS.StreamName: tier.notification, StreamNotificationsDLQ: tier.dlq} {
				stream, err := client.js.Stream(ctx, name)
				require.NoError(t, err)
				require.Equal(t, limit, stream.CachedInfo().Config.MaxBytes, name)
			}
		})
	}
}

// TestHostedStartupMigratesLegacyDLQReservation preserves retained messages while fitting the starter store after an upgrade.
func TestHostedStartupMigratesLegacyDLQReservation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	options := broker.Options{Mode: "embedded", StoreDir: t.TempDir(), MaxMemoryBytes: 16 << 20, MaxStoreBytes: 125 << 20}
	original, err := broker.Start(ctx, options)
	require.NoError(t, err)
	// Failed assertions must still release the original persistent store lock.
	t.Cleanup(func() { require.NoError(t, original.Close(context.Background())) })
	legacy := testClient(t, original, &config.NATSConfig{
		URL: "nats://127.0.0.1:4222", StreamName: "NOTIFICATIONS",
		NotificationsMaxBytes: -1, DLQMaxBytes: 100 << 20,
	})
	require.NoError(t, legacy.initializeNotificationStream(ctx))
	require.NoError(t, legacy.initializeDeadLetterQueue(ctx))
	// Seed both legacy streams so the migration must preserve existing messages.
	for _, subject := range []string{"notifications.user.retained", "notifications.dlq.retained"} {
		_, err := legacy.js.Publish(ctx, subject, []byte("retained before upgrade"))
		require.NoError(t, err)
	}
	legacy.Close()
	require.NoError(t, original.Close(ctx))

	restarted, err := broker.Start(ctx, options)
	require.NoError(t, err)
	// Close the replacement client before its broker releases the restored store.
	t.Cleanup(func() { require.NoError(t, restarted.Close(context.Background())) })
	current := testClient(t, restarted, &config.NATSConfig{
		URL: "nats://127.0.0.1:4222", StreamName: "NOTIFICATIONS",
		NotificationsMaxBytes: 32 << 20, DLQMaxBytes: 16 << 20, ArchivalMaxBytes: 8 << 20,
	})
	require.NoError(t, current.InitStreams(ctx))
	account, err := current.js.AccountInfo(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 9, account.Streams)
	// Resizing must update reservations without recreating either durable stream.
	for name, limit := range map[string]int64{"NOTIFICATIONS": 32 << 20, StreamNotificationsDLQ: 16 << 20} {
		stream, err := current.js.Stream(ctx, name)
		require.NoError(t, err)
		require.Equal(t, limit, stream.CachedInfo().Config.MaxBytes)
		message, err := stream.GetMsg(ctx, 1)
		require.NoError(t, err)
		require.Equal(t, []byte("retained before upgrade"), message.Data)
	}
}

// TestHostedStartupShrinksOversizedArchivalAndDLQReservations verifies that retained volumes carrying both
// oversized DLQ and archival reservations shrink cleanly under default starter-safe limits while keeping messages.
func TestHostedStartupShrinksOversizedArchivalAndDLQReservations(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	storeDir := t.TempDir()
	// Seed a larger store first so retained archival + DLQ streams exceed the 125 MiB starter ceiling combined.
	original, err := broker.Start(ctx, broker.Options{Mode: "embedded", StoreDir: storeDir, MaxMemoryBytes: 64 << 20, MaxStoreBytes: 512 << 20})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, original.Close(context.Background())) })

	prior := testClient(t, original, &config.NATSConfig{
		URL: "nats://127.0.0.1:4222", StreamName: "NOTIFICATIONS",
		NotificationsMaxBytes: -1, DLQMaxBytes: 100 << 20, ArchivalMaxBytes: 64 << 20,
	})
	require.NoError(t, prior.initializeDeadLetterQueue(ctx))
	require.NoError(t, prior.initializeNotificationStream(ctx))
	// Create a retained 64 MiB archival stream alongside the 100 MiB DLQ (164 MiB total > 125 MiB starter store).
	require.NoError(t, prior.ensureStream(ctx, jetstream.StreamConfig{
		Name: StreamActivityLog, Subjects: []string{SubjectActivityLog},
		Retention: jetstream.WorkQueuePolicy, Storage: jetstream.FileStorage,
		Replicas: 1, Discard: jetstream.DiscardNew, MaxBytes: 64 << 20, Duplicates: 5 * time.Minute,
	}))
	for _, subject := range []string{"notifications.user.retained", "notifications.dlq.retained", SubjectActivityLog} {
		_, err := prior.js.Publish(ctx, subject, []byte("retained payload"))
		require.NoError(t, err)
	}
	prior.Close()
	require.NoError(t, original.Close(ctx))

	// Restart with the 125 MiB starter ceiling and zero explicit stream size overrides to test starter-safe defaults.
	restarted, err := broker.Start(ctx, broker.Options{Mode: "embedded", StoreDir: storeDir, MaxMemoryBytes: 16 << 20, MaxStoreBytes: 125 << 20})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, restarted.Close(context.Background())) })

	natsCfg := &config.NATSConfig{
		URL: "nats://127.0.0.1:4222", StreamName: "NOTIFICATIONS",
	}
	// Run the same over-committed retained-store shrink pass used by app startup before opening the client pool.
	require.NoError(t, restarted.ReconcileOvercommittedStore(ctx, NewShrinkReconciler(natsCfg, zap.NewNop())))
	current := testClient(t, restarted, natsCfg)
	require.NoError(t, current.InitStreams(ctx))
	account, err := current.js.AccountInfo(ctx)
	require.NoError(t, err)
	require.EqualValues(t, 9, account.Streams)
	// Verify the restarted embedded broker still enforces the strict 125 MiB store ceiling after reconciliation.
	_, err = current.js.CreateStream(ctx, jetstream.StreamConfig{
		Name: "OVER_STARTER_BUDGET", Subjects: []string{"probe.starter"},
		Storage: jetstream.FileStorage, MaxBytes: 125 << 20,
	})
	require.ErrorContains(t, err, "insufficient storage resources available")

	// Confirm every retained stream shrunk to its starter-safe default without losing existing messages.
	for name, limit := range map[string]int64{
		"NOTIFICATIONS":        config.DefaultNotificationsMaxBytes,
		StreamNotificationsDLQ: config.DefaultDLQMaxBytes,
		StreamActivityLog:      config.DefaultArchivalMaxBytes,
	} {
		stream, err := current.js.Stream(ctx, name)
		require.NoError(t, err)
		require.Equal(t, limit, stream.CachedInfo().Config.MaxBytes, name)
		message, err := stream.GetMsg(ctx, 1)
		require.NoError(t, err)
		require.Equal(t, []byte("retained payload"), message.Data, name)
	}
}
