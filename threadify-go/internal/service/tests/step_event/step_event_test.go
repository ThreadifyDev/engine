package service_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/internal/config"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/service"
	"go.uber.org/zap"
)

type fakeHashStore struct {
	hash    string
	version string
	calls   int
}

func (f *fakeHashStore) AdvanceHash(_ context.Context, _ string, version string, compute func(oldHash string) (string, error)) (string, string, error) {
	f.calls++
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
		&config.Config{Security: config.SecurityConfig{
			HashChainCurrentVersion: "v1",
			HashChainSecrets:        map[string]string{"v1": "secret"},
		}},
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

func TestStepEventService_RecordStepEventDirect_ConfigErrors(t *testing.T) {
	tests := []struct {
		name    string
		cfg     config.SecurityConfig
		wantErr error
	}{
		{
			name:    "missing current version",
			cfg:     config.SecurityConfig{},
			wantErr: service.ErrFailedToProcessStep,
		},
		{
			name: "missing secret mapping",
			cfg: config.SecurityConfig{
				HashChainCurrentVersion: "v1",
			},
			wantErr: service.ErrFailedToProcessStep,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ses := service.NewStepEventService(
				&fakeHashStore{},
				nil,
				nil,
				&config.Config{Security: tc.cfg},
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
			require.ErrorIs(t, err, tc.wantErr)
		})
	}
}

func TestStepEventService_RecordStepEventDirect_Success(t *testing.T) {
	store := &fakeHashStore{hash: "old-hash"}
	ses := service.NewStepEventService(
		store,
		nil,
		nil,
		&config.Config{Security: config.SecurityConfig{
			HashChainCurrentVersion: "v1",
			HashChainSecrets:        map[string]string{"v1": "secret"},
		}},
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

	require.NoError(t, ses.RecordStepEventDirect(context.Background(), event, "owner-1", "service-1", nil))
	require.Equal(t, 1, store.calls)
	require.Equal(t, "v1", store.version)
	require.NotEqual(t, "old-hash", store.hash)
	require.NotEmpty(t, store.hash)
}
