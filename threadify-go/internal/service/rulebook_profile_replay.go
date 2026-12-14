package service

import (
	"context"
	"errors"
	"strings"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/pkg/rulebook"
)

const missingProfileReplayMessage = "Historical profile evidence is missing for replay; current values are not substituted"

// ReplayBeforeOptions supplies optional historical thread state for pure DB-free replay.
type ReplayBeforeOptions struct {
	Denials     []rulebook.StepDenial
	Omitted     map[string]int64
	NextSteps   []rulebook.NextStepExpectation
	Relations   rulebook.RelationResolver
	PrivateKeys []string
}

type replayInputKey struct {
	profile, profileTeamID, metric, window string
	profileVersion                         int
	allTime                                bool
}

func normalizeReplayWindow(allTime bool, window string) (string, bool) {
	if allTime {
		return "", strings.TrimSpace(window) == ""
	}
	norm, _, err := rulebook.ParseProfileWindow(window)
	return norm, err == nil
}

func indexReplayInputs(inputs []domain.ResolvedProfileInput) map[replayInputKey]int64 {
	byKey := make(map[replayInputKey]int64, len(inputs))
	for _, in := range inputs {
		if win, ok := normalizeReplayWindow(in.AllTime, in.Window); ok && in.ProfileVersion > 0 && in.ProfileTeamID != "" {
			byKey[replayInputKey{in.Profile, in.ProfileTeamID, in.Metric, win, in.ProfileVersion, in.AllTime}] = in.Value
		}
	}
	return byKey
}

func setMemberProfileValue(mp map[string]rulebook.ProfileSnapshot, member, slug, metric, winKey string, val int64) {
	if mp[member] == nil {
		mp[member] = rulebook.ProfileSnapshot{}
	}
	if mp[member][slug] == nil {
		mp[member][slug] = map[string]map[string]int64{}
	}
	if mp[member][slug][metric] == nil {
		mp[member][slug][metric] = map[string]int64{}
	}
	mp[member][slug][metric][winKey] = val
}

func buildReplayMemberProfiles(matched []rulebook.MatchedProfileRead, inputs []domain.ResolvedProfileInput) (map[string]rulebook.ProfileSnapshot, error) {
	byKey, mp := indexReplayInputs(inputs), make(map[string]rulebook.ProfileSnapshot)
	for _, m := range matched {
		dep := m.Read
		normWin, ok := normalizeReplayWindow(dep.AllTime, dep.Window)
		if !ok || dep.ProfileVersion <= 0 || dep.ProfileTeamID == "" {
			return nil, profileUnavailable(missingProfileReplayMessage, nil)
		}
		val, found := byKey[replayInputKey{dep.Profile, dep.ProfileTeamID, dep.Metric, normWin, dep.ProfileVersion, dep.AllTime}]
		if !found {
			return nil, profileUnavailable(missingProfileReplayMessage, nil)
		}
		winKey := normWin
		if dep.AllTime {
			winKey = rulebook.ProfileAllTimeKey
		}
		setMemberProfileValue(mp, m.MemberKey, dep.Profile, dep.Metric, winKey, val)
	}
	return mp, nil
}

// ReplayBeforeDecision deterministically re-evaluates a bundle's `before` rules
// using ONLY recorded ProfileDecisionRecord inputs (zero DB or live metric calls).
func ReplayBeforeDecision(ctx context.Context, bundle *rulebook.Bundle, thread *domain.Thread, history []rulebook.Step, rec domain.ProfileDecisionRecord, opts ReplayBeforeOptions) (*rulebook.Result, error) {
	if bundle == nil || thread == nil {
		return nil, errors.New("replay requires rulebook bundle and thread")
	}
	stepCtx := rec.StepContext
	if stepCtx == nil {
		stepCtx = map[string]any{}
	}
	step := rulebook.Step{Name: rec.StepName, Status: "pending", Context: stepCtx, Actor: rec.Actor}
	rt := ruleThread(thread, history)
	rt.Denials, rt.OmittedSteps, rt.NextSteps = opts.Denials, opts.Omitted, opts.NextSteps
	in := rulebook.Input{Trigger: rulebook.TriggerBefore, Step: &step, Thread: rt, Relations: opts.Relations, PrivateKeys: opts.PrivateKeys}
	if bundle.CheckStepScope(rec.StepName).Action == rulebook.StepScopeDeny ||
		rulebook.CheckStrictNextStep(rt.NextSteps, rec.StepName).Action == rulebook.StepScopeDeny {
		return bundle.Evaluate(ctx, in)
	}
	if matched := bundle.MatchingBeforeProfileReads(rec.StepName); len(matched) > 0 {
		mp, err := buildReplayMemberProfiles(matched, rec.Inputs)
		if err != nil {
			return nil, err
		}
		in.MemberProfiles = mp
	}
	return bundle.Evaluate(ctx, in)
}

func bundleHasBeforeProfileReads(rb *rulebook.Bundle) bool {
	if rb == nil {
		return false
	}
	for _, m := range rb.Members {
		if m.Rulebook == nil {
			continue
		}
		for _, r := range m.Rulebook.Rules {
			if len(r.Before) > 0 && len(r.ProfileReads) > 0 {
				return true
			}
		}
	}
	return false
}

func memberVersionsMap(rb *rulebook.Bundle) map[string]int {
	out := map[string]int{}
	if rb == nil {
		return out
	}
	for _, m := range rb.Members {
		if m.Rulebook != nil && m.Rulebook.Name != "" {
			out[m.Rulebook.Name] = m.Version
		}
	}
	return out
}

func replayHistoryBefore(steps []rulebook.Step, rec domain.ProfileDecisionRecord) []rulebook.Step {
	if len(steps) == 0 {
		return nil
	}
	if rec.StepCount > 0 {
		return steps[:min(rec.StepCount, len(steps))]
	}
	if rec.Seq > 0 || rec.AsOf.IsZero() {
		return nil
	}
	var prefix []rulebook.Step
	for _, st := range steps {
		if t, ok := parseStepTimestamp(st.At); ok && t.Before(rec.AsOf) {
			prefix = append(prefix, st)
		}
	}
	return prefix
}
