package domain

import (
	"time"

	"github.com/threadify/engine/pkg/rulebook"
)

// ResolvedProfileInput captures one authorized profile metric value used in a
// rulebook decision. Value has no omitempty so a valid 0 serializes explicitly.
type ResolvedProfileInput struct {
	ProfileID      string     `json:"profileId"`
	Profile        string     `json:"profile"`
	ProfileVersion int        `json:"profileVersion"`
	ProfileTeamID  string     `json:"profileTeamId"`
	Metric         string     `json:"metric"`
	Window         string     `json:"window,omitempty"`
	WindowMs       int64      `json:"windowMs,omitempty"`
	AllTime        bool       `json:"allTime,omitempty"`
	StartTime      *time.Time `json:"startTime,omitempty"`
	RefKey         string     `json:"refKey"`
	RefKeys        []string   `json:"refKeys,omitempty"`
	RefValue       string     `json:"refValue"`
	Value          int64      `json:"value"`
}

// ProfileDecisionRecord is an immutable audit and replay record for a
// profile-backed rulebook `before` decision on a thread.
type ProfileDecisionRecord struct {
	Seq             int64          `json:"seq,omitempty"`
	ThreadID        string         `json:"threadId"`
	InvocationID    string         `json:"invocationId,omitempty"`
	StepName        string         `json:"stepName"`
	Actor           string         `json:"actor,omitempty"`
	Decision        string         `json:"decision"`
	RulebookName    string         `json:"rulebookName"`
	RulebookVersion int            `json:"rulebookVersion,omitempty"`
	MemberVersions  map[string]int `json:"memberVersions,omitempty"`
	AsOf            time.Time      `json:"asOf"`
	StepCount       int            `json:"stepCount"`
	StepContext     map[string]any `json:"stepContext,omitempty"`
	// Keep unavailable decisions scoped even when the inputs could not be resolved.
	ProfileTeamIDs []string               `json:"profileTeamIds,omitempty"`
	Inputs         []ResolvedProfileInput `json:"inputs"`
	Verdicts       []rulebook.Verdict     `json:"verdicts"`
	Message        string                 `json:"message,omitempty"`
}
