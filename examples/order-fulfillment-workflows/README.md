# Order Fulfillment Sample Service (`@threadify/rules` + `@threadify/workflows`)

End-to-end reference service demonstrating how a **Rulebook** (`order_fulfillment`) acts as the non-blocking referee while **Hosted Workflows** (`fulfill_paid_order` and `hold_seller_payouts`) execute multi-step HTTP calls, persist outputs into `step.context` and `thread.refs` on the ledger, and get judged by downstream rules before sealing the thread.

## Process Topology

```text
[step] payment_captured
  └─► [rule] validate_and_fulfill_payment
        └─► ctx.triggerWorkflow("fulfill_paid_order", ...)
              ├─► [step] inventory_reserved  (POST /partner/inventory/reserve + refs.reservation_id)
              └─► [step] shipment_dispatched (POST /partner/shipping/dispatch + refs.tracking_number)
                    └─► [rule] verify_shipment_and_complete ──► ctx.closeThread(..., { status: "completed" })

[step] refund_requested (without funds_settled)
  └─► [rule] refund_before_settlement
        ├─► ctx.violate("Refund requested before funds settled")
        └─► ctx.triggerWorkflow("hold_seller_payouts", ...)
              ├─► [step] payout_held      (POST /partner/billing/hold-payout + refs.payout_hold_id)
              └─► [step] finance_notified (POST /partner/alerts/finance)
                    └─► [rule] audit_payout_hold_completion ──► ctx.closeThread(..., { status: "closed" })
```

## Quick Start

1. **Start the downstream Partner HTTP service:**
   ```bash
   cd examples/order-fulfillment-workflows
   go run .
   ```

2. **Configure workflow secrets in Threadify Engine (`config.yaml`):**
   ```yaml
   workflows:
     http:
       allow_private_networks: true
     secrets:
       PARTNER_BASE_URL: "http://127.0.0.1:9090"
       PARTNER_API_TOKEN: "demo-secret-token"
   ```

3. **Sync the Rulebook and Workflows with `threadify` CLI:**
   ```bash
   threadify rule sync threadify/rulebooks/order_fulfillment.rulebook.ts --publish --yes
   threadify workflow sync threadify/workflows --publish --yes
   threadify workflow graph --contract order_fulfillment
   ```
