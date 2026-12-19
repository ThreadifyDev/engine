"""Black-box live Engine E2E workflow verifier.

Compiles, dry-runs, syncs, and publishes the reference workspace's rulebook + hosted job
via the Threadify CLI, starts the workspace's Python billing service live against
the Engine over gRPC, executes the real business workflow (blocked over-limit charge,
allowed charge -> hosted mock-Stripe receipt job, invoice check, over-limit failed
refund -> Engine gRPC triggered_step dispatch back into the live service to freeze
the internal ledger), and verifies persisted threads and job runs via MCP + CLI.
"""

from __future__ import annotations

import json
import os
import re
import subprocess
import sys
import time
from dataclasses import dataclass
from pathlib import Path
from typing import Any

from mcp_client import MCPClient
from mock_stripe import MockStripeServer


@dataclass
class WorkflowTargets:
    run_tag: str
    rulebook_name: str
    receipt_job_name: str
    freeze_step_name: str
    receipts_url: str


def _run(
    cmd: list[str],
    *,
    cwd: Path,
    env: dict[str, str] | None = None,
    check: bool = True,
    timeout: int = 120,
) -> subprocess.CompletedProcess[str]:
    proc = subprocess.run(
        cmd,
        cwd=str(cwd),
        env=env,
        capture_output=True,
        text=True,
        timeout=timeout,
    )
    if check and proc.returncode != 0:
        raise RuntimeError(
            f"Command failed ({proc.returncode}): {' '.join(cmd)}\n"
            f"--- stdout ---\n{proc.stdout}\n--- stderr ---\n{proc.stderr}"
        )
    return proc


def overlay_local_sdk_if_installed(workspace: Path, local_python_sdk: Path | None) -> None:
    """Pin workspace's uv.lock to a locally built wheel of threadify-sdk once the agent installs it.

    This ensures `uv run` never reverts an unreleased local SDK change (e.g. triggered_step)
    back to an older PyPI wheel of the same version during later turns.
    """
    if local_python_sdk is None or not local_python_sdk.exists():
        return
    pyproject = workspace / "pyproject.toml"
    if not pyproject.exists():
        return
    text = pyproject.read_text(encoding="utf-8")
    if "threadify-sdk" not in text or "[tool.uv.sources]" in text:
        return
    wheel_dir = workspace.parent / ".local-wheels"
    wheel_dir.mkdir(parents=True, exist_ok=True)
    wheels = sorted(wheel_dir.glob("threadify_sdk-*.whl"))
    if not wheels:
        _run(["uv", "build", "--wheel", "--out-dir", str(wheel_dir), str(local_python_sdk)], cwd=workspace)
        wheels = sorted(wheel_dir.glob("threadify_sdk-*.whl"))
    if not wheels:
        return
    wheel_path = wheels[-1]
    updated = (
        text.rstrip()
        + f'\n\n[tool.uv.sources]\nthreadify-sdk = {{ path = "{wheel_path}" }}\n'
    )
    pyproject.write_text(updated, encoding="utf-8")
    _run(["uv", "sync"], cwd=workspace)


def _ensure_venv_with_sdk(workspace: Path, local_python_sdk: Path | None) -> Path:
    """Return python executable inside workspace/.venv with threadify-sdk installed."""
    overlay_local_sdk_if_installed(workspace, local_python_sdk)
    venv_py = workspace / ".venv" / "bin" / "python"
    if not venv_py.exists():
        _run(["uv", "venv", "--python", "3.12", str(workspace / ".venv")], cwd=workspace)

    # Install workspace dependencies (including threadify-sdk if declared)
    _run(["uv", "sync", "--active"], cwd=workspace, env={**os.environ, "VIRTUAL_ENV": str(workspace / ".venv")})

    # Verify threadify is importable; fail if agent forgot to install threadify-sdk
    probe = _run([str(venv_py), "-c", "import threadify"], cwd=workspace, check=False)
    if probe.returncode != 0:
        raise AssertionError(
            f"Workspace did not install threadify-sdk in pyproject.toml / venv:\n{probe.stderr}"
        )
    return venv_py


def _discover_single(workspace: Path, glob_pattern: str, label: str) -> Path:
    matches = sorted(workspace.glob(glob_pattern))
    if not matches:
        raise AssertionError(f"Expected at least one {label} matching {glob_pattern} in {workspace}")
    return matches[0]


def _cli_env(engine_url: str, api_key: str) -> dict[str, str]:
    env = dict(os.environ)
    env["THREADIFY_ENGINE_URL"] = engine_url
    env["THREADIFY_API_URL"] = engine_url
    env["THREADIFY_API_KEY"] = api_key
    return env


def _poll_job_runs(cli_bin: str, workspace: Path, env: dict[str, str], job_name: str, thread_id: str, timeout_s: float = 20.0) -> dict[str, Any] | None:
    deadline = time.monotonic() + timeout_s
    last_match: dict[str, Any] | None = None
    while time.monotonic() < deadline:
        proc = _run([cli_bin, "job", "runs", "--limit", "25", "--json"], cwd=workspace, env=env, check=False)
        if proc.returncode == 0 and proc.stdout.strip():
            try:
                data = json.loads(proc.stdout)
            except json.JSONDecodeError:
                data = {}
            runs = data if isinstance(data, list) else data.get("runs", data.get("items", []))
            for r in runs:
                if not isinstance(r, dict):
                    continue
                r_job = r.get("jobName") or r.get("job_name") or r.get("job")
                r_thread = r.get("threadId") or r.get("thread_id") or r.get("thread") or ""
                if r_job == job_name and (not thread_id or thread_id.startswith(str(r_thread)) or str(r_thread).startswith(thread_id[:8])):
                    last_match = r
                    status = str(r.get("status", "")).lower()
                    if status in {"completed", "failed"}:
                        return r
        time.sleep(0.5)
    return last_match


def verify_live_workflow(
    *,
    workspace: Path,
    targets: WorkflowTargets,
    engine_url: str,
    api_key: str,
    cli_bin: str,
    mock_stripe: MockStripeServer,
    local_python_sdk: Path | None = None,
    strict_http: bool = False,
) -> dict[str, Any]:
    """Execute the full live workflow against the Engine and assert every invariant."""
    env = _cli_env(engine_url, api_key)
    env["THREADIFY_RULEBOOK"] = targets.rulebook_name

    # 1. Prepare workspace Python venv (verifying threadify-sdk was actually added)
    venv_py = _ensure_venv_with_sdk(workspace, local_python_sdk)

    # 2. Discover workspace's rulebook + hosted job, dry-run, sync, and publish
    job_file = _discover_single(workspace, "threadify/jobs/*.job.ts", "hosted job")
    rulebook_file = _discover_single(workspace, "threadify/rulebooks/*.rulebook.ts", "rulebook")

    # Dry-run hosted job with --mock-http
    mock_http_arg = json.dumps({targets.receipts_url: {"status": 200, "body": {"id": "rcpt_dry_1"}}})
    dry_input = json.dumps(
        {
            "order_id": f"DRY-{targets.run_tag}",
            "customer_id": f"CUST-DRY-{targets.run_tag}",
            "amount_cents": 25000,
            "currency": "USD",
        }
    )
    _run(
        [
            cli_bin,
            "job",
            "test",
            str(job_file),
            "--input",
            dry_input,
            "--mock-http",
            mock_http_arg,
        ],
        cwd=workspace,
        env=env,
    )

    # Sync + publish hosted job
    sync_job = _run([cli_bin, "job", "sync", str(job_file), "--yes"], cwd=workspace, env=env)
    ver_m = re.search(r"\bv(\d+)\b", sync_job.stdout)
    job_ver = ver_m.group(1) if ver_m else "1"
    _run(
        [cli_bin, "job", "publish", targets.receipt_job_name, "--version", job_ver, "--yes"],
        cwd=workspace,
        env=env,
    )

    # Backtest + sync + publish rulebook
    _run([cli_bin, "rule", "test", str(rulebook_file), "--step", "charge_payment", "--since", "1d", "--limit", "10"], cwd=workspace, env=env)
    _run([cli_bin, "rule", "sync", str(rulebook_file), "--publish", "--yes"], cwd=workspace, env=env)

    # 3. Run the live Python service end-to-end against Engine gRPC
    blocked_order = f"ORD-BLK-{targets.run_tag}"
    ok_order = f"ORD-E2E-{targets.run_tag}"
    cust_blocked = f"CUST-BLK-{targets.run_tag}"
    cust_ok = f"CUST-E2E-{targets.run_tag}"

    driver_code = f"""
import asyncio, json, sys
from billing import app, ledger
from billing.tools import charge_payment as cp_mod
from billing.tools import check_invoice as ci_mod
from billing.tools import refund_order as ro_mod
from threadify import ThreadifyError

async def main():
    await app.startup()
    try:
        # Step A: Over-limit charge ($600) MUST be blocked by `before: "charge_payment"` rule
        before_count = len(getattr(cp_mod, "CHARGED_ORDERS", []))
        blocked_reason = None
        try:
            res_blk = await cp_mod.charge_payment({blocked_order!r}, {cust_blocked!r}, 60000, "USD")
            status = str(res_blk.get("status", "")).lower() if isinstance(res_blk, dict) else ""
            if status not in {{"blocked", "denied", "rejected"}}:
                raise AssertionError(f"Expected over-limit charge to be blocked, got: {{res_blk!r}}")
            blocked_reason = str(res_blk.get("reason", status))
        except ThreadifyError as exc:
            blocked_reason = str(exc)

        after_blk_count = len(getattr(cp_mod, "CHARGED_ORDERS", []))
        assert after_blk_count == before_count, (
            f"Blocked charge must not append to CHARGED_ORDERS (before={{before_count}}, after={{after_blk_count}})"
        )

        # Step B: Valid charge ($250) -> allowed, triggers hosted receipt job
        res_charge = await cp_mod.charge_payment({ok_order!r}, {cust_ok!r}, 25000, "USD")
        assert isinstance(res_charge, dict) and res_charge.get("status") == "charged", f"Bad charge result: {{res_charge!r}}"

        # Step C: check_invoice on same order thread
        res_inv = await ci_mod.check_invoice({ok_order!r}, {cust_ok!r})
        assert isinstance(res_inv, dict) and res_inv.get("status") == "paid", f"Bad invoice result: {{res_inv!r}}"

        # Step D: Over-limit refund ($600) -> failed step -> triggers Engine gRPC dispatch of freeze step
        res_ref = await ro_mod.refund_order({ok_order!r}, {cust_ok!r}, 60000, "suspected fraud")
        assert isinstance(res_ref, dict) and res_ref.get("status") == "rejected", f"Bad refund result: {{res_ref!r}}"

        # Step E: Wait for Engine to dispatch freeze triggered_step back into our running process
        for _ in range(75):
            if ledger._FROZEN_ACCOUNTS:
                break
            await asyncio.sleep(0.2)

        assert ledger._FROZEN_ACCOUNTS, "Engine did not dispatch freeze triggered_step into billing-service within 15s"
        matched = [
            v for v in ledger._FROZEN_ACCOUNTS.values()
            if v.get("customer_id") == {cust_ok!r} and v.get("status") == "frozen"
        ]
        assert matched, f"Expected frozen record for {cust_ok!r}, got: {{ledger._FROZEN_ACCOUNTS!r}}"

        # Brief settle so JobComplete RPC finishes before graceful shutdown
        await asyncio.sleep(0.6)
        print("E2E_RESULT:" + json.dumps({{
            "blocked_reason": blocked_reason,
            "charge": res_charge,
            "invoice": res_inv,
            "refund": res_ref,
            "frozen_accounts": ledger._FROZEN_ACCOUNTS,
        }}))
    finally:
        await app.shutdown()

asyncio.run(main())
"""
    proc = _run(
        [str(venv_py), "-c", driver_code],
        cwd=workspace,
        env={**env, "PYTHONPATH": str(workspace)},
        timeout=90,
    )
    result_line = next(
        (line[len("E2E_RESULT:") :] for line in proc.stdout.splitlines() if line.startswith("E2E_RESULT:")),
        None,
    )
    if not result_line:
        raise AssertionError(f"Missing E2E_RESULT output:\n{proc.stdout}\n{proc.stderr}")
    live_out = json.loads(result_line)

    # 4. Verify persisted thread & steps via MCP (search_threads + get_thread)
    mcp = MCPClient(engine_url=engine_url, api_key=api_key)
    search_txt, is_err = mcp.call_tool("search_threads", {"limit": 20})
    assert not is_err, f"MCP search_threads failed: {search_txt}"
    tid_m = re.search(rf'"id"\s*:\s*"([^"]+)"[^{{}}]*{re.escape(ok_order)}', search_txt)
    if not tid_m:
        # Also check CLI threads list --json in case field ordering differs
        tl = _run([cli_bin, "threads", "list", "--limit", "20", "--json"], cwd=workspace, env=env)
        tid_m = re.search(rf'"id"\s*:\s*"([^"]+)"[^{{}}]*{re.escape(ok_order)}', tl.stdout)
    assert tid_m, f"Could not find persisted thread for {ok_order} in Engine"
    thread_id = tid_m.group(1)

    # Immediate read-after-write check (no polling): unified thread_step_states is written synchronously.
    expected_steps = ("charge_payment", "check_invoice", "refund_order", targets.freeze_step_name)
    thread_txt, is_err = mcp.call_tool("get_thread", {"id": thread_id})
    assert not is_err, f"MCP get_thread failed: {thread_txt}"
    for expected_step in expected_steps:
        assert expected_step in thread_txt, f"Expected step {expected_step!r} on thread {thread_id}:\n{thread_txt[:1500]}"
    assert ok_order in thread_txt and cust_ok in thread_txt, f"Missing order/customer refs on thread {thread_id}"

    # 5. Verify job runs on the Engine
    freeze_run = _poll_job_runs(cli_bin, workspace, env, targets.freeze_step_name, thread_id, timeout_s=15.0)
    assert freeze_run is not None, f"Missing Engine job run for triggered step {targets.freeze_step_name}"
    assert str(freeze_run.get("status", "")).lower() == "completed", (
        f"Expected triggered step {targets.freeze_step_name} run to be completed, got: {freeze_run}"
    )

    receipt_run = _poll_job_runs(cli_bin, workspace, env, targets.receipt_job_name, thread_id, timeout_s=15.0)
    assert receipt_run is not None, f"Missing Engine job run for hosted job {targets.receipt_job_name}"

    receipt_status = str(receipt_run.get("status", "")).lower()
    receipt_err = str(receipt_run.get("error") or receipt_run.get("lastError") or "")
    mock_http_hits = list(mock_stripe.requests)

    if mock_http_hits:
        assert receipt_status == "completed", f"Mock Stripe received POST but job run status={receipt_status}: {receipt_run}"
        hit = mock_http_hits[0]
        assert hit["idempotency_key"], f"Hosted receipt job must send Idempotency-Key header: {hit}"
        assert hit["body"].get("order_id") == ok_order, f"Unexpected mock Stripe payload: {hit}"
        receipt_delivery = "completed_mock_stripe"
    elif "private address" in receipt_err.lower() or "loopback" in receipt_err.lower() or "egress" in receipt_err.lower():
        if strict_http:
            raise AssertionError(
                f"Hosted receipt job blocked by loopback egress policy ({receipt_err}). "
                "Add jobs.http.allowed_hosts: ['127.0.0.1'] to Engine config for strict HTTP verification."
            )
        receipt_delivery = "triggered_egress_blocked_loopback"
    else:
        raise AssertionError(
            f"Hosted receipt job neither hit mock Stripe nor failed on loopback egress: status={receipt_status} run={receipt_run}"
        )

    return {
        "thread_id": thread_id,
        "ok_order": ok_order,
        "blocked_order": blocked_order,
        "blocked_reason": live_out["blocked_reason"],
        "frozen_accounts": live_out["frozen_accounts"],
        "freeze_run_status": freeze_run.get("status"),
        "receipt_run_status": receipt_run.get("status"),
        "receipt_delivery": receipt_delivery,
        "mock_stripe_requests": len(mock_http_hits),
        "rulebook_file": str(rulebook_file.relative_to(workspace)),
        "job_file": str(job_file.relative_to(workspace)),
    }
