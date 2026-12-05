package archiver

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/assert"
	"github.com/threadify/engine/internal/config"
	"go.uber.org/zap"
)

func newTestNATSConsumer(js JetStreamPublisher, w ConsumerWriter, cfg *config.Config, logger *zap.Logger) *NATSConsumer {
	return &NATSConsumer{
		js:           js,
		writer:       w,
		batchSize:    1,
		batchTimeout: time.Second,
		consumerName: "test-consumer",
		stopChan:     make(chan struct{}),
		cfg:          cfg,
		logger:       logger,
	}
}

func TestNATSConsumer_processThreadMetadata_PropagatesWriterError(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	js := NewMockJetStreamPublisher(ctrl)
	writer := NewMockConsumerWriter(ctrl)

	writer.EXPECT().
		WriteThreadMetadata(gomock.Any(), gomock.Any()).
		Return(nil, errors.New("db write failed")).
		Times(1)

	c := newTestNATSConsumer(js, writer, &config.Config{}, zap.NewNop())

	data, _ := json.Marshal(map[string]interface{}{
		"type": "thread_created", "threadId": "t3", "companyId": "c1",
	})
	msg := NewMockMsg(ctrl)
	msg.EXPECT().Subject().Return("metadata.thread").AnyTimes()
	msg.EXPECT().Data().Return(data).AnyTimes()

	err := c.processThreadMetadata(context.Background(), []jetstream.Msg{msg})

	assert.Error(t, err)
	assert.Contains(t, err.Error(), "db write failed")
}

func TestNATSConsumer_processActivityLog_DropsMissingThreadIDWithoutBlockingValidEvents(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	js := NewMockJetStreamPublisher(ctrl)
	writer := NewMockConsumerWriter(ctrl)

	writer.EXPECT().
		WriteActivityLog(gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ context.Context, events []StreamEvent) error {
			if assert.Len(t, events, 1) {
				assert.Equal(t, "thread-1", events[0].Data["threadId"])
				assert.Equal(t, "step_recorded", events[0].Data["type"])
			}
			return nil
		}).
		Times(1)

	c := newTestNATSConsumer(js, writer, &config.Config{}, zap.NewNop())

	malformedData, _ := json.Marshal(map[string]interface{}{
		"type":  "access_granted",
		"actor": "user-1",
	})
	malformed := NewMockMsg(ctrl)
	malformed.EXPECT().Data().Return(malformedData).AnyTimes()

	validData, _ := json.Marshal(map[string]interface{}{
		"threadId": "thread-1",
		"type":     "step_recorded",
		"hash":     "sha3-256:0000000000000000000000000000000000000000000000000000000000000000",
	})
	valid := NewMockMsg(ctrl)
	valid.EXPECT().Data().Return(validData).AnyTimes()
	valid.EXPECT().Subject().Return("activity.log").AnyTimes()

	err := c.processActivityLog(context.Background(), []jetstream.Msg{malformed, valid})

	assert.NoError(t, err)
}
