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
	"sync/atomic"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
	sharedauth "threadify-go/shared/auth"
	"threadify-go/shared/registry"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/metrics"
	"github.com/threadify/engine/internal/sdkpb"
)

const SDKRPCPath = "/threadify.v1.ThreadifyService/"
const rpcSessionHeader = "X-Threadify-Session"
const rpcSessionLimit = 4096
const rpcDeliveryBuffer = 64

type rpcDeadlineKey struct{}

// SDKRPCHandler exposes the same domain operations through native gRPC and
// gRPC-Web. Connect owns protocol framing; only the compatibility boundary to
// existing domain handlers uses JSON. Session identifiers are bearer secrets.
// A session is deliberately local to one Engine: callers must retain backend
// affinity and explicitly establish a new session after a disconnect.
type SDKRPCHandler struct {
	dispatcher    *SDKDispatcher
	mux           *http.ServeMux
	mu            sync.Mutex
	sessions      map[string]*rpcSession
	stopping      bool
	ctx           context.Context
	cancel        context.CancelFunc
	reaped        chan struct{}
	calls         sync.WaitGroup
	idleTimeout   time.Duration
	verifyBrowser func(context.Context, string, string) (*sharedauth.BrowserCapability, error)
	originAllowed func(*http.Request) bool
	meter         func(context.Context, ...registry.Usage) error
}

type rpcSession struct {
	handler   *SDKRPCHandler
	session   *SDKSession
	id        string
	ctx       context.Context
	cancel    context.CancelFunc
	opMu      sync.Mutex
	closeOnce sync.Once
	waits     *socketWaits
	pushes    chan *sdkpb.OperationResponse
	watching  atomic.Bool
	touched   atomic.Int64
}

func NewSDKRPCHandler(dispatcher *SDKDispatcher) *SDKRPCHandler {
	ctx, cancel := context.WithCancel(context.Background())
	h := &SDKRPCHandler{
		dispatcher: dispatcher, mux: http.NewServeMux(), sessions: make(map[string]*rpcSession),
		ctx: ctx, cancel: cancel, reaped: make(chan struct{}), idleTimeout: time.Minute,
		verifyBrowser: sharedauth.VerifyBrowserCapability,
		originAllowed: sharedauth.BrowserOriginAllowed,
		meter: func(ctx context.Context, usage ...registry.Usage) error {
			return registry.Default().CheckBatch(ctx, usage...)
		},
	}
	if dispatcher.sdkConfig != nil && dispatcher.sdkConfig.ReadDeadlineSeconds > 0 {
		h.idleTimeout = time.Duration(dispatcher.sdkConfig.ReadDeadlineSeconds) * time.Second
	}
	mountSDKRPC[sdkpb.ConnectRequest](h, "Connect", ActionConnect)
	mountSDKRPC[sdkpb.EmptyRequest](h, "CloseConnection", ActionCloseConnection)
	mountSDKRPC[sdkpb.EmptyRequest](h, "Heartbeat", ActionHeartbeat)
	mountSDKRPC[sdkpb.RenewBrowserTokenRequest](h, "RenewBrowserToken", "renewBrowserToken")
	mountSDKRPC[sdkpb.StartThreadRequest](h, "StartThread", ActionStartThread)
	mountSDKRPC[sdkpb.RecordThreadEventRequest](h, "RecordThreadEvent", ActionRecordThreadEvent)
	mountSDKRPC[sdkpb.WaitRequest](h, "Can", domain.WaitActionCan)
	mountSDKRPC[sdkpb.WaitRequest](h, "WaitFor", domain.WaitActionWaitFor)
	mountSDKRPC[sdkpb.AddRefsRequest](h, "AddRefs", ActionAddRefs)
	mountSDKRPC[sdkpb.CloseThreadRequest](h, "CloseThread", ActionCloseThread)
	mountSDKRPC[sdkpb.InvitePartyRequest](h, "InviteParty", ActionInviteParty)
	mountSDKRPC[sdkpb.JoinThreadRequest](h, "JoinThread", ActionJoinThread)
	mountSDKRPC[sdkpb.SubscribeRequest](h, "Subscribe", ActionSubscribe)
	mountSDKRPC[sdkpb.SubscribeRequest](h, "Unsubscribe", ActionUnsubscribe)
	mountSDKRPC[sdkpb.AcknowledgeNotificationRequest](h, "AcknowledgeNotification", ActionAckNotification)
	mountSDKRPC[sdkpb.RegisterJobsRequest](h, "RegisterJobs", ActionRegisterJobs)
	mountSDKRPC[sdkpb.JobLeaseRequest](h, "JobHeartbeat", ActionJobHeartbeat)
	mountSDKRPC[sdkpb.JobStepRequest](h, "JobStepLoad", ActionJobStepLoad)
	mountSDKRPC[sdkpb.JobStepSaveRequest](h, "JobStepSave", ActionJobStepSave)
	mountSDKRPC[sdkpb.JobCompleteRequest](h, "JobComplete", ActionJobComplete)
	mountSDKRPC[sdkpb.JobFailRequest](h, "JobFail", ActionJobFail)
	mountSDKRPC[sdkpb.JobReleaseRequest](h, "JobRelease", ActionJobRelease)
	h.mux.Handle(SDKRPCPath+"Watch", connect.NewServerStreamHandler(SDKRPCPath+"Watch", h.watch,
		connect.WithReadMaxBytes(int(defaultSDKMessageLimitBytes)), connect.WithSendMaxBytes(int(defaultSDKMessageLimitBytes))))
	go h.reap()
	return h
}

func mountSDKRPC[T any](h *SDKRPCHandler, method, action string) {
	path := SDKRPCPath + method
	h.mux.Handle(path, connect.NewUnaryHandler(path,
		func(ctx context.Context, req *connect.Request[T]) (*connect.Response[sdkpb.OperationResponse], error) {
			// Long waits may clear the ordinary HTTP timeout, but sending their
			// final result must still be bounded when a client stops reading.
			defer func() { setRPCWriteDeadline(ctx, time.Now().Add(5*time.Second)) }()
			message, ok := any(req.Msg).(proto.Message)
			if !ok {
				return nil, connect.NewError(connect.CodeInternal, errors.New("invalid RPC message"))
			}
			response, err := h.call(ctx, req.Header(), message, action)
			if err != nil {
				return nil, err
			}
			return connect.NewResponse(response), nil
		}, connect.WithReadMaxBytes(int(defaultSDKMessageLimitBytes)), connect.WithSendMaxBytes(int(defaultSDKMessageLimitBytes))))
}

// Wrap runs before dashboard cookie/CSRF middleware. RPC authorization comes
// exclusively from service credentials or scoped browser grants, never cookies.
func (h *SDKRPCHandler) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, SDKRPCPath) {
			next.ServeHTTP(w, r)
			return
		}
		origin := r.Header.Get("Origin")
		if origin != "" {
			w.Header().Add("Vary", "Origin")
			if !h.originAllowed(r) {
				http.Error(w, "Browser origin denied", http.StatusForbidden)
				return
			}
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Expose-Headers", "Grpc-Status, Grpc-Message, Grpc-Status-Details-Bin")
		}
		if r.Method == http.MethodOptions {
			if origin == "" || r.Header.Get("Access-Control-Request-Method") != http.MethodPost {
				http.Error(w, "Invalid RPC preflight", http.StatusForbidden)
				return
			}
			const allowed = "content-type,x-grpc-web,x-user-agent,grpc-timeout,x-threadify-session,grpc-encoding,grpc-accept-encoding,connect-protocol-version,connect-timeout-ms"
			for _, header := range strings.Split(r.Header.Get("Access-Control-Request-Headers"), ",") {
				if !slices.Contains(strings.Split(allowed, ","), strings.ToLower(strings.TrimSpace(header))) {
					http.Error(w, "RPC header denied", http.StatusForbidden)
					return
				}
			}
			w.Header().Set("Access-Control-Allow-Methods", "POST")
			w.Header().Set("Access-Control-Allow-Headers", allowed)
			w.Header().Set("Access-Control-Max-Age", "600")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		// The normal HTTP write timeout remains active until authentication.
		// Long-running unary waits and Watch use their own RPC contexts.
		ctx := context.WithValue(r.Context(), rpcDeadlineKey{}, func(deadline time.Time) {
			_ = http.NewResponseController(w).SetWriteDeadline(deadline)
		})
		h.mux.ServeHTTP(w, r.WithContext(ctx))
	})
}

func allowRPCWait(ctx context.Context) {
	setRPCWriteDeadline(ctx, time.Time{})
}

func setRPCWriteDeadline(ctx context.Context, deadline time.Time) {
	if set, ok := ctx.Value(rpcDeadlineKey{}).(func(time.Time)); ok {
		set(deadline)
	}
}

func (h *SDKRPCHandler) begin() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.stopping {
		return connect.NewError(connect.CodeUnavailable, errors.New("Engine is shutting down"))
	}
	h.calls.Add(1)
	return nil
}

func needsSyntheticWaitID(action string, msg map[string]any) bool {
	await, _ := msg["await"].(bool)
	reportWait, _ := msg["waitFor"].(bool)
	cancelWait, _ := msg["cancel"].(bool)
	isWaitAction := action == domain.WaitActionCan || action == domain.WaitActionWaitFor
	return (await && !cancelWait && isWaitAction) || (reportWait && action == ActionRecordThreadEvent)
}

func decodeRPCActionMessage(request proto.Message, action string) (map[string]any, []byte, map[string]any, error) {
	raw, err := protojson.Marshal(request)
	if err != nil {
		return nil, nil, nil, connect.NewError(connect.CodeInvalidArgument, errors.New("invalid request"))
	}
	var msg map[string]any
	if err := json.Unmarshal(raw, &msg); err != nil {
		return nil, nil, nil, connect.NewError(connect.CodeInvalidArgument, errors.New("invalid request"))
	}
	msg["action"] = action
	// Protobuf maps have no presence: an explicitly empty SDK context is
	// omitted on the wire. The shared JSON handler distinguishes {} from null,
	// so restore the valid empty map before validating a step report.
	if action == ActionRecordThreadEvent && msg["context"] == nil {
		msg["context"] = map[string]any{}
	}
	requestID, _ := msg["requestId"].(string)
	var correlation map[string]any
	if requestID != "" {
		correlation = map[string]any{"requestId": requestID}
	} else if needsSyntheticWaitID(action, msg) {
		// Existing wait bookkeeping needs an internal ID. Native RPC callers do
		// not need to supply one, and an invented ID must never escape into a
		// legacy SDK dispatcher that would discard an unknown correlated reply.
		msg["requestId"] = uuid.NewString()
	}
	encoded, _ := json.Marshal(msg)
	return msg, encoded, correlation, nil
}

func (h *SDKRPCHandler) call(ctx context.Context, headers http.Header, request proto.Message, action string) (*sdkpb.OperationResponse, error) {
	receivedAt := time.Now()
	if err := h.begin(); err != nil {
		return nil, err
	}
	defer h.calls.Done()
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(h.ctx, cancel)
	defer func() { stop(); cancel() }()
	if err := h.meter(ctx, registry.Usage{Metric: registry.InputRequests, Count: 1},
		registry.Usage{Metric: registry.InputBytes, Count: int64(proto.Size(request) + 5)}); err != nil {
		return nil, rpcQuotaError(err)
	}
	msg, raw, correlation, err := decodeRPCActionMessage(request, action)
	if err != nil {
		return nil, err
	}
	if action == ActionConnect {
		return h.connect(ctx, headers, msg, raw)
	}
	session, err := h.findSession(headers)
	if err != nil {
		return nil, err
	}
	stopSession := context.AfterFunc(session.ctx, cancel)
	defer stopSession()
	return h.callSession(ctx, session, headers, action, msg, raw, correlation, receivedAt)
}

func (h *SDKRPCHandler) callSession(
	ctx context.Context,
	session *rpcSession,
	headers http.Header,
	action string,
	msg map[string]any,
	raw []byte,
	correlation map[string]any,
	receivedAt time.Time,
) (*sdkpb.OperationResponse, error) {
	result, slot, immediate, err := h.dispatchSessionAction(ctx, session, headers, action, msg, raw, correlation, receivedAt)
	if err != nil || immediate != nil {
		return immediate, err
	}
	if slot != nil {
		defer slot.finish()
		result = h.await(slot.ctx, session, action, raw, result)
		// Session shutdown can cancel the wait before AfterFunc cancels the RPC.
		// A wait deadline still returns its normal timed_out decision.
		if err := slot.ctx.Err(); err == context.Canceled {
			return nil, rpcContextError(err)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, rpcContextError(err)
	}
	return h.finalizeSessionResponse(ctx, session, action, result, correlation)
}

func (h *SDKRPCHandler) dispatchSessionAction(
	ctx context.Context,
	session *rpcSession,
	headers http.Header,
	action string,
	msg map[string]any,
	raw []byte,
	correlation map[string]any,
	receivedAt time.Time,
) (any, *pendingSocketWait, *sdkpb.OperationResponse, error) {
	session.opMu.Lock()
	defer session.opMu.Unlock()
	if err := session.ctx.Err(); err != nil {
		return nil, nil, nil, connect.NewError(connect.CodeUnauthenticated, errors.New("RPC session closed"))
	}
	session.touched.Store(time.Now().UnixNano())
	if err := h.authorizeBrowser(ctx, session, headers, action, msg); err != nil {
		return nil, nil, nil, err
	}
	allowRPCWait(ctx)
	if action == "renewBrowserToken" {
		resp, err := h.response(ctx, correlatedResponse(map[string]any{"action": action, "status": StatusSuccess}, correlation), "")
		return nil, nil, resp, err
	}
	if action == ActionRegisterJobs && !session.watching.Load() {
		return nil, nil, nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("open Watch before registering app jobs"))
	}
	slot, err := h.dispatcher.beginSocketWait(session.session.withTeamContext(ctx), action, msg, raw, session.waits, receivedAt)
	if err != nil {
		return nil, nil, nil, connect.NewError(connect.CodeResourceExhausted, err)
	}
	requestCtx := ctx
	if slot != nil {
		requestCtx = slot.ctx
	}
	result := h.dispatcher.handleMessageContext(action, msg, raw, session.session, requestCtx)
	return result, slot, nil, nil
}

func (h *SDKRPCHandler) finalizeSessionResponse(
	ctx context.Context,
	session *rpcSession,
	action string,
	result any,
	correlation map[string]any,
) (*sdkpb.OperationResponse, error) {
	response, err := h.response(ctx, correlatedResponse(result, correlation), "")
	if action == ActionRegisterJobs && h.dispatcher.jobService != nil && response != nil && response.Status == StatusSuccess {
		h.dispatcher.jobService.DrainAppJobsForSession(session.session.sessionID)
	}
	if action == ActionCloseConnection {
		h.closeSession(session)
	}
	return response, err
}

func validateConnectAuth(msg map[string]any, origin string) error {
	apiKey, _ := msg["apiKey"].(string)
	grant, _ := msg["browserToken"].(string)
	if (apiKey == "") == (grant == "") || (origin != "" && grant == "") || (grant != "" && origin == "") {
		return connect.NewError(connect.CodeUnauthenticated, errors.New("provide a service API key, or a browser grant with its allowed Origin"))
	}
	return nil
}

func (h *SDKRPCHandler) reserveSession(origin string) (*rpcSession, error) {
	sessionCtx, cancel := context.WithCancel(h.ctx)
	session := &rpcSession{handler: h, id: uuid.NewString() + uuid.NewString(), ctx: sessionCtx, cancel: cancel,
		pushes: make(chan *sdkpb.OperationResponse, rpcDeliveryBuffer), waits: newSocketWaits(h.dispatcher)}
	session.session = &SDKSession{conn: session, sessionID: uuid.NewString(), ctx: sessionCtx, browserOrigin: origin}
	session.touched.Store(time.Now().UnixNano())
	// Reserve capacity before authenticating to keep concurrent Connect bounded.
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.stopping || len(h.sessions) >= rpcSessionLimit {
		cancel()
		return nil, connect.NewError(connect.CodeResourceExhausted, errors.New("Engine RPC session capacity unavailable"))
	}
	h.sessions[session.id] = session
	metrics.ActiveConnections.Inc()
	return session, nil
}

func (h *SDKRPCHandler) connect(ctx context.Context, headers http.Header, msg map[string]any, raw []byte) (*sdkpb.OperationResponse, error) {
	origin := headers.Get("Origin")
	if err := validateConnectAuth(msg, origin); err != nil {
		return nil, err
	}
	session, err := h.reserveSession(origin)
	if err != nil {
		return nil, err
	}
	session.opMu.Lock()
	result := h.dispatcher.handleMessageContext(ActionConnect, msg, raw, session.session, ctx)
	session.opMu.Unlock()
	if !session.session.isAuthenticated() {
		h.closeSession(session)
		return h.response(ctx, correlatedResponse(result, msg), "")
	}
	if ctx.Err() != nil || session.ctx.Err() != nil {
		h.closeSession(session)
		return nil, rpcContextError(context.Canceled)
	}
	allowRPCWait(ctx)
	response, err := h.response(ctx, correlatedResponse(result, msg), session.id)
	if err != nil {
		h.closeSession(session)
	}
	return response, err
}

func (h *SDKRPCHandler) findSession(headers http.Header) (*rpcSession, error) {
	id := headers.Get(rpcSessionHeader)
	h.mu.Lock()
	session := h.sessions[id]
	h.mu.Unlock()
	if session == nil || session.ctx.Err() != nil {
		return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("RPC session missing or expired; route all calls to the Engine instance that accepted Connect and explicitly reconnect"))
	}
	if headers.Get("Origin") != session.session.browserOrigin {
		return nil, connect.NewError(connect.CodePermissionDenied, errors.New("RPC session origin mismatch"))
	}
	return session, nil
}

func capabilityMatchesSDKSession(capability *sharedauth.BrowserCapability, sess *SDKSession) bool {
	return capability != nil &&
		capability.OwnerID == sess.ownerID &&
		capability.CompanyID == sess.companyID &&
		capability.TeamID == sess.teamID &&
		capability.IsDefaultTeam == sess.isDefaultTeam
}

func browserAllowsAction(capability *sharedauth.BrowserCapability, sess *SDKSession, action string, msg map[string]any) bool {
	threadID, _ := msg["threadId"].(string)
	threadKey, _ := msg["threadKey"].(string)
	sess.mu.Lock()
	created := slices.Clone(sess.threadIDs)
	sess.mu.Unlock()
	if capability.Allows(action, threadID, threadKey, created) {
		return true
	}
	// Both legacy names select the same typed CloseThread operation.
	return action == ActionCloseThread && capability.Allows(ActionThreadEnd, threadID, threadKey, created)
}

// Called under opMu: renewal and per-operation grant checks cannot race.
func (h *SDKRPCHandler) authorizeBrowser(ctx context.Context, session *rpcSession, headers http.Header, action string, msg map[string]any) error {
	sess := session.session
	if sess.browserToken == "" {
		if action == "renewBrowserToken" {
			return connect.NewError(connect.CodePermissionDenied, errors.New("not a browser session"))
		}
		return nil
	}
	token := sess.browserToken
	if action == "renewBrowserToken" {
		token, _ = msg["browserToken"].(string)
	}
	capability, err := h.verifyBrowser(ctx, token, headers.Get("Origin"))
	if err != nil || !capabilityMatchesSDKSession(capability, sess) {
		return connect.NewError(connect.CodePermissionDenied, errors.New("browser grant denied or expired"))
	}
	if action == "renewBrowserToken" {
		sess.browserToken = token
		return nil
	}
	if !browserAllowsAction(capability, sess, action, msg) {
		return connect.NewError(connect.CodePermissionDenied, errors.New("browser operation outside grant scope"))
	}
	return nil
}

func (h *SDKRPCHandler) await(ctx context.Context, session *rpcSession, action string, raw []byte, response any) any {
	waiter, ok := h.dispatcher.threadService.(domain.AwaitService)
	if !ok {
		return response
	}
	request, report, ok := buildDeferredWaitRequest(action, raw, response)
	if !ok {
		return response
	}
	result := waiter.AwaitWait(ctx, request, session.session.ownerID, session.session.companyID)
	if report != nil {
		report.Validation = result
		return report
	}
	return result
}

func rpcResponse(value any, sessionID string) (*sdkpb.OperationResponse, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, errors.New("could not encode RPC result"))
	}
	var fields map[string]any
	if err := json.Unmarshal(encoded, &fields); err != nil {
		return nil, connect.NewError(connect.CodeInternal, errors.New("invalid RPC result"))
	}
	if sessionID != "" {
		fields["sessionId"] = sessionID
	}
	data, err := structpb.NewStruct(fields)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, errors.New("invalid RPC fields"))
	}
	status, _ := fields["status"].(string)
	code, _ := fields["code"].(string)
	message, _ := fields["message"].(string)
	return &sdkpb.OperationResponse{Status: status, Code: code, Message: message, Data: data, SessionId: sessionID}, nil
}
func (h *SDKRPCHandler) response(ctx context.Context, value any, sessionID string) (*sdkpb.OperationResponse, error) {
	response, err := rpcResponse(value, sessionID)
	if err != nil {
		return nil, err
	}
	if proto.Size(response) > int(defaultSDKMessageLimitBytes) {
		return nil, connect.NewError(connect.CodeResourceExhausted, errors.New("RPC response exceeds message limit"))
	}
	if err := h.meter(ctx, registry.Usage{Metric: registry.OutputMessages, Count: 1},
		registry.Usage{Metric: registry.OutputBytes, Count: int64(proto.Size(response) + 5)}); err != nil {
		return nil, rpcQuotaError(err)
	}
	return response, nil
}
func rpcQuotaError(err error) error {
	code := connect.CodeUnavailable
	message := "accounting unavailable"
	if errors.Is(err, registry.ErrLimit) {
		code, message = connect.CodeResourceExhausted, "Registry allowance exceeded"
	}
	if errors.Is(err, registry.ErrUnverified) {
		code, message = connect.CodePermissionDenied, "Engine license unavailable"
	}
	return connect.NewError(code, errors.New(message))
}
func rpcContextError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return connect.NewError(connect.CodeDeadlineExceeded, context.DeadlineExceeded)
	}
	return connect.NewError(connect.CodeCanceled, context.Canceled)
}

// WriteJSON encodes, meters, and queues a server-pushed message for the session's
// Watch stream. Used by both SDKSession.SendMessage and NotificationRouter.
func (s *rpcSession) WriteJSON(value any) error {
	ctx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
	defer cancel()
	response, err := s.handler.response(ctx, value, "")
	if err != nil {
		s.cancel()
		return err
	}
	select {
	case <-ctx.Done():
		s.cancel()
		return ctx.Err()
	case s.pushes <- response:
		return nil
	}
}
func (s *rpcSession) Close() error { s.cancel(); return nil }

func (h *SDKRPCHandler) attachWatchSession(ctx context.Context, req *connect.Request[sdkpb.EmptyRequest]) (*rpcSession, error) {
	if err := h.meter(ctx, registry.Usage{Metric: registry.InputRequests, Count: 1}, registry.Usage{Metric: registry.InputBytes, Count: int64(proto.Size(req.Msg) + 5)}); err != nil {
		return nil, rpcQuotaError(err)
	}
	session, err := h.findSession(req.Header())
	if err != nil {
		return nil, err
	}
	session.opMu.Lock()
	browser := session.session.browserToken != ""
	session.opMu.Unlock()
	if browser {
		return nil, connect.NewError(connect.CodePermissionDenied, errors.New("browser grants do not permit global deliveries"))
	}
	if !session.watching.CompareAndSwap(false, true) {
		return nil, connect.NewError(connect.CodeAlreadyExists, errors.New("Watch already attached to this session"))
	}
	return session, nil
}

// newWatchStreamSender bounds per-message writes and interrupts HTTP/2
// flow-control waits when the session is cancelled.
func newWatchStreamSender(ctx context.Context, session *rpcSession, stream *connect.ServerStream[sdkpb.OperationResponse]) (func(*sdkpb.OperationResponse) error, func()) {
	var deadlineMu sync.Mutex
	writeActive := false
	writeCancelled := make(chan struct{})
	stopWrite := context.AfterFunc(session.ctx, func() {
		defer close(writeCancelled)
		deadlineMu.Lock()
		if writeActive {
			setRPCWriteDeadline(ctx, time.Now())
		}
		deadlineMu.Unlock()
	})
	cleanup := func() {
		if !stopWrite() {
			<-writeCancelled
		}
	}
	send := func(response *sdkpb.OperationResponse) error {
		deadlineMu.Lock()
		if session.ctx.Err() != nil {
			deadlineMu.Unlock()
			return rpcContextError(session.ctx.Err())
		}
		setRPCWriteDeadline(ctx, time.Now().Add(5*time.Second))
		writeActive = true
		deadlineMu.Unlock()
		err := stream.Send(response)
		deadlineMu.Lock()
		writeActive = false
		if session.ctx.Err() == nil {
			allowRPCWait(ctx)
		} else if err == nil {
			// A cancellation racing a completed write should still permit
			// the handler to send its final gRPC status trailers.
			setRPCWriteDeadline(ctx, time.Now().Add(5*time.Second))
		}
		deadlineMu.Unlock()
		return err
	}
	return send, cleanup
}

func (h *SDKRPCHandler) watch(ctx context.Context, req *connect.Request[sdkpb.EmptyRequest], stream *connect.ServerStream[sdkpb.OperationResponse]) error {
	if err := h.begin(); err != nil {
		return err
	}
	defer h.calls.Done()
	session, err := h.attachWatchSession(ctx, req)
	if err != nil {
		return err
	}
	defer h.closeSession(session)
	allowRPCWait(ctx)
	send, cleanup := newWatchStreamSender(ctx, session, stream)
	defer cleanup()
	ready, err := h.response(ctx, map[string]any{"action": "ready", "status": StatusSuccess}, "")
	if err != nil {
		return err
	}
	if err := send(ready); err != nil {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return rpcContextError(ctx.Err())
		case <-session.ctx.Done():
			return connect.NewError(connect.CodeUnavailable, errors.New("RPC session closed"))
		case response := <-session.pushes:
			if err := send(response); err != nil {
				return err
			}
		}
	}
}

func (h *SDKRPCHandler) closeSession(session *rpcSession) {
	session.closeOnce.Do(func() {
		session.cancel()
		h.mu.Lock()
		delete(h.sessions, session.id)
		h.mu.Unlock()
		metrics.ActiveConnections.Dec()
		session.opMu.Lock()
		defer session.opMu.Unlock()
		session.waits.cancelAll()
		if h.dispatcher.jobService != nil {
			cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 5*time.Second)
			h.dispatcher.jobService.HandleAppWorkerDisconnect(cleanupCtx, session.session.sessionID)
			cleanupCancel()
		}
		if session.session.ownerID != "" {
			if session.session.browserToken == "" {
				h.dispatcher.sessions.CompareAndDelete(session.session.ownerID, session.session)
			}
			h.dispatcher.threadService.HandleClose(session.session.ownerID)
			h.dispatcher.unsubscribeFromNotifications(session.session)
			if h.dispatcher.notificationRouter != nil {
				_ = h.dispatcher.notificationRouter.HandleDisconnect(session.session.sessionID)
			}
		}
	})
}

func (h *SDKRPCHandler) reap() {
	defer close(h.reaped)
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-h.ctx.Done():
			for _, session := range h.snapshot() {
				h.closeSession(session)
			}
			return
		case now := <-ticker.C:
			for _, session := range h.snapshot() {
				if session.ctx.Err() != nil || now.Sub(time.Unix(0, session.touched.Load())) > h.idleTimeout {
					h.closeSession(session)
				}
			}
		}
	}
}
func (h *SDKRPCHandler) snapshot() []*rpcSession {
	h.mu.Lock()
	defer h.mu.Unlock()
	sessions := make([]*rpcSession, 0, len(h.sessions))
	for _, session := range h.sessions {
		sessions = append(sessions, session)
	}
	return sessions
}
func (h *SDKRPCHandler) BeginShutdown() {
	h.mu.Lock()
	h.stopping = true
	h.mu.Unlock()
	h.cancel()
}
func (h *SDKRPCHandler) Shutdown(ctx context.Context) error {
	h.BeginShutdown()
	done := make(chan struct{})
	go func() { h.calls.Wait(); <-h.reaped; close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("RPC shutdown: %w", ctx.Err())
	}
}
