#!/usr/bin/env python3
"""Main real-world E2E runner for Threadify Engine, MCP, SDK, and CLI.

Modes:
  mcp-protocol  Verify live MCP 2026-07-28 protocol, skills digests, stub versions, mutation guard
  focused       Run focused Engine contract suites (auth/GraphQL, teams, lifecycle, rulebooks, profiles/integrity, cross-SDK)
  workflow      MCP protocol + deterministic golden reference live Engine E2E (zero LLM cost)
  engine        MCP protocol + workflow + all focused Engine contract suites (zero LLM cost)
"""

from __future__ import annotations

import argparse
import json
import os
import shutil
import subprocess
import sys
import tempfile
import time
from pathlib import Path
from typing import Any

HERE = Path(__file__).resolve().parent
REPO_ROOT = HERE.parents[1]
sys.path.insert(0, str(HERE))

from mcp_client import MCPClient, load_cli_auth  # noqa: E402
from mock_stripe import MockStripeServer  # noqa: E402
from verify_billing_oauth import verify_billing_oauth  # noqa: E402
from verify_graphql_auth import verify_graphql_auth  # noqa: E402
from verify_mcp_protocol import verify_mcp_protocol  # noqa: E402
from verify_profiles_integrity import verify_profiles_integrity  # noqa: E402
from verify_rulebook_lifecycle import verify_rulebook_lifecycle  # noqa: E402
from verify_sdk_parity import verify_sdk_parity  # noqa: E402
from verify_teams_isolation import verify_teams_isolation  # noqa: E402
from verify_thread_lifecycle import verify_thread_lifecycle  # noqa: E402
from verify_unhappy import verify_unhappy_paths  # noqa: E402
from verify_workflow import WorkflowTargets, verify_live_workflow  # noqa: E402

FOCUSED_SUITES = (
    "graphql-auth",
    "billing-oauth",
    "teams-isolation",
    "thread-lifecycle",
    "rulebook-lifecycle",
    "profiles-integrity",
    "sdk-parity",
)


def _find_cli() -> str:
    env_cli = os.environ.get("THREADIFY_CLI_BIN")
    if env_cli and Path(env_cli).exists():
        return env_cli
    for cand in (Path.home() / ".local" / "bin" / "threadify", shutil.which("threadify")):
        if cand and Path(cand).exists():
            return str(cand)
    raise RuntimeError("Could not locate `threadify` CLI binary (set THREADIFY_CLI_BIN)")


def _local_python_sdk() -> Path | None:
    if os.environ.get("E2E_USE_PYPI_SDK") == "1" or os.environ.get("E2E_USE_PUBLISHED_SDKS") == "1":
        return None
    env_path = os.environ.get("THREADIFY_PYTHON_SDK_PATH")
    if env_path:
        return Path(env_path)
    default_local = REPO_ROOT / "threadify-sdk-python"
    return default_local if default_local.exists() else None


def _make_targets(prefix: str, receipts_url: str) -> WorkflowTargets:
    tag = f"{prefix}_{int(time.time()) % 100000}"
    slug = tag.replace("_", "-")
    return WorkflowTargets(
        run_tag=tag,
        rulebook_name=f"{slug}-payment-guards",
        receipt_job_name=f"{tag}_payment_receipt",
        freeze_step_name=f"{tag}_freeze_account",
        receipts_url=receipts_url,
    )


def _init_git_repo(workspace: Path) -> None:
    subprocess.run(["git", "init", "-q"], cwd=str(workspace), check=True)
    subprocess.run(["git", "config", "user.email", "e2e@threadify.test"], cwd=str(workspace), check=True)
    subprocess.run(["git", "config", "user.name", "Threadify E2E"], cwd=str(workspace), check=True)
    subprocess.run(["git", "add", "."], cwd=str(workspace), check=True)
    subprocess.run(["git", "commit", "-q", "-m", "initial billing service"], cwd=str(workspace), check=True)


def _prepare_reference_workspace(dst: Path, targets: WorkflowTargets) -> None:
    shutil.copytree(HERE / "reference", dst)
    replacements = {
        "__RULEBOOK_NAME__": targets.rulebook_name,
        "__RECEIPT_JOB_NAME__": targets.receipt_job_name,
        "__FREEZE_STEP_NAME__": targets.freeze_step_name,
        "__RECEIPTS_URL__": targets.receipts_url,
    }
    for p in dst.rglob("*"):
        if p.is_file() and p.suffix in {".py", ".ts", ".toml"}:
            text = p.read_text(encoding="utf-8")
            for k, v in replacements.items():
                text = text.replace(k, v)
            p.write_text(text, encoding="utf-8")
    # Rename template files to match target names
    (dst / "threadify" / "rulebooks" / "payment-guards.rulebook.ts").rename(
        dst / "threadify" / "rulebooks" / f"{targets.rulebook_name}.rulebook.ts"
    )
    (dst / "threadify" / "jobs" / "payment_receipt_requested.job.ts").rename(
        dst / "threadify" / "jobs" / f"{targets.receipt_job_name}.job.ts"
    )
    _init_git_repo(dst)


def _run_focused_suites(
    *,
    selected: list[str],
    engine_url: str,
    api_key: str,
    cli_bin: str,
    local_sdk: Path | None,
) -> dict[str, Any]:
    runners = {
        "graphql-auth": lambda: verify_graphql_auth(
            engine_url=engine_url, api_key=api_key, local_python_sdk=local_sdk
        ),
        "billing-oauth": lambda: verify_billing_oauth(
            engine_url=engine_url, api_key=api_key
        ),
        "teams-isolation": lambda: verify_teams_isolation(
            engine_url=engine_url, api_key=api_key, local_python_sdk=local_sdk
        ),
        "thread-lifecycle": lambda: verify_thread_lifecycle(
            engine_url=engine_url, api_key=api_key, local_python_sdk=local_sdk
        ),
        "rulebook-lifecycle": lambda: verify_rulebook_lifecycle(
            engine_url=engine_url, api_key=api_key, cli_bin=cli_bin, local_python_sdk=local_sdk
        ),
        "profiles-integrity": lambda: verify_profiles_integrity(
            engine_url=engine_url, api_key=api_key, cli_bin=cli_bin, local_python_sdk=local_sdk
        ),
        "sdk-parity": lambda: verify_sdk_parity(
            engine_url=engine_url, api_key=api_key, local_python_sdk=local_sdk
        ),
    }
    results: dict[str, Any] = {}
    for name in selected:
        t0 = time.monotonic()
        print(f"  [focused] {name}...", flush=True)
        res = runners[name]()
        elapsed = round(time.monotonic() - t0, 2)
        results[name] = {**res, "elapsed_s": elapsed}
        print(f"  PASS focused/{name} ({elapsed}s)", flush=True)
    return results


def main() -> int:
    parser = argparse.ArgumentParser(description="Threadify real-world E2E suite")
    parser.add_argument(
        "--mode",
        choices=["mcp-protocol", "focused", "workflow", "engine"],
        default="workflow",
    )
    parser.add_argument(
        "--suite",
        action="append",
        choices=list(FOCUSED_SUITES),
        default=None,
        help="Run only specific focused suite(s) (repeatable; implies focused execution)",
    )
    parser.add_argument("--strict-http", action="store_true", help="Require loopback mock Stripe HTTP completion")
    parser.add_argument("--no-unhappy", action="store_true", help="Skip unhappy-path scenarios")
    parser.add_argument("--keep-workdir", action="store_true", help="Keep temporary workspace directories on exit")
    args = parser.parse_args()

    engine_url, api_key = load_cli_auth()
    cli_bin = _find_cli()
    local_sdk = _local_python_sdk()

    report: dict[str, Any] = {
        "engine_url": engine_url,
        "cli_bin": cli_bin,
        "local_python_sdk": str(local_sdk) if local_sdk else "pypi",
        "results": {},
    }

    if args.suite and args.mode == "workflow":
        args.mode = "focused"

    # Focused-only runs skip the MCP protocol preamble unless mode includes it.
    if args.mode != "focused":
        print("[1/N] Verifying live Engine MCP 2026-07-28 protocol & skills...", flush=True)
        mcp_summary = verify_mcp_protocol(MCPClient(engine_url=engine_url, api_key=api_key))
        report["results"]["mcp_protocol"] = mcp_summary
        print(f"  PASS mcp_protocol: {json.dumps(mcp_summary)}", flush=True)
        if args.mode == "mcp-protocol":
            print(json.dumps(report, indent=2))
            return 0

    if args.mode in {"focused", "engine"}:
        selected = args.suite or list(FOCUSED_SUITES)
        print(f"\n=== Running focused Engine suites: {', '.join(selected)} ===", flush=True)
        report["results"]["focused"] = _run_focused_suites(
            selected=selected,
            engine_url=engine_url,
            api_key=api_key,
            cli_bin=cli_bin,
            local_sdk=local_sdk,
        )
        if args.mode == "focused":
            print("\n=== E2E REPORT ===")
            print(json.dumps(report, indent=2))
            return 0

    modes_to_run = ["workflow"]

    for mode in modes_to_run:
        workdir = Path(tempfile.mkdtemp(prefix=f"threadify-e2e-{mode}-"))
        workspace = workdir / "billing-service"
        print(f"\n=== Running E2E mode: {mode} (workdir={workspace}) ===", flush=True)
        try:
            with MockStripeServer() as mock_stripe:
                targets = _make_targets(f"e2e_{mode}", mock_stripe.receipts_url)
                mode_report: dict[str, Any] = {"targets": targets.__dict__}

                _prepare_reference_workspace(workspace, targets)

                print(f"  [{mode}] Verifying live workflow execution on Engine...", flush=True)
                wf_summary = verify_live_workflow(
                    workspace=workspace,
                    targets=targets,
                    engine_url=engine_url,
                    api_key=api_key,
                    cli_bin=cli_bin,
                    mock_stripe=mock_stripe,
                    local_python_sdk=local_sdk,
                    strict_http=args.strict_http,
                )
                mode_report["workflow"] = wf_summary
                if not args.no_unhappy:
                    print(f"  [{mode}] Verifying unhappy paths...", flush=True)
                    mode_report["unhappy"] = verify_unhappy_paths(
                        workspace=workspace,
                        targets=targets,
                        engine_url=engine_url,
                        api_key=api_key,
                        cli_bin=cli_bin,
                        blocked_order=wf_summary["blocked_order"],
                    )
                report["results"][mode] = mode_report
                print(
                    f"  PASS {mode}: thread={wf_summary['thread_id'][:8]} "
                    f"freeze={wf_summary['freeze_run_status']} "
                    f"receipt={wf_summary['receipt_delivery']} "
                    f"blocked_reason={wf_summary['blocked_reason']!r} "
                    f"unhappy={'skipped' if args.no_unhappy else len(mode_report['unhappy'])}",
                    flush=True,
                )
        finally:
            if args.keep_workdir:
                print(f"  Kept workdir: {workspace}", flush=True)
            else:
                shutil.rmtree(workdir, ignore_errors=True)

    print("\n=== E2E REPORT ===")
    print(json.dumps(report, indent=2))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
