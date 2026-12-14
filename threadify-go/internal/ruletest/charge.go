// Package ruletest provides rulebook fixtures for Engine and SDK integration tests.
package ruletest

import "fmt"

// Charge requires a new successful approval for each charge attempt.
func Charge(name string) string {
	return fmt.Sprintf(`const { rulebook, buildRule } = require("@threadify/rules");
function approved(steps) {
  const last = steps.filter(s => s.name === "approval" || s.name === "charge").at(-1);
  return last?.name === "approval" && last.status === "success";
}
module.exports = rulebook(%q, [
  buildRule("Approve each charge", {
    before: "charge",
    check({ thread, deny }) {
      if (!approved(thread.steps)) deny("A fresh approval is required");
    },
  }),
  buildRule("Validate the charge", {
    on: "charge", severity: "critical",
    check({ thread, step, violate }) {
      if (!approved(thread.steps.slice(0, -1))) return violate("A fresh approval is required");
      if (!(step.context.amount > 0)) violate("Charge amount must be positive");
    },
  }),
  buildRule("Finish after payment", {
    on: "finish", severity: "critical",
    check({ thread, violate, closeThread }) {
      if (!thread.succeeded("charge")) return violate("Payment required");
      closeThread("Payment complete", { status: "completed" });
    },
  }),
]);`, name)
}
