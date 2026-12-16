package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/handlers"
	"go.uber.org/zap"
)

type mockSDKConnection struct {
	writes [][]byte
	mu     sync.Mutex
}

func (m *mockSDKConnection) WriteJSON(v interface{}) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	m.writes = append(m.writes, data)
	return nil
}

type mockSDKMutex struct {
	mu sync.Mutex
}

func (m *mockSDKMutex) Lock()   { m.mu.Lock() }
func (m *mockSDKMutex) Unlock() { m.mu.Unlock() }

type rpcEnvelope struct {
	Action       string                        `json:"action"`
	AckToken     string                        `json:"ackToken"`
	Notification domain.ValidationNotification `json:"notification"`
}

func TestNotificationRouter_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	logger, _ := zap.NewDevelopment()

	nc, err := nats.Connect(env.Nats.URI)
	require.NoError(t, err)
	defer nc.Close()

	js, err := jetstream.New(nc)
	require.NoError(t, err)

	natsCfg := engineApp.NATSConfig()

	ctx := context.Background()

	_, err = js.Stream(ctx, natsCfg.StreamName)
	require.NoError(t, err, "stream %s should already exist (created by engineApp)", natsCfg.StreamName)

	router, err := handlers.NewNotificationRouter(nc, natsCfg, logger)
	require.NoError(t, err)

	ownerID := uuid.NewString()
	sessionID := uuid.NewString()
	mockConn := &mockSDKConnection{}
	mockMutex := &mockSDKMutex{}

	t.Run("HandleConnect", func(t *testing.T) {
		err := router.HandleConnect(sessionID, ownerID, 10, mockConn, mockMutex)
		assert.NoError(t, err)

		consumerName := fmt.Sprintf("owner-%s", ownerID)
		_, err = js.Consumer(ctx, natsCfg.StreamName, consumerName)
		assert.NoError(t, err)
	})

	t.Run("HandleSubscribe", func(t *testing.T) {
		err := router.HandleSubscribe(sessionID, "test_step", "test_rulebook", []string{"rule.violated.timeout"})
		assert.NoError(t, err)

		// Allow the consumer update to propagate.
		time.Sleep(100 * time.Millisecond)
	})

	t.Run("RouteNotification", func(t *testing.T) {
		stepName := "test_step"
		rulebookName := "test_rulebook"
		threadID := uuid.NewString()

		notification := domain.ValidationNotification{
			ThreadID:         threadID,
			OwnerID:          ownerID,
			StepName:         stepName,
			RulebookName:     rulebookName,
			Source:           domain.NotificationSourceRule,
			NotificationType: "rule.violated.timeout",
			Status:           "violated",
			ViolationType:    "timeout",
			Severity:         "critical",
			Timestamp:        time.Now(),
			Message:          "Test message",
		}

		data, err := json.Marshal(notification)
		require.NoError(t, err)

		msgSubject := fmt.Sprintf("notifications.user.%s.rule.violated.timeout.%s.%s", ownerID, rulebookName, stepName)
		_, err = js.Publish(ctx, msgSubject, data)
		require.NoError(t, err)

		require.Eventually(t, func() bool {
			mockConn.mu.Lock()
			defer mockConn.mu.Unlock()
			return len(mockConn.writes) > 0
		}, 5*time.Second, 50*time.Millisecond)

		mockConn.mu.Lock()
		raw := mockConn.writes[0]
		mockConn.mu.Unlock()

		t.Logf("raw RPC message: %s", string(raw))

		var envelope rpcEnvelope
		require.NoError(t, json.Unmarshal(raw, &envelope))

		assert.Equal(t, "notification", envelope.Action)
		assert.NotEmpty(t, envelope.AckToken, "ackToken should be present")

		n := envelope.Notification
		assert.Equal(t, threadID, n.ThreadID)
		assert.Equal(t, stepName, n.StepName)
		assert.Equal(t, rulebookName, n.RulebookName)
		assert.Equal(t, "violated", n.Status)
		assert.Equal(t, domain.NotificationType("rule.violated.timeout"), n.NotificationType)

		require.NoError(t, router.HandleAck(envelope.AckToken))
	})

	t.Run("HandleDisconnect", func(t *testing.T) {
		err := router.HandleDisconnect(sessionID)
		assert.NoError(t, err)

		consumerName := fmt.Sprintf("owner-%s", ownerID)
		_, err = js.Consumer(ctx, natsCfg.StreamName, consumerName)
		assert.Error(t, err, "consumer should have been deleted after last session disconnects")
	})
}
