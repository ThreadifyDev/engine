package handlers

import (
	"context"
	"fmt"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/stretchr/testify/require"
	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/sdkpb"
	"google.golang.org/protobuf/types/known/structpb"
)

type deferredWaitService struct {
	domain.ThreadService
	entered         chan domain.WaitRequest
	release         chan struct{}
	once            sync.Once
	releaseOnRecord bool
}

func (s *deferredWaitService) HandleConnect(_ context.Context, _ *domain.ConnectCmd) *domain.ConnectResponse {
	return &domain.ConnectResponse{Action: ActionConnect, Status: StatusSuccess, OwnerID: "owner", CompanyID: "company"}
}
func (s *deferredWaitService) HandleClose(string) *domain.CloseConnectionResponse {
	return &domain.CloseConnectionResponse{Action: ActionCloseConnection, Status: StatusSuccess}
}
func (s *deferredWaitService) HandleWait(_ context.Context, req domain.WaitRequest, _, _ string) *domain.WaitResult {
	return &domain.WaitResult{Action: req.Action, Status: "success", Decision: "pending", ThreadID: req.ThreadID, StepName: req.StepName}
}
func (s *deferredWaitService) AwaitWait(ctx context.Context, req domain.WaitRequest, _, _ string) *domain.WaitResult {
	s.entered <- req
	result := &domain.WaitResult{Action: req.Action, Status: "success", ThreadID: req.ThreadID, StepName: req.StepName, StepID: req.StepID, InvocationID: req.InvocationID}
	select {
	case <-ctx.Done():
		result.Decision = "cancelled"
		if ctx.Err() == context.DeadlineExceeded {
			result.Decision = "timed_out"
		}
	case <-s.release:
		result.Decision = "allowed"
		if req.Action != domain.WaitActionCan {
			result.Decision = "passed"
		}
	}
	return result
}
func (s *deferredWaitService) HandleRecordEvent(_ context.Context, req *domain.RecordEventCmd, _, _ string) *domain.RecordEventResponse {
	if s.releaseOnRecord {
		s.once.Do(func() { close(s.release) })
	}
	return &domain.RecordEventResponse{Action: ActionRecordThreadEvent, Status: "success", ThreadID: req.ThreadID, StepID: "event-" + req.StepName}
}

type waitCallResult struct {
	data map[string]any
	err  error
}

func deferredFixture(t *testing.T) (*SDKRPCHandler, *deferredWaitService, *httptest.Server, string) {
	t.Helper()
	svc := &deferredWaitService{entered: make(chan domain.WaitRequest, 64), release: make(chan struct{})}
	rpc, server := lifecycleRPCServer(t, svc)
	session := rpcConnect(t, server, connect.WithGRPC())
	return rpc, svc, server, session
}

func awaitEntered(t *testing.T, svc *deferredWaitService) domain.WaitRequest {
	t.Helper()
	select {
	case req := <-svc.entered:
		return req
	case <-time.After(time.Second):
		t.Fatal("server never registered pending wait")
		return domain.WaitRequest{}
	}
}

func readWaitCallResult(t *testing.T, ch <-chan waitCallResult) map[string]any {
	t.Helper()
	select {
	case res := <-ch:
		require.NoError(t, res.err)
		return res.data
	case <-time.After(2 * time.Second):
		t.Fatal("wait RPC did not complete")
		return nil
	}
}

func TestSynchronousWaitAllowsPrerequisiteOnSameSession(t *testing.T) {
	_, svc, server, session := deferredFixture(t)
	svc.releaseOnRecord = true

	canDone := make(chan waitCallResult, 1)
	go func() {
		resp, err := rpcClient[sdkpb.WaitRequest](server, "Can", connect.WithGRPC()).CallUnary(
			context.Background(), rpcRequest(&sdkpb.WaitRequest{
				ThreadId: "thread", StepName: "charge", InvocationId: "invocation", Await: true, RequestId: "permission",
			}, session))
		if err != nil {
			canDone <- waitCallResult{err: err}
			return
		}
		canDone <- waitCallResult{data: resp.Msg.Data.AsMap()}
	}()

	awaitEntered(t, svc)

	recordResp, err := rpcClient[sdkpb.RecordThreadEventRequest](server, "RecordThreadEvent", connect.WithGRPC()).CallUnary(
		context.Background(), rpcRequest(&sdkpb.RecordThreadEventRequest{
			ThreadId: "thread", StepName: "approval", RequestId: "record",
		}, session))
	require.NoError(t, err)
	recordData := recordResp.Msg.Data.AsMap()
	require.Equal(t, "record", recordData["requestId"])
	require.Equal(t, "event-approval", recordData["stepId"])

	canData := readWaitCallResult(t, canDone)
	require.Equal(t, "permission", canData["requestId"])
	require.Equal(t, "allowed", canData["decision"])
}

func TestSynchronousReportReturnsValidationInOriginalResponse(t *testing.T) {
	_, svc, server, session := deferredFixture(t)

	reportDone := make(chan waitCallResult, 1)
	go func() {
		resp, err := rpcClient[sdkpb.RecordThreadEventRequest](server, "RecordThreadEvent", connect.WithGRPC()).CallUnary(
			context.Background(), rpcRequest(&sdkpb.RecordThreadEventRequest{
				ThreadId: "thread", StepName: "charge", WaitFor: true, RequestId: "report",
			}, session))
		if err != nil {
			reportDone <- waitCallResult{err: err}
			return
		}
		reportDone <- waitCallResult{data: resp.Msg.Data.AsMap()}
	}()

	awaitEntered(t, svc)

	// Heartbeat completes while the report wait is still pending on the same session.
	hbResp, err := rpcClient[sdkpb.EmptyRequest](server, "Heartbeat", connect.WithGRPC()).CallUnary(
		context.Background(), rpcRequest(&sdkpb.EmptyRequest{RequestId: "heartbeat"}, session))
	require.NoError(t, err)
	require.Equal(t, "heartbeat", hbResp.Msg.Data.AsMap()["requestId"])

	close(svc.release)
	response := readWaitCallResult(t, reportDone)
	require.Equal(t, "report", response["requestId"])
	require.Equal(t, "recordThreadEvent", response["action"])
	validation := response["validation"].(map[string]any)
	require.Equal(t, "passed", validation["decision"])
	require.Equal(t, "event-charge", validation["stepId"])
}

func TestCancelAndDisconnectReleaseServerWaits(t *testing.T) {
	rpc, svc, server, session := deferredFixture(t)

	firstCtx, cancelFirst := context.WithCancel(context.Background())
	firstDone := make(chan error, 1)
	go func() {
		_, err := rpcClient[sdkpb.WaitRequest](server, "Can", connect.WithGRPC()).CallUnary(
			firstCtx, rpcRequest(&sdkpb.WaitRequest{
				ThreadId: "thread", StepName: "charge", Await: true, RequestId: "permission",
			}, session))
		firstDone <- err
	}()
	awaitEntered(t, svc)

	cancelFirst()
	select {
	case err := <-firstDone:
		require.Equal(t, connect.CodeCanceled, connect.CodeOf(err))
	case <-time.After(2 * time.Second):
		t.Fatal("cancelled Can RPC never returned")
	}
	require.Eventually(t, func() bool {
		rpc.dispatcher.waitMu.Lock()
		defer rpc.dispatcher.waitMu.Unlock()
		return rpc.dispatcher.activeWaits == 0
	}, time.Second, time.Millisecond)

	secondDone := make(chan error, 1)
	go func() {
		_, err := rpcClient[sdkpb.WaitRequest](server, "WaitFor", connect.WithGRPC()).CallUnary(
			context.Background(), rpcRequest(&sdkpb.WaitRequest{
				ThreadId: "thread", StepName: "funds_settled", Await: true, RequestId: "second",
			}, session))
		secondDone <- err
	}()
	awaitEntered(t, svc)

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	require.NoError(t, rpc.Shutdown(ctx))
	select {
	case err := <-secondDone:
		require.Equal(t, connect.CodeCanceled, connect.CodeOf(err))
	case <-time.After(2 * time.Second):
		t.Fatal("WaitFor RPC never returned on shutdown")
	}
	rpc.dispatcher.waitMu.Lock()
	defer rpc.dispatcher.waitMu.Unlock()
	require.Zero(t, rpc.dispatcher.activeWaits)
}

func TestSynchronousReportTimeoutRetainsAcceptedEventID(t *testing.T) {
	_, _, server, session := deferredFixture(t)
	resp, err := rpcClient[sdkpb.RecordThreadEventRequest](server, "RecordThreadEvent", connect.WithGRPC()).CallUnary(
		context.Background(), rpcRequest(&sdkpb.RecordThreadEventRequest{
			ThreadId: "thread", StepName: "charge", WaitFor: true, TimeoutMs: 20, RequestId: "report",
		}, session))
	require.NoError(t, err)
	response := resp.Msg.Data.AsMap()
	require.Equal(t, "event-charge", response["stepId"])
	require.Equal(t, "timed_out", response["validation"].(map[string]any)["decision"])
}

func TestWaitCapacityAndDuplicateIDs(t *testing.T) {
	h := &SDKDispatcher{}
	waits := newSocketWaits(h)
	slots := []*pendingSocketWait{}
	for i := 0; i < maxConnectionWaits; i++ {
		slot, err := waits.reserve(context.Background(), fmt.Sprint(i), 10000)
		require.NoError(t, err)
		slots = append(slots, slot)
	}
	_, err := waits.reserve(context.Background(), "over-limit", 10000)
	require.Error(t, err)
	_, err = waits.reserve(context.Background(), "0", 10000)
	require.Error(t, err)
	waits.cancelAll()
	for _, slot := range slots {
		require.ErrorIs(t, slot.ctx.Err(), context.Canceled)
		slot.finish()
		slot.finish()
	}
	waits.stop()
	require.Zero(t, h.activeWaits)
}

func TestWaitDeadlineIncludesInputAccountingTime(t *testing.T) {
	h := &SDKDispatcher{}
	waits := newSocketWaits(h)
	// Admission delayed longer than the budget must not start a fresh timer.
	received := time.Now().Add(-time.Second)
	slot, err := waits.reserveAt(context.Background(), "delayed", 100, received)
	require.NoError(t, err)
	deadline, ok := slot.ctx.Deadline()
	require.True(t, ok)
	require.Equal(t, received.Add(100*time.Millisecond), deadline)
	require.ErrorIs(t, slot.ctx.Err(), context.DeadlineExceeded)
	slot.finish()
	waits.stop()
	require.Zero(t, h.activeWaits)
}

func TestWaitActionsReachTheServiceWithTheirAction(t *testing.T) {
	_, svc, server, session := deferredFixture(t)
	amountCtx, err := structpb.NewStruct(map[string]any{"amount": 250})
	require.NoError(t, err)

	canDone := make(chan waitCallResult, 1)
	go func() {
		resp, err := rpcClient[sdkpb.WaitRequest](server, "Can", connect.WithGRPC()).CallUnary(
			context.Background(), rpcRequest(&sdkpb.WaitRequest{
				ThreadId: "thread", StepName: "issue_refund", InvocationId: "invocation",
				Context: amountCtx, Await: true, RequestId: "can",
			}, session))
		if err != nil {
			canDone <- waitCallResult{err: err}
			return
		}
		canDone <- waitCallResult{data: resp.Msg.Data.AsMap()}
	}()

	canReq := awaitEntered(t, svc)
	require.Equal(t, domain.WaitActionCan, canReq.Action)
	require.Equal(t, float64(250), canReq.Context["amount"])

	lookDone := make(chan waitCallResult, 1)
	go func() {
		resp, err := rpcClient[sdkpb.WaitRequest](server, "WaitFor", connect.WithGRPC()).CallUnary(
			context.Background(), rpcRequest(&sdkpb.WaitRequest{
				ThreadId: "thread", StepName: "funds_settled", Await: true, RequestId: "look",
			}, session))
		if err != nil {
			lookDone <- waitCallResult{err: err}
			return
		}
		lookDone <- waitCallResult{data: resp.Msg.Data.AsMap()}
	}()

	lookReq := awaitEntered(t, svc)
	require.Equal(t, domain.WaitActionWaitFor, lookReq.Action)
	require.Empty(t, lookReq.InvocationID)

	close(svc.release)
	canResp := readWaitCallResult(t, canDone)
	lookResp := readWaitCallResult(t, lookDone)
	require.Equal(t, "allowed", canResp["decision"])
	require.Equal(t, "can", canResp["action"])
	require.Equal(t, "passed", lookResp["decision"])
	require.Equal(t, "waitFor", lookResp["action"])
}

func TestReportVerdictWaitUsesReportAction(t *testing.T) {
	_, svc, server, session := deferredFixture(t)

	reportDone := make(chan waitCallResult, 1)
	go func() {
		resp, err := rpcClient[sdkpb.RecordThreadEventRequest](server, "RecordThreadEvent", connect.WithGRPC()).CallUnary(
			context.Background(), rpcRequest(&sdkpb.RecordThreadEventRequest{
				ThreadId: "thread", StepName: "charge", WaitFor: true, RequestId: "report",
			}, session))
		if err != nil {
			reportDone <- waitCallResult{err: err}
			return
		}
		reportDone <- waitCallResult{data: resp.Msg.Data.AsMap()}
	}()

	req := awaitEntered(t, svc)
	require.Equal(t, domain.WaitActionReport, req.Action)
	require.Equal(t, "event-charge", req.StepID)

	close(svc.release)
	readWaitCallResult(t, reportDone)
}
