package postgres

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"
)

const waitChangesChannel = "thread_wait_changes"

// LiveNotifier multiplexes PostgreSQL LISTEN/NOTIFY wakeups onto per-thread
// in-process channels using a single dedicated database connection per Engine.
// Payloads carry "<threadID>|<engineID>" so each Engine ignores its own echoes
// while immediately invalidating cached ThreadMirror entries mutated remotely.
type LiveNotifier struct {
	pool     *pgxpool.Pool
	logger   *zap.Logger
	engineID string

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}

	mu          sync.Mutex
	subs        map[string]map[chan interface{}]struct{}
	onRemote    func(threadID string)
	onEvict     func(threadID string)
	onReconnect func()
	connected   bool
	readyCh     chan struct{}
	closeOnce   sync.Once
}

// NewLiveNotifier starts a background LISTEN loop on the pool.
func NewLiveNotifier(pool *pgxpool.Pool, logger *zap.Logger) *LiveNotifier {
	if logger == nil {
		logger = zap.NewNop()
	}
	ctx, cancel := context.WithCancel(context.Background())
	n := &LiveNotifier{
		pool:     pool,
		logger:   logger,
		engineID: uuid.NewString()[:8],
		ctx:      ctx,
		cancel:   cancel,
		done:     make(chan struct{}),
		subs:     make(map[string]map[chan interface{}]struct{}),
		readyCh:  make(chan struct{}),
	}
	go n.listenLoop()
	return n
}

// SetInvalidator registers callbacks invoked on remote-Engine mutations and
// LISTEN reconnects so ThreadMirrorStore stays coherent across instances.
func (n *LiveNotifier) SetInvalidator(onRemote func(threadID string), onReconnect func()) {
	if n == nil {
		return
	}
	n.mu.Lock()
	n.onRemote = onRemote
	n.onReconnect = onReconnect
	n.mu.Unlock()
}

// SetEvictor registers a callback invoked on remote-Engine thread deletion.
func (n *LiveNotifier) SetEvictor(onEvict func(threadID string)) {
	if n == nil {
		return
	}
	n.mu.Lock()
	n.onEvict = onEvict
	n.mu.Unlock()
}

// Payload formats the pg_notify payload tagged with this Engine's ID.
func (n *LiveNotifier) Payload(threadID string) string {
	if n == nil {
		return threadID
	}
	return threadID + "|" + n.engineID
}

// EvictPayload formats a pg_notify payload that triggers remote ThreadMirror eviction.
func (n *LiveNotifier) EvictPayload(threadID string) string {
	if n == nil {
		return threadID
	}
	return threadID + "|" + n.engineID + "|evict"
}

func (n *LiveNotifier) listenLoop() {
	defer close(n.done)

	backoff := 100 * time.Millisecond
	const maxBackoff = 2 * time.Second
	everConnected := false

	for {
		if n.ctx.Err() != nil {
			return
		}
		err := n.runOnce(everConnected)
		everConnected = true
		if n.ctx.Err() != nil {
			return
		}
		if err != nil {
			n.logger.Warn("postgres live notifier disconnected, reconnecting", zap.Error(err))
		}
		n.setDisconnected()
		select {
		case <-n.ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < maxBackoff {
			backoff *= 2
			if backoff > maxBackoff {
				backoff = maxBackoff
			}
		}
	}
}

func (n *LiveNotifier) runOnce(isReconnect bool) error {
	conn, err := n.pool.Acquire(n.ctx)
	if err != nil {
		return err
	}
	defer func() {
		if n.ctx.Err() != nil {
			_ = conn.Conn().Close(context.Background())
		}
		conn.Release()
	}()

	if _, err := conn.Exec(n.ctx, "LISTEN "+waitChangesChannel); err != nil {
		_ = conn.Conn().Close(context.Background())
		return err
	}

	n.setConnectedAndBroadcast(isReconnect)

	for {
		notification, err := conn.Conn().WaitForNotification(n.ctx)
		if err != nil {
			if n.ctx.Err() != nil {
				return nil
			}
			_ = conn.Conn().Close(context.Background())
			return err
		}
		if notification != nil && notification.Payload != "" {
			n.handleNotificationPayload(notification.Payload)
		}
	}
}

func parseNotificationPayload(payload string) (threadID, senderID, op string) {
	parts := strings.SplitN(payload, "|", 3)
	threadID = parts[0]
	if len(parts) >= 2 {
		senderID = parts[1]
	}
	if len(parts) == 3 {
		op = parts[2]
	}
	return threadID, senderID, op
}

func (n *LiveNotifier) handleNotificationPayload(payload string) {
	threadID, senderID, op := parseNotificationPayload(payload)
	if threadID == "" {
		return
	}
	if threadID == "*" {
		n.invokeReconnectCallback()
		return
	}
	// Self-originated notifications were already applied locally on commit.
	if senderID != "" && senderID == n.engineID {
		return
	}
	n.mu.Lock()
	cb := n.onRemote
	evictCb := n.onEvict
	n.mu.Unlock()
	if op == "evict" && evictCb != nil {
		evictCb(threadID)
	} else if cb != nil {
		cb(threadID)
	}
	n.NotifyLocal(threadID)
}

func (n *LiveNotifier) invokeReconnectCallback() {
	n.mu.Lock()
	onRec := n.onReconnect
	n.mu.Unlock()
	if onRec != nil {
		onRec()
	}
}

func (n *LiveNotifier) setConnectedAndBroadcast(isReconnect bool) {
	n.mu.Lock()
	n.connected = true
	select {
	case <-n.readyCh:
	default:
		close(n.readyCh)
	}
	onRec := n.onReconnect
	for _, set := range n.subs {
		for ch := range set {
			select {
			case ch <- struct{}{}:
			default:
			}
		}
	}
	n.mu.Unlock()
	if isReconnect && onRec != nil {
		onRec()
	}
}

func (n *LiveNotifier) setDisconnected() {
	n.mu.Lock()
	n.connected = false
	select {
	case <-n.readyCh:
		n.readyCh = make(chan struct{})
	default:
	}
	n.mu.Unlock()
}

// WaitReady blocks until the LISTEN connection is active or ctx expires.
func (n *LiveNotifier) WaitReady(ctx context.Context) error {
	n.mu.Lock()
	if n.connected {
		n.mu.Unlock()
		return nil
	}
	ch := n.readyCh
	n.mu.Unlock()

	select {
	case <-ch:
		return nil
	case <-n.ctx.Done():
		return errors.New("live notifier closed")
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Watch subscribes to change signals for a specific thread.
func (n *LiveNotifier) Watch(ctx context.Context, threadID string) (<-chan interface{}, func(), error) {
	if err := n.WaitReady(ctx); err != nil {
		return nil, nil, err
	}
	ch := make(chan interface{}, 1)
	n.mu.Lock()
	if n.subs[threadID] == nil {
		n.subs[threadID] = make(map[chan interface{}]struct{})
	}
	n.subs[threadID][ch] = struct{}{}
	n.mu.Unlock()

	var once sync.Once
	unsubscribe := func() {
		once.Do(func() {
			n.mu.Lock()
			if set, ok := n.subs[threadID]; ok {
				delete(set, ch)
				if len(set) == 0 {
					delete(n.subs, threadID)
				}
			}
			n.mu.Unlock()
		})
	}
	return ch, unsubscribe, nil
}

// NotifyLocal wakes in-process watchers for threadID without blocking.
func (n *LiveNotifier) NotifyLocal(threadID string) {
	if n == nil || threadID == "" {
		return
	}
	n.mu.Lock()
	set := n.subs[threadID]
	for ch := range set {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	n.mu.Unlock()
}

// NotifyEvict emits a PostgreSQL NOTIFY that evicts remote mirrors and wakes local subscribers.
func (n *LiveNotifier) NotifyEvict(ctx context.Context, threadID string) error {
	if n == nil || threadID == "" {
		return nil
	}
	_, err := n.pool.Exec(ctx, "SELECT pg_notify($1, $2)", waitChangesChannel, n.EvictPayload(threadID))
	n.NotifyLocal(threadID)
	return err
}

// NotifyEvictBatch emits eviction notifications for multiple threads in a single SQL query.
func (n *LiveNotifier) NotifyEvictBatch(ctx context.Context, threadIDs []string) error {
	if n == nil || len(threadIDs) == 0 {
		return nil
	}
	if len(threadIDs) == 1 {
		return n.NotifyEvict(ctx, threadIDs[0])
	}
	payloads := make([]string, 0, len(threadIDs))
	for _, tid := range threadIDs {
		if tid != "" {
			payloads = append(payloads, n.EvictPayload(tid))
		}
	}
	if len(payloads) == 0 {
		return nil
	}
	_, err := n.pool.Exec(ctx, "SELECT pg_notify($1, p) FROM unnest($2::text[]) AS p", waitChangesChannel, payloads)
	for _, tid := range threadIDs {
		n.NotifyLocal(tid)
	}
	return err
}

// Close shuts down the background listener and waits for it to exit.
func (n *LiveNotifier) Close() {
	if n == nil {
		return
	}
	n.closeOnce.Do(func() {
		n.cancel()
		<-n.done
	})
}
