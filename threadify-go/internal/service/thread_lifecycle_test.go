package service

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/internal/domain"
	enginemocks "github.com/threadify/engine/internal/service/mocks/engine"
	"github.com/threadify/engine/internal/workerpool"
	"go.uber.org/zap"
)

func TestEndThreadDoesNotAcknowledgeFailedStatusWrite(t *testing.T) {
	ctrl := gomock.NewController(t)
	repo := enginemocks.NewMockThreadRepository(ctrl)
	repo.EXPECT().Get(gomock.Any(), "thread-1").Return(&domain.Thread{ID: "thread-1", Status: domain.ThreadStatusActive}, nil)
	repo.EXPECT().UpdateThreadStatus(gomock.Any(), "thread-1", domain.ThreadStatusCompleted, gomock.Any()).Return(errors.New("cache unavailable"))
	svc := &ThreadService{repo: repo, logger: zap.NewNop()}

	err := svc.EndThread(context.Background(), "thread-1", "actor", "sdk", domain.ThreadStatusCompleted, "done", time.Now())
	require.ErrorContains(t, err, "cache unavailable")
}

func TestAutoCloseThreadPublishesThreadClosedNotification(t *testing.T) {
	ctrl := gomock.NewController(t)
	repo := enginemocks.NewMockThreadRepository(ctrl)
	accessRepo := enginemocks.NewMockLiveAccessRepository(ctrl)
	pub := enginemocks.NewMockNotificationPublisher(ctrl)
	pool := workerpool.New(workerpool.Config{MinWorkers: 1, MaxWorkers: 1})
	defer pool.Shutdown(context.Background())

	now := time.Now().UTC()
	thread := &domain.Thread{
		ID:           "thread-1",
		Status:       domain.ThreadStatusActive,
		RulebookName: "orders",
		OwnerID:      "owner-1",
		StartedAt:    now.Add(-time.Minute),
	}
	repo.EXPECT().Get(gomock.Any(), "thread-1").Return(thread, nil)
	repo.EXPECT().UpdateThreadStatus(gomock.Any(), "thread-1", domain.ThreadStatusClosed, gomock.Any()).Return(nil)
	accessRepo.EXPECT().
		GetUsersByPermissions(gomock.Any(), "thread-1", []string{"notification.thread.closed.*"}).
		Return([]domain.UserPermissionInfo{{UserID: "owner-1", Permissions: []string{"notification.thread.*"}}}, nil)

	published := make(chan domain.ValidationNotification, 1)
	pub.EXPECT().PublishNotification(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, n domain.ValidationNotification) error {
		published <- n
		return nil
	})

	accessSvc := NewThreadAccessService(accessRepo, nil, nil, zap.NewNop())
	notifSvc := NewNotificationService(nil, nil, nil, nil, nil, pub, nil, accessSvc, nil, nil, pool, nil, zap.NewNop())
	svc := &ThreadService{
		repo:                repo,
		notificationService: notifSvc,
		logger:              zap.NewNop(),
	}

	closed, err := svc.AutoCloseThread(context.Background(), "thread-1", domain.ThreadStatusClosed, "exceeded maxDuration", now)
	require.NoError(t, err)
	require.True(t, closed)

	select {
	case n := <-published:
		require.Equal(t, "thread-1", n.ThreadID)
		require.Equal(t, "owner-1", n.OwnerID)
		require.Equal(t, "global", n.StepName)
		require.Equal(t, "orders", n.RulebookName)
		require.Equal(t, domain.NotificationSourceThread, n.Source)
		require.Equal(t, domain.NotificationTypeThreadClosed, n.NotificationType)
		require.Equal(t, "closed", n.StepStatus)
		require.Equal(t, "none", n.Status)
		require.Contains(t, n.Message, "exceeded maxDuration")
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for thread.closed notification to be published")
	}
}

func TestCancelledThreadPublishesThreadCancelledNotification(t *testing.T) {
	ctrl := gomock.NewController(t)
	repo := enginemocks.NewMockThreadRepository(ctrl)
	accessRepo := enginemocks.NewMockLiveAccessRepository(ctrl)
	pub := enginemocks.NewMockNotificationPublisher(ctrl)
	pool := workerpool.New(workerpool.Config{MinWorkers: 1, MaxWorkers: 1})
	defer pool.Shutdown(context.Background())

	now := time.Now().UTC()
	repo.EXPECT().Get(gomock.Any(), "thread-1").Return(&domain.Thread{
		ID:           "thread-1",
		Status:       domain.ThreadStatusActive,
		RulebookName: "orders",
		OwnerID:      "owner-1",
		StartedAt:    now.Add(-time.Minute),
	}, nil)
	repo.EXPECT().UpdateThreadStatus(gomock.Any(), "thread-1", domain.ThreadStatusCancelled, gomock.Any()).Return(nil)
	accessRepo.EXPECT().
		GetUsersByPermissions(gomock.Any(), "thread-1", []string{"notification.thread.cancelled.*"}).
		Return([]domain.UserPermissionInfo{{UserID: "owner-1", Permissions: []string{"notification.thread.*"}}}, nil)

	published := make(chan domain.ValidationNotification, 1)
	pub.EXPECT().PublishNotification(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, n domain.ValidationNotification) error {
		published <- n
		return nil
	})

	accessSvc := NewThreadAccessService(accessRepo, nil, nil, zap.NewNop())
	svc := &ThreadService{
		repo:                repo,
		notificationService: NewNotificationService(nil, nil, nil, nil, nil, pub, nil, accessSvc, nil, nil, pool, nil, zap.NewNop()),
		logger:              zap.NewNop(),
	}

	ended, err := svc.AutoCloseThread(context.Background(), "thread-1", domain.ThreadStatusCancelled, "customer backed out", now)
	require.NoError(t, err)
	require.True(t, ended)

	select {
	case n := <-published:
		// SDKs pick the handler from source and type together, so both must say thread.
		require.Equal(t, domain.NotificationSourceThread, n.Source)
		require.Equal(t, domain.NotificationTypeThreadCancelled, n.NotificationType)
		require.Equal(t, "cancelled", n.StepStatus)
		require.Contains(t, n.Message, "customer backed out")
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for thread.cancelled notification to be published")
	}
}

func TestRunningDeleteNoticesAreThreadCancelled(t *testing.T) {
	svc := &ThreadService{logger: zap.NewNop()}
	for _, ids := range [][]string{{"thread-1"}, {"thread-1", "thread-2"}} {
		notices := svc.PrepareRunningDeletesBatch(context.Background(), ids, "admin")
		require.Len(t, notices, len(ids))
		for i, notice := range notices {
			require.Equal(t, ids[i], notice.notification.ThreadID)
			require.Equal(t, domain.NotificationSourceThread, notice.notification.Source)
			require.Equal(t, domain.NotificationTypeThreadCancelled, notice.notification.NotificationType)
		}
	}
}

type lifecycleStopper struct{ calls atomic.Int32 }

func (s *lifecycleStopper) Stop() { s.calls.Add(1) }

type lifecycleContextStopper struct{ lifecycleStopper }

func (s *lifecycleContextStopper) StopContext(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

func TestThreadServiceShutdownUsesCallerDeadline(t *testing.T) {
	monitor := &lifecycleContextStopper{}
	svc := &ThreadService{timeoutMonitor: monitor}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, svc.StopContext(ctx), context.DeadlineExceeded)
	require.Zero(t, monitor.calls.Load(), "context-aware stop should replace the legacy stop")
}

func TestThreadServiceShutdownWaitsForAcceptedPublications(t *testing.T) {
	monitor := &lifecycleStopper{}
	consumer := NewNotificationConsumer(nil, nil, zap.NewNop())
	svc := &ThreadService{timeoutMonitor: monitor, notificationConsumer: consumer}
	started := make(chan struct{})
	release := make(chan struct{})
	finished := make(chan struct{})
	require.True(t, svc.runBackground(func() {
		close(started)
		<-release
		close(finished)
	}))
	<-started

	svc.Stop()
	svc.Stop()
	require.EqualValues(t, 1, monitor.calls.Load())
	require.ErrorIs(t, consumer.ctx.Err(), context.Canceled)
	require.False(t, svc.runBackground(func() { t.Error("work started after shutdown") }))

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, svc.WaitBackground(ctx), context.DeadlineExceeded)
	close(release)
	ctx, cancel = context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	require.NoError(t, svc.WaitBackground(ctx))
	select {
	case <-finished:
	default:
		t.Fatal("shutdown finished before publication completed")
	}
}

func TestThreadServiceConcurrentSchedulingAndShutdown(t *testing.T) {
	svc := &ThreadService{}
	var callers sync.WaitGroup
	var accepted, finished atomic.Int32
	start := make(chan struct{})
	for range 100 {
		callers.Add(1)
		go func() {
			defer callers.Done()
			<-start
			if svc.runBackground(func() { finished.Add(1) }) {
				accepted.Add(1)
			}
		}()
	}
	close(start)
	svc.Stop()
	callers.Wait()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	require.NoError(t, svc.WaitBackground(ctx))
	require.Equal(t, accepted.Load(), finished.Load())
}
