# Go SDK fallback

Bundled from `github.com/ThreadifyDev/go-sdk` and Threadify docs. Confirm exact
signatures with `get_developer_reference` when available.

```sh
go get github.com/ThreadifyDev/go-sdk
```

```go
package main

import (
	"context"
	"os"
	"time"

	threadify "github.com/ThreadifyDev/go-sdk"
)

func run(ctx context.Context, order Order) error {
	// One long-lived connection per process (Engine URL is required; no default).
	conn, err := threadify.Connect(ctx, os.Getenv("THREADIFY_ENGINE_URL"), os.Getenv("THREADIFY_API_KEY"),
		threadify.WithServiceName("orders-service"))
	if err != nil {
		return err
	}
	defer conn.Close() // waits up to 5s; use conn.Shutdown(ctx) for a custom deadline

	// Single-step stateless handler: atomic create-or-resume + step in 1 message.
	_, err = conn.Record(ctx, "order:"+order.ID, "order_received", threadify.RecordOptions{
		Context:        map[string]any{"amount": order.Total, "currency": order.Currency},
		IdempotencyKey: "order:" + order.ID + ":received",
		Thread: threadify.RecordThreadOptions{
			Label:    "Order " + order.ID,
			Rulebook: "order_processing",
			Refs:     map[string]string{"order_id": order.ID, "customer_id": order.CustomerID},
		},
	})
	if err != nil {
		return err
	}

	// Multi-step or rulebook-gated flow.
	thread, err := conn.Thread(ctx, "order:"+order.ID, threadify.ThreadOptions{Role: "billing"})
	if err != nil {
		return err
	}
	grant, err := thread.Can(ctx, "charge_card", &threadify.CanOptions{
		Context: map[string]any{"amount": order.Total},
		Timeout: 15 * time.Second,
	})
	if err != nil {
		return err
	}
	charge, err := chargeCard(ctx, order)
	if err != nil {
		_, _ = grant.Cancel(ctx)
		_, _ = thread.Step("charge_card").AddContext(map[string]any{"amount": order.Total}).Failed(ctx, err.Error())
		return err
	}
	if _, err := thread.Step("charge_card").
		IdempotencyKey("order:"+order.ID+":charge:"+charge.ID).
		AddContext(map[string]any{"amount": order.Total, "charge_id": charge.ID}).
		Success(ctx, "Card charged", threadify.ReportOptions{WaitFor: true, Timeout: 15 * time.Second}); err != nil {
		return err
	}

	// Wait for another service's validated step (optional StepID for one exact event).
	_, err = thread.WaitFor(ctx, "funds_settled", &threadify.WaitForOptions{Timeout: 30 * time.Second})
	return err
}
```

## Rules & Notes

- `threadKey` is scoped **per team** (`Default` keeps legacy derivation).
- Cross-team joins require a signed invite token:
  `inv, _ := thread.InviteParty(ctx, threadify.InviteOptions{Role: "partner", AccessLevel: "participant", ExpiresIn: "1h"})`
  → `conn.Join(ctx, threadify.WithJoinToken(inv.Token))`. Direct
  `conn.Join(ctx, threadify.WithJoinThreadID(id), threadify.WithJoinRole(role))`
  fails with `code: "invite_required"` across teams.
- Call `thread.Complete(ctx, ...)` on rulebook-free multi-step threads;
  rulebook-bound threads finish when their terminal step passes.
- OpenTelemetry is handled by the standalone `threadify-otel` binary
  (`threadify otel install`), not an in-SDK exporter. Set standard span
  attributes (`threadify.step_name`, `threadify.thread_key`,
  `threadify.thread_token`) on your OTel spans.
