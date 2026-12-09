package service

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/pkg/rulebook"
	sharedauth "threadify-go/shared/auth"
	"threadify-go/shared/ingestion"
	"threadify-go/shared/teams"
)

type stubOTelOpsTeams struct {
	byRef map[string]*domain.FusedTeamInfo
}

func (s stubOTelOpsTeams) ResolveTeam(_ context.Context, _, teamRef string) (*domain.FusedTeamInfo, error) {
	if teamRef == "" {
		teamRef = "default"
	}
	if info, ok := s.byRef[teamRef]; ok {
		return info, nil
	}
	return nil, teams.ErrNotFound
}

type stubOTelOpsContracts struct {
	items []domain.ContractWithSelectedVersion
}

func (s stubOTelOpsContracts) ListForFlowGraph(context.Context, string, string, bool, int) ([]domain.ContractWithSelectedVersion, error) {
	return s.items, nil
}

func TestOTelOperationsServiceCRUDPreviewAndRulebookLinks(t *testing.T) {
	store := newMemoryOTelOpsStore()
	now := time.Date(2026, 12, 7, 15, 0, 0, 0, time.UTC)

	graphJSON, err := json.Marshal(codeRulebookGraph{
		Format:   codeRulebookFormat,
		Rulebook: "refunds",
		Rules: []rulebook.Rule{
			{Name: "r1", On: []string{"order_placed", "issue_refund", "$thread.completed"}, Before: []string{"charge_card"}},
		},
	})
	require.NoError(t, err)

	svc := &OTelOperationsService{
		store: store,
		teams: stubOTelOpsTeams{
			byRef: map[string]*domain.FusedTeamInfo{
				"default": {ID: "team-a", Name: "Checkout", Slug: "checkout", IsDefault: true},
				"team-a":  {ID: "team-a", Name: "Checkout", Slug: "checkout", IsDefault: true},
				"team-b":  {ID: "team-b", Name: "Billing", Slug: "billing"},
			},
		},
		contracts: stubOTelOpsContracts{
			items: []domain.ContractWithSelectedVersion{
				{
					Contract: domain.Contract{ID: "rb-1", Name: "refunds", TeamID: "team-a"},
					Version:  domain.ContractVersion{Version: 1, Status: "live", Graph: graphJSON},
				},
			},
		},
		now: func() time.Time { return now },
	}

	require.NoError(t, store.RecordTallies(context.Background(), "co-1", "team-a", []ingestion.TallyDelta{
		{
			Service: "checkout", Operation: "POST /orders", SpanCount: 500, TraceCount: 500,
			DefaultStepName: "POST /orders", AttributeCounts: map[string]int64{"order.id": 490},
			LastSeenAt: now.Add(-24 * time.Hour),
		},
		{
			Service: "payments", Operation: "charge_card", SpanCount: 500, TraceCount: 500,
			Marked: true, DefaultStepName: "charge_card",
			LastSeenAt: now.Add(-24 * time.Hour),
		},
	}))

	// Member of team-a cannot access team-b.
	ctxTeamA := context.WithValue(context.Background(), sharedauth.CtxTeamID, "team-a")
	ctxTeamA = context.WithValue(ctxTeamA, sharedauth.CtxSeesAllTeams, false)
	code, _ := svc.GetOperations(ctxTeamA, "co-1", "team-b", true)
	require.Equal(t, http.StatusForbidden, code)

	// Initial GET for team-a: charge_card is marked (ticked), POST /orders is unticked -> order_placed & issue_refund unproduced!
	code, body := svc.GetOperations(ctxTeamA, "co-1", "", true)
	require.Equal(t, http.StatusOK, code)
	res := body.(ingestion.TeamOperationsResponse)
	require.Equal(t, "team-a", res.TeamID)
	require.Len(t, res.Operations, 2)
	require.Len(t, res.UnproducedRulebookSteps, 2)

	// Preview ticking POST /orders as order_placed: estimated threads/day jumps to 1000 and only issue_refund stays unproduced.
	code, prevBody := svc.PreviewOperations(ctxTeamA, "co-1", PreviewOTelOperationsRequest{
		Rows: []ingestion.OperationRule{
			{Service: "checkout", Operation: "POST /orders", Ticked: true, StepName: "order_placed", ThreadKeyAttribute: "order.id"},
		},
	})
	require.Equal(t, http.StatusOK, code)
	prev := prevBody.(ingestion.PreviewEstimateResponse)
	require.Equal(t, int64(1000), prev.EstimatedThreadsPerDay)
	require.Equal(t, 2, prev.TickedOperations)
	require.Len(t, prev.UnproducedRulebookSteps, 1)
	require.Equal(t, "issue_refund", prev.UnproducedRulebookSteps[0].StepName)

	// Save with current revision succeeds; stale revision returns 409.
	code, savedBody := svc.SaveOperations(ctxTeamA, "co-1", SaveOTelOperationsRequest{
		Revision: res.Revision,
		Rows: []ingestion.OperationRule{
			{Service: "checkout", Operation: "POST /orders", Ticked: true, StepName: "order_placed", ThreadKeyAttribute: "order.id"},
		},
	})
	require.Equal(t, http.StatusOK, code)
	saved := savedBody.(ingestion.TeamOperationsResponse)
	require.NotEmpty(t, saved.Revision)

	code, _ = svc.SaveOperations(ctxTeamA, "co-1", SaveOTelOperationsRequest{
		Revision: "stale",
		Rows:     nil,
	})
	require.Equal(t, http.StatusConflict, code)
}
