"""Focused E2E: Multi-team isolation, per-team threadKey namespacing, and invite-token joins."""

from __future__ import annotations

import time
from pathlib import Path
from typing import Any

from engine_client import EngineClient, ensure_sdk_python, run_py_snippet
from mcp_client import MCPClient

_TEAM_OPEN_STEP = """
import asyncio, json, os
from threadify import Threadify, ThreadOptions

async def main():
    conn = await Threadify.connect(os.environ["E2E_URL"], os.environ["E2E_KEY"], service_name=os.environ["E2E_SVC"])
    try:
        t = await conn.thread(
            os.environ["E2E_THREAD_KEY"],
            ThreadOptions(
                label=os.environ["E2E_LABEL"],
                refs={"secret_ref": os.environ["E2E_REF"]},
            ),
        )
        async with t.step(os.environ["E2E_STEP"]) as ctx:
            ctx.add_context({"team": os.environ["E2E_SVC"]})
        print("JSON_OUT:" + json.dumps({"thread_id": t.thread_id}))
    finally:
        await conn.close()

asyncio.run(main())
"""

_CROSS_TEAM_JOIN = """
import asyncio, json, os
from threadify import Threadify

async def main():
    conn = await Threadify.connect(os.environ["E2E_URL"], os.environ["E2E_KEY"], service_name="team-b-svc")
    tid = os.environ["E2E_TARGET_THREAD"]
    token = os.environ["E2E_INVITE_TOKEN"]
    out = {}
    try:
        # 1. Direct join without invite token must fail with invite_required.
        try:
            await conn.join(thread_id=tid, role="support")
            out["direct_join"] = "allowed"
        except BaseException as exc:
            out["direct_join"] = f"rejected:{getattr(exc, 'code', '')}:{exc}"

        # 2. Bad invite token must fail.
        try:
            await conn.join(token="invalid-invite-token-0000")
            out["bad_token_join"] = "allowed"
        except BaseException as exc:
            out["bad_token_join"] = f"rejected:{exc}"

        # 3. Valid invite token must succeed and allow recording a step.
        t = await conn.join(token=token)
        async with t.step("partner_ack") as ctx:
            ctx.add_context({"joined": True})
        out["valid_join_thread_id"] = t.thread_id
        print("JSON_OUT:" + json.dumps(out))
    finally:
        await conn.close()

asyncio.run(main())
"""


def verify_teams_isolation(
    *,
    engine_url: str,
    api_key: str,
    local_python_sdk: Path | None,
) -> dict[str, Any]:
    admin = EngineClient(engine_url, api_key)
    tag = f"teamiso_{int(time.time()) % 100000}"
    venv_py = ensure_sdk_python(local_python_sdk)

    team_a = admin.create_team(f"E2E Team A {tag}", f"e2e-a-{tag}")
    team_b = admin.create_team(f"E2E Team B {tag}", f"e2e-b-{tag}")
    team_a_id, team_b_id = team_a["id"], team_b["id"]

    sa_a, key_a_id, key_a = admin.create_sa_key(f"sa-a-{tag}", "standard_service", team_id=team_a_id)
    sa_b, key_b_id, key_b = admin.create_sa_key(f"sa-b-{tag}", "standard_service", team_id=team_b_id)
    client_a = EngineClient(engine_url, key_a)
    client_b = EngineClient(engine_url, key_b)

    shared_key = f"shared-order:{tag}"
    ref_a = f"SECRET-A-{tag}"
    ref_b = f"SECRET-B-{tag}"
    created_threads: list[str] = []

    try:
        # 1. Team A opens thread with `shared_key`.
        res_a = run_py_snippet(
            venv_py,
            _TEAM_OPEN_STEP,
            env={
                "E2E_URL": engine_url,
                "E2E_KEY": key_a,
                "E2E_SVC": "team-a-svc",
                "E2E_THREAD_KEY": shared_key,
                "E2E_LABEL": "Team A private thread",
                "E2E_REF": ref_a,
                "E2E_STEP": "team_a_init",
            },
        )
        tid_a = res_a["thread_id"]
        created_threads.append(tid_a)

        # 2. Team A can read its own thread; Team B MUST NOT see it via GraphQL or MCP.
        own = client_a.gql_ok("query($id: ID!) { thread(id: $id) { id } }", {"id": tid_a})
        assert own["thread"] and own["thread"]["id"] == tid_a, f"Team A could not read own thread: {own}"

        st_b, body_b = client_b.graphql("query($id: ID!) { thread(id: $id) { id } }", {"id": tid_a})
        b_thread = (body_b.get("data") or {}).get("thread") if isinstance(body_b, dict) else None
        assert b_thread is None, f"Cross-team leak! Team B read Team A thread {tid_a}: status={st_b} body={body_b}"

        b_refs = client_b.gql_ok(
            "query($v: String!) { threadsByRef(refValue: $v) { threads { id } } }",
            {"v": ref_a},
        )
        assert not b_refs["threadsByRef"]["threads"], f"Cross-team ref leak to Team B: {b_refs}"

        mcp_b = MCPClient(engine_url=engine_url, api_key=key_b)
        mcp_text, mcp_err = mcp_b.call_tool("get_thread", {"id": tid_a})
        assert mcp_err or tid_a not in mcp_text, f"Cross-team MCP leak to Team B: {mcp_text[:500]}"

        # 3. Per-team threadKey isolation: Team B opening the EXACT SAME `shared_key` must get a different thread!
        res_b = run_py_snippet(
            venv_py,
            _TEAM_OPEN_STEP,
            env={
                "E2E_URL": engine_url,
                "E2E_KEY": key_b,
                "E2E_SVC": "team-b-svc",
                "E2E_THREAD_KEY": shared_key,
                "E2E_LABEL": "Team B own thread",
                "E2E_REF": ref_b,
                "E2E_STEP": "team_b_init",
            },
        )
        tid_b = res_b["thread_id"]
        created_threads.append(tid_b)
        assert tid_b != tid_a, f"Per-team threadKey isolation broken: both teams got {tid_a}"

        # 4. Cross-team invite-token flow: Team A invites; Team B fails direct & bad-token joins, succeeds with token.
        inv_st, inv_body = client_a.create_invite(tid_a, role="participant")
        invite_token = (inv_body or {}).get("threadToken") or (inv_body or {}).get("thread_token")
        assert inv_st == 201 and invite_token, f"create_invite failed ({inv_st}): {inv_body}"

        join_res = run_py_snippet(
            venv_py,
            _CROSS_TEAM_JOIN,
            env={
                "E2E_URL": engine_url,
                "E2E_KEY": key_b,
                "E2E_TARGET_THREAD": tid_a,
                "E2E_INVITE_TOKEN": invite_token,
            },
        )
        assert join_res["direct_join"].startswith("rejected:"), f"Direct cross-team join should fail: {join_res}"
        assert join_res["bad_token_join"].startswith("rejected:"), f"Bad-token cross-team join should fail: {join_res}"
        assert join_res["valid_join_thread_id"] == tid_a, f"Valid invite join mismatch: {join_res}"

        # Verify Team B's step landed on Team A's thread.
        after = client_a.gql_ok("query($id: ID!) { thread(id: $id) { steps { stepName } } }", {"id": tid_a})
        steps = [s["stepName"] for s in (after["thread"]["steps"] or [])]
        assert "partner_ack" in steps, f"Invited Team B step did not land on {tid_a}: {steps}"

        return {
            "team_a_thread": tid_a,
            "team_b_thread": tid_b,
            "thread_key_isolated": tid_a != tid_b,
            "invite_join_steps": steps,
        }
    finally:
        if created_threads:
            admin.delete_threads(created_threads, include_running=True)
        admin.cleanup_sa_key(sa_a, key_a_id)
        admin.cleanup_sa_key(sa_b, key_b_id)
        admin.delete_team(team_a_id)
        admin.delete_team(team_b_id)
