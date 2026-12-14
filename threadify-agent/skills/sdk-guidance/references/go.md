# Go

Install `github.com/ThreadifyDev/go-sdk` and import it as `threadify`.
Connect once at startup. Here `runWorkflows` represents the application's
existing work and passes the shared connection to `processOrder`.

```go
func run(ctx context.Context) error {
    conn, err := threadify.Connect(ctx, os.Getenv("THREADIFY_ENGINE_URL"),
        os.Getenv("THREADIFY_API_KEY"), threadify.WithServiceName("orders-service"))
    if err != nil {
        return err
    }
    defer conn.Close()
    return runWorkflows(ctx, conn)
}

func processOrder(ctx context.Context, conn *threadify.Connection, order Order) error {
    thread, err := conn.Thread(ctx, "order:"+order.ID)
    if err != nil {
        return err
    }
    return fulfillOrder(ctx, thread, order)
}

func fulfillOrder(ctx context.Context, thread *threadify.ThreadInstance, order Order) error {
    if err := thread.Step("reserve_stock").Run(ctx, func(step *threadify.StepContext) error {
        return reserveStock(step, order)
    }); err != nil {
        return err
    }
    return thread.Step("ship_order").Run(ctx, func(step *threadify.StepContext) error {
        return shipOrder(step, order)
    })
}
```

If the caller already has a thread, call `fulfillOrder(ctx, thread, order)`.
To get a handle from a same-team Threadify ID, use
`conn.Join(ctx, threadify.WithJoinThreadID(id))` and check the error.

`*threadify.StepContext` implements `context.Context`. Use `step.Failed("Card declined")`
and return `nil` for a business decline. Use `threadify.RunStep(ctx, thread, name, fn)`
for a callback returning `(T, error)`. For a gated step, create the thread with
`threadify.ThreadOptions{Rulebook: "orders"}`, then check the error from
`thread.Can(ctx, "charge_card", opts)` before charging.

## One action with only an order ID

```go
func sendOrderReceipt(ctx context.Context, conn *threadify.Connection, orderID string) error {
    return conn.Step("order:"+orderID, "send_receipt").Run(ctx, func(step *threadify.StepContext) error {
        return sendReceipt(step, orderID)
    })
}
```

For an internal ID use `conn.StepByID(id, "send_receipt").Run(ctx, fn)`.

## Trigger-only steps

Add `threadify.WithSteps(receipt)` to the shared `threadify.Connect`.

```go
receipt := threadify.StepDefinition{
    Name: "send_receipt", TriggerOnly: true,
    Run: func(ctx *threadify.TriggeredStepContext) (any, error) {
        orderID, _ := ctx.Input["orderId"].(string)
        if orderID == "" {
            ctx.Failed("Missing order ID")
            return nil, nil
        }
        return nil, emailReceipt(ctx.Context(), orderID, ctx.Run.ID)
    },
}
```
