# Go SDK fallback

Bundled from the Threadify Go SDK and documentation. Confirm exact signatures
with `get_developer_reference` when it is available.

```sh
go get github.com/ThreadifyDev/go-sdk
```

```go
package main

import (
    "context"
    "os"

    threadify "github.com/ThreadifyDev/go-sdk"
)

func main() {
    ctx := context.Background()
    // The Engine URL is required (Threadify is self-hosted; there is no default).
    conn, err := threadify.Connect(ctx, "https://threadify.example.com", os.Getenv("THREADIFY_API_KEY"),
        threadify.WithServiceName("orders-service"))
    if err != nil { panic(err) }
    defer conn.Close()

    thread, err := conn.Thread(ctx, "order:ORD-123", threadify.ThreadOptions{
        Label: "Order ORD-123",
        Contract: "order_processing",
        Refs: map[string]string{"order_id": "ORD-123"},
    })
    if err != nil { panic(err) }
    _, err = thread.Step("order_received").
        AddContext(map[string]any{"order_id": "ORD-123"}).
        Success(ctx, "Order accepted")
    if err != nil { panic(err) }
}
```

Use the application's stable key to resume the same active thread within your
team (`threadKey` is scoped **per team**; the `Default` team keeps legacy
derivation, while non-default teams isolate keys per team). Use `Can` (with
`CanOptions{Context: ...}`) to ask before a side effect, and `WaitFor` (with
`WaitForOptions{StepID: ...}` for one exact event) to wait until a step
happened and was judged correct.

To join an existing thread across teams or organizations, mint a signed invite
token (`thread.InviteParty(ctx, threadify.InviteOptions{Role: ..., AccessLevel: ..., ExpiresIn: ...})`
or Dashboard **Invite a team / party**) and redeem it via
`conn.Join(ctx, threadify.WithJoinToken(invite.Token))`. Direct
`conn.Join(ctx, threadify.WithJoinThreadID(id), threadify.WithJoinRole(role))`
only works within the same team and fails with `code: "invite_required"` across
teams. For cross-team OpenTelemetry spans, set `threadify.thread_token`
(`threadify.thread_id` is same-team only).

To report a single step when nothing else needs the thread handle, prefer
`conn.Record(ctx, threadKey, stepName, threadify.RecordOptions{...})`. It
creates or resumes the thread and records the step in one message, so a process
that exits mid-report can't leave a thread with no step. `Close()` waits up to
5 s for requests already sent; `Shutdown(ctx)` sets the limit.
