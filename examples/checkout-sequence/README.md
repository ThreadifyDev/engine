# Card or cash checkout

The demo simulates payment and inventory work on the engine at
`http://localhost:8080`. It makes no calls to a payment or inventory provider.

Sign the CLI into the updated local engine and set `THREADIFY_LOCAL_API_KEY` to
a local SDK key. From the repository root, publish the rulebook once, then run
either scenario with a new order number.

```sh
threadify rule sync examples/checkout-sequence/checkout_sequence_demo.rulebook.ts --publish --api-url http://localhost:8080
node examples/checkout-sequence/run.mjs 1046 card
node examples/checkout-sequence/run.mjs 1047 cash
```

Open each printed URL and compare **Previous Steps** under **Approve order**.
**All of** (AND) requires both a successful stock reservation and a satisfied
**Any of** (OR) payment group. Both groups should show **Satisfied**.

| Scenario | Card payment | Cash payment | Approval |
| --- | --- | --- | --- |
| Card | Succeeded | Skipped, no link | Allowed, capture payment next |
| Cash | Failed | Succeeded | Allowed, no card capture |

JavaScript skips the cash check when the card succeeds. The cash scenario
records a declined card before accepting cash. Click the failed card to inspect
it and use Back to return to approval.

The two stock calls overlap with payment. The stock link opens the last
reservation reported, `reserve-item-2`. The risk check intentionally raises
a timing warning. Approval never queries it, so it stays out of the list.
