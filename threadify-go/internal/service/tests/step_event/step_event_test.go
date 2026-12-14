package service_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/internal/config"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/service"
	"github.com/threadify/engine/pkg/ledger"
	"go.uber.org/zap"
)

type fakeHashStore struct {
	hash    string
	version string
	calls   int
	event   domain.StepEvent
}

func (f *fakeHashStore) CommitStepEvent(_ context.Context, event domain.StepEvent, _ string, version string, compute func(oldHash string) (string, error)) (string, string, error) {
	f.calls++
	f.event = event
	oldHash := f.hash
	newHash, err := compute(oldHash)
	if err != nil {
		return "", "", err
	}
	f.hash = newHash
	f.version = version
	return oldHash, newHash, nil
}

func TestStepEventService_RecordStepEventDirect_ValidatesRequiredFields(t *testing.T) {
	ses := service.NewStepEventService(
		&fakeHashStore{},
		nil,
		nil,
		&config.Config{},
		zap.NewNop(),
	)

	tests := []struct {
		name    string
		event   domain.StepEvent
		wantErr error
	}{
		{
			name: "missing step id",
			event: domain.StepEvent{
				ThreadID: "t1",
				Context:  map[string]interface{}{"foo": "bar"},
			},
			wantErr: service.ErrStepIdRequired,
		},
		{
			name: "missing thread id",
			event: domain.StepEvent{
				StepID:  "s1",
				Context: map[string]interface{}{"foo": "bar"},
			},
			wantErr: service.ErrThreadIdRequired,
		},
		{
			name: "missing context",
			event: domain.StepEvent{
				StepID:   "s1",
				ThreadID: "t1",
			},
			wantErr: service.ErrContextRequired,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ses.RecordStepEventDirect(context.Background(), tc.event, "o1", "svc1", nil)
			require.ErrorIs(t, err, tc.wantErr)
		})
	}
}

func TestStepEventService_RecordStepEventDirect_MissingHashStore(t *testing.T) {
	ses := service.NewStepEventService(
		nil,
		nil,
		nil,
		&config.Config{},
		zap.NewNop(),
	)

	event := domain.StepEvent{
		ThreadID:    "thread-123",
		StepID:      "step-456",
		StepName:    "process",
		ContentHash: "hash-789",
		Timestamp:   time.Now(),
		Context:     map[string]interface{}{"k": "v"},
	}

	err := ses.RecordStepEventDirect(context.Background(), event, "o1", "svc1", nil)
	require.ErrorIs(t, err, service.ErrFailedToProcessStep)
}

func TestStepEventService_RecordStepEventDirect_Success(t *testing.T) {
	store := &fakeHashStore{hash: "old-hash"}
	ses := service.NewStepEventService(
		store,
		nil,
		nil,
		&config.Config{},
		zap.NewNop(),
	)

	ts := time.Date(2026, 12, 5, 18, 30, 0, 123456789, time.UTC)
	event := domain.StepEvent{
		ThreadID:    "thread-123",
		StepID:      "step-456",
		StepName:    "process",
		Status:      "success",
		ContentHash: ledger.ContentHash(`{"k":"v"}`),
		Timestamp:   ts,
		Context:     map[string]interface{}{"k": "v"},
	}

	require.NoError(t, ses.RecordStepEventDirect(context.Background(), event, "owner-1", "service-1", nil))
	require.Equal(t, 1, store.calls)
	require.Equal(t, event.StepID, store.event.IdempotencyKey)
	require.Equal(t, event.Timestamp, store.event.Timestamp)
	require.Equal(t, ledger.HashVersion, store.version)
	require.True(t, ledger.IsValidStepHashFormat(store.hash))
	expected := ledger.StepHash(ledger.StepHashInput{
		PrevHash:     "old-hash",
		ThreadID:     event.ThreadID,
		StepUUID:     event.StepID,
		StepName:     event.StepName,
		Status:       event.Status,
		Actor:        "owner-1",
		ActorService: "service-1",
		ContentHash:  event.ContentHash,
		RecordedAt:   event.Timestamp,
	})
	require.Equal(t, expected, store.hash)
}
