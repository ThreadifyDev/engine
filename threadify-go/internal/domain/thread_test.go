package domain

import (
	"slices"
	"strings"
	"testing"
)

func parseSQLQuotedList(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		trimmed := strings.TrimSpace(p)
		trimmed = strings.TrimPrefix(trimmed, "'")
		trimmed = strings.TrimSuffix(trimmed, "'")
		out = append(out, trimmed)
	}
	slices.Sort(out)
	return out
}

func TestThreadStatusLifecyclePredicates(t *testing.T) {
	cases := []struct {
		status           ThreadStatus
		valid            bool
		terminal         bool
		open             bool
		acceptsSteps     bool
		canEnd           bool
		endUser          bool
		endSystem        bool
		recordsClosedAt  bool
	}{
		{ThreadStatusActive, true, false, true, true, true, false, false, false},
		{ThreadStatusCompleted, true, true, false, false, false, true, true, false},
		{ThreadStatusCancelled, true, true, false, false, false, true, true, true},
		{ThreadStatusClosed, true, true, false, false, false, false, true, true},
		{ThreadStatusFailed, true, true, false, false, false, false, false, true},
		{"", false, false, true, true, true, false, false, false},
		{ThreadStatus("unknown"), false, false, true, false, true, false, false, false},
	}

	for _, tc := range cases {
		if got := tc.status.IsValid(); got != tc.valid {
			t.Errorf("%q.IsValid() = %v, want %v", tc.status, got, tc.valid)
		}
		if got := tc.status.IsTerminal(); got != tc.terminal {
			t.Errorf("%q.IsTerminal() = %v, want %v", tc.status, got, tc.terminal)
		}
		if got := tc.status.IsOpen(); got != tc.open {
			t.Errorf("%q.IsOpen() = %v, want %v", tc.status, got, tc.open)
		}
		if got := tc.status.AcceptsSteps(); got != tc.acceptsSteps {
			t.Errorf("%q.AcceptsSteps() = %v, want %v", tc.status, got, tc.acceptsSteps)
		}
		if got := tc.status.CanEnd(); got != tc.canEnd {
			t.Errorf("%q.CanEnd() = %v, want %v", tc.status, got, tc.canEnd)
		}
		if got := tc.status.IsValidEndStatus(false); got != tc.endUser {
			t.Errorf("%q.IsValidEndStatus(false) = %v, want %v", tc.status, got, tc.endUser)
		}
		if got := tc.status.IsValidEndStatus(true); got != tc.endSystem {
			t.Errorf("%q.IsValidEndStatus(true) = %v, want %v", tc.status, got, tc.endSystem)
		}
		if got := tc.status.RecordsClosedAt(); got != tc.recordsClosedAt {
			t.Errorf("%q.RecordsClosedAt() = %v, want %v", tc.status, got, tc.recordsClosedAt)
		}
	}
}

func TestParseAndNormalizeThreadStatus(t *testing.T) {
	if got := NormalizeThreadStatus(""); got != ThreadStatusActive {
		t.Fatalf("NormalizeThreadStatus(\"\") = %q, want %q", got, ThreadStatusActive)
	}
	if got := NormalizeThreadStatus("closed"); got != ThreadStatusClosed {
		t.Fatalf("NormalizeThreadStatus(\"closed\") = %q, want %q", got, ThreadStatusClosed)
	}
	for _, s := range AllThreadStatuses() {
		parsed, ok := ParseThreadStatus(s.String())
		if !ok || parsed != s {
			t.Fatalf("ParseThreadStatus(%q) = (%q, %v), want (%q, true)", s, parsed, ok, s)
		}
	}
	if _, ok := ParseThreadStatus("bogus"); ok {
		t.Fatalf("ParseThreadStatus(\"bogus\") unexpectedly succeeded")
	}
}

func TestThreadMethodsConsistentWithStatus(t *testing.T) {
	for _, s := range AllThreadStatuses() {
		th := &Thread{Status: s}
		if th.IsActive() != (s == ThreadStatusActive) {
			t.Errorf("status %q: IsActive mismatch", s)
		}
		if th.AcceptsSteps() != s.AcceptsSteps() {
			t.Errorf("status %q: AcceptsSteps mismatch", s)
		}
		if th.IsTerminal() != s.IsTerminal() {
			t.Errorf("status %q: IsTerminal mismatch", s)
		}
		if th.IsOpen() != s.IsOpen() {
			t.Errorf("status %q: IsOpen mismatch", s)
		}
		if th.IsCompleted() != s.IsTerminal() {
			t.Errorf("status %q: IsCompleted mismatch (want %v)", s, s.IsTerminal())
		}
	}
}

func TestSQLThreadStatusFragmentsMatchEnumPredicates(t *testing.T) {
	if SQLThreadStatusActive != "'"+ThreadStatusActive.String()+"'" {
		t.Fatalf("SQLThreadStatusActive = %s", SQLThreadStatusActive)
	}
	if SQLThreadStatusCompleted != "'"+ThreadStatusCompleted.String()+"'" {
		t.Fatalf("SQLThreadStatusCompleted = %s", SQLThreadStatusCompleted)
	}
	if SQLThreadStatusFailed != "'"+ThreadStatusFailed.String()+"'" {
		t.Fatalf("SQLThreadStatusFailed = %s", SQLThreadStatusFailed)
	}

	var wantTerminal, wantClosedAt []string
	for _, s := range AllThreadStatuses() {
		if s.IsTerminal() {
			wantTerminal = append(wantTerminal, s.String())
		}
		if s.RecordsClosedAt() {
			wantClosedAt = append(wantClosedAt, s.String())
		}
	}
	slices.Sort(wantTerminal)
	slices.Sort(wantClosedAt)

	if got := parseSQLQuotedList(SQLThreadStatusTerminalList); !slices.Equal(got, wantTerminal) {
		t.Fatalf("SQLThreadStatusTerminalList = %v, want %v", got, wantTerminal)
	}
	if got := parseSQLQuotedList(SQLThreadStatusClosedAtList); !slices.Equal(got, wantClosedAt) {
		t.Fatalf("SQLThreadStatusClosedAtList = %v, want %v", got, wantClosedAt)
	}
	wantFailedOrCancelled := []string{ThreadStatusCancelled.String(), ThreadStatusFailed.String()}
	if got := parseSQLQuotedList(SQLThreadStatusFailedOrCancelledList); !slices.Equal(got, wantFailedOrCancelled) {
		t.Fatalf("SQLThreadStatusFailedOrCancelledList = %v, want %v", got, wantFailedOrCancelled)
	}
}
