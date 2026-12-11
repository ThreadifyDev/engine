package service

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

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
