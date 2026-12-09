package postgres

import (
	"testing"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/pkg/rulebook"
)

func TestThreadMirrorDenialsCoalesceAndInvalidate(t *testing.T) {
	mirror := NewThreadMirrorStore()
	mirror.SeedCreatedWithAccess(&domain.Thread{
		ID:           "t-guard",
		ContractName: "agent",
		Status:       domain.ThreadStatusActive,
	}, "owner-1", nil)

	// Freshly seeded thread has clean empty denials & omittedSteps.
	denials, ok := mirror.GetCleanDenials("t-guard")
	if !ok || len(denials) != 0 {
		t.Fatalf("expected clean empty denials, got ok=%v len=%d", ok, len(denials))
	}
	omitted, ok := mirror.GetCleanOmittedSteps("t-guard")
	if !ok || len(omitted) != 0 {
		t.Fatalf("expected clean empty omittedSteps, got ok=%v len=%d", ok, len(omitted))
	}

	// Consecutive identical denials coalesce.
	mirror.ApplyLocalDenial("t-guard", rulebook.StepDenial{
		Step:    "mcp:stripe:refund",
		Rule:    "cap",
		Message: "over cap",
		Actor:   "agent-1",
		Count:   1,
		FirstAt: "2026-01-01T00:00:00Z",
		LastAt:  "2026-01-01T00:00:00Z",
	}, liveMaxStoredDenials)
	mirror.ApplyLocalDenial("t-guard", rulebook.StepDenial{
		Step:    "mcp:stripe:refund",
		Rule:    "cap",
		Message: "over cap",
		Actor:   "agent-1",
		Count:   1,
		FirstAt: "2026-01-01T00:00:05Z",
		LastAt:  "2026-01-01T00:00:05Z",
	}, liveMaxStoredDenials)
	// Different step appends a new entry.
	mirror.ApplyLocalDenial("t-guard", rulebook.StepDenial{
		Step:    "mcp:github:delete",
		Rule:    rulebook.StepScopeRuleName,
		Message: "not allowed",
		Actor:   "agent-1",
		Count:   1,
		FirstAt: "2026-01-01T00:00:10Z",
		LastAt:  "2026-01-01T00:00:10Z",
	}, liveMaxStoredDenials)

	denials, ok = mirror.GetCleanDenials("t-guard")
	if !ok || len(denials) != 2 {
		t.Fatalf("expected 2 coalesced denial rows, got ok=%v denials=%+v", ok, denials)
	}
	if denials[0].Count != 2 || denials[0].FirstAt != "2026-01-01T00:00:00Z" || denials[0].LastAt != "2026-01-01T00:00:05Z" {
		t.Fatalf("unexpected coalesced first denial: %+v", denials[0])
	}
	if denials[1].Step != "mcp:github:delete" || denials[1].Count != 1 {
		t.Fatalf("unexpected second denial: %+v", denials[1])
	}

	// StoreOmittedSteps updates clean cache; MarkDirty invalidates both.
	ep := mirror.Epoch()
	mirror.StoreOmittedSteps("t-guard", map[string]int64{"llm.token": 4}, ep)
	omitted, ok = mirror.GetCleanOmittedSteps("t-guard")
	if !ok || omitted["llm.token"] != 4 {
		t.Fatalf("expected llm.token=4, got ok=%v omitted=%+v", ok, omitted)
	}

	mirror.MarkDirty("t-guard")
	if _, ok := mirror.GetCleanDenials("t-guard"); ok {
		t.Fatal("expected denials dirty after MarkDirty")
	}
	if _, ok := mirror.GetCleanOmittedSteps("t-guard"); ok {
		t.Fatal("expected omittedSteps dirty after MarkDirty")
	}
	if _, ok := mirror.GetCleanNextSteps("t-guard"); ok {
		t.Fatal("expected nextSteps dirty after MarkDirty")
	}

	ep = mirror.Epoch()
	mirror.StoreNextSteps("t-guard", []rulebook.NextStepExpectation{
		{Steps: []string{"human_approval"}, Mode: rulebook.NextStepModeStrict, Rule: "route"},
	}, ep)
	ns, ok := mirror.GetCleanNextSteps("t-guard")
	if !ok || len(ns) != 1 || ns[0].Steps[0] != "human_approval" || ns[0].Mode != rulebook.NextStepModeStrict {
		t.Fatalf("expected cached strict next step, got ok=%v ns=%+v", ok, ns)
	}
	mirror.MarkAllDirty()
	if _, ok := mirror.GetCleanNextSteps("t-guard"); ok {
		t.Fatal("expected nextSteps dirty after MarkAllDirty")
	}
}
