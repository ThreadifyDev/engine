package postgres

import (
	"fmt"
	"testing"

	"threadify-go/shared/ingestion"
)

// Marked operations count towards the per-team tally cap like any other, so a
// library emitting many distinct marked span names can't grow the list without
// bound. The cap only limits what the list counts, not what gets captured.
func TestOTelTallyCapAppliesToMarkedOperations(t *testing.T) {
	store := NewLiveOTelOperations(nil)
	for i := 0; i < ingestion.MaxOperationsPerTeam; i++ {
		if !store.allowKnownOp("company-1", "team-a", ingestion.OperationKey{Service: "svc", Operation: fmt.Sprintf("op-%d", i)}) {
			t.Fatalf("operation %d rejected before the cap", i)
		}
	}
	if store.allowKnownOp("company-1", "team-a", ingestion.OperationKey{Service: "svc", Operation: "marked-extra"}) {
		t.Fatal("a new operation over the cap must not be tallied")
	}
	if !store.allowKnownOp("company-1", "team-a", ingestion.OperationKey{Service: "svc", Operation: "op-0"}) {
		t.Fatal("an already known operation must still be tallied")
	}
	if !store.allowKnownOp("company-1", "team-b", ingestion.OperationKey{Service: "svc", Operation: "marked-extra"}) {
		t.Fatal("the cap is per team")
	}
}
