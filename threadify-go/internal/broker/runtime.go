// Package broker owns the optional in-process NATS JetStream server.
package broker

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
)

type Options struct {
	Mode           string
	StoreDir       string
	MaxMemoryBytes int64
	MaxStoreBytes  int64
}

// Runtime owns the broker, but not the client connections or consumers. Close
// those after draining their work and before closing this runtime.
type Runtime struct {
	server         *server.Server
	storeLock      *os.File
	storeDir       string
	maxMemoryBytes int64
	maxStoreBytes  int64
	started        chan struct{}
	closeOnce      sync.Once
	closed         atomic.Bool
	done           chan struct{}
}

// newServerOptions returns a fresh in-process JetStream server configuration for each start or reload call.
func newServerOptions(storeDir string, maxMemoryBytes, maxStoreBytes int64) *server.Options {
	return &server.Options{
		ServerName:         "threadify",
		DontListen:         true,
		NoSigs:             true,
		NoLog:              true,
		JetStream:          true,
		StoreDir:           storeDir,
		JetStreamMaxMemory: maxMemoryBytes,
		JetStreamMaxStore:  maxStoreBytes,
	}
}

// serverIsHealthy reports whether a running embedded server has JetStream active and healthy.
func serverIsHealthy(srv *server.Server) bool {
	return srv != nil && srv.Running() && srv.JetStreamEnabled() &&
		srv.Healthz(&server.HealthzOptions{JSEnabled: true}).Status == "ok"
}

// startServer starts an embedded JetStream server with the given limits and waits until it reports healthy.
func (r *Runtime) startServer(ctx context.Context, maxMemoryBytes, maxStoreBytes int64) error {
	srv, err := server.NewServer(newServerOptions(r.storeDir, maxMemoryBytes, maxStoreBytes))
	// Reject invalid server configuration before launching a startup goroutine.
	if err != nil {
		return fmt.Errorf("configure embedded NATS: %w", err)
	}
	started := make(chan struct{})
	go func() {
		defer close(started)
		srv.Start()
	}()
	startupCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for {
		// Clean up the partially started server on timeout or cancellation before returning.
		if err := startupCtx.Err(); err != nil {
			<-started
			srv.Shutdown()
			srv.WaitForShutdown()
			return fmt.Errorf("start embedded NATS: %w", err)
		}
		// Only expose the server on Runtime once JetStream passes health checks.
		if srv.ReadyForConnections(100*time.Millisecond) && serverIsHealthy(srv) {
			r.server = srv
			r.started = started
			return nil
		}
	}
}

// stopServer shuts down the embedded server while keeping r.storeLock held so in-place restarts stay exclusive.
func (r *Runtime) stopServer() {
	// Skip shutdown in external mode or if a previous stop already cleared the server handle.
	if r.server == nil {
		return
	}
	// DontListen makes Start return after initialization. Let it
	// finish before shutdown, even when startup was canceled.
	<-r.started
	r.server.Shutdown()
	r.server.WaitForShutdown()
	r.server = nil
	r.started = nil
}

func validateEmbeddedOptions(cfg Options) error {
	if strings.TrimSpace(cfg.StoreDir) == "" {
		return fmt.Errorf("embedded NATS requires a persistent store_dir")
	}
	if cfg.MaxMemoryBytes <= 0 || cfg.MaxStoreBytes <= 0 {
		return fmt.Errorf("embedded NATS memory and storage limits must be positive")
	}
	return nil
}

func prepareEmbeddedStore(rawDir string) (string, *os.File, error) {
	storeDir, err := filepath.Abs(rawDir)
	if err != nil {
		return "", nil, fmt.Errorf("resolve embedded NATS storage: %w", err)
	}
	if err := os.MkdirAll(storeDir, 0700); err != nil {
		return "", nil, fmt.Errorf("create embedded NATS storage: %w", err)
	}
	// Fail before starting any goroutines if the persistent directory is unusable.
	probe, err := os.CreateTemp(storeDir, ".threadify-write-check-*")
	if err != nil {
		return "", nil, fmt.Errorf("embedded NATS storage is not writable: %w", err)
	}
	probe.Close()
	if err := os.Remove(probe.Name()); err != nil {
		return "", nil, fmt.Errorf("clean embedded NATS storage probe: %w", err)
	}
	// Keep the lock file in place across shutdowns so another process cannot
	// lock a replacement inode while an existing process still owns this one.
	lock, err := os.OpenFile(filepath.Join(storeDir, ".threadify.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return "", nil, fmt.Errorf("open embedded NATS storage lock: %w", err)
	}
	if err := lockFile(lock); err != nil {
		lock.Close()
		return "", nil, fmt.Errorf("lock embedded NATS storage (another Threadify process may be using store_dir): %w", err)
	}
	return storeDir, lock, nil
}

// Start validates storage configuration and launches the embedded broker when cfg.Mode is "embedded".
func Start(ctx context.Context, cfg Options) (*Runtime, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r := &Runtime{done: make(chan struct{})}
	switch strings.ToLower(strings.TrimSpace(cfg.Mode)) {
	case "external":
		return r, nil
	case "embedded":
	default:
		return nil, fmt.Errorf("NATS mode must be embedded or external")
	}
	if err := validateEmbeddedOptions(cfg); err != nil {
		return nil, err
	}
	storeDir, storeLock, err := prepareEmbeddedStore(cfg.StoreDir)
	if err != nil {
		return nil, err
	}
	r.storeLock = storeLock
	r.storeDir = storeDir
	r.maxMemoryBytes = cfg.MaxMemoryBytes
	r.maxStoreBytes = cfg.MaxStoreBytes
	if err := r.startServer(ctx, r.maxMemoryBytes, r.maxStoreBytes); err != nil {
		r.storeLock.Close()
		return nil, err
	}
	return r, nil
}

func (r *Runtime) canReconcile(shrink func(context.Context, []nats.Option) error) (bool, error) {
	// External mode, nil receivers, or nil shrink callbacks have no embedded server to reconcile.
	if r == nil || r.server == nil || shrink == nil {
		return false, nil
	}
	// Refuse to reload or restart a runtime that has already started closing.
	if r.closed.Load() {
		return false, fmt.Errorf("reconcile embedded NATS: runtime is closed")
	}
	return true, nil
}

// ReconcileOvercommittedStore shrinks retained streams when their combined JetStream reservations exceed the configured embedded ceiling.
// nats-server rejects stream updates (including shrinks) while reserved bytes exceed MaxStore or MaxMemory, so this temporarily raises
// the embedded ceiling via ReloadOptions, invokes shrink, and restarts the server under the strict configured limits.
func (r *Runtime) ReconcileOvercommittedStore(ctx context.Context, shrink func(context.Context, []nats.Option) error) error {
	ok, err := r.canReconcile(shrink)
	if !ok || err != nil {
		return err
	}
	memReserved, storeReserved, err := r.server.JetStreamReservedResources()
	if err != nil {
		return fmt.Errorf("inspect embedded NATS reservations: %w", err)
	}
	// Fast path: skip the ceiling lift and restart when existing reservations already fit within configured limits.
	if memReserved <= r.maxMemoryBytes && storeReserved <= r.maxStoreBytes {
		return nil
	}
	relaxedMemory := max(r.maxMemoryBytes, memReserved)
	relaxedStore := max(r.maxStoreBytes, storeReserved)
	// Raise embedded limits just enough for nats-server to allow shrinking stream updates on over-committed retained stores.
	if err := r.server.ReloadOptions(newServerOptions(r.storeDir, relaxedMemory, relaxedStore)); err != nil {
		return fmt.Errorf("relax embedded NATS limits for stream shrink: %w", err)
	}
	// Invoke only shrink operations while limits are relaxed so no stream can allocate above the configured ceiling.
	if err := shrink(ctx, r.ClientOptions()); err != nil {
		return err
	}
	// nats-server cannot decrease JetStream limits via ReloadOptions, so restart in place under the strict ceiling while keeping storeLock held.
	r.stopServer()
	if err := r.startServer(ctx, r.maxMemoryBytes, r.maxStoreBytes); err != nil {
		return fmt.Errorf("restart embedded NATS with configured limits: %w", err)
	}
	return nil
}

// ClientOptions routes clients through in-process connections. No TCP listener
// is opened in embedded mode. External connections retain their configured URL.
func (r *Runtime) ClientOptions() []nats.Option {
	if r == nil || r.server == nil {
		return nil
	}
	return []nats.Option{nats.InProcessServer(r.server)}
}

// IsHealthy reports the owned broker's status. External broker connectivity is
// checked by the application's client pool instead.
func (r *Runtime) IsHealthy() bool {
	if r == nil || r.closed.Load() {
		return false
	}
	if r.server == nil {
		return true
	}
	return serverIsHealthy(r.server)
}

func (r *Runtime) Close(ctx context.Context) error {
	if r == nil {
		return nil
	}
	r.closeOnce.Do(func() {
		r.closed.Store(true)
		go func() {
			defer close(r.done)
			r.stopServer()
			if r.storeLock != nil {
				r.storeLock.Close()
			}
		}()
	})
	select {
	case <-r.done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("stop embedded NATS: %w", ctx.Err())
	}
}
