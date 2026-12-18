package nats

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/threadify/engine/internal/config"
	"github.com/threadify/engine/internal/domain"
	"go.uber.org/zap"
)

type Client struct {
	conn   *nats.Conn
	js     jetstream.JetStream
	cfg    *config.NATSConfig
	logger *zap.Logger
}

func NewClient(cfg *config.NATSConfig, logger *zap.Logger, options ...nats.Option) (*Client, error) {
	opts := []nats.Option{
		nats.Name(cfg.ClientID),
		nats.MaxReconnects(-1),
		nats.ReconnectWait(2 * time.Second),
	}
	opts = append(opts, options...)
	nc, err := nats.Connect(cfg.URL, opts...)
	if err != nil {
		return nil, fmt.Errorf("connect to message broker: %w", err)
	}

	js, err := jetstream.New(nc, jetstream.WithPublishAsyncMaxPending(256))
	if err != nil {
		nc.Close()
		return nil, fmt.Errorf("initialize message broker: %w", err)
	}

	c := &Client{conn: nc, js: js, cfg: cfg, logger: logger}

	return c, nil
}

// InitStreams reconciles durable stream limits before the application starts publishing.
func (c *Client) InitStreams(ctx context.Context) error {
	// Release any oversized reservations on existing streams before any other stream allocates or grows.
	if err := c.ShrinkOversizedStreams(ctx); err != nil {
		return fmt.Errorf("shrink oversized streams: %w", err)
	}
	steps := []struct {
		fn  func(context.Context) error
		msg string
	}{
		// Reconcile DLQ before notifications so legacy retained reservations cannot block notification bounds.
		{c.initializeDeadLetterQueue, "initialize DLQ"},
		{c.initializeNotificationStream, "initialize notifications"},
		{c.initializeArchivalStreams, "initialize archival system"},
		{c.initializeOutboxStream, "initialize outbox triggers"},
	}
	// Preserve this order so a restored legacy reservation cannot block its own migration.
	for _, step := range steps {
		// Stop before publishers start if any durable stream remains incompatible.
		if err := step.fn(ctx); err != nil {
			return fmt.Errorf("%s: %w", step.msg, err)
		}
	}
	return nil
}

// NewShrinkReconciler returns a callback suitable for broker.Runtime.ReconcileOvercommittedStore that shrinks oversized existing streams with a short-lived client.
func NewShrinkReconciler(cfg *config.NATSConfig, logger *zap.Logger) func(context.Context, []nats.Option) error {
	return func(ctx context.Context, clientOpts []nats.Option) error {
		client, err := NewClient(cfg, logger, clientOpts...)
		if err != nil {
			return fmt.Errorf("connect for stream shrink: %w", err)
		}
		defer client.Close()
		return client.ShrinkOversizedStreams(ctx)
	}
}

// ShrinkOversizedStreams lowers MaxBytes on existing managed streams before other streams reserve store budget.
func (c *Client) ShrinkOversizedStreams(ctx context.Context) error {
	archivalCfgs, err := c.archivalStreamConfigs()
	// Fail fast on invalid archival config before inspecting or mutating any stream.
	if err != nil {
		return err
	}
	candidates := make([]jetstream.StreamConfig, 0, len(archivalCfgs)+3)
	candidates = append(candidates, c.deadLetterQueueConfig(), c.notificationStreamConfig())
	candidates = append(candidates, archivalCfgs...)
	candidates = append(candidates, c.outboxStreamConfig())

	for _, desired := range candidates {
		// Only bounded positive limits can release an oversized storage reservation.
		if desired.MaxBytes <= 0 {
			continue
		}
		existing, err := c.js.Stream(ctx, desired.Name)
		// Absent streams have no prior reservation to release yet.
		if errors.Is(err, jetstream.ErrStreamNotFound) {
			continue
		}
		if err != nil {
			return fmt.Errorf("inspect stream %q: %w", desired.Name, err)
		}
		current := existing.CachedInfo().Config
		// Never attempt to shrink an archival stream whose retention policy requires explicit migration.
		if desired.Retention == jetstream.WorkQueuePolicy && current.Retention != jetstream.WorkQueuePolicy {
			return fmt.Errorf("archival stream %q requires an explicit migration to work-queue retention: drain pending events using the previous engine and archiver, preserve the original store, then migrate to a fresh store or explicitly recreate the drained stream", desired.Name)
		}
		// Only shrink streams that currently reserve more bytes than the target tier allows.
		if current.MaxBytes > desired.MaxBytes {
			if err := c.ensureStream(ctx, desired); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c *Client) ensureStream(ctx context.Context, cfg jetstream.StreamConfig) error {
	if _, err := c.js.CreateOrUpdateStream(ctx, cfg); err != nil {
		return fmt.Errorf("create/update stream %q: %w", cfg.Name, err)
	}
	return nil
}

// notificationStreamConfig builds the desired JetStream config for user notifications.
func (c *Client) notificationStreamConfig() jetstream.StreamConfig {
	retentionDays := c.cfg.NotificationsRetentionDays
	// Fall back to the 3-day default when retention is unset or non-positive.
	if retentionDays <= 0 {
		retentionDays = 3
	}
	maxBytes := c.cfg.NotificationsMaxBytes
	// Apply the starter-safe default when unset while preserving explicit negative values (-1 unlimited).
	if maxBytes == 0 {
		maxBytes = config.DefaultNotificationsMaxBytes
	}
	return jetstream.StreamConfig{
		Name:       c.cfg.StreamName,
		Subjects:   []string{SubjectNotificationsUser},
		Retention:  jetstream.LimitsPolicy,
		MaxAge:     time.Duration(retentionDays) * 24 * time.Hour,
		Storage:    jetstream.FileStorage,
		Replicas:   1,
		Discard:    jetstream.DiscardOld,
		MaxMsgs:    0,
		MaxBytes:   maxBytes,
		Duplicates: 5 * time.Minute,
	}
}

func (c *Client) initializeNotificationStream(ctx context.Context) error {
	if err := c.ensureStream(ctx, c.notificationStreamConfig()); err != nil {
		return err
	}
	c.logger.Info("initialized notifications stream", zap.String("subject", SubjectNotificationsUser))
	return nil
}

// deadLetterQueueConfig builds the desired JetStream config for notification dead letters.
func (c *Client) deadLetterQueueConfig() jetstream.StreamConfig {
	retentionDays := c.cfg.DLQRetentionDays
	// Fall back to the 7-day default when DLQ retention is unset or non-positive.
	if retentionDays <= 0 {
		retentionDays = 7
	}
	maxBytes := c.cfg.DLQMaxBytes
	// Apply the starter-safe DLQ default when no explicit tier ceiling is configured.
	if maxBytes <= 0 {
		maxBytes = config.DefaultDLQMaxBytes
	}
	return jetstream.StreamConfig{
		Name:      StreamNotificationsDLQ,
		Subjects:  []string{SubjectNotificationsDLQ},
		Retention: jetstream.LimitsPolicy,
		MaxAge:    time.Duration(retentionDays) * 24 * time.Hour,
		Storage:   jetstream.FileStorage,
		Replicas:  1,
		Discard:   jetstream.DiscardOld,
		MaxMsgs:   10000,
		MaxBytes:  maxBytes,
	}
}

func (c *Client) initializeDeadLetterQueue(ctx context.Context) error {
	if err := c.ensureStream(ctx, c.deadLetterQueueConfig()); err != nil {
		return err
	}
	c.logger.Info("initialized notifications DLQ stream")
	return nil
}

// archivalStreamConfigs builds the six work-queue archival stream configs after validating storage and age bounds.
func (c *Client) archivalStreamConfigs() ([]jetstream.StreamConfig, error) {
	maxBytes := c.cfg.ArchivalMaxBytes
	// Apply the starter-safe per-stream archival default when no explicit tier ceiling is configured.
	if maxBytes == 0 {
		maxBytes = config.DefaultArchivalMaxBytes
	}
	// Reject negative storage or age limits before touching any JetStream state.
	if maxBytes < 0 || c.cfg.ArchivalMaxAgeHours < 0 {
		return nil, fmt.Errorf("archival storage limit must be positive and max age cannot be negative")
	}
	streams := []struct {
		name    string
		subject []string
	}{
		{StreamActivityLog, []string{SubjectActivityLog}},
		{StreamThreadMetadata, []string{SubjectThreadMetadata}},
		{StreamThreadAccess, []string{SubjectThreadAccess}},
		{StreamThreadValidations, []string{SubjectThreadValidations}},
		{StreamThreadNotifications, []string{SubjectThreadNotifications}},
	}
	configs := make([]jetstream.StreamConfig, 0, len(streams))
	for _, stream := range streams {
		configs = append(configs, jetstream.StreamConfig{
			Name:       stream.name,
			Subjects:   stream.subject,
			Retention:  jetstream.WorkQueuePolicy,
			MaxAge:     time.Duration(c.cfg.ArchivalMaxAgeHours) * time.Hour,
			Storage:    jetstream.FileStorage,
			Replicas:   1,
			Discard:    jetstream.DiscardNew,
			MaxMsgs:    0,
			MaxBytes:   maxBytes,
			Duplicates: 5 * time.Minute,
		})
	}
	return configs, nil
}

func (c *Client) initializeArchivalStreams(ctx context.Context) error {
	configs, err := c.archivalStreamConfigs()
	if err != nil {
		return err
	}
	for _, cfg := range configs {
		// NATS cannot change retention to/from WorkQueuePolicy. Never delete or
		// recreate an existing stream here: its unarchived events may be unique.
		existing, err := c.js.Stream(ctx, cfg.Name)
		if err != nil && !errors.Is(err, jetstream.ErrStreamNotFound) {
			return fmt.Errorf("inspect archival stream %q: %w", cfg.Name, err)
		}
		if err == nil && existing.CachedInfo().Config.Retention != jetstream.WorkQueuePolicy {
			return fmt.Errorf("archival stream %q requires an explicit migration to work-queue retention: drain pending events using the previous engine and archiver, preserve the original store, then migrate to a fresh store or explicitly recreate the drained stream", cfg.Name)
		}
		if err := c.ensureStream(ctx, cfg); err != nil {
			return err
		}
	}
	return c.removeLegacyStepStateStream(ctx)
}

// legacyStepStateStream carried step-state archival events. Steps are now
// written synchronously to thread_step_states, and every event in this stream
// was already committed there, so a leftover stream is safe to discard. Leaving
// it would let a stale replay overwrite newer rows.
const legacyStepStateStream = "step_state"

func (c *Client) removeLegacyStepStateStream(ctx context.Context) error {
	if err := c.js.DeleteStream(ctx, legacyStepStateStream); err != nil && !errors.Is(err, jetstream.ErrStreamNotFound) {
		return fmt.Errorf("remove legacy %q stream: %w", legacyStepStateStream, err)
	}
	return nil
}

// outboxStreamConfig builds the desired JetStream config for outbox wake-up triggers.
func (c *Client) outboxStreamConfig() jetstream.StreamConfig {
	return jetstream.StreamConfig{
		Name:      StreamOutboxTriggers,
		Subjects:  []string{SubjectOutboxTrigger},
		Retention: jetstream.WorkQueuePolicy,
		MaxAge:    24 * time.Hour,
		Storage:   jetstream.FileStorage,
		Replicas:  1,
		Discard:   jetstream.DiscardOld,
		MaxMsgs:   0,
		MaxBytes:  0,
	}
}

func (c *Client) initializeOutboxStream(ctx context.Context) error {
	if err := c.ensureStream(ctx, c.outboxStreamConfig()); err != nil {
		return err
	}
	c.logger.Info("initialized outbox triggers stream", zap.String("subject", SubjectOutboxTrigger))
	return nil
}

func (c *Client) JetStream() jetstream.JetStream {
	return c.js
}

func (c *Client) Conn() *nats.Conn {
	return c.conn
}

func (c *Client) Close() {
	if c.conn != nil {
		c.conn.Close()
	}
}

func (c *Client) IsConnected() bool {
	return c.conn != nil && c.conn.IsConnected()
}

func (c *Client) FetchMessage(subject, consumerName string, timeout time.Duration) (*domain.NATSMessage, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout+time.Second)
	defer cancel()

	consumerConfig := jetstream.ConsumerConfig{
		Durable:       consumerName,
		FilterSubject: subject,
		AckPolicy:     jetstream.AckExplicitPolicy,
		AckWait:       time.Duration(c.cfg.AckWaitSeconds) * time.Second,
		MaxDeliver:    3,
		DeliverPolicy: jetstream.DeliverNewPolicy,
	}

	cons, err := c.js.CreateOrUpdateConsumer(ctx, c.cfg.StreamName, consumerConfig)
	if err != nil {
		return nil, fmt.Errorf("create consumer: %w", err)
	}

	batch, err := cons.Fetch(1, jetstream.FetchMaxWait(timeout))
	if err != nil {
		return nil, err
	}

	msg := <-batch.Messages()
	if msg == nil {
		return nil, fmt.Errorf("no messages available")
	}

	if err := msg.Ack(); err != nil {
		return nil, fmt.Errorf("ACK message: %w", err)
	}
	return &domain.NATSMessage{Subject: msg.Subject(), Data: msg.Data()}, nil
}
