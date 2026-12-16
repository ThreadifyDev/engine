package domain

import (
	"context"

	"github.com/threadify/engine/pkg/rulebook"
)

// Wait actions. `can` looks forward: may this step run next (runs `before`
// rules and reserves the step)? `waitFor` looks back: has this step happened
// and been judged correct? WaitActionReport waits for the verdict on the event
// the same request just reported with `waitFor: true`.
const (
	WaitActionCan     = "can"
	WaitActionWaitFor = "waitFor"
	WaitActionReport  = "recordThreadEvent"
)

// WaitRequest is shared by SDKs. For `can`, InvocationID identifies one
// idempotent reservation and Context is the data the step will be reported with.
// For `waitFor`, StepID selects one exact event instead of the latest report.
type WaitRequest struct {
	GrantRequirements []rulebook.RequiredStep `json:"-"`
	Action            string                  `json:"action"`
	Await             bool                    `json:"await,omitempty"`
	TimeoutMs         int                     `json:"timeoutMs,omitempty"`
	ThreadID          string                  `json:"threadId"`
	StepName          string                  `json:"stepName"`
	StepID            string                  `json:"stepId,omitempty"`
	InvocationID      string                  `json:"invocationId,omitempty"`
	Context           map[string]any          `json:"context,omitempty"`
	Cancel            bool                    `json:"cancel,omitempty"`
}

type WaitResult struct {
	GrantRequirements []rulebook.RequiredStep `json:"-"`
	Action            string                  `json:"action"`
	Status            string                  `json:"status"`
	ThreadID          string                  `json:"threadId"`
	StepName          string                  `json:"stepName"`
	StepID            string                  `json:"stepId,omitempty"`
	InvocationID      string                  `json:"invocationId,omitempty"`
	// StepStatus is the status the event was reported with (success, failed, error).
	StepStatus string                         `json:"stepStatus,omitempty"`
	Decision   string                         `json:"decision"` // allowed, denied, pending, passed, violated, failed, unvalidated, cancelled, timed_out, unavailable
	Message    string                         `json:"message,omitempty"`
	Violations []Violation                    `json:"violations,omitempty"`
	NextSteps  []rulebook.NextStepExpectation `json:"nextSteps,omitempty"`
}

type WaitService interface {
	HandleWait(context.Context, WaitRequest, string, string) *WaitResult
}

// AwaitService returns a final decision while the SDK session remains available.
type AwaitService interface {
	AwaitWait(context.Context, WaitRequest, string, string) *WaitResult
}
