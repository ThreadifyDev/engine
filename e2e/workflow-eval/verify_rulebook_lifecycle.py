"""Focused E2E: Code-rulebook lifecycle (draft rejects live, publish, imports/reach, backtest, ctx.closeThread)."""

from __future__ import annotations

import json
import shutil
import tempfile
import time
from pathlib import Path
from typing import Any

from engine_client import EngineClient, ensure_sdk_python, run_py_snippet
from verify_workflow import _cli_env, _run

_BASE_RB = """import { rulebook, buildRule } from "@threadify/rules";

export default rulebook("__BASE_NAME__", [
  buildRule("Block huge amount", {
    description: "Shared e2e guard rulebook",
    before: "submit_order",
    severity: "critical",
    check({ step, deny }) {
      if (Number(step?.context.amount ?? 0) > 1000) {
        deny("Amount exceeds base limit");
      }
    },
  }),
]);
"""

_CHILD_RB = """import { rulebook, buildRule } from "@threadify/rules";

export default rulebook(
  "__CHILD_NAME__",
  [
    buildRule("Match latest successful submit_order and auto-close", {
      description: "Verify cross-step successful context ignores failed steps, then close thread",
      on: "finalize_order",
      severity: "critical",
      check({ thread, step, violate, closeThread }) {
        const latest = thread.stepsNamed("submit_order").filter((s) => s.status === "success").at(-1);
        const tracking = latest?.context.tracking_number;
        if (!tracking || tracking !== step?.context.tracking_number) {
          violate("Tracking number mismatch against latest successful submit_order");
          return;
        }
        closeThread("Order finalized by rulebook");
      },
    }),
  ],
  { imports: ["__BASE_NAME__@1"] }
);
"""

_BACKTEST_FAIL_RB = """import { rulebook, buildRule } from "@threadify/rules";

export default rulebook(
  "__CHILD_NAME__",
  [
    buildRule("Flag every submit_order", {
      description: "Stricter backtest variant that flags existing orders",
      on: "submit_order",
      severity: "major",
      check({ violate }) {
        violate("Strict policy violation");
      },
    }),
  ],
  { imports: ["__BASE_NAME__@1"] }
);
"""

_RUN_ORDER_SCRIPT = """
import asyncio, json, os
from threadify import Threadify, ThreadOptions, WaitOptions

async def main():
    conn = await Threadify.connect(os.environ["E2E_URL"], os.environ["E2E_KEY"], service_name="rb-life-svc")
    mode = os.environ["E2E_ACTION"]
    rb = os.environ["E2E_RULEBOOK"]
    tkey = os.environ["E2E_THREAD_KEY"]
    try:
        if mode == "try_open":
            try:
                t = await conn.thread(tkey, ThreadOptions(label="Draft test", rulebook=rb))
                print("JSON_OUT:" + json.dumps({"outcome": "opened", "thread_id": t.thread_id}))
            except BaseException as exc:
                print("JSON_OUT:" + json.dumps({"outcome": "rejected", "error": str(exc)}))
            return

        t = await conn.thread(tkey, ThreadOptions(label="Live order", rulebook=rb, refs={"order_ref": os.environ["E2E_REF"]}))
        # 1. Imported base rule must deny amount > 1000 via can().
        try:
            deny_grant = await t.can("submit_order", WaitOptions(timeout=10), context={"amount": 5000})
            denied = getattr(deny_grant, "decision", "allowed")
        except BaseException as exc:
            denied = "denied" if "exceeds base limit" in str(exc) else f"error:{exc}"

        # 2. Cross-step successful context history: OLD (success) -> NEW (success) -> FAILED (failed must NOT overwrite NEW).
        async with t.step("submit_order", wait_for=True) as ctx:
            ctx.idempotency_key("sub-old")
            ctx.add_context({"amount": 100, "tracking_number": "OLD"})
        async with t.step("submit_order", wait_for=True) as ctx:
            ctx.idempotency_key("sub-new")
            ctx.add_context({"amount": 200, "tracking_number": "NEW"})
        try:
            async with t.step("submit_order", wait_for=True) as ctx:
                ctx.idempotency_key("sub-failed")
                ctx.add_context({"amount": 250, "tracking_number": "FAILED"})
                raise RuntimeError("carrier rejected")
        except RuntimeError:
            pass

        # 3. finalize_order with OLD or FAILED must violate (not close); NEW must pass and trigger ctx.closeThread().
        mismatches = {}
        for bad_val in ("OLD", "FAILED"):
            try:
                async with t.step("finalize_order", wait_for=True) as ctx:
                    ctx.idempotency_key(f"fin-{bad_val}")
                    ctx.add_context({"tracking_number": bad_val})
                mismatches[bad_val] = getattr(getattr(ctx.result, "validation", None), "decision", "passed")
            except BaseException as exc:
                val = getattr(exc, "validation", None)
                mismatches[bad_val] = getattr(val, "decision", "") or ("violated" if "violated" in str(exc).lower() else str(exc))

        async with t.step("finalize_order", wait_for=True) as ctx:
            ctx.idempotency_key("fin-new")
            ctx.add_context({"tracking_number": "NEW"})
        final_decision = getattr(getattr(ctx.result, "validation", None), "decision", "") or "passed"

        # 4. Subsequent step after ctx.closeThread() must be rejected (give autoclose a moment).
        late_outcome = "accepted"
        for _ in range(15):
            try:
                async with t.step("after_autoclose", wait_for=True) as ctx:
                    ctx.add_context({"late": True})
                await asyncio.sleep(0.2)
            except BaseException as exc:
                late_outcome = f"rejected:{exc}"
                break

        print("JSON_OUT:" + json.dumps({
            "thread_id": t.thread_id,
            "imported_deny": denied,
            "mismatches": mismatches,
            "final_decision": final_decision,
            "late_after_autoclose": late_outcome,
        }))
    finally:
        await conn.close()

asyncio.run(main())
"""


def verify_rulebook_lifecycle(
    *,
    engine_url: str,
    api_key: str,
    cli_bin: str,
    local_python_sdk: Path | None,
) -> dict[str, Any]:
    admin = EngineClient(engine_url, api_key)
    tag = f"rblife-{int(time.time()) % 100000}"
    base_name = f"{tag}-base"
    child_name = f"{tag}-child"
    venv_py = ensure_sdk_python(local_python_sdk)
    env = _cli_env(engine_url, api_key)

    workdir = Path(tempfile.mkdtemp(prefix="threadify-e2e-rblife-"))
    rb_dir = workdir / "threadify" / "rulebooks"
    rb_dir.mkdir(parents=True, exist_ok=True)
    created_threads: list[str] = []

    try:
        base_file = rb_dir / f"{base_name}.rulebook.ts"
        child_file = rb_dir / f"{child_name}.rulebook.ts"
        base_file.write_text(_BASE_RB.replace("__BASE_NAME__", base_name), encoding="utf-8")
        child_file.write_text(
            _CHILD_RB.replace("__CHILD_NAME__", child_name).replace("__BASE_NAME__", base_name),
            encoding="utf-8",
        )

        # 1. Sync base rulebook as DRAFT (no --publish) -> live thread against draft-only rulebook MUST fail closed.
        _run([cli_bin, "rule", "sync", str(base_file), "--yes", "--json"], cwd=workdir, env=env)
        draft_try = run_py_snippet(
            venv_py,
            _RUN_ORDER_SCRIPT,
            env={
                "E2E_URL": engine_url,
                "E2E_KEY": api_key,
                "E2E_ACTION": "try_open",
                "E2E_RULEBOOK": base_name,
                "E2E_THREAD_KEY": f"draft-check:{tag}",
                "E2E_REF": f"DRAFT-{tag}",
            },
        )
        assert draft_try["outcome"] == "rejected", f"Draft-only rulebook must reject live threads: {draft_try}"

        # 2. Publish base rulebook (draft -> live), then sync & publish child importing base@1.
        st_pub, body_pub = admin.request("POST", f"/v1/rulebooks/{base_name}/versions/1/status", {"status": "live"})
        assert st_pub == 200, f"Publishing base rulebook failed ({st_pub}): {body_pub}"

        _run([cli_bin, "rule", "sync", str(child_file), "--publish", "--yes", "--json"], cwd=workdir, env=env)

        # 3. Verify GraphQL `rulebookReach` shows child pinned to base@1.
        reach = admin.gql_ok(
            "query($n: String!) { rulebookReach(name: $n) { pinned { name } followingLatest { name } } }",
            {"n": base_name},
        )
        pinned_names = [x["name"] for x in (reach["rulebookReach"].get("pinned") or [])]
        assert child_name in pinned_names, f"Expected {child_name} in rulebookReach.pinned for {base_name}: {reach}"

        # 4. Run live workflow on child: imported base rule denies >1000, allowed step passes, finalize_order auto-closes!
        live = run_py_snippet(
            venv_py,
            _RUN_ORDER_SCRIPT,
            env={
                "E2E_URL": engine_url,
                "E2E_KEY": api_key,
                "E2E_ACTION": "run_live",
                "E2E_RULEBOOK": child_name,
                "E2E_THREAD_KEY": f"live-rb:{tag}",
                "E2E_REF": f"ORD-RB-{tag}",
            },
        )
        tid = live["thread_id"]
        created_threads.append(tid)
        assert live["imported_deny"] == "denied", f"Imported base@1 rule must deny over-limit can(): {live}"
        assert live["mismatches"] == {"OLD": "violated", "FAILED": "violated"}, (
            f"Cross-step history must violate OLD and FAILED tracking numbers: {live}"
        )
        assert live["final_decision"] == "passed", f"Latest successful NEW tracking must pass: {live}"
        assert live["late_after_autoclose"].startswith("rejected:"), (
            f"ctx.closeThread() must close thread and reject later steps: {live}"
        )

        # Confirm persisted thread status is closed (default for closeThread).
        gql_t = admin.gql_ok("query($id: ID!) { thread(id: $id) { status } }", {"id": tid})
        assert gql_t["thread"]["status"] == "closed", f"Auto-closed thread should be closed: {gql_t}"

        # 5. CLI `rule test` backtest: wait briefly for archiver flush, confirm unchanged passes and stricter variant catches regression!
        deadline = time.monotonic() + 10.0
        while time.monotonic() < deadline:
            hist = admin.gql_ok(
                "query($tid: String!) { stepHistory(threadId: $tid, stepName: \"submit_order\", limit: 5) { attempt } }",
                {"tid": tid},
            )
            if hist["stepHistory"]:
                break
            time.sleep(0.3)

        bt_pass = _run(
            [cli_bin, "rule", "test", str(child_file), "--rulebook", child_name, "--fail-on", "new-violations>0", "--json"],
            cwd=workdir,
            env=env,
            check=False,
        )
        assert bt_pass.returncode == 0, f"Unchanged rulebook backtest should pass:\n{bt_pass.stdout}\n{bt_pass.stderr}"

        child_file.write_text(
            _BACKTEST_FAIL_RB.replace("__CHILD_NAME__", child_name).replace("__BASE_NAME__", base_name),
            encoding="utf-8",
        )
        bt_fail = _run(
            [cli_bin, "rule", "test", str(child_file), "--rulebook", child_name, "--fail-on", "new-violations>0", "--json"],
            cwd=workdir,
            env=env,
            check=False,
        )
        assert bt_fail.returncode != 0, f"Stricter rulebook backtest should fail on new violations:\n{bt_fail.stdout}"

        return {
            "base_rulebook": base_name,
            "child_rulebook": child_name,
            "draft_rejected": True,
            "pinned_importers": pinned_names,
            "autoclosed_thread": tid,
            "backtest_caught_regression": True,
        }
    finally:
        if created_threads:
            admin.delete_threads(created_threads, include_running=True)
        admin.request("DELETE", f"/v1/rulebooks/{child_name}")
        admin.request("DELETE", f"/v1/rulebooks/{base_name}")
        shutil.rmtree(workdir, ignore_errors=True)
