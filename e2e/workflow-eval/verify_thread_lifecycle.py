"""Focused E2E: Thread manual end, hard delete cascade, tombstones, threadKey reuse, and RBAC."""

from __future__ import annotations

import time
from pathlib import Path
from typing import Any

from engine_client import EngineClient, ensure_sdk_python, run_py_snippet

_OPEN_STEP_SCRIPT = """
import asyncio, json, os
from threadify import Threadify, ThreadOptions

async def main():
    conn = await Threadify.connect(os.environ["E2E_URL"], os.environ["E2E_KEY"], service_name="lifecycle-svc")
    try:
        t = await conn.thread(
            os.environ["E2E_THREAD_KEY"],
            ThreadOptions(label=os.environ["E2E_LABEL"], refs={"case_id": os.environ["E2E_REF"]}),
        )
        async with t.step(os.environ["E2E_STEP"]) as ctx:
            ctx.add_context({"ok": True})
        print("JSON_OUT:" + json.dumps({"thread_id": t.thread_id}))
    finally:
        await conn.close()

asyncio.run(main())
"""

_LATE_STEP_SCRIPT = """
import asyncio, json, os
from threadify import Threadify

async def main():
    conn = await Threadify.connect(os.environ["E2E_URL"], os.environ["E2E_KEY"], service_name="lifecycle-svc")
    tid = os.environ["E2E_THREAD_ID"]
    try:
        t = await conn.join(thread_id=tid)
        async with t.step("late_after_delete") as ctx:
            ctx.add_context({"late": True})
        print("JSON_OUT:" + json.dumps({"outcome": "accepted"}))
    except BaseException as exc:
        print("JSON_OUT:" + json.dumps({"outcome": "rejected", "error": str(exc)}))
    finally:
        await conn.close()

asyncio.run(main())
"""


def verify_thread_lifecycle(
    *,
    engine_url: str,
    api_key: str,
    local_python_sdk: Path | None,
) -> dict[str, Any]:
    admin = EngineClient(engine_url, api_key)
    tag = f"tlife_{int(time.time()) % 100000}"
    venv_py = ensure_sdk_python(local_python_sdk)

    sa_std, key_std_id, key_std = admin.create_sa_key(f"e2e-std-{tag}", "standard_service")
    std = EngineClient(engine_url, key_std)
    cleanup_ids: list[str] = []

    try:
        # 1. Manual end state machine: complete -> GraphQL consistency -> double-end 409 -> invalid status 400.
        key_end = f"tlife-end:{tag}"
        r1 = run_py_snippet(
            venv_py,
            _OPEN_STEP_SCRIPT,
            env={
                "E2E_URL": engine_url,
                "E2E_KEY": api_key,
                "E2E_THREAD_KEY": key_end,
                "E2E_LABEL": "Lifecycle end test",
                "E2E_REF": f"CASE-END-{tag}",
                "E2E_STEP": "work_done",
            },
        )
        tid_end = r1["thread_id"]
        cleanup_ids.append(tid_end)

        # standard_service cannot end or delete threads (403).
        st_forb_end, _ = std.end_thread(tid_end, "completed", "forbid")
        assert st_forb_end == 403, f"standard_service must get 403 on end_thread, got {st_forb_end}"
        st_forb_del, _ = std.delete_threads([tid_end], include_running=True)
        assert st_forb_del == 403, f"standard_service must get 403 on delete_threads, got {st_forb_del}"

        # Invalid status -> 400
        st_bad, _ = admin.end_thread(tid_end, "not_a_status", "bad")
        assert st_bad == 400, f"Invalid end status must return 400, got {st_bad}"

        # Complete -> 200 and visible in GraphQL threads(status: "completed")
        st_ok, body_ok = admin.end_thread(tid_end, "completed", "done by e2e")
        assert st_ok == 200 and body_ok.get("status") == "completed", f"end_thread failed ({st_ok}): {body_ok}"

        gql_t = admin.gql_ok("query($id: ID!) { thread(id: $id) { id status } }", {"id": tid_end})
        assert gql_t["thread"]["status"] == "completed", f"Expected completed status in GraphQL: {gql_t}"

        gql_list = admin.gql_ok(
            "query($refs: Map) { threads(status: \"completed\", refs: $refs) { threads { id } } }",
            {"refs": {"case_id": f"CASE-END-{tag}"}},
        )
        assert tid_end in [t["id"] for t in gql_list["threads"]["threads"]], f"Completed thread missing from filter: {gql_list}"

        # Double-end -> 409
        st_dup, _ = admin.end_thread(tid_end, "cancelled", "double end")
        assert st_dup == 409, f"Double end_thread must return 409, got {st_dup}"

        # 2. Hard delete of completed thread: dryRun -> delete -> tombstone -> thread_deleted integrity -> threadKey reuse!
        st_dry, body_dry = admin.delete_threads([tid_end], include_running=False, dry_run=True)
        assert st_dry == 200 and body_dry.get("matched") == 1 and body_dry.get("deleted") == 0, f"dryRun wrong: {body_dry}"

        st_del, body_del = admin.delete_threads([tid_end], include_running=False, dry_run=False)
        assert st_del == 200 and body_del.get("deleted") == 1, f"delete_threads failed ({st_del}): {body_del}"

        # After deletion, thread(id) is absent/error and verifyThreadIntegrity reports deleted/tombstone (not verified).
        _, after_t = admin.graphql("query($id: ID!) { thread(id: $id) { id } }", {"id": tid_end})
        assert ((after_t.get("data") or {}).get("thread") is None), f"Deleted thread still readable: {after_t}"

        _, integ = admin.graphql(
            "query($id: String!) { verifyThreadIntegrity(threadId: $id) { verified error } }",
            {"id": tid_end},
        )
        integ_data = (integ.get("data") or {}).get("verifyThreadIntegrity") or {}
        integ_err = str(integ_data.get("error") or "") + json_errors(integ)
        assert not integ_data.get("verified") and "deleted" in integ_err.lower(), (
            f"Deleted thread integrity must report thread_deleted tombstone, got: {integ}"
        )

        # threadKey reuse after deletion must clear the tombstone and start a fresh active thread (deterministic UUIDv5)!
        r_reuse = run_py_snippet(
            venv_py,
            _OPEN_STEP_SCRIPT,
            env={
                "E2E_URL": engine_url,
                "E2E_KEY": api_key,
                "E2E_THREAD_KEY": key_end,
                "E2E_LABEL": "Reused key after delete",
                "E2E_REF": f"CASE-REUSE-{tag}",
                "E2E_STEP": "reborn_step",
            },
        )
        tid_reused = r_reuse["thread_id"]
        cleanup_ids.append(tid_reused)
        assert tid_reused == tid_end, f"Deterministic threadKey UUIDv5 expected {tid_end}, got {tid_reused}"
        reborn = admin.gql_ok("query($id: ID!) { thread(id: $id) { status steps { stepName } } }", {"id": tid_reused})
        reborn_steps = [s["stepName"] for s in (reborn["thread"]["steps"] or [])]
        assert reborn["thread"]["status"] == "active", f"Reborn thread should be active: {reborn}"
        assert "reborn_step" in reborn_steps and "work_done" not in reborn_steps, (
            f"Reborn thread must have only new steps (old steps purged): {reborn_steps}"
        )

        # 3. Deleting a RUNNING thread (skipped without includeRunning, deleted with includeRunning; rejects late writes).
        st_skip, body_skip = admin.delete_threads([tid_reused], include_running=False)
        assert st_skip == 200 and body_skip.get("deleted") == 0 and body_skip.get("skippedRunning") == 1, (
            f"Running thread should be skipped when includeRunning=false: {body_skip}"
        )
        st_kill, body_kill = admin.delete_threads([tid_reused], include_running=True)
        assert st_kill == 200 and body_kill.get("deleted") == 1 and body_kill.get("deletedRunning") == 1, (
            f"Running thread should be deleted when includeRunning=true: {body_kill}"
        )

        late = run_py_snippet(
            venv_py,
            _LATE_STEP_SCRIPT,
            env={"E2E_URL": engine_url, "E2E_KEY": api_key, "E2E_THREAD_ID": tid_reused},
        )
        assert late["outcome"] == "rejected", f"Deleted running thread must reject late writes: {late}"

        return {
            "ended_and_deleted": tid_end,
            "reused_thread_id": tid_reused,
            "integrity_after_delete": integ_data.get("error") or integ_err[:80],
        }
    finally:
        if cleanup_ids:
            admin.delete_threads(cleanup_ids, include_running=True)
        admin.cleanup_sa_key(sa_std, key_std_id)


def json_errors(body: Any) -> str:
    if isinstance(body, dict) and body.get("errors"):
        return str(body["errors"])
    return ""
