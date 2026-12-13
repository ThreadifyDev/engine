package service

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/threadify/engine/internal/domain"
)

// HandleWait answers one evaluation of a `can`, `waitFor` or report-verdict
// request. It may return "pending"; AwaitWait blocks until a final answer.
func (s *ThreadService) HandleWait(ctx context.Context, req domain.WaitRequest, owner, company string) *domain.WaitResult {
	if waitContextDone(ctx) {
		return waitContextResult(ctx, req)
	}
	reply := &domain.WaitResult{Action: waitReplyAction(req), Status: "success", ThreadID: req.ThreadID, StepName: req.StepName, StepID: req.StepID, InvocationID: req.InvocationID, Decision: "denied"}
	if denied := s.validateWaitBasics(req, owner, company, reply); denied != nil {
		return denied
	}
	thread, denied := s.authorizeWaitThread(ctx, req, owner, reply)
	if denied != nil {
		return denied
	}
	switch req.Action {
	case domain.WaitActionCan:
		return s.handleWaitCan(ctx, req, owner, thread, reply)
	case domain.WaitActionReport:
		return s.handleWaitReport(ctx, req, reply)
	default:
		return s.lookBack(ctx, req, thread, reply)
	}
}

func (s *ThreadService) validateWaitBasics(req domain.WaitRequest, owner, company string, reply *domain.WaitResult) *domain.WaitResult {
	switch req.Action {
	case domain.WaitActionCan, domain.WaitActionWaitFor, domain.WaitActionReport:
	default:
		reply.Message = "Unknown wait action"
		return reply
	}
	if owner == "" || company == "" || !s.connectionMgr.IsConnected(owner) {
		reply.Message = "Not authenticated"
		return reply
	}
	if req.ThreadID == "" || req.StepName == "" {
		reply.Message = "Thread and step are required"
		return reply
	}
	return nil
}

func (s *ThreadService) authorizeWaitThread(ctx context.Context, req domain.WaitRequest, owner string, reply *domain.WaitResult) (*domain.Thread, *domain.WaitResult) {
	thread, err := s.getThread(req.ThreadID)
	if err != nil {
		if s.isThreadDeleted(ctx, req.ThreadID) {
			reply.Message = "thread_deleted: Thread deleted"
			return nil, reply
		}
		reply.Message = "Thread unavailable"
		return nil, reply
	}
	access, err := s.accessService.CheckThreadAccess(ctx, req.ThreadID, owner, "thread.write.*", thread)
	if err != nil || !access {
		reply.Message = "Thread write access required"
		return nil, reply
	}
	if s.waitRepo == nil {
		reply.Decision = "unavailable"
		reply.Message = "Wait service unavailable"
		return nil, reply
	}
	if req.StepID != "" {
		if _, err := uuid.Parse(req.StepID); err != nil {
			reply.Message = "Invalid step event ID"
			return nil, reply
		}
	}
	return thread, nil
}

func (s *ThreadService) handleWaitCan(ctx context.Context, req domain.WaitRequest, owner string, thread *domain.Thread, reply *domain.WaitResult) *domain.WaitResult {
	if _, err := uuid.Parse(req.InvocationID); err != nil {
		reply.Message = "A UUID invocationId is required"
		return reply
	}
	if thread.RulebookName == "" {
		reply.Message = "can requires a rulebook"
		return reply
	}
	return s.handleCodeCan(ctx, req, owner, thread, reply)
}

func (s *ThreadService) handleWaitReport(ctx context.Context, req domain.WaitRequest, reply *domain.WaitResult) *domain.WaitResult {
	// The verdict on the event this request just reported, whatever its status.
	if req.StepID == "" {
		reply.Message = "Event ID is required"
		return reply
	}
	result, err := s.waitRepo.Result(ctx, req.ThreadID, req.StepID)
	if err != nil {
		reply.Decision = "unavailable"
		reply.Message = err.Error()
		return reply
	}
	if result.StepName != req.StepName {
		reply.Message = "Event does not belong to this step"
		return reply
	}
	return result
}

func waitReplyAction(req domain.WaitRequest) string {
	if req.Action == domain.WaitActionCan {
		return domain.WaitActionCan
	}
	return domain.WaitActionWaitFor
}

// lookBack answers `waitFor`: has the step happened and been judged correct?
// Correct means it succeeded and every rule on it passed. Without StepID it
// looks at the latest report of the step from any service.
func (s *ThreadService) lookBack(ctx context.Context, req domain.WaitRequest, thread *domain.Thread, reply *domain.WaitResult) *domain.WaitResult {
	var (
		result *domain.WaitResult
		err    error
	)
	if req.StepID != "" {
		result, err = s.waitRepo.Result(ctx, req.ThreadID, req.StepID)
		if err == nil && result.StepName != req.StepName {
			reply.Message = "Event does not belong to this step"
			return reply
		}
	} else {
		result, err = s.waitRepo.Latest(ctx, req.ThreadID, req.StepName)
	}
	if err != nil {
		reply.Decision = "unavailable"
		reply.Message = "Validation state unavailable"
		return reply
	}
	return lookBackDecision(req, thread.Status, result, reply)
}

// lookBackDecision turns the step's latest validation record into a `waitFor`
// answer: pending until it's judged, then passed only if it succeeded and every
// rule on it passed.
func lookBackDecision(req domain.WaitRequest, threadStatus domain.ThreadStatus, result, reply *domain.WaitResult) *domain.WaitResult {
	if result == nil || result.Decision == "pending" {
		if result != nil {
			reply.StepID = result.StepID
		}
		if threadStatus.IsTerminal() {
			reply.Decision = "unavailable"
			reply.Message = fmt.Sprintf("Thread is %s and %s was never judged", threadStatus, req.StepName)
			return reply
		}
		reply.Decision = "pending"
		reply.Message = "Waiting for " + req.StepName
		return reply
	}
	out := *result
	out.Action = domain.WaitActionWaitFor
	out.Status = "success"
	switch {
	case out.Decision == "cancelled":
		// The thread ended before the step could be judged; the caller's wait itself wasn't cancelled.
		out.Decision = "unavailable"
		out.Message = "Validation was cancelled: " + out.Message
	case out.Decision == "passed" && out.StepStatus == "":
		out.Decision = "unavailable"
		out.Message = "The step's reported status is unknown"
	case out.Decision == "passed" && out.StepStatus != StepStatusSuccess:
		out.Decision = "failed"
		out.Message = fmt.Sprintf("%s was reported as %s", req.StepName, out.StepStatus)
	}
	return &out
}

// Network deadlines may fire before the context timer goroutine is scheduled.
func waitContextDone(ctx context.Context) bool {
	if ctx.Err() != nil {
		return true
	}
	deadline, ok := ctx.Deadline()
	return ok && !time.Now().Before(deadline)
}

func waitContextResult(ctx context.Context, req domain.WaitRequest) *domain.WaitResult {
	decision, message := "cancelled", "Wait cancelled"
	deadline, hasDeadline := ctx.Deadline()
	if ctx.Err() == context.DeadlineExceeded || hasDeadline && !time.Now().Before(deadline) {
		decision, message = "timed_out", "Timed out waiting for Threadify"
	}
	return &domain.WaitResult{Action: waitReplyAction(req), Status: "success", ThreadID: req.ThreadID, StepName: req.StepName, StepID: req.StepID, InvocationID: req.InvocationID, Decision: decision, Message: message}
}

// AwaitWait is only called after the initial authenticated check. State stays
// authoritative in PostgreSQL; NOTIFY wakes us to re-evaluate immediately.
func (s *ThreadService) AwaitWait(ctx context.Context, req domain.WaitRequest, owner, company string) *domain.WaitResult {
	if waitContextDone(ctx) {
		return waitContextResult(ctx, req)
	}
	if s.waitRepo == nil {
		return s.HandleWait(ctx, req, owner, company)
	}
	// Subscribe to local/NOTIFY wakeups first (pure in-memory subscription) so we run
	// HandleWait once rather than twice before blocking on changes.
	changes, closeWatch, err := s.waitRepo.Watch(ctx, req.ThreadID)
	if err != nil {
		return waitUnavailableOrContext(ctx, req, "Validation notification channel unavailable")
	}
	defer closeWatch()
	for {
		if waitContextDone(ctx) {
			return waitContextResult(ctx, req)
		}
		result := s.HandleWait(ctx, req, owner, company)
		if result.Decision != "pending" {
			return result
		}
		if terminal := waitNextChange(ctx, req, changes, result); terminal != nil {
			return terminal
		}
	}
}

func waitUnavailableOrContext(ctx context.Context, req domain.WaitRequest, message string) *domain.WaitResult {
	if waitContextDone(ctx) {
		return waitContextResult(ctx, req)
	}
	return &domain.WaitResult{Action: waitReplyAction(req), Status: "success", ThreadID: req.ThreadID, StepName: req.StepName, StepID: req.StepID, InvocationID: req.InvocationID, Decision: "unavailable", Message: message}
}

func waitNextChange[T any](ctx context.Context, req domain.WaitRequest, changes <-chan T, pending *domain.WaitResult) *domain.WaitResult {
	select {
	case <-ctx.Done():
		return waitContextResult(ctx, req)
	case _, ok := <-changes:
		if ok {
			return nil
		}
		if waitContextDone(ctx) {
			return waitContextResult(ctx, req)
		}
		pending.Decision = "unavailable"
		pending.Message = "Validation notification channel closed"
		return pending
	}
}
