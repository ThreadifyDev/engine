package service

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/threadify/engine/internal/domain"
	"github.com/threadify/engine/internal/repository/postgres"
	"github.com/threadify/engine/pkg/rulebook"
)

type genStep struct {
	name, actor, status string
	ctx                 map[string]any
}

// refundsCohort is 46 finished refund threads:
//   - 30 take the main path and complete cleanly
//   - 10 go through manual_review and complete cleanly
//   - 2 refund without payment and fail (rare and failing)
//   - 4 complete but stop at issue_refund (neither clearly right nor wrong)
func refundsCohort() []postgres.BacktestThreadData {
	base := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	var out []postgres.BacktestThreadData
	add := func(n int, prefix string, status domain.ThreadStatus, steps []genStep) {
		for i := 0; i < n; i++ {
			var rs []rulebook.Step
			for j, st := range steps {
				ctx := map[string]any{}
				for k, v := range st.ctx {
					ctx[k] = v
				}
				switch st.name {
				case "take_payment":
					ctx["currency"] = []string{"GBP", "USD"}[i%2]
				case "create_order":
					ctx["order_id"] = fmt.Sprintf("%s-%d", prefix, i)
				}
				rs = append(rs, rulebook.Step{
					Name: st.name, Status: st.status, Actor: st.actor, Context: ctx,
					At: base.Add(time.Duration(i)*time.Hour + time.Duration(j*10)*time.Minute).Format(time.RFC3339Nano),
				})
			}
			out = append(out, postgres.BacktestThreadData{
				Thread: &domain.Thread{ID: fmt.Sprintf("%s-%02d", prefix, i), RulebookName: "refunds", Status: status},
				Steps:  rs,
			})
		}
	}
	create := genStep{"create_order", "agent", "success", nil}
	pay := genStep{"take_payment", "payments", "success", map[string]any{"amount": 50.0}}
	refund := genStep{"issue_refund", "support", "success", map[string]any{"amount": 20.0, "email": "a@example.com"}}
	receipt := genStep{"send_receipt", "mailer", "success", nil}
	review := genStep{"manual_review", "ops", "success", nil}
	add(30, "main", domain.ThreadStatusCompleted, []genStep{create, pay, refund, receipt})
	add(10, "review", domain.ThreadStatusCompleted, []genStep{create, pay, review, refund, receipt})
	add(2, "nopay", domain.ThreadStatusFailed, []genStep{create, {"issue_refund", "support", "failed", map[string]any{"amount": 20.0}}})
	add(4, "short", domain.ThreadStatusCompleted, []genStep{create, pay, refund})
	return out
}

func newGenerateAPI(threads []postgres.BacktestThreadData) *RulebookAPIService {
	store := newMemoryRulebookStore()
	codeSvc := NewCodeRulebookService(store, memoryStepLog{}, zap.NewNop())
	return NewRulebookAPIService(store, nil, codeSvc, &memoryBacktestReader{threads: threads}, zap.NewNop())
}

func pathByFirstThread(t *testing.T, resp GeneratePathsResponse, prefix string, threads []postgres.BacktestThreadData) GeneratedPath {
	t.Helper()
	for _, p := range resp.Paths {
		for _, ex := range p.Examples {
			if strings.HasPrefix(ex, prefix) {
				return p
			}
		}
	}
	t.Fatalf("no path for %s", prefix)
	return GeneratedPath{}
}

func TestGeneratePathsScoresRightWrongAndUnsure(t *testing.T) {
	threads := refundsCohort()
	api := newGenerateAPI(threads)
	status, raw := api.GeneratePaths(context.Background(), "co", GeneratePathsRequest{})
	require.Equal(t, 200, status, "%v", raw)
	resp := raw.(GeneratePathsResponse)

	require.Equal(t, 46, resp.ThreadsFinished)
	require.Equal(t, "send_receipt", resp.UsualEnd)
	require.Len(t, resp.Paths, 4)
	require.Empty(t, resp.Warnings)

	main := pathByFirstThread(t, resp, "main", threads)
	require.Equal(t, []string{"create_order", "take_payment", "issue_refund", "send_receipt"}, main.Steps)
	require.Equal(t, PathScoreRight, main.Score)
	require.Equal(t, 30, main.Threads)
	require.Contains(t, main.Reasons, "Every thread completed with no failed step")

	review := pathByFirstThread(t, resp, "review", threads)
	require.Equal(t, PathScoreRight, review.Score)

	nopay := pathByFirstThread(t, resp, "nopay", threads)
	require.Equal(t, PathScoreWrong, nopay.Score)
	require.Contains(t, strings.Join(nopay.Reasons, " | "), "Rare: 2 threads")

	short := pathByFirstThread(t, resp, "short", threads)
	require.Equal(t, PathScoreUnsure, short.Score)
	require.Contains(t, strings.Join(short.Reasons, " | "), "Ends on issue_refund; most completed threads end on send_receipt")
}

func TestGenerateDraftNeedsDecisionsAndEnoughThreads(t *testing.T) {
	threads := refundsCohort()
	api := newGenerateAPI(threads)
	ctx := context.Background()

	status, resp := api.GenerateDraft(ctx, "co", GenerateDraftRequest{Name: "refunds"})
	require.Equal(t, 409, status, "unsure paths must be decided first")
	require.Len(t, resp.(map[string]any)["undecided"], 1)

	status, _ = api.GenerateDraft(ctx, "co", GenerateDraftRequest{Name: "Refunds!"})
	require.Equal(t, 400, status)

	status, resp = newGenerateAPI(threads[:10]).GeneratePaths(ctx, "co", GeneratePathsRequest{})
	require.Equal(t, 422, status)
	require.Contains(t, resp.(map[string]any)["message"], "at least 20 are needed")
}

func TestGenerateDraftWritesRulesEveryRightPathObeys(t *testing.T) {
	threads := refundsCohort()
	api := newGenerateAPI(threads)
	ctx := context.Background()
	_, raw := api.GeneratePaths(ctx, "co", GeneratePathsRequest{})
	short := pathByFirstThread(t, raw.(GeneratePathsResponse), "short", threads)

	status, out := api.GenerateDraft(ctx, "co", GenerateDraftRequest{
		Name:      "refunds",
		Decisions: map[string]string{short.ID: PathScoreWrong},
	})
	require.Equal(t, 200, status, "%v", out)
	draft := out.(GenerateDraftResponse)
	require.Equal(t, DraftBasis{Threads: 46, RightPaths: 2, RightThreads: 40, WrongPaths: 2}, draft.BasedOn)

	names := map[string]bool{}
	for _, r := range draft.Rules {
		names[r.Name] = true
	}
	for _, want := range []string{
		"Starts with create_order",
		"take_payment after create_order",
		// create_order is implied by take_payment; manual_review isn't on every right path.
		"issue_refund after take_payment",
		"take_payment is run by payments",
		"take_payment details",
		"Completed threads include create_order, take_payment, issue_refund and send_receipt",
		"Completed threads end on send_receipt",
	} {
		require.True(t, names[want], "missing rule %q in %v", want, names)
	}
	require.False(t, names["issue_refund after create_order and take_payment"])
	// manual_review only happens on one right path, so nothing requires it; when
	// it does happen, payment has always succeeded first.
	require.True(t, names["manual_review after take_payment"])
	require.NotContains(t, draft.Source, "after manual_review")

	// Field checks: amounts above 0, currency from a short list, and the
	// email only checked for presence, so its value never appears.
	require.Contains(t, draft.Source, `if (!(Number(step.context.amount) > 0))`)
	require.Contains(t, draft.Source, `if (!["GBP", "USD"].includes(step.context.currency))`)
	require.Contains(t, draft.Source, `"issue_refund needs email"`)
	// Order IDs differ on every thread, so they're only checked for presence.
	require.Contains(t, draft.Source, `if (step.context.order_id == null || step.context.order_id === "")`)
	require.NotContains(t, draft.Source, "order_id must be")
	require.NotContains(t, draft.Source, "a@example.com")
	require.True(t, strings.HasPrefix(draft.Source, `import { rulebook, buildRule } from "@threadify/rules";`))
	require.Contains(t, draft.Compiled, `module.exports = rulebook("refunds", [`)
	require.Contains(t, draft.Source, `on: "$thread.completed"`)
	require.NotContains(t, draft.Source, `thread.status !== "completed"`)

	// Timing rules are now emitted as real `after: { step, wait }` rules for
	// unconditional step pairs, and NOT emitted for optional branches like manual_review.
	require.True(t, names["take_payment within 10m of create_order"])
	require.True(t, names["issue_refund within 20m of take_payment"])
	require.True(t, names["send_receipt within 10m of issue_refund"])
	require.False(t, names["manual_review within 10m of take_payment"])
	require.Contains(t, draft.Source, `after: { step: "create_order", wait: "10m" }`)
	require.Contains(t, draft.Source, `after: { step: "take_payment", wait: "20m" }`)
	require.Contains(t, draft.Source, `after: { step: "issue_refund", wait: "10m" }`)
	require.Empty(t, draft.Suggestions)

	// The draft passes every right thread and flags the others.
	require.NotNil(t, draft.Backtest)
	require.Equal(t, 46, draft.Backtest.ThreadsEvaluated)
	require.Equal(t, 40, draft.Backtest.WouldPass)
	require.Equal(t, 6, draft.Backtest.WouldFail)
	flagged := map[string]bool{}
	for _, ex := range draft.Backtest.Examples {
		require.False(t, strings.HasPrefix(ex.ThreadID, "main") || strings.HasPrefix(ex.ThreadID, "review"), ex.ThreadID)
		flagged[strings.SplitN(ex.ThreadID, "-", 2)[0]] = true
	}
	require.Equal(t, map[string]bool{"nopay": true, "short": true}, flagged)

	// Saving goes through the normal sync as a generated draft.
	status, saved := api.SyncRulebook(ctx, "u1", "co", "u1", SyncRulebookRequest{
		Source: draft.Source, Compiled: draft.Compiled, Origin: domain.RulebookVersionOriginGenerated,
	})
	require.Equal(t, 200, status, "%v", saved)
	version := saved.(SyncRulebookResponse).RulebookVersion
	require.Equal(t, domain.RulebookVersionStatusDraft, version.Status)
	require.Equal(t, domain.RulebookVersionOriginGenerated, version.Origin)
}

func TestGeneratePathsWarnsAboutMixedProcesses(t *testing.T) {
	threads := refundsCohort()
	for i := 0; i < 20; i++ {
		threads = append(threads, postgres.BacktestThreadData{
			Thread: &domain.Thread{ID: fmt.Sprintf("onboard-%02d", i), RulebookName: "onboarding", Status: domain.ThreadStatusCompleted},
			Steps:  []rulebook.Step{{Name: "sign_up", Status: "success"}, {Name: "verify_email", Status: "success"}},
		})
	}
	status, raw := newGenerateAPI(threads).GeneratePaths(context.Background(), "co", GeneratePathsRequest{})
	require.Equal(t, 200, status)
	resp := raw.(GeneratePathsResponse)
	require.Len(t, resp.Processes, 2)
	require.Equal(t, []string{"onboarding", "refunds"}, resp.Rulebooks)
	require.Len(t, resp.Warnings, 2)
}

func TestGeneratePathsCountsThreadsThatBreakTheLiveRulebook(t *testing.T) {
	threads := refundsCohort()
	api := newGenerateAPI(threads)
	ctx := context.Background()
	live := `const { rulebook, buildRule } = require("@threadify/rules");
module.exports = rulebook("refunds", [
  buildRule("paid first", { on: "issue_refund", check({ thread, violate }) {
    if (!thread.succeeded("take_payment")) violate("Refund before payment");
  } }),
]);`
	status, resp := api.SyncRulebook(ctx, "u1", "co", "u1", SyncRulebookRequest{Compiled: live, Publish: true})
	require.Equal(t, 200, status, "%v", resp)

	status, raw := api.GeneratePaths(ctx, "co", GeneratePathsRequest{Selectors: postgres.BacktestThreadSelector{Rulebook: "refunds"}})
	require.Equal(t, 200, status, "%v", raw)
	paths := raw.(GeneratePathsResponse)
	require.NotNil(t, paths.LiveVersion)
	nopay := pathByFirstThread(t, paths, "nopay", threads)
	require.Equal(t, 2, *nopay.BreaksLive)
	require.Contains(t, nopay.Reasons, "Breaks the live rulebook on 2 of 2 threads")
	main := pathByFirstThread(t, paths, "main", threads)
	require.Equal(t, 0, *main.BreaksLive)
	require.Equal(t, PathScoreRight, main.Score)
}

func TestGenerateDraftTimingRuleExceedingSevenDaysFallsBackToSuggestion(t *testing.T) {
	base := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	var threads []postgres.BacktestThreadData
	for i := 0; i < 20; i++ {
		start := base.Add(time.Duration(i) * time.Hour)
		threads = append(threads, postgres.BacktestThreadData{
			Thread: &domain.Thread{ID: fmt.Sprintf("slow-%02d", i), RulebookName: "onboarding", Status: domain.ThreadStatusCompleted},
			Steps: []rulebook.Step{
				{Name: "sign_up", Status: "success", At: start.Format(time.RFC3339Nano)},
				{Name: "first_invoice", Status: "success", At: start.Add(10 * 24 * time.Hour).Format(time.RFC3339Nano)},
			},
		})
	}
	api := newGenerateAPI(threads)
	status, raw := api.GenerateDraft(context.Background(), "co", GenerateDraftRequest{
		Name:      "onboarding",
		Selectors: postgres.BacktestThreadSelector{Rulebook: "onboarding"},
	})
	require.Equal(t, 200, status, "%v", raw)
	draft := raw.(GenerateDraftResponse)
	require.NotContains(t, draft.Source, "after:")
	require.Len(t, draft.Suggestions, 1)
	require.False(t, draft.Suggestions[0].Soon)
	require.Contains(t, draft.Suggestions[0].Text, "exceeds the 7d maximum for after rules")
}

func TestThreadRunTreatsErrorsAsFailures(t *testing.T) {
	for status, wantClean := range map[string]bool{"success": true, "failed": false, "error": false} {
		run := newThreadRun(postgres.BacktestThreadData{
			Thread: &domain.Thread{Status: domain.ThreadStatusCompleted},
			Steps:  []rulebook.Step{{Name: "ship_order", Status: status}},
		})
		require.Equal(t, wantClean, run.clean, status)
		require.Equal(t, !wantClean, run.failing, status)
	}
}
