package service

import "context"

// DecisionClassifier can interpret an action goal and advise on an eligible
// action. Its output never bypasses rulebook eligibility.
type DecisionClassifier interface {
	MatchAction(context.Context, string, []string) (string, error)
	Recommend(context.Context, string, DecisionSnapshot) (string, string, error)
}

// DecisionSnapshot contains bounded, validated process facts for advice.
type DecisionSnapshot struct {
	SuccessfulSteps []string                     `json:"successful_steps"`
	StepContext     map[string]map[string]string `json:"step_context,omitempty"`
	ThreadRefs      map[string]string            `json:"thread_refs,omitempty"`
}
