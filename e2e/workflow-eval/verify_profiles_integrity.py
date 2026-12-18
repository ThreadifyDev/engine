"""Focused E2E: Entity profile auto-materialization + PQ cryptographic integrity & DB tamper detection."""

from __future__ import annotations

import shutil
import subprocess
import tempfile
import time
from pathlib import Path
from typing import Any

from engine_client import EngineClient, ensure_sdk_python, pg_url_from_config, run_py_snippet
from verify_workflow import _cli_env, _run

_PROFILE_TS = """import { profile, query, agg, col, view } from "@threadify/profiles";

const totalPurchases = query
  .steps("record_purchase")
  .select({
    value: agg.count(),
  });

export default profile("__SLUG__", {
  name: "E2E Buyers __TAG__",
  description: "Focused e2e profile type",
  refs: ["__REF_KEY__"],
  metrics: {
    total_purchases: {
      label: "Total purchases",
      query: totalPurchases,
    },
  },
  overview: view({
    title: "Buyer Overview",
    range: "30d",
    columns: 2,
    blocks: [
      { source: "totalDeliveries", title: "Total deliveries" },
      { metric: "total_purchases", display: "card" },
    ],
  }),
});
"""

_PURCHASE_SCRIPT = """
import asyncio, json, os
from threadify import Threadify, ThreadOptions

async def main():
    conn = await Threadify.connect(os.environ["E2E_URL"], os.environ["E2E_KEY"], service_name="profile-integ-svc")
    try:
        t = await conn.thread(
            os.environ["E2E_THREAD_KEY"],
            ThreadOptions(label="Buyer purchase", refs={os.environ["E2E_REF_KEY"]: os.environ["E2E_REF_VAL"]}),
        )
        async with t.step("record_purchase") as ctx:
            ctx.add_context({"amount": 9900, "currency": "USD"})
        await t.complete("purchase done")
        print("JSON_OUT:" + json.dumps({"thread_id": t.thread_id}))
    finally:
        await conn.close()

asyncio.run(main())
"""


def verify_profiles_integrity(
    *,
    engine_url: str,
    api_key: str,
    cli_bin: str,
    local_python_sdk: Path | None,
) -> dict[str, Any]:
    admin = EngineClient(engine_url, api_key)
    tag = f"pi{int(time.time()) % 100000}"
    slug = f"e2e-buyers-{tag}"
    ref_key = f"buyer_id_{tag}"
    ref_val = f"BUYER-{tag}"
    venv_py = ensure_sdk_python(local_python_sdk)
    env = _cli_env(engine_url, api_key)
    workdir = Path(tempfile.mkdtemp(prefix="threadify-e2e-pi-"))
    prof_dir = workdir / "threadify" / "profiles"
    prof_dir.mkdir(parents=True, exist_ok=True)
    created_threads: list[str] = []

    try:
        # 1. Public PQ signing keys endpoint must publish at least one signing key (Ed25519 + ML-DSA-65).
        st_keys, body_keys = admin.request("GET", "/.well-known/threadify-keys.json", auth=False)
        assert st_keys == 200 and isinstance(body_keys, dict), f"well-known keys failed ({st_keys}): {body_keys}"
        keys = body_keys.get("keys") or []
        assert keys, f"Expected published signing keys at /.well-known/threadify-keys.json, got: {body_keys}"

        # 2. Sync & publish a code entity profile type via CLI.
        prof_file = prof_dir / f"{slug}.profile.ts"
        prof_file.write_text(
            _PROFILE_TS.replace("__SLUG__", slug).replace("__TAG__", tag).replace("__REF_KEY__", ref_key),
            encoding="utf-8",
        )
        _run([cli_bin, "profile", "sync", str(prof_file), "--publish", "--yes", "--json"], cwd=workdir, env=env)

        # 3. Record and complete a thread carrying ref_key=ref_val -> profile auto-materializes & thread is sealed.
        res = run_py_snippet(
            venv_py,
            _PURCHASE_SCRIPT,
            env={
                "E2E_URL": engine_url,
                "E2E_KEY": api_key,
                "E2E_THREAD_KEY": f"purchase:{tag}",
                "E2E_REF_KEY": ref_key,
                "E2E_REF_VAL": ref_val,
            },
        )
        tid = res["thread_id"]
        created_threads.append(tid)

        # Verify entity profile auto-materialization + history (poll briefly for async profile projection).
        profile_id = ""
        deadline = time.monotonic() + 15.0
        while time.monotonic() < deadline and not profile_id:
            ep = admin.gql_ok(
                "query($rk: String, $t: String) { entityProfile(refKey: $rk, type: $t) { id refKey computedMetrics(range: \"30d\") } }",
                {"rk": ref_val, "t": slug},
            )
            if ep.get("entityProfile"):
                profile_id = ep["entityProfile"]["id"]
                break
            time.sleep(0.5)
        assert profile_id, f"Entity profile {slug}/{ref_val} was not auto-materialized from thread {tid}"

        hist = admin.gql_ok(
            "query($pid: ID!) { entityProfileHistory(profileID: $pid) { threads { id } totalCount } }",
            {"pid": profile_id},
        )
        assert tid in [t["id"] for t in hist["entityProfileHistory"]["threads"]], (
            f"Thread {tid} missing from entityProfileHistory({profile_id}): {hist}"
        )

        # 4. Verify untampered thread passes cryptographic integrity (poll briefly for seal archival).
        integ = _poll_verified_integrity(admin, tid)
        assert integ["verified"] is True, f"Clean completed thread must verify true: {integ}"

        # CLI `threads verify` agrees.
        cli_ver = _run([cli_bin, "threads", "verify", "--id", tid, "--json"], cwd=workdir, env=env)
        assert "true" in cli_ver.stdout.lower(), f"CLI threads verify unexpected output: {cli_ver.stdout}"

        # 5. Adversarial DB tamper checks:
        #    (a) mutate step context in thread_activities -> hash chain must fail (verified=False)
        #    (b) mutate threads.status -> PQ seal check must fail (verified=False, signatureVerified=False)
        tamper_detected = False
        pg_url = pg_url_from_config()
        if pg_url:
            tamper_ctx_sql = (
                f"UPDATE thread_activities SET payload = jsonb_set(payload, '{{context}}', "
                f"'\"{{\\\"amount\\\":999999}}\"'::jsonb) "
                f"WHERE thread_id = '{tid}' AND activity_type = 'step_recorded';"
            )
            proc = subprocess.run(["psql", pg_url, "-v", "ON_ERROR_STOP=1", "-c", tamper_ctx_sql], capture_output=True, text=True)
            assert proc.returncode == 0, f"Context tamper SQL failed: {proc.stderr}"
            after_ctx = admin.gql_ok(
                "query($id: String!) { verifyThreadIntegrity(threadId: $id) { verified signatureVerified brokenAt error } }",
                {"id": tid},
            )["verifyThreadIntegrity"]
            assert after_ctx["verified"] is False, (
                f"CONTEXT TAMPER ESCAPED! verifyThreadIntegrity returned verified=true: {after_ctx}"
            )

            tamper_status_sql = f"UPDATE threads SET status = 'failed' WHERE id = '{tid}';"
            proc2 = subprocess.run(["psql", pg_url, "-v", "ON_ERROR_STOP=1", "-c", tamper_status_sql], capture_output=True, text=True)
            assert proc2.returncode == 0, f"Status tamper SQL failed: {proc2.stderr}"
            after_status = admin.gql_ok(
                "query($id: String!) { verifyThreadIntegrity(threadId: $id) { verified signatureVerified error } }",
                {"id": tid},
            )["verifyThreadIntegrity"]
            assert after_status["verified"] is False and after_status["signatureVerified"] is False, (
                f"SEAL TAMPER ESCAPED! verifyThreadIntegrity did not reject status edit: {after_status}"
            )
            tamper_detected = True

        return {
            "public_keys_count": len(keys),
            "profile_slug": slug,
            "profile_id": profile_id,
            "thread_id": tid,
            "algorithm": integ.get("algorithm"),
            "signature_verified": integ.get("signatureVerified"),
            "tamper_detected": tamper_detected,
        }
    finally:
        if created_threads:
            admin.delete_threads(created_threads, include_running=True)
        admin.request("DELETE", f"/v1/entity-profile-types/{slug}")
        shutil.rmtree(workdir, ignore_errors=True)


def _poll_verified_integrity(admin: EngineClient, thread_id: str, timeout_s: float = 15.0) -> dict[str, Any]:
    deadline = time.monotonic() + timeout_s
    last: dict[str, Any] = {}
    while time.monotonic() < deadline:
        res = admin.gql_ok(
            "query($id: String!) { verifyThreadIntegrity(threadId: $id) { verified signatureVerified algorithm keyId totalEvents error } }",
            {"id": thread_id},
        )["verifyThreadIntegrity"]
        last = res
        if res.get("verified") and res.get("totalEvents", 0) > 0:
            return res
        time.sleep(0.5)
    raise AssertionError(f"Thread {thread_id} never reached verified integrity: {last}")
