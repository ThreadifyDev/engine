package archiver

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/threadify/engine/internal/config"
	natsrepo "github.com/threadify/engine/internal/repository/nats"
	"go.uber.org/zap"
)

const defaultShutdownTimeout = 10 * time.Second

// Runtime owns all persistence consumers, but not their broker or database.
// Start's context bounds initialization. Call Close before closing dependencies;
// canceling the application's request context does not cancel pending DB writes.
type Runtime struct {
	js           JetStreamPublisher
	cfg          *config.Config
	logger       *zap.Logger
	batchSize    int
	streams      []*runtimeStream
	mu           sync.Mutex
	started      bool
	closing      bool
	stop         chan struct{}
	done         chan struct{}
	metadataDone chan struct{}
	shutdownCtx  context.Context
	cancelWrites context.CancelFunc
	shutdownErr  error
	wg           sync.WaitGroup
}

type runtimeStream struct {
	name, subject, durable string
	interval               time.Duration
	processor              func(context.Context, []jetstream.Msg) error
	iter                   jetstream.MessagesContext
	healthy                atomic.Bool
}

func NewRuntime(js JetStreamPublisher, db DBExecer, metrics MetricsInvalidator, cfg *config.Config, logger *zap.Logger, retainedGuard ...bool) (*Runtime, error) {
	size, interval, stepInterval, err := validateRuntimeParams(js, db, cfg)
	if err != nil {
		return nil, err
	}
	if logger == nil {
		logger = zap.NewNop()
	}
	general, err := NewNATSConsumer(js, db, metrics, size, interval, "archiver", cfg, logger)
	if err != nil {
		return nil, err
	}
	// A company can enable retention at any time, and tombstones outlive the
	// policy, so production writers always enable this guard.
	general.retentionGuard = len(retainedGuard) > 0 && retainedGuard[0]
	steps, err := NewStepStateConsumer(js, db, size, stepInterval, "step-state-archivers", logger)
	if err != nil {
		return nil, err
	}
	steps.SetRetentionEnabled(general.retentionGuard)
	r := &Runtime{
		js:           js,
		cfg:          cfg,
		logger:       logger,
		batchSize:    size,
		stop:         make(chan struct{}),
		done:         make(chan struct{}),
		metadataDone: make(chan struct{}),
		streams:      buildRuntimeStreams(general, steps, interval, stepInterval),
	}
	return r, nil
}

func validateRuntimeParams(js JetStreamPublisher, db DBExecer, cfg *config.Config) (int, time.Duration, time.Duration, error) {
	if js == nil || db == nil || cfg == nil {
		return 0, 0, 0, errors.New("archiver requires JetStream, PostgreSQL, and configuration")
	}
	size := cfg.Archiver.Streams.BatchSize
	interval := cfg.Archiver.Streams.BlockTimeout
	stepInterval := cfg.Archiver.Streams.StepStateFlushInterval
	if size <= 0 {
		return 0, 0, 0, errors.New("archiver batch size must be positive")
	}
	if interval <= 0 {
		return 0, 0, 0, errors.New("archiver block timeout must be positive")
	}
	if stepInterval <= 0 {
		stepInterval = 5 * time.Second
	}
	return size, interval, stepInterval, nil
}

func buildRuntimeStreams(general *NATSConsumer, steps *StepStateConsumer, interval, stepInterval time.Duration) []*runtimeStream {
	defs := []struct {
		name, subject string
		process       func(context.Context, []jetstream.Msg) error
	}{
		{"activity_log", "activity.log", general.processActivityLog},
		{"thread_metadata", "metadata.thread", general.processThreadMetadata},
		{"thread_access", "access.thread", general.processThreadAccess},
		{"thread_validations", "validations.thread", general.processThreadValidations},
		{"thread_notifications", "notifications.thread", general.processThreadNotifications},
	}
	streams := make([]*runtimeStream, 0, len(defs)+1)
	for _, s := range defs {
		streams = append(streams, &runtimeStream{
			name:      s.name,
			subject:   s.subject,
			durable:   "archiver-" + s.name,
			interval:  interval,
			processor: s.process,
		})
	}
	streams = append(streams, &runtimeStream{
		name:      natsrepo.StreamStepState,
		subject:   natsrepo.SubjectStepState,
		durable:   "step-state-archivers",
		interval:  stepInterval,
		processor: steps.processMessages,
	})
	return streams
}

// Start establishes every durable consumer and iterator before any worker runs.
// A partial startup releases all established iterators and returns an error.
func (r *Runtime) Start(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.started || r.closing {
		return errors.New("archiver runtime already started or closed")
	}
	for _, s := range r.streams {
		consumer, err := r.js.CreateOrUpdateConsumer(ctx, s.name, jetstream.ConsumerConfig{
			Durable: s.durable, FilterSubject: s.subject, AckPolicy: jetstream.AckExplicitPolicy,
			MaxDeliver: r.cfg.NATS.ArchiverMaxDeliver,
			AckWait:    time.Duration(r.cfg.NATS.ArchiverAckWaitSeconds) * time.Second,
		})
		if err == nil {
			s.iter, err = consumer.Messages(jetstream.PullMaxMessages(r.batchSize))
		}
		if err != nil {
			for _, opened := range r.streams {
				if opened.iter != nil {
					opened.iter.Stop()
					opened.iter = nil
				}
			}
			return fmt.Errorf("start archiver consumer %s: %w", s.name, err)
		}
	}
	writeCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	r.cancelWrites = cancel
	r.started = true
	for _, s := range r.streams {
		s.healthy.Store(true)
		r.wg.Add(1)
		go r.runStream(writeCtx, s)
	}
	go func() { r.wg.Wait(); cancel(); close(r.done) }()
	r.logger.Info("persistence consumers ready", zap.Int("streams", len(r.streams)))
	return nil
}

func (r *Runtime) IsHealthy() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.started || r.closing {
		return false
	}
	for _, s := range r.streams {
		if !s.healthy.Load() {
			return false
		}
	}
	return true
}

// Close stops pulls, flushes received batches using ctx, and awaits all readers
// and writers. A context without a deadline gets a ten-second shutdown bound.
// Failed writes remain unacknowledged or are negatively acknowledged for replay.
func (r *Runtime) Close(ctx context.Context) error {
	r.mu.Lock()
	if !r.closing {
		r.closing = true
		if !r.started {
			close(r.done)
		} else {
			shutdownCtx, cancel := context.WithCancel(ctx)
			if _, ok := ctx.Deadline(); !ok {
				cancel()
				shutdownCtx, cancel = context.WithTimeout(ctx, defaultShutdownTimeout)
			}
			r.shutdownCtx = shutdownCtx
			context.AfterFunc(shutdownCtx, r.cancelWrites)
			close(r.stop)
			// Stop unblocks Next. Readers never block indefinitely on their output queue.
			for _, s := range r.streams {
				s.iter.Stop()
			}
			go func() { <-r.done; cancel() }()
		}
	}
	done := r.done
	shutdownCtx := r.shutdownCtx
	r.mu.Unlock()
	if shutdownCtx == nil {
		return nil
	}
	select {
	case <-done:
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.shutdownErr
	case <-ctx.Done():
		return ctx.Err()
	case <-shutdownCtx.Done():
		select {
		case <-done:
			r.mu.Lock()
			defer r.mu.Unlock()
			return r.shutdownErr
		default:
			return shutdownCtx.Err()
		}
	}
}

func (r *Runtime) processingContext(normal context.Context) (context.Context, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closing {
		return r.shutdownCtx, true
	}
	return normal, false
}

// Reference writes received before shutdown must follow the metadata batches
// that create their threads. This does not claim to drain unread broker backlog;
// unacknowledged deliveries remain durable for replay.
func (r *Runtime) waitForShutdownMetadata(ctx context.Context, s *runtimeStream) error {
	if s.name == "thread_metadata" {
		return ctx.Err()
	}
	select {
	case <-r.metadataDone:
		return ctx.Err()
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *Runtime) runStream(ctx context.Context, s *runtimeStream) {
	defer r.wg.Done()
	if s.name == "thread_metadata" {
		defer close(r.metadataDone)
	}
	defer s.healthy.Store(false)
	messages := make(chan jetstream.Msg, r.batchSize)
	readerDone := make(chan struct{})
	go r.readRuntimeStream(s, messages, readerDone)
	defer func() { s.iter.Stop(); <-readerDone }()

	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()
	batch := make([]jetstream.Msg, 0, r.batchSize)
	flush := func(reason string) {
		if len(batch) == 0 {
			return
		}
		r.flushRuntimeBatch(ctx, s, batch, reason)
		batch = batch[:0]
	}
	appendMessage := func(msg jetstream.Msg) {
		StreamMessagesConsumed.WithLabelValues(s.name).Inc()
		batch = append(batch, msg)
		if len(batch) >= r.batchSize {
			flush("size")
		}
	}
	for {
		select {
		case <-r.stop:
			for msg := range messages {
				appendMessage(msg)
			}
			flush("shutdown")
			return
		case msg, ok := <-messages:
			if !ok {
				flush("shutdown")
				return
			}
			appendMessage(msg)
		case <-ticker.C:
			flush("time")
		}
	}
}

func (r *Runtime) readRuntimeStream(s *runtimeStream, messages chan<- jetstream.Msg, readerDone chan<- struct{}) {
	defer close(readerDone)
	defer close(messages)
	backoff := 100 * time.Millisecond
	for {
		msg, err := s.iter.Next()
		if err != nil {
			if !r.handleRuntimePullError(s, err, backoff) {
				return
			}
			backoff = min(2*backoff, 30*time.Second)
			continue
		}
		backoff = 100 * time.Millisecond
		select {
		case messages <- msg:
		case <-r.stop:
			return
		}
	}
}

func (r *Runtime) handleRuntimePullError(s *runtimeStream, err error, backoff time.Duration) bool {
	select {
	case <-r.stop:
		return false
	default:
	}
	s.healthy.Store(false)
	if errors.Is(err, jetstream.ErrMsgIteratorClosed) {
		r.logger.Error("archiver iterator closed unexpectedly", zap.String("stream", s.name), zap.Error(err))
		return false
	}
	r.logger.Error("archiver pull failed", zap.String("stream", s.name), zap.Error(err))
	StreamConsumptionErrors.WithLabelValues(s.name).Inc()
	timer := time.NewTimer(backoff)
	select {
	case <-r.stop:
		timer.Stop()
		return false
	case <-timer.C:
		return true
	}
}

func (r *Runtime) flushRuntimeBatch(ctx context.Context, s *runtimeStream, batch []jetstream.Msg, reason string) {
	BatchSize.WithLabelValues(s.name).Observe(float64(len(batch)))
	start := time.Now()
	closing, err := r.executeRuntimeBatch(ctx, s, batch)
	if closing {
		reason = "shutdown"
	}
	BatchProcessingDuration.WithLabelValues(s.name).Observe(time.Since(start).Seconds())
	s.healthy.Store(err == nil)
	if err != nil {
		r.handleRuntimeBatchError(s, batch, closing, err)
	} else {
		r.ackRuntimeBatch(s, batch)
	}
	BufferFlushes.WithLabelValues(s.name, reason).Inc()
}

func (r *Runtime) executeRuntimeBatch(ctx context.Context, s *runtimeStream, batch []jetstream.Msg) (bool, error) {
	writeCtx, closing := r.processingContext(ctx)
	if closing {
		if err := r.waitForShutdownMetadata(writeCtx, s); err != nil {
			return true, err
		}
		return true, s.processor(writeCtx, batch)
	}
	err := s.processor(writeCtx, batch)
	shutdownCtx, nowClosing := r.processingContext(ctx)
	// A normal in-flight batch can discover a missing thread just as
	// shutdown begins. Retry once after metadata completes instead of
	// treating the scheduling race as a permanent shutdown failure.
	if nowClosing && errors.Is(err, ErrThreadNotFound) && s.name != "thread_metadata" {
		if waitErr := r.waitForShutdownMetadata(shutdownCtx, s); waitErr != nil {
			return true, waitErr
		}
		return true, s.processor(shutdownCtx, batch)
	}
	return nowClosing, err
}

func (r *Runtime) handleRuntimeBatchError(s *runtimeStream, batch []jetstream.Msg, closing bool, err error) {
	// Another Engine may own the metadata batch, or it may still be
	// unread in JetStream. Local metadataDone cannot establish global
	// ordering. Return dependent messages for durable replay on shutdown.
	deferred := closing && errors.Is(err, ErrThreadNotFound) && s.name != "thread_metadata"
	if deferred {
		r.logger.Info("archiver batch awaiting metadata; retained for replay", zap.String("stream", s.name))
	} else {
		r.logger.Error("archiver batch failed", zap.String("stream", s.name), zap.Error(err))
	}
	BatchesProcessed.WithLabelValues(s.name, "error").Inc()
	if closing && !deferred {
		r.appendShutdownErr(fmt.Errorf("flush %s: %w", s.name, err))
	}
	r.nackRuntimeBatch(s, batch, closing, err)
}

func (r *Runtime) nackRuntimeBatch(s *runtimeStream, batch []jetstream.Msg, closing bool, err error) {
	delayed := errors.Is(err, ErrThreadNotFound) || s.name == natsrepo.StreamStepState
	for _, msg := range batch {
		var retryErr error
		if delayed {
			retryErr = msg.NakWithDelay(5 * time.Second)
		} else {
			retryErr = msg.Nak()
		}
		if closing && retryErr != nil {
			r.appendShutdownErr(fmt.Errorf("requeue %s: %w", s.name, retryErr))
		}
		RetryAttempts.WithLabelValues(s.name).Inc()
	}
}

func (r *Runtime) ackRuntimeBatch(s *runtimeStream, batch []jetstream.Msg) {
	BatchesProcessed.WithLabelValues(s.name, "success").Inc()
	for _, msg := range batch {
		if err := msg.Ack(); err != nil {
			r.logger.Warn("archiver acknowledgement failed", zap.String("stream", s.name), zap.Error(err))
		}
	}
}

func (r *Runtime) appendShutdownErr(err error) {
	r.mu.Lock()
	r.shutdownErr = errors.Join(r.shutdownErr, err)
	r.mu.Unlock()
}
