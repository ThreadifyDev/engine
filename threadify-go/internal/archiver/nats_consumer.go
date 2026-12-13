package archiver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/threadify/engine/internal/config"
	"go.uber.org/zap"
)

type StreamEvent struct {
	StreamID string
	Data     map[string]string
}

type MetricsInvalidator interface {
	InvalidateEntityMetrics(ctx context.Context, profileID string) error
}

type NATSConsumer struct {
	js                 JetStreamPublisher
	db                 DBExecer
	metricsInvalidator MetricsInvalidator
	writer             ConsumerWriter
	batchSize          int
	batchTimeout       time.Duration
	consumerName       string
	stopOnce           sync.Once
	stopChan           chan struct{}
	cfg                *config.Config
	retentionGuard     bool
	logger             *zap.Logger
}

func NewNATSConsumer(
	js JetStreamPublisher,
	db DBExecer,
	metricsInvalidator MetricsInvalidator,
	batchSize int,
	batchTimeout time.Duration,
	consumerName string,
	cfg *config.Config,
	logger *zap.Logger,
) (*NATSConsumer, error) {
	return &NATSConsumer{
		js:                 js,
		db:                 db,
		metricsInvalidator: metricsInvalidator,
		writer:             NewPostgresWriter(db, logger),
		batchSize:          batchSize,
		batchTimeout:       batchTimeout,
		consumerName:       consumerName,
		stopChan:           make(chan struct{}),
		cfg:                cfg,
		logger:             logger,
	}, nil
}

func (c *NATSConsumer) Start(ctx context.Context) error {
	c.logger.Info("starting NATS archival consumer", zap.String("consumer", c.consumerName))

	var wg sync.WaitGroup

	consumers := []struct {
		streamName string
		subject    string
		processor  func(context.Context, []jetstream.Msg) error
	}{
		{"activity_log", "activity.log", c.processActivityLog},
		{"thread_metadata", "metadata.thread", c.processThreadMetadata},
		{"thread_access", "access.thread", c.processThreadAccess},
		{"thread_validations", "validations.thread", c.processThreadValidations},
		{"thread_notifications", "notifications.thread", c.processThreadNotifications},
	}

	for _, consumer := range consumers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c.consumeStream(ctx, consumer.streamName, consumer.subject, consumer.processor)
		}()
	}

	c.logger.Info("NATS archival consumer started", zap.String("consumer", c.consumerName))

	<-ctx.Done()
	c.Stop()
	wg.Wait()
	return nil
}

func (c *NATSConsumer) Stop() {
	c.stopOnce.Do(func() {
		c.logger.Info("stopping NATS archival consumer")
		close(c.stopChan)
	})
}

func (c *NATSConsumer) consumeStream(ctx context.Context, streamName, subject string, processor func(context.Context, []jetstream.Msg) error) {
	c.logger.Info("starting stream consumer", zap.String("stream", streamName), zap.String("subject", subject))

	consumer, err := c.js.CreateOrUpdateConsumer(ctx, streamName, jetstream.ConsumerConfig{
		Durable:       fmt.Sprintf("archiver-%s", streamName),
		AckPolicy:     jetstream.AckExplicitPolicy,
		MaxDeliver:    c.cfg.NATS.ArchiverMaxDeliver,
		AckWait:       time.Duration(c.cfg.NATS.ArchiverAckWaitSeconds) * time.Second,
		FilterSubject: subject,
	})
	if err != nil {
		c.logger.Error("failed to create consumer", zap.String("stream", streamName), zap.Error(err))
		return
	}

	iter, err := consumer.Messages()
	if err != nil {
		c.logger.Error("failed to get message iterator", zap.String("stream", streamName), zap.Error(err))
		return
	}
	defer iter.Stop()

	msgChan := make(chan jetstream.Msg, c.batchSize)
	go c.pumpStreamIterator(ctx, streamName, iter, msgChan)

	batch := make([]jetstream.Msg, 0, c.batchSize)
	ticker := time.NewTicker(c.batchTimeout)
	defer ticker.Stop()

	flush := func(reason string) {
		if len(batch) == 0 {
			return
		}
		c.flushStreamBatch(ctx, streamName, batch, reason, processor)
		batch = batch[:0]
	}

	for {
		select {
		case <-c.stopChan:
			batch = drainStreamMessages(streamName, msgChan, batch)
			flush("shutdown")
			return

		case <-ticker.C:
			flush("time")

		case msg, ok := <-msgChan:
			if !ok {
				flush("shutdown")
				return
			}
			StreamMessagesConsumed.WithLabelValues(streamName).Inc()
			batch = append(batch, msg)
			if len(batch) >= c.batchSize {
				flush("size")
			}
		}
	}
}

func (c *NATSConsumer) pumpStreamIterator(ctx context.Context, streamName string, iter jetstream.MessagesContext, msgChan chan<- jetstream.Msg) {
	defer close(msgChan)
	backoff := 100 * time.Millisecond
	for {
		msg, err := iter.Next()
		if err != nil {
			if isIteratorTerminated(ctx, err) {
				return
			}
			c.logger.Error("error fetching message", zap.String("stream", streamName), zap.Error(err))
			StreamConsumptionErrors.WithLabelValues(streamName).Inc()
			if !waitBackoff(ctx, backoff) {
				return
			}
			backoff = min(backoff*2, 30*time.Second)
			continue
		}
		backoff = 100 * time.Millisecond
		msgChan <- msg
	}
}

func isIteratorTerminated(ctx context.Context, err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
		strings.Contains(err.Error(), "iterator closed") {
		return true
	}
	return ctx.Err() != nil
}

func waitBackoff(ctx context.Context, d time.Duration) bool {
	select {
	case <-time.After(d):
		return true
	case <-ctx.Done():
		return false
	}
}

func drainStreamMessages(streamName string, msgChan <-chan jetstream.Msg, batch []jetstream.Msg) []jetstream.Msg {
	for {
		select {
		case msg, ok := <-msgChan:
			if !ok {
				return batch
			}
			StreamMessagesConsumed.WithLabelValues(streamName).Inc()
			batch = append(batch, msg)
		default:
			return batch
		}
	}
}

func (c *NATSConsumer) flushStreamBatch(
	ctx context.Context,
	streamName string,
	batch []jetstream.Msg,
	reason string,
	processor func(context.Context, []jetstream.Msg) error,
) {
	BatchSize.WithLabelValues(streamName).Observe(float64(len(batch)))
	start := time.Now()
	err := processor(ctx, batch)
	BatchProcessingDuration.WithLabelValues(streamName).Observe(time.Since(start).Seconds())
	if err != nil {
		c.handleStreamBatchError(streamName, batch, err)
	} else {
		BatchesProcessed.WithLabelValues(streamName, "success").Inc()
		for _, msg := range batch {
			msg.Ack()
		}
	}
	BufferFlushes.WithLabelValues(streamName, reason).Inc()
}

func (c *NATSConsumer) handleStreamBatchError(streamName string, batch []jetstream.Msg, err error) {
	if strings.Contains(err.Error(), "wait for thread metadata") {
		c.logger.Debug("batch processing delayed (waiting for thread metadata)", zap.String("stream", streamName), zap.Error(err))
	} else {
		c.logger.Error("failed to process batch", zap.String("stream", streamName), zap.Error(err))
	}
	BatchesProcessed.WithLabelValues(streamName, "error").Inc()
	for _, msg := range batch {
		if errors.Is(err, ErrThreadNotFound) {
			msg.NakWithDelay(5 * time.Second)
		} else {
			msg.Nak()
		}
		RetryAttempts.WithLabelValues(streamName).Inc()
	}
}

func (c *NATSConsumer) parseMsgs(streamName string, msgs []jetstream.Msg) ([]StreamEvent, []jetstream.Msg) {
	events := make([]StreamEvent, 0, len(msgs))
	var failed []jetstream.Msg
	for _, msg := range msgs {
		var data map[string]interface{}
		if err := json.Unmarshal(msg.Data(), &data); err != nil {
			c.logger.Error("failed to unmarshal message", zap.String("stream", streamName), zap.Error(err))
			failed = append(failed, msg)
			continue
		}
		events = append(events, StreamEvent{StreamID: msg.Subject(), Data: convertToStringMap(data)})
	}
	return events, failed
}

func (c *NATSConsumer) logDroppedMalformed(streamName string, failed []jetstream.Msg) {
	if len(failed) > 0 {
		c.logger.Warn("dropping malformed messages from batch",
			zap.String("stream", streamName),
			zap.Int("count", len(failed)),
		)
	}
}

func (c *NATSConsumer) logPerf(subject string, count int, start time.Time) {
	duration := time.Since(start)
	rate := 0.0
	if duration > 0 {
		rate = float64(count) / duration.Seconds()
	}
	c.logger.Info("processed messages",
		zap.String("subject", subject),
		zap.Int("count", count),
		zap.Duration("duration", duration),
		zap.Float64("rate", rate),
	)
}

func (c *NATSConsumer) processActivityLog(ctx context.Context, msgs []jetstream.Msg) error {
	if len(msgs) == 0 {
		return nil
	}
	start := time.Now()

	events, allSubSteps, failed := c.parseActivityLogMsgs(msgs)
	c.logDroppedMalformed("activity_log", failed)

	var err error
	events, allSubSteps, err = c.excludeRetainedActivityBatch(ctx, events, allSubSteps)
	if err != nil {
		return err
	}

	if len(events) > 0 {
		if err := c.writer.WriteActivityLog(ctx, events); err != nil {
			return err
		}
	}
	if len(allSubSteps) > 0 {
		if err := c.writer.WriteSubSteps(ctx, allSubSteps); err != nil {
			return err
		}
	}

	c.logPerf("activity.log", len(msgs), start)
	return nil
}

func (c *NATSConsumer) parseActivityLogMsgs(msgs []jetstream.Msg) ([]StreamEvent, []map[string]interface{}, []jetstream.Msg) {
	events := make([]StreamEvent, 0, len(msgs))
	var allSubSteps []map[string]interface{}
	var failed []jetstream.Msg

	for _, msg := range msgs {
		var data map[string]interface{}
		if err := json.Unmarshal(msg.Data(), &data); err != nil {
			c.logger.Error("failed to unmarshal activity log message", zap.Error(err))
			failed = append(failed, msg)
			continue
		}
		if eventType, ok := data["type"].(string); ok && eventType == "substeps_batch" {
			allSubSteps = append(allSubSteps, extractSubSteps(data)...)
			continue
		}
		threadID, _ := data["threadId"].(string)
		if strings.TrimSpace(threadID) == "" {
			c.logger.Warn("dropping activity log message without threadId",
				zap.String("type", fmt.Sprintf("%v", data["type"])),
			)
			failed = append(failed, msg)
			continue
		}
		events = append(events, StreamEvent{StreamID: msg.Subject(), Data: convertToStringMap(data)})
	}
	return events, allSubSteps, failed
}

func extractSubSteps(data map[string]interface{}) []map[string]interface{} {
	substeps, ok := data["substeps"].([]interface{})
	if !ok {
		return nil
	}
	result := make([]map[string]interface{}, 0, len(substeps))
	for _, ss := range substeps {
		if subStepMap, ok := ss.(map[string]interface{}); ok {
			result = append(result, subStepMap)
		}
	}
	return result
}

func (c *NATSConsumer) processThreadMetadata(ctx context.Context, msgs []jetstream.Msg) error {
	if len(msgs) == 0 {
		return nil
	}
	start := time.Now()
	events, failed := c.parseMsgs("thread_metadata", msgs)
	c.logDroppedMalformed("thread_metadata", failed)
	events, err := c.excludeRetainedEvents(ctx, events)
	if err != nil {
		return err
	}
	profileIDs, err := c.writer.WriteThreadMetadata(ctx, events)
	if err != nil {
		return err
	}

	if c.metricsInvalidator != nil {
		for _, profileID := range profileIDs {
			if profileID != "" {
				_ = c.metricsInvalidator.InvalidateEntityMetrics(ctx, profileID)
			}
		}
	}

	c.logPerf("metadata.thread", len(msgs), start)
	return nil
}

func (c *NATSConsumer) processThreadAccess(ctx context.Context, msgs []jetstream.Msg) error {
	if len(msgs) == 0 {
		return nil
	}
	start := time.Now()
	events, failed := c.parseMsgs("thread_access", msgs)
	c.logDroppedMalformed("thread_access", failed)
	events, err := c.excludeRetainedEvents(ctx, events)
	if err != nil {
		return err
	}
	err = c.writer.WriteThreadAccess(ctx, events)
	if errors.Is(err, ErrThreadNotFound) {
		c.logger.Debug("thread access arrived before thread metadata, will retry",
			zap.Int("count", len(msgs)),
		)
		c.logPerf("access.thread", len(msgs), start)
		return err
	}
	c.logPerf("access.thread", len(msgs), start)
	return err
}

func (c *NATSConsumer) processThreadValidations(ctx context.Context, msgs []jetstream.Msg) error {
	if len(msgs) == 0 {
		return nil
	}
	start := time.Now()
	events, failed := c.parseMsgs("thread_validations", msgs)
	c.logDroppedMalformed("thread_validations", failed)
	events, err := c.excludeRetainedEvents(ctx, events)
	if err != nil {
		return err
	}
	err = c.writer.WriteThreadValidations(ctx, events)
	c.logPerf("validations.thread", len(msgs), start)
	return err
}

func (c *NATSConsumer) processThreadNotifications(ctx context.Context, msgs []jetstream.Msg) error {
	if len(msgs) == 0 {
		return nil
	}
	start := time.Now()
	events, failed := c.parseMsgs("thread_notifications", msgs)
	c.logDroppedMalformed("thread_notifications", failed)
	events, err := c.excludeRetainedEvents(ctx, events)
	if err != nil {
		return err
	}
	err = c.writer.WriteThreadNotifications(ctx, events)
	c.logPerf("notifications.thread", len(msgs), start)
	return err
}

func convertToStringMap(data map[string]interface{}) map[string]string {
	result := make(map[string]string, len(data))
	for k, v := range data {
		result[k] = fmt.Sprintf("%v", v)
	}
	return result
}
