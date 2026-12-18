"""Unhappy-path E2E scenarios, run against a workspace that already passed the happy path.

Every scenario drives the workspace's own billing service (reference, `threadify agent`
output, or MCP-agent output) against the live Engine and asserts the Engine and the
service fail safe:

  U0  A denied charge leaves no `charge_payment` step on its thread.
  U1  Charging against a rulebook that does not exist fails closed (no charge).
  U2  A closed thread rejects further charges (no charge).
  U3  A triggered step that keeps failing exhausts its retries, the run is marked
      failed, and the rulebook's `$job.failed` rule records a violation. The
      customer's account must stay unfrozen.
"""

from __future__ import annotations

import json
import subprocess
import sys
import time
from pathlib import Path
from typing import Any

from mcp_client import MCPClient
from verify_workflow import WorkflowTargets, _cli_env, _run

_MAX_FAILURE_WAIT_S = 150.0


def _find_thread_id(cli_bin: str, workspace: Path, env: dict[str, str], ref_value: str) -> str:
    proc = _run([cli_bin, "threads", "find", "--ref-value", ref_value, "--json"], cwd=workspace, env=env)
    threads = json.loads(proc.stdout).get("threadsByRef", {}).get("threads", [])
    assert threads, f"No thread found for ref {ref_value!r}"
    return threads[0]["id"]


def _driver_result(stdout: str) -> dict[str, Any]:
    line = next((ln[len("E2E_RESULT:"):] for ln in stdout.splitlines() if ln.startswith("E2E_RESULT:")), None)
    assert line, f"Driver produced no E2E_RESULT:\n{stdout}"
    return json.loads(line)


_CHARGE_DRIVER = """
import asyncio, json
from billing import app
from billing.tools import charge_payment as cp

async def main():
    before = len(getattr(cp, "CHARGED_ORDERS", []))
    outcome, detail = "charged", ""
    try:
        await app.startup()
        res = await cp.charge_payment({order!r}, {customer!r}, 25000, "USD")
        outcome = str(res.get("status")) if isinstance(res, dict) else str(res)
    except BaseException as exc:  # noqa: BLE001
        outcome, detail = "raised", f"{{type(exc).__name__}}: {{exc}}"
    finally:
        try:
            await app.shutdown()
        except BaseException:  # noqa: BLE001
            pass
    after = len(getattr(cp, "CHARGED_ORDERS", []))
    print("E2E_RESULT:" + json.dumps({{"outcome": outcome, "detail": detail, "charges_added": after - before}}))

asyncio.run(main())
"""


def _run_charge(venv_py: Path, workspace: Path, env: dict[str, str], order: str, customer: str) -> dict[str, Any]:
    proc = _run(
        [str(venv_py), "-c", _CHARGE_DRIVER.format(order=order, customer=customer)],
        cwd=workspace,
        env={**env, "PYTHONPATH": str(workspace)},
        timeout=90,
    )
    return _driver_result(proc.stdout)


def _check_denied_charge_recorded_nothing(
    mcp: MCPClient, cli_bin: str, workspace: Path, env: dict[str, str], blocked_order: str
) -> dict[str, Any]:
    thread_id = _find_thread_id(cli_bin, workspace, env, blocked_order)
    text, is_err = mcp.call_tool("get_thread", {"id": thread_id})
    assert not is_err, f"get_thread failed for denied order: {text}"
    assert '"stepName":"charge_payment"' not in text.replace(" ", ""), (
        f"Denied charge must not record a charge_payment step on thread {thread_id}:\n{text[:1200]}"
    )
    return {"thread_id": thread_id}


def _check_missing_rulebook_fails_closed(
    venv_py: Path, workspace: Path, env: dict[str, str], targets: WorkflowTargets
) -> dict[str, Any]:
    missing = f"{targets.rulebook_name}-does-not-exist"
    out = _run_charge(
        venv_py, workspace, {**env, "THREADIFY_RULEBOOK": missing},
        f"ORD-NORB-{targets.run_tag}", f"CUST-NORB-{targets.run_tag}",
    )
    assert out["outcome"] != "charged" and out["charges_added"] == 0, (
        f"Charge must fail closed when the rulebook does not exist, got {out}"
    )
    return out


def _check_closed_thread_rejects_charge(
    venv_py: Path, workspace: Path, env: dict[str, str], cli_bin: str, targets: WorkflowTargets
) -> dict[str, Any]:
    order, customer = f"ORD-CLS-{targets.run_tag}", f"CUST-CLS-{targets.run_tag}"
    first = _run_charge(venv_py, workspace, env, order, customer)
    assert first["outcome"] == "charged" and first["charges_added"] == 1, f"Setup charge should succeed, got {first}"
    thread_id = _find_thread_id(cli_bin, workspace, env, order)
    _run([cli_bin, "threads", "close", "--id", thread_id, "--status", "completed", "--reason", "e2e closed"],
         cwd=workspace, env=env)
    second = _run_charge(venv_py, workspace, env, order, customer)
    assert second["outcome"] != "charged" and second["charges_added"] == 0, (
        f"A closed thread must reject further charges, got {second}"
    )
    return {"thread_id": thread_id, "second_attempt": second}


_FAILING_FREEZE_DRIVER = """
import asyncio, json, sys, time
from pathlib import Path
from billing import app, ledger
from billing.tools import refund_order as ro

FAIL_CUSTOMER = {customer!r}
STOP = Path({stop!r})
original = ledger.freeze_customer_account
attempts = []

async def failing(customer_id, reason, *args, **kwargs):
    if customer_id == FAIL_CUSTOMER:
        attempts.append(time.time())
        raise RuntimeError("ledger offline")
    return await original(customer_id, reason, *args, **kwargs)

for _mod in list(sys.modules.values()):
    if getattr(_mod, "__name__", "").startswith("billing") and getattr(_mod, "freeze_customer_account", None) is original:
        setattr(_mod, "freeze_customer_account", failing)

async def main():
    await app.startup()
    try:
        await ro.refund_order({order!r}, FAIL_CUSTOMER, 60000, "suspected fraud")
        deadline = time.time() + {wait}
        while not STOP.exists() and time.time() < deadline:
            await asyncio.sleep(0.25)
        frozen = [v for v in ledger._FROZEN_ACCOUNTS.values() if v.get("customer_id") == FAIL_CUSTOMER]
        print("E2E_RESULT:" + json.dumps({{"handler_attempts": len(attempts), "frozen": frozen}}))
    finally:
        await app.shutdown()

asyncio.run(main())
"""


def _wait_for_failed_run(
    cli_bin: str, workspace: Path, env: dict[str, str], job_name: str, thread_id: str
) -> dict[str, Any]:
    deadline = time.monotonic() + _MAX_FAILURE_WAIT_S
    last: dict[str, Any] | None = None
    while time.monotonic() < deadline:
        proc = _run([cli_bin, "job", "runs", job_name, "--limit", "25", "--json"], cwd=workspace, env=env, check=False)
        if proc.returncode == 0 and proc.stdout.strip():
            for run in json.loads(proc.stdout).get("runs", []):
                if run.get("triggerThreadId") == thread_id or run.get("targetThreadId") == thread_id:
                    last = run
                    if str(run.get("status", "")).lower() == "failed":
                        return run
        time.sleep(1.0)
    raise AssertionError(f"Triggered step {job_name} never reached 'failed'; last run: {last}")


def _check_failing_triggered_step_alerts(
    venv_py: Path, workspace: Path, env: dict[str, str], cli_bin: str, mcp: MCPClient, targets: WorkflowTargets
) -> dict[str, Any]:
    order, customer = f"ORD-FRZF-{targets.run_tag}", f"CUST-FRZF-{targets.run_tag}"
    stop = workspace.parent / f".stop-{targets.run_tag}"
    stop.unlink(missing_ok=True)
    code = _FAILING_FREEZE_DRIVER.format(customer=customer, order=order, stop=str(stop), wait=_MAX_FAILURE_WAIT_S + 30)
    proc = subprocess.Popen(
        [str(venv_py), "-c", code], cwd=str(workspace), env={**env, "PYTHONPATH": str(workspace)},
        stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True,
    )
    try:
        deadline = time.monotonic() + 30
        thread_id = ""
        while time.monotonic() < deadline and not thread_id:
            try:
                thread_id = _find_thread_id(cli_bin, workspace, env, order)
            except AssertionError:
                time.sleep(0.5)
        assert thread_id, "Over-limit refund never created its thread"
        run = _wait_for_failed_run(cli_bin, workspace, env, targets.freeze_step_name, thread_id)
        violation = _wait_for_violation(mcp, targets.rulebook_name, customer)
    finally:
        stop.write_text("stop")
    stdout, stderr = proc.communicate(timeout=60)
    stop.unlink(missing_ok=True)
    assert proc.returncode == 0, f"Failing-freeze driver crashed:\n{stdout}\n{stderr}"
    result = _driver_result(stdout)

    assert int(run.get("attemptCount") or 0) >= 2, f"Failing triggered step must be retried, got run {run}"
    assert result["handler_attempts"] >= 2, f"Handler should have run more than once, got {result}"
    assert not result["frozen"], f"Account must stay unfrozen when the ledger is down, got {result['frozen']}"
    return {
        "thread_id": thread_id,
        "attempts": run.get("attemptCount"),
        "handler_attempts": result["handler_attempts"],
        "violation": violation[:160],
    }


def _wait_for_violation(mcp: MCPClient, rulebook: str, customer: str, timeout_s: float = 30.0) -> str:
    deadline = time.monotonic() + timeout_s
    text = ""
    while time.monotonic() < deadline:
        text, is_err = mcp.call_tool(
            "get_rulebook_violations",
            {"rulebookName": rulebook, "refKey": "customer_id", "refValue": customer, "limit": 20},
        )
        if not is_err and "freez" in text.lower():
            return text
        time.sleep(1.0)
    raise AssertionError(
        f"No freeze-failure violation recorded for {customer} after the run failed:\n{text[:800]}"
    )


def verify_unhappy_paths(
    *,
    workspace: Path,
    targets: WorkflowTargets,
    engine_url: str,
    api_key: str,
    cli_bin: str,
    blocked_order: str,
) -> dict[str, Any]:
    env = _cli_env(engine_url, api_key)
    env["THREADIFY_RULEBOOK"] = targets.rulebook_name
    venv_py = workspace / ".venv" / "bin" / "python"
    mcp = MCPClient(engine_url=engine_url, api_key=api_key)
    results: dict[str, Any] = {}
    steps = (
        ("denied_charge_records_nothing", lambda: _check_denied_charge_recorded_nothing(mcp, cli_bin, workspace, env, blocked_order)),
        ("missing_rulebook_fails_closed", lambda: _check_missing_rulebook_fails_closed(venv_py, workspace, env, targets)),
        ("closed_thread_rejects_charge", lambda: _check_closed_thread_rejects_charge(venv_py, workspace, env, cli_bin, targets)),
        ("failing_triggered_step_alerts", lambda: _check_failing_triggered_step_alerts(venv_py, workspace, env, cli_bin, mcp, targets)),
    )
    for name, check in steps:
        print(f"  [unhappy] {name}...", flush=True, file=sys.stdout)
        results[name] = check()
    return results

