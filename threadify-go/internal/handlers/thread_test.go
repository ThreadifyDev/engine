package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/threadify/engine/internal/config"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/dto"
	"github.com/threadify/engine/internal/service"
	sharedauth "threadify-go/shared/auth"
)

const testThreadID = "thread_111"

func TestWebSocketHandler_HandleMessage(t *testing.T) {
	tests := []struct {
		name      string
		action    string
		msg       map[string]interface{}
		setupMock func(d *MockedEngineHandlers)
		wantResp  interface{}
	}{
		{
			name:   "connect_success",
			action: ActionConnect,
			msg:    map[string]interface{}{"action": ActionConnect, "apiKey": "key_123"},
			setupMock: func(d *MockedEngineHandlers) {
				resp := &domain.ConnectResponse{
					Action:    ActionConnect,
					Status:    StatusSuccess,
					OwnerID:   testUserID,
					CompanyID: testCompanyID,
				}
				d.ThreadSvc.EXPECT().
					HandleConnect(gomock.Any(), gomock.Any()).
					Return(resp)

				d.NotificationRouter.EXPECT().
					HandleSubscribe(gomock.Any(), "global", "", nil).
					Return(nil)

				d.NotificationRouter.EXPECT().
					HandleConnect(gomock.Any(), testUserID, gomock.Any(), gomock.Any(), gomock.Any()).
					Return(nil)
			},
			wantResp: &dto.ConnectResponse{
				Action:    ActionConnect,
				Status:    StatusSuccess,
				OwnerID:   testUserID,
				CompanyID: testCompanyID,
			},
		},
		{
			name:   "connect_failure_auth",
			action: ActionConnect,
			msg:    map[string]interface{}{"action": ActionConnect, "apiKey": "bad_key"},
			setupMock: func(d *MockedEngineHandlers) {
				resp := &domain.ConnectResponse{
					Action: ActionConnect,
					Status: StatusError,
				}
				d.ThreadSvc.EXPECT().
					HandleConnect(gomock.Any(), gomock.Any()).
					Return(resp)
			},
			wantResp: &dto.ConnectResponse{
				Action: ActionConnect,
				Status: StatusError,
			},
		},
		{
			name:   "startThread_success",
			action: ActionStartThread,
			msg:    map[string]interface{}{"action": ActionStartThread, "contractName": "Test"},
			setupMock: func(d *MockedEngineHandlers) {
				d.PlanSvc.EXPECT().
					CheckCompany(gomock.Any(), testCompanyID).
					Return(nil)

				resp := &domain.StartThreadResponse{
					Action:   ActionStartThread,
					Status:   StatusSuccess,
					ThreadID: testThreadID,
				}
				d.ThreadSvc.EXPECT().
					HandleStartThread(gomock.Any(), gomock.Any(), testUserID, testCompanyID).
					Return(resp)
			},
			wantResp: &dto.StartThreadResponse{
				Action:   ActionStartThread,
				Status:   StatusSuccess,
				ThreadID: testThreadID,
			},
		},
		{
			name:   "recordEvent_success",
			action: ActionRecordThreadEvent,
			msg:    map[string]interface{}{"action": ActionRecordThreadEvent, "threadId": testThreadID, "stepName": "Step1"},
			setupMock: func(d *MockedEngineHandlers) {
				d.PlanSvc.EXPECT().
					CheckCompany(gomock.Any(), testCompanyID).
					Return(nil)

				resp := &domain.RecordEventResponse{
					Action: ActionRecordThreadEvent,
					Status: StatusSuccess,
				}
				d.ThreadSvc.EXPECT().
					HandleRecordEvent(gomock.Any(), gomock.Any(), testUserID, testCompanyID).
					Return(resp)
			},
			wantResp: &dto.RecordEventResponse{
				Action: ActionRecordThreadEvent,
				Status: StatusSuccess,
			},
		},
		{
			name:   "inviteParty_success",
			action: ActionInviteParty,
			msg:    map[string]interface{}{"action": ActionInviteParty, "role": "member"},
			setupMock: func(d *MockedEngineHandlers) {
				d.PlanSvc.EXPECT().
					CheckCompany(gomock.Any(), testCompanyID).
					Return(nil)

				resp := &domain.InvitePartyResponse{
					Action: ActionInviteParty,
					Status: StatusSuccess,
				}
				d.ThreadSvc.EXPECT().
					HandleInviteParty(gomock.Any(), gomock.Any(), testUserID, testCompanyID, gomock.Any()).
					Return(resp, nil)
			},
			wantResp: &dto.InvitePartyResponse{
				Action: ActionInviteParty,
				Status: StatusSuccess,
			},
		},
		{
			name:   "joinThread_success",
			action: ActionJoinThread,
			msg:    map[string]interface{}{"action": ActionJoinThread, "threadToken": "token123"},
			setupMock: func(d *MockedEngineHandlers) {
				d.PlanSvc.EXPECT().
					CheckCompany(gomock.Any(), testCompanyID).
					Return(nil)

				resp := &domain.JoinThreadResponse{
					Action:   ActionJoinThread,
					Status:   StatusSuccess,
					ThreadID: testThreadID,
				}
				d.ThreadSvc.EXPECT().
					HandleJoinThread(gomock.Any(), gomock.Any(), testUserID, testCompanyID).
					Return(resp, nil)
			},
			wantResp: &dto.JoinThreadResponse{
				Action:   ActionJoinThread,
				Status:   StatusSuccess,
				ThreadID: testThreadID,
			},
		},
		{
			name:   "enforceCredits_license_error",
			action: ActionStartThread,
			msg:    map[string]interface{}{"action": ActionStartThread},
			setupMock: func(d *MockedEngineHandlers) {
				d.PlanSvc.EXPECT().
					CheckCompany(gomock.Any(), testCompanyID).
					Return(errors.New("license unverified"))
			},
			wantResp: dto.ErrorResponse{
				Action:  ActionStartThread,
				Status:  StatusError,
				Message: "failed to verify Threadify license",
				Details: "license unverified",
			},
		},
		{
			name:   "subscribe_no_router",
			action: ActionSubscribe,
			msg:    map[string]interface{}{"action": ActionSubscribe, "stepName": "Step1"},
			setupMock: func(d *MockedEngineHandlers) {
				d.PlanSvc.EXPECT().
					CheckCompany(gomock.Any(), testCompanyID).
					Return(nil)
			},
			wantResp: dto.ErrorResponse{
				Action:  ActionSubscribe,
				Status:  StatusError,
				Message: "Notification router not available",
			},
		},
		{
			name:   "unknown_action",
			action: "unknown",
			msg:    map[string]interface{}{"action": "unknown"},
			setupMock: func(d *MockedEngineHandlers) {
				d.PlanSvc.EXPECT().
					CheckCompany(gomock.Any(), testCompanyID).
					Return(nil)
			},
			wantResp: dto.ErrorResponse{
				Action:  "unknown",
				Status:  StatusError,
				Message: "Unknown action: unknown",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := NewMockedEngineHandlers(t)
			tt.setupMock(d)

			var nRouter domain.NotificationRouter
			if tt.name != "subscribe_no_router" {
				nRouter = d.NotificationRouter
			}

			h := NewWebSocketHandler(
				d.ThreadSvc,
				d.StepEventSvc,
				d.InvitationSvc,
				d.NotificationConsumer,
				nRouter,
				d.PlanSvc,
				&config.WebSocketConfig{},
				d.Logger,
			)

			session := &WSSession{
				conn:      &MockWSConnection{},
				ownerID:   testUserID,
				companyID: testCompanyID,
				ctx:       context.Background(),
			}

			msgBytes, _ := json.Marshal(tt.msg)
			resp := h.handleMessage(tt.action, tt.msg, msgBytes, session)

			assert.Equal(t, tt.wantResp, resp)
		})
	}
}

func TestWebSocketHandler_HandleThreadEnd(t *testing.T) {
	tests := []struct {
		name      string
		threadID  string
		setupMock func(d *MockedEngineHandlers)
		wantResp  interface{}
	}{
		{
			name:     "success",
			threadID: testThreadID,
			setupMock: func(d *MockedEngineHandlers) {
				d.ThreadSvc.EXPECT().
					EndThread(gomock.Any(), testThreadID, testUserID, service.ActorServiceRuleEngine, domain.ThreadStatusCompleted, gomock.Any(), gomock.Any()).
					Return(nil)
			},
			wantResp: map[string]interface{}{
				"action":       ActionThreadEnd,
				"status":       StatusSuccess,
				"threadId":     testThreadID,
				"threadStatus": "completed",
				"message":      "Thread completed successfully",
			},
		},
		{
			name:     "service_error",
			threadID: testThreadID,
			setupMock: func(d *MockedEngineHandlers) {
				d.ThreadSvc.EXPECT().
					EndThread(gomock.Any(), testThreadID, testUserID, service.ActorServiceRuleEngine, domain.ThreadStatusCompleted, gomock.Any(), gomock.Any()).
					Return(errors.New("end error"))
			},
			wantResp: dto.ErrorResponse{
				Action:  ActionThreadEnd,
				Status:  StatusError,
				Message: "Failed to end thread: end error",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := NewMockedEngineHandlers(t)
			tt.setupMock(d)

			h := NewWebSocketHandler(
				d.ThreadSvc,
				d.StepEventSvc,
				d.InvitationSvc,
				d.NotificationConsumer,
				d.NotificationRouter,
				d.PlanSvc,
				&config.WebSocketConfig{},
				d.Logger,
			)

			session := &WSSession{
				conn:      &MockWSConnection{},
				ownerID:   testUserID,
				companyID: testCompanyID,
				ctx:       context.Background(),
			}

			resp := h.handleThreadEnd(session, tt.threadID, "completed", "done")

			if tt.name == "success" {
				respMap := resp.(map[string]interface{})
				delete(respMap, "completedAt")
				delete(respMap, "cancelledAt")
				assert.Equal(t, tt.wantResp, respMap)
			} else {
				assert.Equal(t, tt.wantResp, resp)
			}
		})
	}
}

func TestWebSocketThreadKeyRequestAndStoredMetadata(t *testing.T) {
	d := NewMockedEngineHandlers(t)
	d.PlanSvc.EXPECT().CheckCompany(gomock.Any(), testCompanyID).Return(nil)
	version := 3
	d.ThreadSvc.EXPECT().HandleStartThread(gomock.Any(), gomock.Any(), testUserID, testCompanyID).
		DoAndReturn(func(_ context.Context, cmd *domain.StartThreadCmd, _, _ string) *domain.StartThreadResponse {
			assert.Equal(t, "thread", cmd.Action)
			assert.Equal(t, "session-1", cmd.ThreadKey)
			assert.Empty(t, cmd.ContractName, "resuming must not require the contract")
			assert.Equal(t, "worker-service", cmd.ServiceName)
			return &domain.StartThreadResponse{Action: ActionStartThread, Status: StatusSuccess, ThreadID: testThreadID, ThreadKey: "session-1", Label: "Original", ContractName: "agent", ContractVersion: &version, Refs: map[string]string{"customerId": "customer"}}
		})
	h := NewWebSocketHandler(d.ThreadSvc, d.StepEventSvc, d.InvitationSvc, d.NotificationConsumer, d.NotificationRouter, d.PlanSvc, &config.WebSocketConfig{}, d.Logger)
	session := &WSSession{conn: &MockWSConnection{}, ownerID: testUserID, companyID: testCompanyID, ctx: context.Background()}
	msg := map[string]interface{}{"action": "thread", "threadKey": "session-1", "serviceName": "worker-service", "requestId": "request-1"}
	raw, err := json.Marshal(msg)
	assert.NoError(t, err)
	response := correlatedResponse(h.handleMessage("thread", msg, raw, session), msg).(map[string]interface{})
	assert.Equal(t, "thread", response["action"])
	assert.Equal(t, "request-1", response["requestId"])
	assert.Equal(t, "session-1", response["threadKey"])
	assert.Equal(t, "agent", response["contractName"])
	assert.EqualValues(t, 3, response["contractVersion"])
	assert.Equal(t, "Original", response["label"])
	assert.Equal(t, []string{testThreadID}, session.threadIDs)
}

func TestWebSocketHandler_PropagatesTeamContext(t *testing.T) {
	d := NewMockedEngineHandlers(t)
	d.PlanSvc.EXPECT().CheckCompany(gomock.Any(), testCompanyID).Return(nil).Times(3)

	assertTeamCtx := func(ctx context.Context) {
		assert.Equal(t, "team-payments", ctx.Value(sharedauth.CtxTeamID))
		assert.Equal(t, false, ctx.Value(sharedauth.CtxIsDefaultTeam))
		assert.Equal(t, true, ctx.Value(sharedauth.CtxSeesAllTeams))
	}

	d.ThreadSvc.EXPECT().HandleStartThread(gomock.Any(), gomock.Any(), testUserID, testCompanyID).
		DoAndReturn(func(ctx context.Context, _ *domain.StartThreadCmd, _, _ string) *domain.StartThreadResponse {
			assertTeamCtx(ctx)
			return &domain.StartThreadResponse{Action: ActionStartThread, Status: StatusSuccess, ThreadID: testThreadID}
		})
	d.ThreadSvc.EXPECT().HandleRecordEvent(gomock.Any(), gomock.Any(), testUserID, testCompanyID).
		DoAndReturn(func(ctx context.Context, _ *domain.RecordEventCmd, _, _ string) *domain.RecordEventResponse {
			assertTeamCtx(ctx)
			return &domain.RecordEventResponse{Action: ActionRecordThreadEvent, Status: StatusSuccess}
		})
	d.ThreadSvc.EXPECT().HandleJoinThread(gomock.Any(), gomock.Any(), testUserID, testCompanyID).
		DoAndReturn(func(ctx context.Context, _ *domain.JoinThreadCmd, _, _ string) (*domain.JoinThreadResponse, error) {
			assertTeamCtx(ctx)
			return &domain.JoinThreadResponse{Action: ActionJoinThread, Status: StatusSuccess, ThreadID: testThreadID}, nil
		})
	d.ThreadSvc.EXPECT().EndThread(gomock.Any(), testThreadID, testUserID, service.ActorServiceRuleEngine, domain.ThreadStatusCompleted, gomock.Any(), gomock.Any()).
		DoAndReturn(func(ctx context.Context, _, _, _ string, _ domain.ThreadStatus, _ string, _ time.Time) error {
			assertTeamCtx(ctx)
			return nil
		})

	h := NewWebSocketHandler(d.ThreadSvc, d.StepEventSvc, d.InvitationSvc, d.NotificationConsumer, d.NotificationRouter, d.PlanSvc, &config.WebSocketConfig{}, d.Logger)
	session := &WSSession{
		conn:          &MockWSConnection{},
		ownerID:       testUserID,
		companyID:     testCompanyID,
		teamID:        "team-payments",
		isDefaultTeam: false,
		seesAllTeams:  true,
		ctx:           context.Background(),
	}

	startMsg := map[string]interface{}{"action": ActionStartThread, "contractName": "Test"}
	startBytes, _ := json.Marshal(startMsg)
	h.handleMessage(ActionStartThread, startMsg, startBytes, session)

	recMsg := map[string]interface{}{"action": ActionRecordThreadEvent, "threadId": testThreadID, "stepName": "Step1"}
	recBytes, _ := json.Marshal(recMsg)
	h.handleMessage(ActionRecordThreadEvent, recMsg, recBytes, session)

	joinMsg := map[string]interface{}{"action": ActionJoinThread, "threadToken": "tok"}
	joinBytes, _ := json.Marshal(joinMsg)
	h.handleMessage(ActionJoinThread, joinMsg, joinBytes, session)

	h.handleThreadEnd(session, testThreadID, "completed", "done")
}

func TestWebSocketHandler_JoinThreadInviteRequiredAndCodePropagation(t *testing.T) {
	t.Run("joinThread_invite_required_returns_structured_code", func(t *testing.T) {
		d := NewMockedEngineHandlers(t)
		d.PlanSvc.EXPECT().CheckCompany(gomock.Any(), testCompanyID).Return(nil)
		d.ThreadSvc.EXPECT().
			HandleJoinThread(gomock.Any(), gomock.Any(), testUserID, testCompanyID).
			Return(nil, service.ErrInviteRequired)

		h := NewWebSocketHandler(d.ThreadSvc, d.StepEventSvc, d.InvitationSvc, d.NotificationConsumer, d.NotificationRouter, d.PlanSvc, &config.WebSocketConfig{}, d.Logger)
		session := &WSSession{conn: &MockWSConnection{}, ownerID: testUserID, companyID: testCompanyID, teamID: "team-b", ctx: context.Background()}

		msg := map[string]interface{}{"action": ActionJoinThread, "threadId": testThreadID}
		raw, _ := json.Marshal(msg)
		resp := h.handleMessage(ActionJoinThread, msg, raw, session)
		assert.Equal(t, dto.ErrorResponse{
			Action:  ActionJoinThread,
			Status:  StatusError,
			Code:    "invite_required",
			Message: "Joining another team's thread requires an invite token",
			Details: service.ErrInviteRequired.Error(),
		}, resp)
	})

	t.Run("inviteParty_forwards_explicit_threadId", func(t *testing.T) {
		d := NewMockedEngineHandlers(t)
		d.PlanSvc.EXPECT().CheckCompany(gomock.Any(), testCompanyID).Return(nil)
		d.ThreadSvc.EXPECT().
			HandleInviteParty(gomock.Any(), gomock.Any(), testUserID, testCompanyID, gomock.Any()).
			DoAndReturn(func(_ context.Context, cmd *domain.InvitePartyCmd, _, _ string, _ []string) (*domain.InvitePartyResponse, error) {
				assert.Equal(t, testThreadID, cmd.ThreadID)
				return &domain.InvitePartyResponse{Action: ActionInviteParty, Status: StatusSuccess, ThreadToken: "tok"}, nil
			})

		h := NewWebSocketHandler(d.ThreadSvc, d.StepEventSvc, d.InvitationSvc, d.NotificationConsumer, d.NotificationRouter, d.PlanSvc, &config.WebSocketConfig{}, d.Logger)
		session := &WSSession{conn: &MockWSConnection{}, ownerID: testUserID, companyID: testCompanyID, ctx: context.Background()}

		msg := map[string]interface{}{"action": ActionInviteParty, "threadId": testThreadID, "role": "partner"}
		raw, _ := json.Marshal(msg)
		resp := h.handleMessage(ActionInviteParty, msg, raw, session)
		assert.Equal(t, &dto.InvitePartyResponse{Action: ActionInviteParty, Status: StatusSuccess, ThreadToken: "tok"}, resp)
	})

	t.Run("startThread_and_recordThreadEvent_propagate_error_code", func(t *testing.T) {
		d := NewMockedEngineHandlers(t)
		d.PlanSvc.EXPECT().CheckCompany(gomock.Any(), testCompanyID).Return(nil).Times(2)
		d.ThreadSvc.EXPECT().
			HandleStartThread(gomock.Any(), gomock.Any(), testUserID, testCompanyID).
			Return(&domain.StartThreadResponse{
				Action:  ActionStartThread,
				Status:  StatusError,
				Code:    "invite_required",
				Message: service.ErrInviteRequired.Error(),
			}).Times(2)

		h := NewWebSocketHandler(d.ThreadSvc, d.StepEventSvc, d.InvitationSvc, d.NotificationConsumer, d.NotificationRouter, d.PlanSvc, &config.WebSocketConfig{}, d.Logger)
		session := &WSSession{conn: &MockWSConnection{}, ownerID: testUserID, companyID: testCompanyID, ctx: context.Background()}

		startMsg := map[string]interface{}{"action": "thread", "threadKey": "order-1"}
		startRaw, _ := json.Marshal(startMsg)
		startResp := h.handleMessage("thread", startMsg, startRaw, session)
		assert.Equal(t, &dto.StartThreadResponse{
			Action:  "thread",
			Status:  StatusError,
			Code:    "invite_required",
			Message: service.ErrInviteRequired.Error(),
		}, startResp)

		recMsg := map[string]interface{}{"action": ActionRecordThreadEvent, "threadKey": "order-1", "stepName": "charge"}
		recRaw, _ := json.Marshal(recMsg)
		recResp := h.handleMessage(ActionRecordThreadEvent, recMsg, recRaw, session)
		assert.Equal(t, &dto.RecordEventResponse{
			Action:    ActionRecordThreadEvent,
			Status:    StatusError,
			Code:      "invite_required",
			Message:   service.ErrInviteRequired.Error(),
			ThreadKey: "order-1",
		}, recResp)
	})
}
