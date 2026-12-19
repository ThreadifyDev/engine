package webhook

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCompileAndExecuteMultiEventWebhookHandler(t *testing.T) {
	compiledJS := `
const { webhook } = require("@threadify/webhooks");
module.exports.default = webhook("stripe-charges", {
  description: "Route Stripe charge outcomes onto order threads",
  on: ["stripe.charge.disputed", "stripe.charge.succeeded"],
  handle(event) {
    const obj = (event.body && event.body.data && event.body.data.object) || {};
    const disputed = event.event === "charge.disputed";
    return {
      thread: {
        ref: "order_id",
        value: String((obj.metadata && obj.metadata.order_id) || ""),
      },
      step: disputed ? "charge_disputed" : "charge_succeeded",
      status: disputed ? "failed" : "success",
      context: {
        chargeId: obj.id,
        amount: obj.amount,
      },
      refs: {
        stripe_charge_id: obj.id,
      },
    };
  },
});
`
	h, err := Compile(compiledJS, DefaultLimits)
	require.NoError(t, err)
	require.Equal(t, "stripe-charges", h.Name)
	require.Equal(t, []string{"stripe.charge.disputed", "stripe.charge.succeeded"}, h.Events)
	require.Contains(t, h.DeclaredSteps, "charge_disputed")
	require.Contains(t, h.DeclaredSteps, "charge_succeeded")

	out, err := h.Execute(context.Background(), EventInput{
		ID:      "evt_1",
		Name:    "stripe.charge.disputed",
		Service: "stripe",
		Event:   "charge.disputed",
		Body: map[string]any{
			"data": map[string]any{
				"object": map[string]any{
					"id":       "ch_999",
					"amount":   4200,
					"metadata": map[string]any{"order_id": "ord_555"},
				},
			},
		},
	})
	require.NoError(t, err)
	require.Equal(t, "charge_disputed", out.Step)
	require.Equal(t, "failed", out.Status)
	require.Equal(t, "order_id", out.Thread.RefKey)
	require.Equal(t, "ord_555", out.Thread.Value)
	require.Equal(t, "", out.Thread.Rulebook)
	require.Equal(t, "ch_999", out.Context["chargeId"])
	require.Equal(t, "4200", out.Context["amount"])
	require.Equal(t, "ch_999", out.Refs["stripe_charge_id"])
}

func TestWebhookRejectsWildcardsAndSilentDrops(t *testing.T) {
	_, err := Compile(`
const { webhook } = require("@threadify/webhooks");
module.exports.default = webhook("wildcard-bad", {
  on: ["stripe.*"],
  handle() { return { step: "x" }; }
});
`, DefaultLimits)
	require.Error(t, err)
	require.Contains(t, err.Error(), "cannot subscribe to wildcard")

	h, err := Compile(`
const { webhook } = require("@threadify/webhooks");
module.exports.default = webhook("null-return-bad", {
  on: ["github.pull_request.closed"],
  handle() { return null; }
});
`, DefaultLimits)
	require.NoError(t, err)

	_, err = h.Execute(context.Background(), EventInput{
		ID:      "evt_2",
		Name:    "github.pull_request.closed",
		Service: "github",
		Event:   "pull_request.closed",
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), `{ skip: "why" }`)
}

func TestWebhookSkipNeedsAReasonAndNoStep(t *testing.T) {
	run := func(result string) (*StepOutput, error) {
		h, err := Compile(`
const { webhook } = require("@threadify/webhooks");
module.exports.default = webhook("skips", { on: ["okta.user.activated"], handle() { return `+result+`; } });
`, DefaultLimits)
		require.NoError(t, err)
		return h.Execute(context.Background(), EventInput{ID: "e1", Name: "okta.user.activated", Service: "okta", Event: "user.activated"})
	}
	out, err := run(`{ skip: "  not an admin " }`)
	require.NoError(t, err)
	require.Equal(t, "not an admin", out.Skip)
	require.Empty(t, out.Step)

	for _, bad := range []string{`{ skip: "" }`, `{ skip: true }`, `{ skip: "x", step: "y" }`, `undefined`} {
		_, err := run(bad)
		require.Error(t, err, bad)
	}
	_, err = run(`{ step: "s", thread: { ref: "workspace_id", value: "" } }`)
	require.ErrorContains(t, err, "thread.value is empty")
}

func TestGenerateWebhookEventsDTSWithOpenAPISchemas(t *testing.T) {
	openapi := []byte(`{
		"openapi": "3.1.0",
		"components": {
			"schemas": {
				"ChargeDisputed": {
					"type": "object",
					"required": ["id", "amount"],
					"properties": {
						"id": {"type": "string"},
						"amount": {"type": "integer"},
						"status": {"enum": ["needs_response", "won", "lost"]},
						"metadata": {
							"type": "object",
							"properties": {
								"order_id": {"type": "string"}
							}
						}
					}
				}
			}
		},
		"webhooks": {
			"stripe.charge.disputed": {
				"post": {
					"summary": "Charge disputed",
					"x-fused-service": "stripe",
					"x-fused-event": "charge.disputed",
					"requestBody": {
						"content": {
							"application/json": {
								"schema": {"$ref": "#/components/schemas/ChargeDisputed"}
							}
						}
					}
				}
			}
		}
	}`)

	specs := ParseOpenAPIWebhooks(openapi)
	specs = append(specs, EventSpec{Key: "github.push", Service: "github", Event: "push", Source: "nango"})
	dts, events := GenerateWebhookEventsDTS([]string{"fused: billing-app (v2)", "nango"}, specs)
	require.Equal(t, []string{"github.push", "stripe.charge.disputed"}, events)
	require.Contains(t, dts, `interface WebhookEvents {`)
	require.Contains(t, dts, `/** Charge disputed */`)
	require.Contains(t, dts, `"stripe.charge.disputed": {`)
	require.Contains(t, dts, `id: string;`)
	require.Contains(t, dts, `amount: number;`)
	require.Contains(t, dts, `status?: "needs_response" | "won" | "lost";`)
	require.Contains(t, dts, `order_id?: string;`)
	require.Contains(t, dts, `"github.push": Record<string, any>;`)
}

func TestWebhookRejectsReservedRefPrefixes(t *testing.T) {
	for _, refKey := range []string{"threadify.thread_key", "linkedThread:parent"} {
		t.Run(refKey, func(t *testing.T) {
			h, err := Compile(`
const { webhook } = require("@threadify/webhooks");
module.exports.default = webhook("reserved-ref-bad", {
  on: ["stripe.charge.disputed"],
  handle() {
    return { step: "s1", refs: { "`+refKey+`": "spoofed" } };
  },
});
`, DefaultLimits)
			require.NoError(t, err)
			_, err = h.Execute(context.Background(), EventInput{
				ID:      "evt_bad_ref",
				Name:    "stripe.charge.disputed",
				Service: "stripe",
				Event:   "charge.disputed",
			})
			require.Error(t, err)
			require.Contains(t, err.Error(), "cannot set reserved ref")
		})
	}
}

func TestWebhookDeclaredStepsFromOutputs(t *testing.T) {
	require.Equal(t, []string{"yes", "no"}, ExtractDeclaredSteps(`return {step:event.ok?"yes":"no"}`))
	require.Equal(t, []string{"last"}, ExtractDeclaredSteps(`return {step:"first",step:"last"}`))
	require.Equal(t, []string{"late"}, ExtractDeclaredSteps(`
		module.exports = require("@threadify/webhooks").webhook("payments", {handle});
		function handle(event) { return {step:"late"} }
	`))
	src := `const {webhook}=require("@threadify/webhooks");
    const note='step: "quoted"';
    module.exports=webhook("payments",{on:["demo.paid"],handle(event){
        const ignored={step:"unused"};
        const helper=()=>{return {step:"nested"}};
        // step:"comment"
        const step=event.body.paid ? "Card payment" :
            (event.body.cash ? "cash" : "rejected");
        const result={step,context:{step:"nested-value"}};
        if (event.body.retry) return {"step":"retry"};
        return event.body.check ? result : {step:"prefix" + event.event};
    }});`
	require.Equal(t, []string{"retry", "Card payment", "cash", "rejected"}, ExtractDeclaredSteps(src))
}
