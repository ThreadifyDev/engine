package service

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/internal/workerpool"
	"go.uber.org/zap"
)

func TestDrainThreadValidationsWaitsForInFlightStep(t *testing.T) {
	pool := workerpool.New(workerpool.Config{Name: "test-val", MinWorkers: 2, MaxWorkers: 2, QueueSize: 16})
	defer func() { _ = pool.Shutdown(context.Background()) }()

	ns := &NotificationService{validationPool: pool, logger: zap.NewNop()}

	// Idle thread returns immediately.
	if err := ns.DrainThreadValidations(context.Background(), "th-idle"); err != nil {
		t.Fatalf("idle drain failed: %v", err)
	}

	var stepCommitted atomic.Bool
	started := make(chan struct{})
	release := make(chan struct{})
	if ok := ns.submitThreadValidation("th-race", func(context.Context) {
		close(started)
		<-release
		stepCommitted.Store(true)
	}); !ok {
		t.Fatal("failed to submit validation job")
	}

	<-started
	drainDone := make(chan error, 1)
	go func() {
		drainDone <- ns.DrainThreadValidations(context.Background(), "th-race")
	}()

	select {
	case err := <-drainDone:
		t.Fatalf("drain returned before in-flight step committed (err=%v)", err)
	case <-time.After(30 * time.Millisecond):
	}

	close(release)
	if err := <-drainDone; err != nil {
		t.Fatalf("drain returned error: %v", err)
	}
	if !stepCommitted.Load() {
		t.Fatal("expected step to be committed before drain returned")
	}
}

func TestCommittedValidationWaitsForQueueCapacity(t *testing.T) {
	pool := workerpool.New(workerpool.Config{Name: "busy", MinWorkers: 1, MaxWorkers: 1, QueueSize: 1})
	defer func() { _ = pool.Shutdown(context.Background()) }()
	ns := &NotificationService{validationPool: pool, logger: zap.NewNop()}
	busy, release := make(chan struct{}), make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	require.True(t, pool.Submit(func(context.Context) { close(busy); <-release }))
	<-busy
	require.True(t, pool.Submit(func(context.Context) {}))
	submitted := make(chan bool, 1)
	order := make(chan int, 2)
	go func() { submitted <- ns.submitThreadValidation("busy-thread", func(context.Context) { order <- 1 }) }()
	require.Eventually(t, func() bool {
		ns.threadValMu.Lock()
		defer ns.threadValMu.Unlock()
		return ns.threadValQueues["busy-thread"] != nil
	}, time.Second, time.Millisecond)
	require.True(t, ns.submitThreadValidation("busy-thread", func(context.Context) { order <- 2 }))
	close(release)
	require.True(t, <-submitted)
	require.NoError(t, ns.DrainThreadValidations(t.Context(), "busy-thread"))
	require.Len(t, order, 2)
	require.Equal(t, 1, <-order)
	require.Equal(t, 2, <-order)
}
