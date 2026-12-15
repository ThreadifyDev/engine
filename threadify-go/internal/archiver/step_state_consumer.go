package archiver

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	natsrepo "github.com/threadify/engine/internal/repository/nats"
	"go.uber.org/zap"
)

type StepStateConsumer struct {
	js               JetStreamPublisher
	db               DBExecer
	batchSize        int
	flushTimeout     time.Duration
	consumerID       string
	logger           *zap.Logger
	retentionEnabled bool

	mu     sync.Mutex
	buffer []pendingStepState

	stopOnce sync.Once
	stopChan chan struct{}
	wg       sync.WaitGroup
}

type stepStateEvent struct {
	RequiredSteps  json.RawMessage `json:"requiredSteps"`
	SuccessOrder   string          `json:"successOrder"`
	SuccessContext string          `json:"successContext"`
	StepID         string          `json:"stepId"`
	ThreadID       string          `json:"threadId"`
	StepName       string          `json:"stepName"`
	IdempotencyKey string          `json:"idempotencyKey"`
	Status         string          `json:"status"`
	RetryCount     int             `json:"retryCount"`
	FirstSeenAt    string          `json:"firstSeenAt"`
	LastUpdatedAt  string          `json:"lastUpdatedAt"`
	StartedAt      string          `json:"startedAt"`
	FinishedAt     string          `json:"finishedAt"`
	PreviousStep   string          `json:"previousStep"`
	Actor          string          `json:"actor"`
	ActorService   string          `json:"actorService"`
	LatestContext  string          `json:"latestContext"`
}

type pendingStepState struct {
	event stepStateEvent
	msg   jetstream.Msg
}

func NewStepStateConsumer(
	js JetStreamPublisher,
	db DBExecer,
	batchSize int,
	flushInterval time.Duration,
	consumerID string,
	logger *zap.Logger,
) (*StepStateConsumer, error) {
	return &StepStateConsumer{
		js:           js,
		db:           db,
		batchSize:    batchSize,
		flushTimeout: flushInterval,
		consumerID:   consumerID,
		logger:       logger,
		buffer:       make([]pendingStepState, 0, batchSize),
		stopChan:     make(chan struct{}),
	}, nil
}

func (c *StepStateConsumer) SetRetentionEnabled(enabled bool) {
	c.retentionEnabled = enabled
}

func (c *StepStateConsumer) Start(ctx context.Context) error {
	cons, err := c.js.CreateOrUpdateConsumer(ctx, natsrepo.StreamStepState, jetstream.ConsumerConfig{
		Durable:       "step-state-archivers",
		FilterSubject: natsrepo.SubjectStepState,
		AckPolicy:     jetstream.AckExplicitPolicy,
	})
	if err != nil {
		return fmt.Errorf("create consumer: %w", err)
	}

	c.logger.Info("started step state consumer", zap.String("consumer", c.consumerID))

	c.wg.Add(1)
	go c.run(ctx, cons)
	return nil
}

func (c *StepStateConsumer) run(ctx context.Context, cons jetstream.Consumer) {
	defer c.wg.Done()

	consumeCtx, err := cons.Consume(func(msg jetstream.Msg) {
		var event stepStateEvent
		if err := json.Unmarshal(msg.Data(), &event); err != nil {
			c.logger.Error("unmarshal error",
				zap.String("consumer", c.consumerID),
				zap.Error(err),
			)
			msg.Nak()
			return
		}

		c.mu.Lock()
		c.buffer = append(c.buffer, pendingStepState{event: event, msg: msg})
		if len(c.buffer) >= c.batchSize {
			c.flushLocked(ctx)
		}
		c.mu.Unlock()
	}, jetstream.ConsumeErrHandler(func(consumeCtx jetstream.ConsumeContext, err error) {
		c.logger.Error("consume error", zap.Error(err))
	}))
	if err != nil {
		c.logger.Error("failed to start consume", zap.Error(err))
		return
	}

	ticker := time.NewTicker(c.flushTimeout)
	defer ticker.Stop()

	for {
		select {
		case <-c.stopChan:
			consumeCtx.Stop()
			c.flushAll(context.Background())
			return

		case <-ctx.Done():
			consumeCtx.Stop()
			c.flushAll(context.Background())
			return

		case <-ticker.C:
			c.flushAll(ctx)

		}
	}
}

func (c *StepStateConsumer) flushAll(ctx context.Context) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.flushLocked(ctx)
}

func (c *StepStateConsumer) flushLocked(ctx context.Context) {
	if len(c.buffer) == 0 {
		return
	}

	pending := c.buffer
	c.buffer = make([]pendingStepState, 0, c.batchSize)

	events := make([]stepStateEvent, 0, len(pending))
	for _, p := range pending {
		events = append(events, p.event)
	}

	c.logger.Info("flushing step states",
		zap.Int("total", len(pending)),
		zap.Int("events", len(events)),
		zap.String("consumer", c.consumerID),
	)

	if err := c.writeBatch(ctx, events); err != nil {
		c.logger.Error("flush failed, nacking batch",
			zap.String("consumer", c.consumerID),
			zap.Error(err),
		)
		for _, p := range pending {
			p.msg.NakWithDelay(5 * time.Second)
		}
		return
	}

	for _, p := range pending {
		p.msg.Ack()
	}

	c.logger.Info("wrote step states",
		zap.Int("count", len(pending)),
		zap.String("consumer", c.consumerID),
	)
}

// processMessages is used by Runtime, whose worker owns batching and acknowledgements.
func (c *StepStateConsumer) processMessages(ctx context.Context, msgs []jetstream.Msg) error {
	events := make([]stepStateEvent, 0, len(msgs))
	for _, msg := range msgs {
		var event stepStateEvent
		if err := json.Unmarshal(msg.Data(), &event); err != nil {
			return fmt.Errorf("decode step state: %w", err)
		}
		events = append(events, event)
	}

	return c.writeBatch(ctx, events)
}

type stepSuccessKey struct{ thread, step string }

type stepSuccessEntry struct {
	stepID  string
	order   int64
	context string
}

func (c *StepStateConsumer) writeBatch(ctx context.Context, events []stepStateEvent) error {
	if len(events) == 0 {
		return nil
	}

	// Validate and deduplicate newest successful attempts before mutable state deduplication
	// can discard a success followed by a failed retry in the same message batch.
	newestSuccesses, err := collectNewestStepSuccesses(events)
	if err != nil {
		return err
	}

	events = dedupeAndSortStepStates(events)
	fastPath := !c.retentionEnabled && len(newestSuccesses) == 0
	placeholderRows, args := buildStepStateRowsAndArgs(events, fastPath, len(newestSuccesses)*5)

	// Fast path when neither retention tombstones nor successful contexts apply (14 args per row).
	if fastPath {
		return c.execFastStepStates(ctx, placeholderRows, args)
	}

	// Combined single-CTE path: inline tombstone filter + thread_successful_contexts + thread_step_states in 1 query.
	return c.execCombinedStepStates(ctx, placeholderRows, args, newestSuccesses)
}

func collectNewestStepSuccesses(events []stepStateEvent) (map[stepSuccessKey]stepSuccessEntry, error) {
	newestSuccesses := make(map[stepSuccessKey]stepSuccessEntry)
	for _, e := range events {
		if e.SuccessOrder == "" {
			continue
		}
		order, err := parseValidatedSuccessOrder(e.SuccessOrder, e.Status, e.SuccessContext)
		if err != nil {
			return nil, err
		}
		k := stepSuccessKey{e.ThreadID, e.StepName}
		prior, ok := newestSuccesses[k]
		if !ok || order > prior.order || (order == prior.order && e.StepID > prior.stepID) {
			newestSuccesses[k] = stepSuccessEntry{stepID: e.StepID, order: order, context: e.SuccessContext}
		}
	}
	return newestSuccesses, nil
}

func parseValidatedSuccessOrder(orderStr, status, contextJSON string) (int64, error) {
	order, err := strconv.ParseInt(orderStr, 10, 64)
	if err != nil || order <= 0 || status != "success" {
		return 0, fmt.Errorf("invalid successful context order/status")
	}
	var parsedCtx map[string]string
	if err := json.Unmarshal([]byte(contextJSON), &parsedCtx); err != nil {
		return 0, fmt.Errorf("invalid successful context: %w", err)
	}
	return order, nil
}

func dedupeAndSortStepStates(events []stepStateEvent) []stepStateEvent {
	type key struct{ thread, step, idempotency string }
	seen := map[key]int{}
	deduped := make([]stepStateEvent, 0, len(events))
	for _, e := range events {
		k := key{e.ThreadID, e.StepName, e.IdempotencyKey}
		if i, ok := seen[k]; ok {
			deduped[i] = e
		} else {
			seen[k] = len(deduped)
			deduped = append(deduped, e)
		}
	}
	sort.Slice(deduped, func(i, j int) bool {
		if deduped[i].ThreadID != deduped[j].ThreadID {
			return deduped[i].ThreadID < deduped[j].ThreadID
		}
		if deduped[i].StepName != deduped[j].StepName {
			return deduped[i].StepName < deduped[j].StepName
		}
		return deduped[i].IdempotencyKey < deduped[j].IdempotencyKey
	})
	return deduped
}

func buildStepStateRowsAndArgs(events []stepStateEvent, fastPath bool, extraArgsCap int) ([]string, []interface{}) {
	const numCols = 15
	placeholderRows := make([]string, 0, len(events))
	args := make([]interface{}, 0, len(events)*numCols+extraArgsCap)

	for i, e := range events {
		base := i * numCols
		cols := make([]string, numCols)
		for j := range cols {
			cols[j] = fmt.Sprintf("$%d", base+j+1)
		}
		if fastPath {
			placeholderRows = append(placeholderRows, "("+strings.Join(cols, ", ")+", NOW())")
		} else {
			cols[5] = fmt.Sprintf("$%d::integer", base+6)
			placeholderRows = append(placeholderRows, "("+strings.Join(cols, ", ")+")")
		}

		args = append(args,
			e.StepID,
			e.ThreadID,
			e.StepName,
			e.IdempotencyKey,
			e.Status,
			e.RetryCount,
			nullIfEmpty(e.FirstSeenAt),
			nullIfEmpty(e.LastUpdatedAt),
			nullIfEmpty(e.StartedAt),
			nullIfEmpty(e.FinishedAt),
			e.PreviousStep,
			e.Actor,
			e.ActorService,
			nullIfEmpty(e.LatestContext),
			nullIfEmpty(string(e.RequiredSteps)),
		)
	}
	return placeholderRows, args
}

func (c *StepStateConsumer) execFastStepStates(ctx context.Context, placeholderRows []string, args []interface{}) error {
	query := `INSERT INTO thread_step_states (
			id, thread_id, step_name, idempotency_key, status,
			retry_count, first_seen_at, last_updated_at, started_at, finished_at,
			previous_step, actor, actor_service, latest_context, required_steps, created_at
		) VALUES ` + strings.Join(placeholderRows, ", ") + `
		ON CONFLICT (thread_id, step_name, idempotency_key) DO UPDATE SET
			status          = EXCLUDED.status,
			retry_count     = EXCLUDED.retry_count,
			last_updated_at = EXCLUDED.last_updated_at,
			started_at      = EXCLUDED.started_at,
			finished_at     = EXCLUDED.finished_at,
			previous_step   = EXCLUDED.previous_step,
			actor           = EXCLUDED.actor,
			actor_service   = EXCLUDED.actor_service,
			required_steps  = EXCLUDED.required_steps,
			latest_context  = EXCLUDED.latest_context`

	if _, err := c.db.Exec(ctx, query, args...); err != nil {
		return fmt.Errorf("insert step states: %w", err)
	}
	return nil
}

func (c *StepStateConsumer) execCombinedStepStates(
	ctx context.Context,
	placeholderRows []string,
	args []interface{},
	newestSuccesses map[stepSuccessKey]stepSuccessEntry,
) error {
	tombstoneWhere := ""
	if c.retentionEnabled {
		tombstoneWhere = ` WHERE NOT EXISTS (SELECT 1 FROM thread_retention_tombstones trt WHERE trt.thread_id = v.thread_id)`
	}

	withPrefix := ""
	if len(newestSuccesses) > 0 {
		var cte string
		cte, args = buildSuccessContextsCTE(newestSuccesses, tombstoneWhere, args)
		withPrefix = "WITH " + cte + "\n"
	}

	query := withPrefix + `INSERT INTO thread_step_states (
		id, thread_id, step_name, idempotency_key, status,
		retry_count, first_seen_at, last_updated_at, started_at, finished_at,
		previous_step, actor, actor_service, latest_context, required_steps, created_at
	)
	SELECT
		v.id, v.thread_id, v.step_name, v.idempotency_key, v.status,
		v.retry_count::integer, v.first_seen_at::timestamptz, v.last_updated_at::timestamptz,
		v.started_at::timestamptz, v.finished_at::timestamptz,
		v.previous_step, v.actor, v.actor_service, v.latest_context::jsonb, v.required_steps::jsonb, NOW()
	FROM (VALUES ` + strings.Join(placeholderRows, ", ") + `) AS v(
		id, thread_id, step_name, idempotency_key, status,
		retry_count, first_seen_at, last_updated_at, started_at, finished_at,
		previous_step, actor, actor_service, latest_context, required_steps
	)` + tombstoneWhere + `
	ON CONFLICT (thread_id, step_name, idempotency_key) DO UPDATE SET
		status          = EXCLUDED.status,
		retry_count     = EXCLUDED.retry_count,
		last_updated_at = EXCLUDED.last_updated_at,
		started_at      = EXCLUDED.started_at,
		finished_at     = EXCLUDED.finished_at,
		previous_step   = EXCLUDED.previous_step,
		actor           = EXCLUDED.actor,
		actor_service   = EXCLUDED.actor_service,
		required_steps  = EXCLUDED.required_steps,
		latest_context  = EXCLUDED.latest_context`

	if _, err := c.db.Exec(ctx, query, args...); err != nil {
		return fmt.Errorf("insert step states: %w", err)
	}
	return nil
}

func buildSuccessContextsCTE(
	newestSuccesses map[stepSuccessKey]stepSuccessEntry,
	tombstoneWhere string,
	args []interface{},
) (string, []interface{}) {
	sKeys := make([]stepSuccessKey, 0, len(newestSuccesses))
	for k := range newestSuccesses {
		sKeys = append(sKeys, k)
	}
	sort.Slice(sKeys, func(i, j int) bool {
		if sKeys[i].thread != sKeys[j].thread {
			return sKeys[i].thread < sKeys[j].thread
		}
		return sKeys[i].step < sKeys[j].step
	})
	sPlaceholders := make([]string, 0, len(sKeys))
	for _, k := range sKeys {
		se := newestSuccesses[k]
		base := len(args)
		sPlaceholders = append(sPlaceholders, fmt.Sprintf("($%d, $%d, $%d, $%d::bigint, $%d::jsonb)", base+1, base+2, base+3, base+4, base+5))
		args = append(args, k.thread, k.step, se.stepID, se.order, se.context)
	}
	cte := `ins_success AS (
			INSERT INTO thread_successful_contexts (thread_id, step_name, step_id, validation_order, context)
			SELECT v.thread_id, v.step_name, v.step_id, v.validation_order, v.context
			FROM (VALUES ` + strings.Join(sPlaceholders, ", ") + `) AS v(thread_id, step_name, step_id, validation_order, context)` + tombstoneWhere + `
			ON CONFLICT (thread_id, step_name) DO UPDATE SET
				step_id          = EXCLUDED.step_id,
				validation_order = EXCLUDED.validation_order,
				context          = EXCLUDED.context
			WHERE (EXCLUDED.validation_order, EXCLUDED.step_id) > (thread_successful_contexts.validation_order, thread_successful_contexts.step_id)
		)`
	return cte, args
}

func nullIfEmpty(s string) interface{} {
	if s == "" {
		return nil
	}
	return s
}

func (c *StepStateConsumer) Stop() {
	c.stopOnce.Do(func() {
		close(c.stopChan)
	})
	c.wg.Wait()
	c.logger.Info("stopped step state consumer", zap.String("consumer", c.consumerID))
}
