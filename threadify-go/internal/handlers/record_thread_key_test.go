package handlers

import (
	"context"
	"encoding/json"
	"testing"

	"connectrpc.com/connect"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/internal/config"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/dto"
	"github.com/threadify/engine/internal/sdkpb"
)

func recordByKey(t *testing.T, d *MockedEngineHandlers, msg map[string]interface{}) (*dto.RecordEventResponse, *SDKSession) {
	t.Helper()
	h := NewSDKDispatcher(d.ThreadSvc, d.StepEventSvc, d.InvitationSvc, d.NotificationConsumer, d.NotificationRouter, d.PlanSvc, &config.SDKConfig{}, d.Logger)
	session := &SDKSession{conn: &MockSDKConnection{}, ownerID: testUserID, companyID: testCompanyID, ctx: context.Background()}
	raw, err := json.Marshal(msg)
	assert.NoError(t, err)
	resp, ok := h.handleMessage(ActionRecordThreadEvent, msg, raw, session).(*dto.RecordEventResponse)
	assert.True(t, ok, "recordThreadEvent must answer with a RecordEventResponse")
	return resp, session
}

func TestRecordThreadEventByThreadKeyCreatesThreadAndStepInOneMessage(t *testing.T) {
	d := NewMockedEngineHandlers(t)
	d.PlanSvc.EXPECT().CheckCompany(gomock.Any(), testCompanyID).Return(nil).AnyTimes()
	gomock.InOrder(
		d.ThreadSvc.EXPECT().HandleStartThread(gomock.Any(), gomock.Any(), testUserID, testCompanyID).
			DoAndReturn(func(_ context.Context, cmd *domain.StartThreadCmd, _, _ string) *domain.StartThreadResponse {
				assert.Equal(t, "thread", cmd.Action)
				assert.Equal(t, "minion-focus:start", cmd.ThreadKey)
				assert.Equal(t, "minion-focus", cmd.ServiceName)
				assert.Equal(t, "minion-focus start", cmd.Label)
				assert.Equal(t, map[string]string{"user": "u1"}, cmd.Refs)
				return &domain.StartThreadResponse{Action: "thread", Status: StatusSuccess, ThreadID: testThreadID, ThreadKey: cmd.ThreadKey}
			}),
		d.ThreadSvc.EXPECT().HandleRecordEvent(gomock.Any(), gomock.Any(), testUserID, testCompanyID).
			DoAndReturn(func(_ context.Context, cmd *domain.RecordEventCmd, _, _ string) *domain.RecordEventResponse {
				assert.Equal(t, testThreadID, cmd.ThreadID, "the step must be recorded on the resolved thread")
				assert.Equal(t, "start", cmd.StepName)
				return &domain.RecordEventResponse{Action: ActionRecordThreadEvent, Status: StatusSuccess, ThreadID: cmd.ThreadID, StepID: "step-1"}
			}),
	)
	resp, session := recordByKey(t, d, map[string]interface{}{
		"action": ActionRecordThreadEvent, "threadKey": " minion-focus:start ", "stepName": "start",
		"serviceName": "minion-focus", "status": "success",
		"thread": map[string]interface{}{"label": "minion-focus start", "refs": map[string]string{"user": "u1"}},
	})
	assert.Equal(t, StatusSuccess, resp.Status)
	assert.Equal(t, testThreadID, resp.ThreadID)
	assert.Equal(t, "minion-focus:start", resp.ThreadKey)
	assert.Equal(t, "step-1", resp.StepID)
	assert.Equal(t, []string{testThreadID}, session.threadIDs)
}

func TestRecordThreadEventByThreadKeyReportsThreadOnDuplicate(t *testing.T) {
	d := NewMockedEngineHandlers(t)
	d.PlanSvc.EXPECT().CheckCompany(gomock.Any(), testCompanyID).Return(nil).AnyTimes()
	d.ThreadSvc.EXPECT().HandleStartThread(gomock.Any(), gomock.Any(), testUserID, testCompanyID).
		Return(&domain.StartThreadResponse{Action: "thread", Status: StatusSuccess, ThreadID: testThreadID, ThreadKey: "k"})
	d.ThreadSvc.EXPECT().HandleRecordEvent(gomock.Any(), gomock.Any(), testUserID, testCompanyID).
		Return(&domain.RecordEventResponse{Action: ActionRecordThreadEvent, Status: StatusError, Message: "Step with this signature already recorded", IsDuplicate: true})
	resp, _ := recordByKey(t, d, map[string]interface{}{"action": ActionRecordThreadEvent, "threadKey": "k", "stepName": "s"})
	assert.True(t, resp.IsDuplicate)
	assert.Equal(t, testThreadID, resp.ThreadID)
	assert.Equal(t, "k", resp.ThreadKey)
}

func TestRecordThreadEventByThreadKeyRejectsBadRequestsWithoutWriting(t *testing.T) {
	cases := []struct {
		name    string
		msg     map[string]interface{}
		message string
	}{
		{"both identities", map[string]interface{}{"threadId": testThreadID, "threadKey": "k"}, "Send threadId or threadKey, not both"},
		{"options without key", map[string]interface{}{"threadId": testThreadID, "thread": map[string]interface{}{"label": "x"}}, "thread options require threadKey"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := NewMockedEngineHandlers(t)
			d.PlanSvc.EXPECT().CheckCompany(gomock.Any(), testCompanyID).Return(nil).AnyTimes()
			// No HandleStartThread or HandleRecordEvent expectation: any call fails the test.
			tc.msg["action"], tc.msg["stepName"] = ActionRecordThreadEvent, "s"
			resp, _ := recordByKey(t, d, tc.msg)
			assert.Equal(t, StatusError, resp.Status)
			assert.Equal(t, tc.message, resp.Message)
		})
	}
}

func TestRecordThreadEventByThreadKeyStopsWhenThreadCannotBeResolved(t *testing.T) {
	d := NewMockedEngineHandlers(t)
	d.PlanSvc.EXPECT().CheckCompany(gomock.Any(), testCompanyID).Return(nil).AnyTimes()
	d.ThreadSvc.EXPECT().HandleStartThread(gomock.Any(), gomock.Any(), testUserID, testCompanyID).
		Return(&domain.StartThreadResponse{Action: ActionStartThread, Status: StatusError, Message: "conflicting rulebook"})
	resp, session := recordByKey(t, d, map[string]interface{}{"action": ActionRecordThreadEvent, "threadKey": "k", "stepName": "s"})
	assert.Equal(t, StatusError, resp.Status)
	assert.Equal(t, "conflicting rulebook", resp.Message)
	assert.Equal(t, "k", resp.ThreadKey)
	assert.Empty(t, session.threadIDs)
}

// HandleStartThread lets the deferred-wait fixture resolve key-addressed steps.
func (s *deferredWaitService) HandleStartThread(_ context.Context, req *domain.StartThreadCmd, _, _ string) *domain.StartThreadResponse {
	return &domain.StartThreadResponse{Action: "thread", Status: StatusSuccess, ThreadID: "thread-from-" + req.ThreadKey, ThreadKey: req.ThreadKey}
}

func TestSynchronousReportByThreadKeyWaitsOnResolvedThread(t *testing.T) {
	_, svc, server, session := deferredFixture(t)
	reportDone := make(chan waitCallResult, 1)
	go func() {
		resp, err := rpcClient[sdkpb.RecordThreadEventRequest](server, "RecordThreadEvent", connect.WithGRPC()).CallUnary(
			context.Background(), rpcRequest(&sdkpb.RecordThreadEventRequest{
				ThreadKey: "order-1", StepName: "charge", WaitFor: true, RequestId: "report",
			}, session))
		if err != nil {
			reportDone <- waitCallResult{err: err}
			return
		}
		reportDone <- waitCallResult{data: resp.Msg.Data.AsMap()}
	}()

	req := awaitEntered(t, svc)
	require.Equal(t, "thread-from-order-1", req.ThreadID, "validation must wait on the thread the key resolved to")
	require.Equal(t, "event-charge", req.StepID)

	close(svc.release)
	response := readWaitCallResult(t, reportDone)
	require.Equal(t, "report", response["requestId"])
	require.Equal(t, "thread-from-order-1", response["threadId"])
	require.Equal(t, "order-1", response["threadKey"])
	require.Equal(t, "passed", response["validation"].(map[string]any)["decision"])
}
