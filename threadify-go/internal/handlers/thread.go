package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	sharedauth "threadify-go/shared/auth"
	"threadify-go/shared/rbac"
	"time"

	"go.uber.org/zap"

	"github.com/threadify/engine/internal/config"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/dto"
	"github.com/threadify/engine/internal/metrics"
	"github.com/threadify/engine/internal/perf"
	"github.com/threadify/engine/internal/service"
)

const (
	ActionConnect           = "connect"
	ActionStartThread       = "startThread"
	ActionRecordThreadEvent = "recordThreadEvent"
	ActionAddRefs           = "addRefs"
	ActionCloseConnection   = "closeConnection"
	ActionInviteParty       = "inviteParty"
	ActionJoinThread        = "joinThread"
	ActionAckNotification   = "ack_notification"
	ActionSubscribe         = "subscribe"
	ActionUnsubscribe       = "unsubscribe"
	ActionCloseThread       = "closeThread"
	ActionThreadEnd         = "threadEnd"
	ActionHeartbeat         = "heartbeat"
	ActionRegisterJobs      = "register_jobs"
	ActionJobHeartbeat      = "job_heartbeat"
	ActionJobStepLoad       = "job_step_load"
	ActionJobStepSave       = "job_step_save"
	ActionJobComplete       = "job_complete"
	ActionJobFail           = "job_fail"
	ActionJobRelease        = "job_release"
)

const (
	StatusSuccess = "success"
	StatusError   = "error"

	defaultSDKMessageLimitBytes = int64(2 * 1024 * 1024) // 2MB message size safety cap
)

type SDKDispatcher struct {
	waitMu               sync.Mutex
	activeWaits          int
	threadService        domain.ThreadService
	stepEventService     domain.StepEventProcessor
	invitationService    domain.InvitationTokenService
	notificationConsumer domain.NotificationConsumer
	notificationRouter   domain.NotificationRouter
	planService          domain.PlanService
	jobService           *service.JobService
	sessions             sync.Map
	sdkConfig            *config.SDKConfig
	logger               *zap.Logger
}

type SDKSession struct {
	conn          domain.SDKConnection
	sessionID     string
	ownerID       string
	companyID     string
	serviceName   string
	roles         []string
	teamID        string
	isDefaultTeam bool
	seesAllTeams  bool
	browserToken  string
	browserOrigin string
	threadIDs     []string
	ctx           context.Context
	mu            sync.Mutex
	sendMu        sync.Mutex
}

func (s *SDKSession) withTeamContext(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	s.mu.Lock()
	teamID := s.teamID
	isDefaultTeam := s.isDefaultTeam
	seesAllTeams := s.seesAllTeams
	s.mu.Unlock()
	ctx = context.WithValue(ctx, sharedauth.CtxTeamID, teamID)
	ctx = context.WithValue(ctx, sharedauth.CtxIsDefaultTeam, isDefaultTeam)
	ctx = context.WithValue(ctx, sharedauth.CtxSeesAllTeams, seesAllTeams)
	return ctx
}

func (s *SDKSession) isAuthenticated() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ownerID != "" && s.companyID != ""
}

func (s *SDKSession) canWrite() bool {
	s.mu.Lock()
	roles := s.roles
	browserToken := s.browserToken
	s.mu.Unlock()
	if browserToken != "" {
		return true
	}
	if len(roles) == 0 {
		return true
	}
	loader := rbac.DefaultEmbeddedLoader()
	if loader == nil {
		return true
	}
	return loader.HasPermission(roles, "thread.write")
}

type NotificationACKMessage struct {
	Action         string `json:"action"`
	NotificationID string `json:"notification_id"`
	ThreadID       string `json:"thread_id"`
	Processed      bool   `json:"processed"`
	AckToken       string `json:"ack_token"`
}

func dtoConnectResponseFromDomain(r *domain.ConnectResponse) *dto.ConnectResponse {
	if r == nil {
		return &dto.ConnectResponse{}
	}
	return &dto.ConnectResponse{
		Action:           r.Action,
		Status:           r.Status,
		Message:          r.Message,
		OwnerID:          r.OwnerID,
		CompanyID:        r.CompanyID,
		SubscribedEvents: r.SubscribedEvents,
	}
}

func dtoStartThreadResponseFromDomain(r *domain.StartThreadResponse) *dto.StartThreadResponse {
	if r == nil {
		return &dto.StartThreadResponse{}
	}
	return &dto.StartThreadResponse{
		Action:          r.Action,
		Status:          r.Status,
		Code:            r.Code,
		Message:         r.Message,
		ThreadID:        r.ThreadID,
		ThreadKey:       r.ThreadKey,
		Label:           r.Label,
		RulebookID:      r.RulebookID,
		RulebookName:    r.RulebookName,
		RulebookVersion: r.RulebookVersion,
		Refs:            r.Refs,
		Tags:            r.Tags,
	}
}

func recordThreadResolveError(started *domain.StartThreadResponse, threadKey string) *dto.RecordEventResponse {
	message := "Could not resolve thread for threadKey"
	code := ""
	if started != nil {
		if started.Message != "" {
			message = started.Message
		}
		code = started.Code
	}
	return &dto.RecordEventResponse{Action: ActionRecordThreadEvent, Status: StatusError, Code: code, Message: message, ThreadKey: threadKey}
}

func recordSessionThread(session *SDKSession, threadID string) {
	session.mu.Lock()
	if !slices.Contains(session.threadIDs, threadID) {
		session.threadIDs = append(session.threadIDs, threadID)
	}
	session.mu.Unlock()
}

// resolveRecordThread lets a step name its thread by threadKey. The thread is
// created or resumed through the same path as the thread action, then the step
// is recorded against it in the same message. Requests that send threadId are
// unchanged. It returns a response only when the request must fail.
func (h *SDKDispatcher) resolveRecordThread(ctx context.Context, session *SDKSession, req *dto.RecordEventRequest) *dto.RecordEventResponse {
	req.ThreadKey = strings.TrimSpace(req.ThreadKey)
	if req.ThreadKey == "" {
		if req.Thread != nil {
			return &dto.RecordEventResponse{Action: ActionRecordThreadEvent, Status: StatusError, Message: "thread options require threadKey"}
		}
		return nil
	}
	if req.ThreadID != "" {
		return &dto.RecordEventResponse{Action: ActionRecordThreadEvent, Status: StatusError, Message: "Send threadId or threadKey, not both"}
	}
	opts := dto.RecordThreadOptions{}
	if req.Thread != nil {
		opts = *req.Thread
	}
	started := h.threadService.HandleStartThread(ctx, &domain.StartThreadCmd{
		Action:       "thread",
		ThreadKey:    req.ThreadKey,
		ServiceName:  req.ServiceName,
		Label:        opts.Label,
		RulebookName: opts.RulebookName,
		Role:         opts.Role,
		Refs:         opts.Refs,
		Tags:         opts.Tags,
	}, session.ownerID, session.companyID)
	if started == nil || started.Status != StatusSuccess || started.ThreadID == "" {
		return recordThreadResolveError(started, req.ThreadKey)
	}
	req.ThreadID = started.ThreadID
	recordSessionThread(session, started.ThreadID)
	return nil
}

func dtoRecordEventResponseFromDomain(r *domain.RecordEventResponse) *dto.RecordEventResponse {
	if r == nil {
		return &dto.RecordEventResponse{}
	}
	return &dto.RecordEventResponse{
		Action:      r.Action,
		Status:      r.Status,
		Code:        r.Code,
		Message:     r.Message,
		ThreadID:    r.ThreadID,
		StepID:      r.StepID,
		IsDuplicate: r.IsDuplicate,
	}
}

func dtoAddRefsResponseFromDomain(r *domain.AddRefsResponse) *dto.AddRefsResponse {
	if r == nil {
		return &dto.AddRefsResponse{}
	}
	return &dto.AddRefsResponse{
		Action:   r.Action,
		Status:   r.Status,
		Message:  r.Message,
		ThreadID: r.ThreadID,
	}
}

func dtoInvitePartyResponseFromDomain(r *domain.InvitePartyResponse) *dto.InvitePartyResponse {
	if r == nil {
		return &dto.InvitePartyResponse{}
	}
	return &dto.InvitePartyResponse{
		Action:      r.Action,
		Status:      r.Status,
		ThreadToken: r.ThreadToken,
		Role:        r.Role,
		AccessLevel: r.AccessLevel,
		ExpiresAt:   r.ExpiresAt,
		Message:     r.Message,
	}
}

func dtoJoinThreadResponseFromDomain(r *domain.JoinThreadResponse) *dto.JoinThreadResponse {
	if r == nil {
		return &dto.JoinThreadResponse{}
	}
	return &dto.JoinThreadResponse{
		Action:      r.Action,
		Status:      r.Status,
		Code:        r.Code,
		ThreadID:    r.ThreadID,
		RulebookID:  r.RulebookID,
		Role:        r.Role,
		AccessLevel: r.AccessLevel,
		Message:     r.Message,
	}
}

func NewSDKDispatcher(
	threadService domain.ThreadService,
	stepEventService domain.StepEventProcessor,
	invitationService domain.InvitationTokenService,
	notificationConsumer domain.NotificationConsumer,
	notificationRouter domain.NotificationRouter,
	planService domain.PlanService,
	sdkConfig *config.SDKConfig,
	logger *zap.Logger,
) *SDKDispatcher {
	return &SDKDispatcher{
		threadService:        threadService,
		stepEventService:     stepEventService,
		invitationService:    invitationService,
		notificationConsumer: notificationConsumer,
		notificationRouter:   notificationRouter,
		planService:          planService,
		sdkConfig:            sdkConfig,
		logger:               logger,
	}
}

// enforceCredits verifies Registry license access for authenticated SDK session actions.
func (s *SDKSession) enforceCredits(planSvc domain.PlanService, action string) *dto.ErrorResponse {
	if action == ActionConnect || action == ActionCloseThread || action == ActionThreadEnd || action == ActionCloseConnection || s.companyID == "" {
		return nil
	}

	checkCtx, cancel := context.WithTimeout(s.ctx, 2*time.Second)
	err := planSvc.CheckCompany(checkCtx, s.companyID)
	cancel()

	if err != nil {
		return &dto.ErrorResponse{
			Action:  action,
			Status:  StatusError,
			Message: "failed to verify Threadify license",
			Details: err.Error(),
		}
	}
	return nil
}

func (h *SDKDispatcher) newErrorResponse(action, message, details string) dto.ErrorResponse {
	return dto.ErrorResponse{
		Action:  action,
		Status:  StatusError,
		Message: message,
		Details: details,
	}
}

func (h *SDKDispatcher) handleMessage(action string, msg map[string]interface{}, msgBytes []byte, session *SDKSession) interface{} {
	return h.handleMessageContext(action, msg, msgBytes, session, session.ctx)
}

type sdkActionFunc func(h *SDKDispatcher, ctx context.Context, action string, msgBytes []byte, session *SDKSession) interface{}

var sdkActionDispatch = map[string]sdkActionFunc{
	ActionConnect:           func(h *SDKDispatcher, ctx context.Context, _ string, b []byte, s *SDKSession) interface{} { return h.handleConnectAction(ctx, s, b) },
	ActionStartThread:       (*SDKDispatcher).handleStartThreadAction,
	"thread":                (*SDKDispatcher).handleStartThreadAction,
	domain.WaitActionCan:     (*SDKDispatcher).handleWaitAction,
	domain.WaitActionWaitFor: (*SDKDispatcher).handleWaitAction,
	ActionRecordThreadEvent: func(h *SDKDispatcher, ctx context.Context, _ string, b []byte, s *SDKSession) interface{} { return h.handleRecordEventAction(ctx, s, b) },
	ActionAddRefs:           func(h *SDKDispatcher, ctx context.Context, _ string, b []byte, s *SDKSession) interface{} { return h.handleAddRefsAction(ctx, s, b) },
	ActionCloseConnection:   func(_ *SDKDispatcher, _ context.Context, _ string, _ []byte, _ *SDKSession) interface{} {
		return &dto.CloseConnectionResponse{Action: ActionCloseConnection, Status: StatusSuccess, Message: "Connection will be closed"}
	},
	ActionInviteParty:     func(h *SDKDispatcher, _ context.Context, _ string, b []byte, s *SDKSession) interface{} { return h.handleInvitePartyAction(s, b) },
	ActionJoinThread:      func(h *SDKDispatcher, _ context.Context, _ string, b []byte, s *SDKSession) interface{} { return h.handleJoinThreadAction(s, b) },
	ActionAckNotification: func(h *SDKDispatcher, _ context.Context, _ string, b []byte, s *SDKSession) interface{} { return h.handleAckNotificationAction(s, b) },
	ActionSubscribe:       func(h *SDKDispatcher, _ context.Context, _ string, b []byte, s *SDKSession) interface{} { return h.handleSubscribeAction(s, b) },
	ActionUnsubscribe:     func(h *SDKDispatcher, _ context.Context, _ string, b []byte, s *SDKSession) interface{} { return h.handleUnsubscribeAction(s, b) },
	ActionHeartbeat:       func(_ *SDKDispatcher, _ context.Context, _ string, _ []byte, _ *SDKSession) interface{} {
		return map[string]interface{}{"action": ActionHeartbeat, "status": StatusSuccess}
	},
	ActionCloseThread:  func(h *SDKDispatcher, _ context.Context, _ string, b []byte, s *SDKSession) interface{} { return h.handleThreadEndAction(s, b) },
	ActionThreadEnd:    func(h *SDKDispatcher, _ context.Context, _ string, b []byte, s *SDKSession) interface{} { return h.handleThreadEndAction(s, b) },
	ActionRegisterJobs: func(h *SDKDispatcher, ctx context.Context, _ string, b []byte, s *SDKSession) interface{} { return h.handleRegisterJobs(ctx, s, b) },
	ActionJobHeartbeat: func(h *SDKDispatcher, ctx context.Context, _ string, b []byte, s *SDKSession) interface{} { return h.handleJobHeartbeat(ctx, s, b) },
	ActionJobStepLoad:  func(h *SDKDispatcher, ctx context.Context, _ string, b []byte, s *SDKSession) interface{} { return h.handleJobStepLoad(ctx, s, b) },
	ActionJobStepSave:  func(h *SDKDispatcher, ctx context.Context, _ string, b []byte, s *SDKSession) interface{} { return h.handleJobStepSave(ctx, s, b) },
	ActionJobComplete:  func(h *SDKDispatcher, ctx context.Context, _ string, b []byte, s *SDKSession) interface{} { return h.handleJobComplete(ctx, s, b) },
	ActionJobFail:      func(h *SDKDispatcher, ctx context.Context, _ string, b []byte, s *SDKSession) interface{} { return h.handleJobFail(ctx, s, b) },
	ActionJobRelease:   func(h *SDKDispatcher, ctx context.Context, _ string, b []byte, s *SDKSession) interface{} { return h.handleJobRelease(ctx, s, b) },
}

func (h *SDKDispatcher) handleMessageContext(action string, msg map[string]interface{}, msgBytes []byte, session *SDKSession, ctx context.Context) interface{} {
	sdkStart := perf.Now()
	defer func() {
		duration := perf.Since(sdkStart)
		metrics.RequestDuration.WithLabelValues(action).Observe(duration.Seconds())
	}()

	if errResp := session.enforceCredits(h.planService, action); errResp != nil {
		return *errResp
	}
	if action != ActionConnect {
		ctx = session.withTeamContext(ctx)
	}
	fn, ok := sdkActionDispatch[action]
	if !ok {
		return h.newErrorResponse(action, "Unknown action: "+action, "")
	}
	return fn(h, ctx, action, msgBytes, session)
}

func (h *SDKDispatcher) handleConnectAction(ctx context.Context, session *SDKSession, msgBytes []byte) interface{} {
	var req dto.ConnectRequest
	if err := json.Unmarshal(msgBytes, &req); err != nil {
		return h.newErrorResponse(ActionConnect, "Invalid request format", err.Error())
	}

	var resp *domain.ConnectResponse
	if req.BrowserToken != "" {
		var errResp interface{}
		resp, errResp = h.connectWithBrowserToken(ctx, session, &req)
		if errResp != nil {
			return errResp
		}
	} else {
		resp = h.threadService.HandleConnect(ctx, &domain.ConnectCmd{
			Action:           req.Action,
			ApiKey:           req.ApiKey,
			ServiceName:      req.ServiceName,
			SubscribedEvents: req.SubscribedEvents,
			MaxInFlight:      req.MaxInFlight,
		})
	}

	if resp.Status == StatusSuccess {
		h.bindConnectedSession(ctx, session, &req, resp)
	}
	return dtoConnectResponseFromDomain(resp)
}

func (h *SDKDispatcher) connectWithBrowserToken(ctx context.Context, session *SDKSession, req *dto.ConnectRequest) (*domain.ConnectResponse, interface{}) {
	if req.ApiKey != "" || session.browserOrigin == "" {
		return nil, h.newErrorResponse(ActionConnect, "Browser grant denied", "")
	}
	capability, err := sharedauth.VerifyBrowserCapability(ctx, req.BrowserToken, session.browserOrigin)
	if err != nil {
		return nil, h.newErrorResponse(ActionConnect, "Browser grant denied", "")
	}
	connector, ok := h.threadService.(interface {
		HandleBrowserConnect(context.Context, string, string, string) *domain.ConnectResponse
	})
	if !ok {
		return nil, h.newErrorResponse(ActionConnect, "Browser connections unavailable", "")
	}
	resp := connector.HandleBrowserConnect(ctx, capability.OwnerID, capability.CompanyID, req.ServiceName)
	if resp.Status == StatusSuccess {
		session.browserToken = req.BrowserToken
		resp.TeamID = capability.TeamID
		resp.IsDefaultTeam = capability.IsDefaultTeam
	}
	return resp, nil
}

func resolveSessionTeam(ctx context.Context, req *dto.ConnectRequest, resp *domain.ConnectResponse) (string, bool) {
	teamID, isDefaultTeam := resp.TeamID, resp.IsDefaultTeam
	if teamID == "" && req.BrowserToken == "" && req.ApiKey != "" && sharedauth.BrowserSessionsEnabled() {
		if claims, err := sharedauth.VerifyLocalAPIKey(ctx, req.ApiKey); err == nil && claims != nil {
			teamID, isDefaultTeam = claims.TeamID, claims.IsDefaultTeam
		}
	}
	if teamID == "" {
		if tid, def, err := sharedauth.PrincipalTeam(ctx, resp.OwnerID); err == nil {
			teamID, isDefaultTeam = tid, def
		}
	}
	return teamID, isDefaultTeam
}

func (h *SDKDispatcher) bindConnectedSession(ctx context.Context, session *SDKSession, req *dto.ConnectRequest, resp *domain.ConnectResponse) {
	teamID, isDefaultTeam := resolveSessionTeam(ctx, req, resp)
	session.mu.Lock()
	session.ownerID = resp.OwnerID
	session.companyID = resp.CompanyID
	session.serviceName = strings.TrimSpace(req.ServiceName)
	session.roles = resp.Roles
	session.teamID = teamID
	session.isDefaultTeam = isDefaultTeam
	session.seesAllTeams = sharedauth.SeesAllTeams(resp.Roles)
	session.mu.Unlock()

	if session.browserToken != "" {
		return
	}
	h.sessions.Store(resp.OwnerID, session)
	if h.notificationRouter == nil {
		return
	}
	maxInFlight := req.MaxInFlight
	if maxInFlight < 1 || maxInFlight > h.sdkConfig.MaxInFlightMax {
		maxInFlight = h.sdkConfig.MaxInFlightDefault
	}
	if err := h.notificationRouter.HandleConnect(session.sessionID, resp.OwnerID, maxInFlight, session.conn, &session.sendMu); err != nil {
		perf.LogStructured("SDK NATS_SETUP_FAILED", zap.String("session", session.sessionID), zap.Error(err))
	} else if len(req.SubscribedEvents) > 0 {
		h.handleSubscribe(session, "global", req.SubscribedEvents)
	}
}

func (h *SDKDispatcher) handleStartThreadAction(ctx context.Context, action string, msgBytes []byte, session *SDKSession) interface{} {
	if !session.canWrite() {
		return h.newErrorResponse(action, "Insufficient permissions: thread.write required", "")
	}
	var req dto.StartThreadRequest
	if err := json.Unmarshal(msgBytes, &req); err != nil {
		return h.newErrorResponse(action, "Invalid request format", err.Error())
	}
	resp := h.threadService.HandleStartThread(ctx, &domain.StartThreadCmd{
		Action:       req.Action,
		ThreadKey:    req.ThreadKey,
		ServiceName:  req.ServiceName,
		Label:        req.Label,
		RulebookName: req.RulebookName,
		Role:         req.Role,
		Refs:         req.Refs,
		Tags:         req.Tags,
	}, session.ownerID, session.companyID)
	resp.Action = action
	if resp.Status == StatusSuccess {
		recordSessionThread(session, resp.ThreadID)
		metrics.RequestsTotal.WithLabelValues(action, StatusSuccess).Inc()
	} else {
		metrics.RequestsTotal.WithLabelValues(action, StatusError).Inc()
	}
	return dtoStartThreadResponseFromDomain(resp)
}

func (h *SDKDispatcher) handleWaitAction(ctx context.Context, action string, msgBytes []byte, session *SDKSession) interface{} {
	var req domain.WaitRequest
	if err := json.Unmarshal(msgBytes, &req); err != nil {
		return h.newErrorResponse(action, "Invalid request", "")
	}
	req.Action = action
	waiter, ok := h.threadService.(domain.WaitService)
	if !ok {
		return h.newErrorResponse(action, "Wait service unavailable", "")
	}
	return waiter.HandleWait(ctx, req, session.ownerID, session.companyID)
}

func (h *SDKDispatcher) handleRecordEventAction(ctx context.Context, session *SDKSession, msgBytes []byte) interface{} {
	if !session.canWrite() {
		return h.newErrorResponse(ActionRecordThreadEvent, "Insufficient permissions: thread.write required", "")
	}
	var req dto.RecordEventRequest
	if err := json.Unmarshal(msgBytes, &req); err != nil {
		return h.newErrorResponse(ActionRecordThreadEvent, "Invalid request format", err.Error())
	}
	if failed := h.resolveRecordThread(ctx, session, &req); failed != nil {
		return failed
	}
	subSteps := make([]domain.SubStepCmd, len(req.SubSteps))
	for i, s := range req.SubSteps {
		subSteps[i] = domain.SubStepCmd{
			Name:       s.Name,
			Status:     s.Status,
			Payload:    s.Payload,
			RecordedAt: s.RecordedAt,
		}
	}
	resp := h.threadService.HandleRecordEvent(ctx, &domain.RecordEventCmd{
		InvocationID:      req.InvocationID,
		Action:            req.Action,
		ThreadID:          req.ThreadID,
		StepName:          req.StepName,
		Type:              req.Type,
		StartedAt:         req.StartedAt,
		FinishedAt:        req.FinishedAt,
		Context:           req.Context,
		Refs:              req.Refs,
		Status:            req.Status,
		ServiceName:       req.ServiceName,
		IdempotencyKey:    req.IdempotencyKey,
		ThreadifyMetadata: req.ThreadifyMetadata,
		SubSteps:          subSteps,
	}, session.ownerID, session.companyID)
	out := dtoRecordEventResponseFromDomain(resp)
	if req.ThreadKey != "" {
		// Key-addressed writes always report the resolved thread, duplicates included.
		out.ThreadID, out.ThreadKey = req.ThreadID, req.ThreadKey
	}
	return out
}

func (h *SDKDispatcher) handleAddRefsAction(ctx context.Context, session *SDKSession, msgBytes []byte) interface{} {
	if !session.canWrite() {
		return h.newErrorResponse(ActionAddRefs, "Insufficient permissions: thread.write required", "")
	}
	var req dto.AddRefsRequest
	if err := json.Unmarshal(msgBytes, &req); err != nil {
		return h.newErrorResponse(ActionAddRefs, "Invalid request format", err.Error())
	}
	resp := h.threadService.HandleAddRefs(ctx, &domain.AddRefsCmd{
		Action:   req.Action,
		ThreadID: req.ThreadID,
		Refs:     req.Refs,
	}, session.ownerID)
	return dtoAddRefsResponseFromDomain(resp)
}

func (h *SDKDispatcher) handleInvitePartyAction(session *SDKSession, msgBytes []byte) interface{} {
	var req dto.InvitePartyRequest
	if err := json.Unmarshal(msgBytes, &req); err != nil {
		return h.newErrorResponse(ActionInviteParty, "Invalid request format", err.Error())
	}
	return h.handleInviteParty(session, &domain.InvitePartyCmd{
		Action:      req.Action,
		ThreadID:    req.ThreadID,
		Role:        req.Role,
		AccessLevel: req.AccessLevel,
		ExpiresIn:   req.ExpiresIn,
	})
}

func (h *SDKDispatcher) handleJoinThreadAction(session *SDKSession, msgBytes []byte) interface{} {
	var req dto.JoinThreadRequest
	if err := json.Unmarshal(msgBytes, &req); err != nil {
		return h.newErrorResponse(ActionJoinThread, "Invalid request format", err.Error())
	}
	if req.ThreadID != "" && req.ThreadToken == "" && !session.canWrite() {
		return h.newErrorResponse(ActionJoinThread, "Insufficient permissions: thread.write required", "")
	}
	return h.handleJoinThread(session, &domain.JoinThreadCmd{
		Action:      req.Action,
		ThreadToken: req.ThreadToken,
		ThreadID:    req.ThreadID,
		Role:        req.Role,
	})
}

func (h *SDKDispatcher) handleAckNotificationAction(session *SDKSession, msgBytes []byte) interface{} {
	var ackMsg NotificationACKMessage
	if err := json.Unmarshal(msgBytes, &ackMsg); err != nil {
		return h.newErrorResponse(ActionAckNotification, "Invalid acknowledgement", "")
	}
	// Published SDKs use ackToken; the typed RPC contract retains the
	// original ack_token spelling. Accept both during migration.
	if ackMsg.AckToken == "" {
		var legacy struct {
			AckToken string `json:"ackToken"`
		}
		_ = json.Unmarshal(msgBytes, &legacy)
		ackMsg.AckToken = legacy.AckToken
	}
	return h.handleNotificationAck(session, &ackMsg)
}

func (h *SDKDispatcher) handleSubscribeAction(session *SDKSession, msgBytes []byte) interface{} {
	var req struct {
		StepName   string   `json:"stepName"`
		EventTypes []string `json:"eventTypes"`
	}
	json.Unmarshal(msgBytes, &req) //nolint:errcheck
	return h.handleSubscribe(session, req.StepName, req.EventTypes)
}

func (h *SDKDispatcher) handleUnsubscribeAction(session *SDKSession, msgBytes []byte) interface{} {
	var req struct {
		StepName string `json:"stepName"`
	}
	json.Unmarshal(msgBytes, &req) //nolint:errcheck
	if req.StepName == "" {
		return h.newErrorResponse(ActionUnsubscribe, "Step name is required", "")
	}
	return h.handleUnsubscribe(session, req.StepName)
}

func (h *SDKDispatcher) handleThreadEndAction(session *SDKSession, msgBytes []byte) interface{} {
	var req struct {
		ThreadID string `json:"threadId"`
		Status   string `json:"status"`
		Reason   string `json:"reason,omitempty"`
	}
	json.Unmarshal(msgBytes, &req) //nolint:errcheck
	return h.handleThreadEnd(session, req.ThreadID, req.Status, req.Reason)
}

func (h *SDKDispatcher) handleInviteParty(session *SDKSession, req *domain.InvitePartyCmd) interface{} {
	if req.Action != ActionInviteParty {
		return h.newErrorResponse(ActionInviteParty, "Invalid action", "")
	}
	session.mu.Lock()
	threadIDs := make([]string, len(session.threadIDs))
	copy(threadIDs, session.threadIDs)
	session.mu.Unlock()

	resp, err := h.threadService.HandleInviteParty(session.withTeamContext(session.ctx), req, session.ownerID, session.companyID, threadIDs)
	if err != nil {
		if strings.Contains(err.Error(), "thread_deleted") {
			return h.newErrorResponse(ActionInviteParty, err.Error(), "")
		}
		return h.newErrorResponse(ActionInviteParty, "Invite failed", err.Error())
	}
	return dtoInvitePartyResponseFromDomain(resp)
}

func (h *SDKDispatcher) handleJoinThread(session *SDKSession, req *domain.JoinThreadCmd) interface{} {
	if req.Action != ActionJoinThread {
		return h.newErrorResponse(ActionJoinThread, "Invalid action", "")
	}
	resp, err := h.threadService.HandleJoinThread(session.withTeamContext(session.ctx), req, session.ownerID, session.companyID)
	if err != nil {
		if errors.Is(err, service.ErrInviteRequired) {
			return dto.ErrorResponse{
				Action:  ActionJoinThread,
				Status:  StatusError,
				Code:    "invite_required",
				Message: "Joining another team's thread requires an invite token",
				Details: err.Error(),
			}
		}
		if strings.Contains(err.Error(), "thread_deleted") {
			return h.newErrorResponse(ActionJoinThread, err.Error(), "")
		}
		return h.newErrorResponse(ActionJoinThread, "Join failed", err.Error())
	}
	if resp.Status == StatusSuccess {
		session.mu.Lock()
		session.threadIDs = append(session.threadIDs, resp.ThreadID)
		session.mu.Unlock()
	}
	return dtoJoinThreadResponseFromDomain(resp)
}

func (h *SDKDispatcher) unsubscribeFromNotifications(session *SDKSession) {
	if h.notificationConsumer == nil {
		return
	}
	session.mu.Lock()
	threadIDs := session.threadIDs
	ownerID := session.ownerID
	session.mu.Unlock()

	for _, threadID := range threadIDs {
		if err := h.notificationConsumer.Unsubscribe(threadID, ownerID); err != nil {
			h.logger.Warn("failed to unsubscribe from thread notifications",
				zap.String("thread_id", threadID), zap.String("owner_id", ownerID), zap.Error(err))
		}
	}
}

func (h *SDKDispatcher) handleSubscribe(session *SDKSession, stepNameRaw string, eventTypes []string) interface{} {
	if stepNameRaw == "" {
		stepNameRaw = "global"
	}
	if h.notificationRouter == nil {
		return h.newErrorResponse(ActionSubscribe, "Notification router not available", "")
	}

	var rulebookName, stepName string
	if strings.Contains(stepNameRaw, "@") {
		parts := strings.SplitN(stepNameRaw, "@", 2)
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			return h.newErrorResponse(ActionSubscribe, "Invalid format. Use 'stepName' or 'rulebook@stepName'", "")
		}
		rulebookName, stepName = parts[0], parts[1]
	} else {
		stepName = stepNameRaw
	}

	if err := h.notificationRouter.HandleSubscribe(session.sessionID, stepName, rulebookName, eventTypes); err != nil {
		return h.newErrorResponse(ActionSubscribe, fmt.Sprintf("Failed to subscribe: %v", err), "")
	}
	return map[string]interface{}{"action": ActionSubscribe, "status": StatusSuccess, "message": fmt.Sprintf("Subscribed to %s", stepNameRaw)}
}

func (h *SDKDispatcher) handleUnsubscribe(session *SDKSession, stepNameRaw string) interface{} {
	if h.notificationRouter == nil {
		return h.newErrorResponse(ActionUnsubscribe, "Notification router not available", "")
	}
	var rulebookName, stepName string
	if strings.Contains(stepNameRaw, "@") {
		parts := strings.Split(stepNameRaw, "@")
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			return h.newErrorResponse(ActionUnsubscribe, "Invalid format. Use 'stepName' or 'rulebook@stepName'", "")
		}
		rulebookName, stepName = parts[0], parts[1]
	} else {
		stepName = stepNameRaw
	}
	if err := h.notificationRouter.HandleUnsubscribe(session.sessionID, stepName, rulebookName); err != nil {
		return h.newErrorResponse(ActionUnsubscribe, fmt.Sprintf("Failed to unsubscribe: %v", err), "")
	}
	return map[string]interface{}{"action": ActionUnsubscribe, "status": StatusSuccess, "message": fmt.Sprintf("Unsubscribed from %s", stepNameRaw)}
}

func (h *SDKDispatcher) handleNotificationAck(session *SDKSession, ackMsg *NotificationACKMessage) interface{} {
	if !session.isAuthenticated() {
		return h.newErrorResponse(ActionAckNotification, "Authentication required", "")
	}
	if h.notificationRouter == nil {
		return h.newErrorResponse(ActionAckNotification, "Notification router not available", "")
	}
	if ackMsg.AckToken != "" {
		if err := h.notificationRouter.HandleAck(ackMsg.AckToken); err != nil {
			return h.newErrorResponse(ActionAckNotification, err.Error(), "")
		}
	}
	return map[string]interface{}{
		"action":          ActionAckNotification,
		"status":          StatusSuccess,
		"notification_id": ackMsg.NotificationID,
	}
}

func (h *SDKDispatcher) handleThreadEnd(session *SDKSession, threadID, status, reason string) interface{} {
	if !session.isAuthenticated() {
		return h.newErrorResponse(ActionThreadEnd, "Authentication required", "")
	}
	if !session.canWrite() {
		return h.newErrorResponse(ActionThreadEnd, "Insufficient permissions: thread.write required", "")
	}
	if threadID == "" {
		return h.newErrorResponse(ActionThreadEnd, "Thread ID is required", "")
	}
	finalStatus := domain.ThreadStatusCancelled
	if status != "" {
		parsed, ok := domain.ParseThreadStatus(status)
		if !ok || !parsed.IsValidEndStatus(false) {
			return h.newErrorResponse(ActionThreadEnd, "Status must be 'cancelled' or 'completed'", "")
		}
		finalStatus = parsed
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ctx = session.withTeamContext(ctx)

	recordedAt := time.Now()
	if err := h.threadService.EndThread(ctx, threadID, session.ownerID, service.ActorServiceRuleEngine, finalStatus, reason, recordedAt); err != nil {
		return h.newErrorResponse(ActionThreadEnd, "Failed to end thread: "+err.Error(), "")
	}

	timestampField := "cancelledAt"
	if finalStatus == domain.ThreadStatusCompleted {
		timestampField = "completedAt"
	}

	return map[string]interface{}{
		"action":       ActionThreadEnd,
		"status":       StatusSuccess,
		"threadId":     threadID,
		"threadStatus": finalStatus.String(),
		timestampField: recordedAt.Format(time.RFC3339),
		"message":      "Thread " + finalStatus.String() + " successfully",
	}
}

// SendMessage writes a server-pushed message to the session's RPC transport.
// Production RPC transports meter their protobuf envelope inside WriteJSON.
func (s *SDKSession) SendMessage(message interface{}) error {
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	return s.conn.WriteJSON(message)
}
