package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/service"
)

// SetJobService attaches JobService to WebSocketHandler for app job worker messages.
func (h *WebSocketHandler) SetJobService(js *service.JobService) {
	if h != nil {
		h.jobService = js
	}
}

func (h *WebSocketHandler) checkAppJobSession(action string, session *WSSession) (companyID, teamID, serviceName string, errResp interface{}) {
	if h.jobService == nil {
		return "", "", "", h.newErrorResponse(action, "Jobs service unavailable", "")
	}
	if !session.isAuthenticated() {
		return "", "", "", h.newErrorResponse(action, "Authentication required", "")
	}
	if session.browserToken != "" {
		return "", "", "", h.newErrorResponse(action, "Browser sessions cannot register or execute app jobs", "")
	}
	if !session.canWrite() {
		return "", "", "", h.newErrorResponse(action, "Insufficient permissions: thread.write required", "")
	}
	session.mu.Lock()
	companyID = session.companyID
	teamID = session.teamID
	serviceName = session.serviceName
	session.mu.Unlock()
	return companyID, teamID, serviceName, nil
}

func (h *WebSocketHandler) handleRegisterJobs(ctx context.Context, session *WSSession, msgBytes []byte) interface{} {
	companyID, teamID, sessService, errResp := h.checkAppJobSession(ActionRegisterJobs, session)
	if errResp != nil {
		return errResp
	}
	var req struct {
		ServiceName string               `json:"serviceName,omitempty"`
		Concurrency int                  `json:"concurrency,omitempty"`
		Jobs        []service.AppJobSpec `json:"jobs"`
	}
	if err := json.Unmarshal(msgBytes, &req); err != nil {
		return h.newErrorResponse(ActionRegisterJobs, "Invalid register_jobs payload", err.Error())
	}
	svcName := strings.TrimSpace(req.ServiceName)
	if svcName == "" {
		svcName = sessService
	}
	regs, err := h.jobService.RegisterAppJobsNoDrain(ctx, session.sessionID, companyID, teamID, svcName, req.Concurrency, req.Jobs, session)
	if err != nil {
		code := ""
		if errors.Is(err, domain.ErrAppJobNameConflict) {
			code = "job_name_conflict"
		}
		return map[string]interface{}{
			"action":  ActionRegisterJobs,
			"status":  StatusError,
			"code":    code,
			"message": err.Error(),
		}
	}
	names := make([]string, 0, len(regs))
	for _, r := range regs {
		names = append(names, r.Name)
	}
	return map[string]interface{}{
		"action": ActionRegisterJobs,
		"status": StatusSuccess,
		"jobs":   names,
	}
}

func (h *WebSocketHandler) handleJobHeartbeat(ctx context.Context, session *WSSession, msgBytes []byte) interface{} {
	companyID, teamID, _, errResp := h.checkAppJobSession(ActionJobHeartbeat, session)
	if errResp != nil {
		return errResp
	}
	var req struct {
		RunID      string `json:"runId"`
		LeaseToken string `json:"leaseToken"`
	}
	if err := json.Unmarshal(msgBytes, &req); err != nil {
		return h.newErrorResponse(ActionJobHeartbeat, "Invalid job_heartbeat payload", err.Error())
	}
	if err := h.jobService.HandleAppJobHeartbeat(ctx, companyID, teamID, req.RunID, req.LeaseToken); err != nil {
		code := ""
		if errors.Is(err, domain.ErrJobLeaseMismatch) {
			code = "lease_lost"
		}
		return map[string]interface{}{
			"action":  ActionJobHeartbeat,
			"status":  StatusError,
			"code":    code,
			"runId":   req.RunID,
			"message": err.Error(),
		}
	}
	return map[string]interface{}{
		"action": ActionJobHeartbeat,
		"status": StatusSuccess,
		"runId":  req.RunID,
	}
}

func (h *WebSocketHandler) handleJobStepLoad(ctx context.Context, session *WSSession, msgBytes []byte) interface{} {
	companyID, teamID, _, errResp := h.checkAppJobSession(ActionJobStepLoad, session)
	if errResp != nil {
		return errResp
	}
	var req struct {
		RunID      string `json:"runId"`
		LeaseToken string `json:"leaseToken"`
		Seq        int    `json:"seq"`
		StepName   string `json:"stepName"`
	}
	if err := json.Unmarshal(msgBytes, &req); err != nil {
		return h.newErrorResponse(ActionJobStepLoad, "Invalid job_step_load payload", err.Error())
	}
	hit, result, err := h.jobService.HandleAppJobStepLoad(ctx, companyID, teamID, req.RunID, req.LeaseToken, req.Seq, req.StepName)
	if err != nil {
		code := ""
		if errors.Is(err, domain.ErrJobLeaseMismatch) {
			code = "lease_lost"
		}
		return map[string]interface{}{
			"action":  ActionJobStepLoad,
			"status":  StatusError,
			"code":    code,
			"runId":   req.RunID,
			"message": err.Error(),
		}
	}
	resp := map[string]interface{}{
		"action": ActionJobStepLoad,
		"status": StatusSuccess,
		"runId":  req.RunID,
		"hit":    hit,
	}
	if hit {
		var decoded any
		if len(result) > 0 {
			_ = json.Unmarshal(result, &decoded)
		}
		resp["result"] = decoded
	}
	return resp
}

func (h *WebSocketHandler) handleJobStepSave(ctx context.Context, session *WSSession, msgBytes []byte) interface{} {
	companyID, teamID, _, errResp := h.checkAppJobSession(ActionJobStepSave, session)
	if errResp != nil {
		return errResp
	}
	var req struct {
		RunID            string            `json:"runId"`
		LeaseToken       string            `json:"leaseToken"`
		Seq              int               `json:"seq"`
		StepName         string            `json:"stepName"`
		Result           json.RawMessage   `json:"result"`
		Context          map[string]any    `json:"context"`
		Refs             map[string]string `json:"refs,omitempty"`
		PrivateKeys      []string          `json:"privateKeys,omitempty"`
		WrappedResult    bool              `json:"wrappedResult,omitempty"`
		HasCustomContext bool              `json:"hasCustomContext,omitempty"`
	}
	if err := json.Unmarshal(msgBytes, &req); err != nil {
		return h.newErrorResponse(ActionJobStepSave, "Invalid job_step_save payload", err.Error())
	}
	err := h.jobService.HandleAppJobStepSave(ctx, companyID, teamID, req.RunID, req.LeaseToken, service.AppJobStepSaveInput{
		Seq:              req.Seq,
		StepName:         req.StepName,
		Result:           req.Result,
		Context:          req.Context,
		Refs:             req.Refs,
		PrivateKeys:      req.PrivateKeys,
		WrappedResult:    req.WrappedResult,
		HasCustomContext: req.HasCustomContext,
	})
	if err != nil {
		code := ""
		if errors.Is(err, domain.ErrJobLeaseMismatch) {
			code = "lease_lost"
		}
		return map[string]interface{}{
			"action":  ActionJobStepSave,
			"status":  StatusError,
			"code":    code,
			"runId":   req.RunID,
			"message": err.Error(),
		}
	}
	return map[string]interface{}{
		"action": ActionJobStepSave,
		"status": StatusSuccess,
		"runId":  req.RunID,
	}
}

func (h *WebSocketHandler) handleJobComplete(ctx context.Context, session *WSSession, msgBytes []byte) interface{} {
	companyID, teamID, _, errResp := h.checkAppJobSession(ActionJobComplete, session)
	if errResp != nil {
		return errResp
	}
	var req struct {
		RunID      string          `json:"runId"`
		LeaseToken string          `json:"leaseToken"`
		Result     json.RawMessage `json:"result,omitempty"`
	}
	if err := json.Unmarshal(msgBytes, &req); err != nil {
		return h.newErrorResponse(ActionJobComplete, "Invalid job_complete payload", err.Error())
	}
	if err := h.jobService.HandleAppJobComplete(ctx, companyID, teamID, session.sessionID, req.RunID, req.LeaseToken, req.Result); err != nil {
		code := ""
		if errors.Is(err, domain.ErrJobLeaseMismatch) {
			code = "lease_lost"
		}
		return map[string]interface{}{
			"action":  ActionJobComplete,
			"status":  StatusError,
			"code":    code,
			"runId":   req.RunID,
			"message": err.Error(),
		}
	}
	return map[string]interface{}{
		"action": ActionJobComplete,
		"status": StatusSuccess,
		"runId":  req.RunID,
	}
}

func (h *WebSocketHandler) handleJobFail(ctx context.Context, session *WSSession, msgBytes []byte) interface{} {
	companyID, teamID, _, errResp := h.checkAppJobSession(ActionJobFail, session)
	if errResp != nil {
		return errResp
	}
	var req struct {
		RunID      string `json:"runId"`
		LeaseToken string `json:"leaseToken"`
		Error      string `json:"error"`
		Retryable  *bool  `json:"retryable,omitempty"`
	}
	if err := json.Unmarshal(msgBytes, &req); err != nil {
		return h.newErrorResponse(ActionJobFail, "Invalid job_fail payload", err.Error())
	}
	retryable := true
	if req.Retryable != nil {
		retryable = *req.Retryable
	}
	if err := h.jobService.HandleAppJobFail(ctx, companyID, teamID, session.sessionID, req.RunID, req.LeaseToken, req.Error, retryable); err != nil {
		code := ""
		if errors.Is(err, domain.ErrJobLeaseMismatch) {
			code = "lease_lost"
		}
		return map[string]interface{}{
			"action":  ActionJobFail,
			"status":  StatusError,
			"code":    code,
			"runId":   req.RunID,
			"message": err.Error(),
		}
	}
	return map[string]interface{}{
		"action": ActionJobFail,
		"status": StatusSuccess,
		"runId":  req.RunID,
	}
}

func (h *WebSocketHandler) handleJobRelease(ctx context.Context, session *WSSession, msgBytes []byte) interface{} {
	companyID, teamID, _, errResp := h.checkAppJobSession(ActionJobRelease, session)
	if errResp != nil {
		return errResp
	}
	var req struct {
		RunID      string `json:"runId"`
		LeaseToken string `json:"leaseToken"`
		Reason     string `json:"reason,omitempty"`
	}
	if err := json.Unmarshal(msgBytes, &req); err != nil {
		return h.newErrorResponse(ActionJobRelease, "Invalid job_release payload", err.Error())
	}
	if err := h.jobService.HandleAppJobRelease(ctx, companyID, teamID, session.sessionID, req.RunID, req.LeaseToken, req.Reason); err != nil {
		code := ""
		if errors.Is(err, domain.ErrJobLeaseMismatch) {
			code = "lease_lost"
		}
		return map[string]interface{}{
			"action":  ActionJobRelease,
			"status":  StatusError,
			"code":    code,
			"runId":   req.RunID,
			"message": err.Error(),
		}
	}
	return map[string]interface{}{
		"action": ActionJobRelease,
		"status": StatusSuccess,
		"runId":  req.RunID,
	}
}
