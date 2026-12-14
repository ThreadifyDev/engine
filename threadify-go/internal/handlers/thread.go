package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	sharedauth "threadify-go/shared/auth"
	"threadify-go/shared/rbac"
	"threadify-go/shared/registry"
	"time"

	"go.uber.org/zap"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/gorilla/websocket"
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

	defaultWebSocketReadLimitBytes = int64(2 * 1024 * 1024) // 2MB safety cap before auth/plan resolution
	readLimitOverheadBytes         = int64(64 * 1024)       // JSON envelope overhead allowance
	defaultReadDeadlineSeconds     = 60                     // fallback if not set in config
	pingWriteTimeoutSeconds        = 5                      // write deadline for sending a ping frame
)

var upgrader websocket.Upgrader

type WebSocketHandler struct {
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
	websocketConfig      *config.WebSocketConfig
	logger               *zap.Logger
	lifecycleMu          sync.Mutex
	shuttingDown         bool
	activeHandlers       int
	connections          map[*websocket.Conn]struct{}
	shutdownDone         chan struct{}
}

type WSSession struct {
	conn          domain.WSConnection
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

func (s *WSSession) withTeamContext(ctx context.Context) context.Context {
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

func (s *WSSession) isAuthenticated() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ownerID != "" && s.companyID != ""
}

func (s *WSSession) canWrite() bool {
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

func recordSessionThread(session *WSSession, threadID string) {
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
func (h *WebSocketHandler) resolveRecordThread(ctx context.Context, session *WSSession, req *dto.RecordEventRequest) *dto.RecordEventResponse {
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

func NewWebSocketHandler(
	threadService domain.ThreadService,
	stepEventService domain.StepEventProcessor,
	invitationService domain.InvitationTokenService,
	notificationConsumer domain.NotificationConsumer,
	notificationRouter domain.NotificationRouter,
	planService domain.PlanService,
	websocketConfig *config.WebSocketConfig,
	logger *zap.Logger,
) *WebSocketHandler {
	upgrader = websocket.Upgrader{
		CheckOrigin:       sharedauth.BrowserOriginAllowed,
		HandshakeTimeout:  time.Duration(websocketConfig.HandshakeTimeoutSeconds) * time.Second,
		ReadBufferSize:    websocketConfig.ReadBufferSize,
		WriteBufferSize:   websocketConfig.WriteBufferSize,
		EnableCompression: true,
	}

	return &WebSocketHandler{
		threadService:        threadService,
		stepEventService:     stepEventService,
		invitationService:    invitationService,
		notificationConsumer: notificationConsumer,
		notificationRouter:   notificationRouter,
		planService:          planService,
		websocketConfig:      websocketConfig,
		logger:               logger,
	}
}

// enforceCredits verifies Registry license access for authenticated WebSocket actions.
func (s *WSSession) enforceCredits(planSvc domain.PlanService, action string) *dto.ErrorResponse {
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

func (h *WebSocketHandler) beginWSHandler() bool {
	h.lifecycleMu.Lock()
	defer h.lifecycleMu.Unlock()
	if h.shuttingDown {
		return false
	}
	h.activeHandlers++
	return true
}

func (h *WebSocketHandler) endWSHandler() {
	h.lifecycleMu.Lock()
	h.activeHandlers--
	if h.shuttingDown && h.activeHandlers == 0 {
		close(h.shutdownDone)
	}
	h.lifecycleMu.Unlock()
}

func (h *WebSocketHandler) registerWSConn(conn *websocket.Conn) bool {
	h.lifecycleMu.Lock()
	defer h.lifecycleMu.Unlock()
	if h.shuttingDown {
		return false
	}
	if h.connections == nil {
		h.connections = make(map[*websocket.Conn]struct{})
	}
	h.connections[conn] = struct{}{}
	return true
}

func (h *WebSocketHandler) unregisterWSConn(conn *websocket.Conn) {
	h.lifecycleMu.Lock()
	delete(h.connections, conn)
	h.lifecycleMu.Unlock()
}

func (h *WebSocketHandler) wsReadDeadline() time.Duration {
	deadlineSecs := h.websocketConfig.ReadDeadlineSeconds
	if deadlineSecs <= 0 {
		deadlineSecs = defaultReadDeadlineSeconds
	}
	return time.Duration(deadlineSecs) * time.Second
}

// startWSPinger sends a WebSocket ping frame at half the read-deadline interval
// to keep TCP connections alive through proxies and load balancers.
func startWSPinger(conn *websocket.Conn, session *WSSession, readDeadline time.Duration) func() {
	pingStop := make(chan struct{})
	pingDone := make(chan struct{})
	go func() {
		defer close(pingDone)
		ticker := time.NewTicker(readDeadline / 2)
		defer ticker.Stop()
		for {
			select {
			case <-pingStop:
				return
			case <-ticker.C:
				session.sendMu.Lock()
				writeDeadline := time.Now().Add(pingWriteTimeoutSeconds * time.Second)
				_ = conn.WriteControl(websocket.PingMessage, nil, writeDeadline)
				session.sendMu.Unlock()
			}
		}
	}()
	return func() {
		close(pingStop)
		// Unblock a pending control-frame write before waiting for the pinger.
		_ = conn.Close()
		<-pingDone
	}
}

func (h *WebSocketHandler) HandleWebSocket(c *gin.Context) {
	if !h.beginWSHandler() {
		c.AbortWithStatus(http.StatusServiceUnavailable)
		return
	}
	defer h.endWSHandler()

	conn, err := upgrader.Upgrade(c.Writer, c.Request, nil)
	if err != nil {
		h.logger.Error("websocket upgrade error", zap.Error(err))
		return
	}
	defer conn.Close()
	if !h.registerWSConn(conn) {
		return
	}
	defer h.unregisterWSConn(conn)

	conn.SetReadLimit(defaultWebSocketReadLimitBytes)
	readDeadline := h.wsReadDeadline()
	// Reset read deadline whenever a pong arrives so the pinger keeps the
	// connection alive through proxies and load balancers.
	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(readDeadline))
	})

	sessionCtx, cancelSession := context.WithCancel(c.Request.Context())
	session := &WSSession{
		conn:          conn,
		sessionID:     uuid.New().String(),
		ctx:           sessionCtx,
		browserOrigin: c.Request.Header.Get("Origin"),
	}

	waits := newSocketWaits(h)
	var stopWaitsOnce sync.Once
	stopWaits := func() { stopWaitsOnce.Do(func() { cancelSession(); _ = conn.Close(); waits.stop() }) }
	defer stopWaits()

	stopPinger := startWSPinger(conn, session, readDeadline)
	defer stopPinger()

	h.serveWSLoop(conn, session, waits, readDeadline)
	stopWaits()
	h.disconnectWSSession(session)
}

func (h *WebSocketHandler) serveWSLoop(conn *websocket.Conn, session *WSSession, waits *socketWaits, readDeadline time.Duration) {
	for {
		conn.SetReadDeadline(time.Now().Add(readDeadline))
		messageType, msgBytes, err := conn.ReadMessage()
		receivedAt := time.Now()
		if err != nil {
			return
		}
		if err := registry.Default().CheckBatch(session.ctx,
			registry.Usage{Metric: registry.InputRequests, Count: 1},
			registry.Usage{Metric: registry.InputBytes, Count: int64(len(msgBytes))}); err != nil {
			session.closeForRegistryError(err)
			return
		}
		if messageType != websocket.TextMessage {
			continue
		}
		if !h.handleWSFrame(session, waits, msgBytes, receivedAt) {
			return
		}
	}
}

func (h *WebSocketHandler) handleWSFrame(session *WSSession, waits *socketWaits, msgBytes []byte, receivedAt time.Time) bool {
	var msg map[string]interface{}
	if err := json.Unmarshal(msgBytes, &msg); err != nil {
		return session.SendMessage(h.newErrorResponse("error", "Invalid JSON payload", err.Error())) == nil
	}

	action, _ := msg["action"].(string)
	if handled, keepGoing := h.handleWSBrowserFrame(session, action, msg, msgBytes); handled {
		return keepGoing
	}
	if action == "cancelWait" {
		target, _ := msg["targetRequestId"].(string)
		waits.cancel(target)
		return session.SendMessage(correlatedResponse(map[string]interface{}{"action": "cancelWait", "status": "success"}, msg)) == nil
	}
	if action == ActionConnect {
		waits.cancelAll()
	}
	return h.dispatchWSFrameAction(session, waits, action, msg, msgBytes, receivedAt)
}

func (h *WebSocketHandler) handleWSBrowserFrame(session *WSSession, action string, msg map[string]interface{}, raw []byte) (handled bool, keepGoing bool) {
	if session.browserToken == "" {
		return false, true
	}
	if action == "renewBrowserToken" {
		return true, h.renewWSBrowserToken(session, action, msg)
	}
	if action == ActionConnect {
		return true, session.SendMessage(h.newErrorResponse(action, "Already connected", "")) == nil
	}
	// Match the action DTO's JSON decoding, including case-insensitive field
	// names, so the grant always covers the exact target the handler will use.
	var target struct {
		ThreadID  string `json:"threadId"`
		ThreadKey string `json:"threadKey"`
	}
	if err := json.Unmarshal(raw, &target); err != nil {
		return true, session.SendMessage(correlatedResponse(h.newErrorResponse(action, "Invalid thread target", ""), msg)) == nil
	}
	capability, authErr := sharedauth.VerifyBrowserCapability(session.ctx, session.browserToken, session.browserOrigin)
	session.mu.Lock()
	created := slices.Clone(session.threadIDs)
	session.mu.Unlock()
	if authErr != nil || !capability.Allows(action, target.ThreadID, target.ThreadKey, created) {
		return true, session.SendMessage(correlatedResponse(h.newErrorResponse(action, "Browser grant denied or expired", ""), msg)) == nil
	}
	return false, true
}

func (h *WebSocketHandler) renewWSBrowserToken(session *WSSession, action string, msg map[string]interface{}) bool {
	token, _ := msg["browserToken"].(string)
	capability, authErr := sharedauth.VerifyBrowserCapability(session.ctx, token, session.browserOrigin)
	if authErr != nil || capability.OwnerID != session.ownerID || capability.CompanyID != session.companyID {
		return session.SendMessage(correlatedResponse(h.newErrorResponse(action, "Browser grant denied", ""), msg)) == nil
	}
	session.browserToken = token
	return session.SendMessage(correlatedResponse(map[string]any{"action": action, "status": StatusSuccess}, msg)) == nil
}

func (h *WebSocketHandler) dispatchWSFrameAction(session *WSSession, waits *socketWaits, action string, msg map[string]interface{}, msgBytes []byte, receivedAt time.Time) bool {
	slot, waitErr := h.beginSocketWait(session.withTeamContext(session.ctx), action, msg, msgBytes, waits, receivedAt)
	if waitErr != nil {
		return session.SendMessage(correlatedResponse(h.newErrorResponse(action, waitErr.Error(), ""), msg)) == nil
	}
	requestCtx := session.ctx
	if slot != nil {
		requestCtx = slot.ctx
	}
	response := h.handleMessageContext(action, msg, msgBytes, session, requestCtx)
	if slot != nil {
		if h.deferSocketResponse(action, msgBytes, msg, response, session, slot) {
			return true
		}
		slot.finish()
	}
	if err := session.SendMessage(correlatedResponse(response, msg)); err != nil {
		return false
	}
	h.drainAppJobsIfRegistered(action, response, session.sessionID)
	return action != ActionCloseConnection
}

func (h *WebSocketHandler) drainAppJobsIfRegistered(action string, response interface{}, sessionID string) {
	if action != ActionRegisterJobs || h.jobService == nil {
		return
	}
	if m, ok := response.(map[string]interface{}); ok && m["status"] == StatusSuccess {
		h.jobService.DrainAppJobsForSession(sessionID)
	}
}

func (h *WebSocketHandler) disconnectWSSession(session *WSSession) {
	if h.jobService != nil {
		h.jobService.HandleAppWorkerDisconnect(context.Background(), session.sessionID)
	}
	if session.ownerID == "" {
		return
	}
	if session.browserToken == "" {
		h.sessions.Delete(session.ownerID)
	}
	h.threadService.HandleClose(session.ownerID)
	h.unsubscribeFromNotifications(session)

	if h.notificationRouter != nil {
		if err := h.notificationRouter.HandleDisconnect(session.sessionID); err != nil {
			h.logger.Warn("failed to disconnect notification session",
				zap.String("session_id", session.sessionID), zap.Error(err))
		}
	}
}

// Shutdown rejects new upgrades, closes every upgraded connection (including
// connections that never authenticated), and waits for handlers and pingers.
// HTTP server shutdown alone does not wait for hijacked WebSocket connections.
func (h *WebSocketHandler) Shutdown(ctx context.Context) error {
	h.lifecycleMu.Lock()
	if !h.shuttingDown {
		h.shuttingDown = true
		h.shutdownDone = make(chan struct{})
		if h.activeHandlers == 0 {
			close(h.shutdownDone)
		}
	}
	done := h.shutdownDone
	connections := make([]*websocket.Conn, 0, len(h.connections))
	for conn := range h.connections {
		connections = append(connections, conn)
	}
	h.lifecycleMu.Unlock()
	for _, conn := range connections {
		_ = conn.Close()
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (h *WebSocketHandler) newErrorResponse(action, message, details string) dto.ErrorResponse {
	return dto.ErrorResponse{
		Action:  action,
		Status:  StatusError,
		Message: message,
		Details: details,
	}
}

func (h *WebSocketHandler) handleMessage(action string, msg map[string]interface{}, msgBytes []byte, session *WSSession) interface{} {
	return h.handleMessageContext(action, msg, msgBytes, session, session.ctx)
}
type wsActionFunc func(h *WebSocketHandler, ctx context.Context, action string, msgBytes []byte, session *WSSession) interface{}

var wsActionDispatch = map[string]wsActionFunc{
	ActionConnect:           func(h *WebSocketHandler, ctx context.Context, _ string, b []byte, s *WSSession) interface{} { return h.handleConnectAction(ctx, s, b) },
	ActionStartThread:       (*WebSocketHandler).handleStartThreadAction,
	"thread":                (*WebSocketHandler).handleStartThreadAction,
	domain.WaitActionCan:     (*WebSocketHandler).handleWaitAction,
	domain.WaitActionWaitFor: (*WebSocketHandler).handleWaitAction,
	ActionRecordThreadEvent: func(h *WebSocketHandler, ctx context.Context, _ string, b []byte, s *WSSession) interface{} { return h.handleRecordEventAction(ctx, s, b) },
	ActionAddRefs:           func(h *WebSocketHandler, ctx context.Context, _ string, b []byte, s *WSSession) interface{} { return h.handleAddRefsAction(ctx, s, b) },
	ActionCloseConnection:   func(_ *WebSocketHandler, _ context.Context, _ string, _ []byte, _ *WSSession) interface{} {
		return &dto.CloseConnectionResponse{Action: ActionCloseConnection, Status: StatusSuccess, Message: "Connection will be closed"}
	},
	ActionInviteParty:     func(h *WebSocketHandler, _ context.Context, _ string, b []byte, s *WSSession) interface{} { return h.handleInvitePartyAction(s, b) },
	ActionJoinThread:      func(h *WebSocketHandler, _ context.Context, _ string, b []byte, s *WSSession) interface{} { return h.handleJoinThreadAction(s, b) },
	ActionAckNotification: func(h *WebSocketHandler, _ context.Context, _ string, b []byte, s *WSSession) interface{} { return h.handleAckNotificationAction(s, b) },
	ActionSubscribe:       func(h *WebSocketHandler, _ context.Context, _ string, b []byte, s *WSSession) interface{} { return h.handleSubscribeAction(s, b) },
	ActionUnsubscribe:     func(h *WebSocketHandler, _ context.Context, _ string, b []byte, s *WSSession) interface{} { return h.handleUnsubscribeAction(s, b) },
	ActionHeartbeat:       func(_ *WebSocketHandler, _ context.Context, _ string, _ []byte, _ *WSSession) interface{} {
		return map[string]interface{}{"action": ActionHeartbeat, "status": StatusSuccess}
	},
	ActionCloseThread:  func(h *WebSocketHandler, _ context.Context, _ string, b []byte, s *WSSession) interface{} { return h.handleThreadEndAction(s, b) },
	ActionThreadEnd:    func(h *WebSocketHandler, _ context.Context, _ string, b []byte, s *WSSession) interface{} { return h.handleThreadEndAction(s, b) },
	ActionRegisterJobs: func(h *WebSocketHandler, ctx context.Context, _ string, b []byte, s *WSSession) interface{} { return h.handleRegisterJobs(ctx, s, b) },
	ActionJobHeartbeat: func(h *WebSocketHandler, ctx context.Context, _ string, b []byte, s *WSSession) interface{} { return h.handleJobHeartbeat(ctx, s, b) },
	ActionJobStepLoad:  func(h *WebSocketHandler, ctx context.Context, _ string, b []byte, s *WSSession) interface{} { return h.handleJobStepLoad(ctx, s, b) },
	ActionJobStepSave:  func(h *WebSocketHandler, ctx context.Context, _ string, b []byte, s *WSSession) interface{} { return h.handleJobStepSave(ctx, s, b) },
	ActionJobComplete:  func(h *WebSocketHandler, ctx context.Context, _ string, b []byte, s *WSSession) interface{} { return h.handleJobComplete(ctx, s, b) },
	ActionJobFail:      func(h *WebSocketHandler, ctx context.Context, _ string, b []byte, s *WSSession) interface{} { return h.handleJobFail(ctx, s, b) },
	ActionJobRelease:   func(h *WebSocketHandler, ctx context.Context, _ string, b []byte, s *WSSession) interface{} { return h.handleJobRelease(ctx, s, b) },
}

func (h *WebSocketHandler) handleMessageContext(action string, msg map[string]interface{}, msgBytes []byte, session *WSSession, ctx context.Context) interface{} {
	wsStart := perf.Now()
	defer func() {
		duration := perf.Since(wsStart)
		metrics.RequestDuration.WithLabelValues(action).Observe(duration.Seconds())
	}()

	if errResp := session.enforceCredits(h.planService, action); errResp != nil {
		return *errResp
	}
	if action != ActionConnect {
		ctx = session.withTeamContext(ctx)
	}
	fn, ok := wsActionDispatch[action]
	if !ok {
		return h.newErrorResponse(action, "Unknown action: "+action, "")
	}
	return fn(h, ctx, action, msgBytes, session)
}

func (h *WebSocketHandler) handleConnectAction(ctx context.Context, session *WSSession, msgBytes []byte) interface{} {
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

func (h *WebSocketHandler) connectWithBrowserToken(ctx context.Context, session *WSSession, req *dto.ConnectRequest) (*domain.ConnectResponse, interface{}) {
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

func (h *WebSocketHandler) bindConnectedSession(ctx context.Context, session *WSSession, req *dto.ConnectRequest, resp *domain.ConnectResponse) {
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
	if maxInFlight < 1 || maxInFlight > h.websocketConfig.MaxInFlightMax {
		maxInFlight = h.websocketConfig.MaxInFlightDefault
	}
	if err := h.notificationRouter.HandleConnect(session.sessionID, resp.OwnerID, maxInFlight, session.conn, &session.sendMu); err != nil {
		perf.LogStructured("WebSocket NATS_SETUP_FAILED", zap.String("session", session.sessionID), zap.Error(err))
	} else if len(req.SubscribedEvents) > 0 {
		h.handleSubscribe(session, "global", req.SubscribedEvents)
	}
}

func (h *WebSocketHandler) handleStartThreadAction(ctx context.Context, action string, msgBytes []byte, session *WSSession) interface{} {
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

func (h *WebSocketHandler) handleWaitAction(ctx context.Context, action string, msgBytes []byte, session *WSSession) interface{} {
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

func (h *WebSocketHandler) handleRecordEventAction(ctx context.Context, session *WSSession, msgBytes []byte) interface{} {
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

func (h *WebSocketHandler) handleAddRefsAction(ctx context.Context, session *WSSession, msgBytes []byte) interface{} {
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

func (h *WebSocketHandler) handleInvitePartyAction(session *WSSession, msgBytes []byte) interface{} {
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

func (h *WebSocketHandler) handleJoinThreadAction(session *WSSession, msgBytes []byte) interface{} {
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

func (h *WebSocketHandler) handleAckNotificationAction(session *WSSession, msgBytes []byte) interface{} {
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

func (h *WebSocketHandler) handleSubscribeAction(session *WSSession, msgBytes []byte) interface{} {
	var req struct {
		StepName   string   `json:"stepName"`
		EventTypes []string `json:"eventTypes"`
	}
	json.Unmarshal(msgBytes, &req) //nolint:errcheck
	return h.handleSubscribe(session, req.StepName, req.EventTypes)
}

func (h *WebSocketHandler) handleUnsubscribeAction(session *WSSession, msgBytes []byte) interface{} {
	var req struct {
		StepName string `json:"stepName"`
	}
	json.Unmarshal(msgBytes, &req) //nolint:errcheck
	if req.StepName == "" {
		return h.newErrorResponse(ActionUnsubscribe, "Step name is required", "")
	}
	return h.handleUnsubscribe(session, req.StepName)
}

func (h *WebSocketHandler) handleThreadEndAction(session *WSSession, msgBytes []byte) interface{} {
	var req struct {
		ThreadID string `json:"threadId"`
		Status   string `json:"status"`
		Reason   string `json:"reason,omitempty"`
	}
	json.Unmarshal(msgBytes, &req) //nolint:errcheck
	return h.handleThreadEnd(session, req.ThreadID, req.Status, req.Reason)
}

func (h *WebSocketHandler) handleInviteParty(session *WSSession, req *domain.InvitePartyCmd) interface{} {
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

func (h *WebSocketHandler) handleJoinThread(session *WSSession, req *domain.JoinThreadCmd) interface{} {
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

func (h *WebSocketHandler) unsubscribeFromNotifications(session *WSSession) {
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

func (h *WebSocketHandler) handleSubscribe(session *WSSession, stepNameRaw string, eventTypes []string) interface{} {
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

func (h *WebSocketHandler) handleUnsubscribe(session *WSSession, stepNameRaw string) interface{} {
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

func (h *WebSocketHandler) handleNotificationAck(session *WSSession, ackMsg *NotificationACKMessage) interface{} {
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

func (h *WebSocketHandler) handleThreadEnd(session *WSSession, threadID, status, reason string) interface{} {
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

// closeForRegistryError sends a bounded transport close without leaking an
// application payload past quota. WriteControl is safe alongside other writes.
// Clients must not retry mutations automatically: output denial can follow a
// successful mutation whose acknowledgement could not be delivered.
func (s *WSSession) closeForRegistryError(err error) {
	code, reason := websocket.CloseTryAgainLater, "accounting_unavailable"
	switch {
	case errors.Is(err, registry.ErrLimit):
		code, reason = websocket.ClosePolicyViolation, "registry_allowance_exceeded"
	case errors.Is(err, registry.ErrUnverified):
		code, reason = websocket.ClosePolicyViolation, "license_unavailable"
	}
	// Real sockets support transport controls; lightweight service mocks only
	// implement application writes.
	if conn, ok := s.conn.(interface {
		WriteControl(int, []byte, time.Time) error
	}); ok {
		_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, reason), time.Now().Add(time.Second))
	}
}

// SendMessage reserves licensed output before sending application bytes.
func (s *WSSession) SendMessage(message interface{}) error {
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	// RPC transports meter their protobuf envelope rather than the compatibility
	// JSON representation used by domain handlers.
	if writer, ok := s.conn.(interface{ WriteMeteredJSON(any) error }); ok {
		return writer.WriteMeteredJSON(message)
	}
	data, err := json.Marshal(message)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := registry.Default().CheckBatch(ctx,
		registry.Usage{Metric: registry.OutputMessages, Count: 1},
		registry.Usage{Metric: registry.OutputBytes, Count: int64(len(data) + 1)}); err != nil {
		s.closeForRegistryError(err)
		return err
	}
	return s.conn.WriteJSON(message)
}
