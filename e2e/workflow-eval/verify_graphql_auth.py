"""Focused E2E: GraphQL query surface, filter/pagination parity, unauth 401s, and reader RBAC."""

from __future__ import annotations

import time
from pathlib import Path
from typing import Any

from engine_client import EngineClient, ensure_sdk_python, run_py_snippet

_SEED_SCRIPT = """
import asyncio, json, os
from threadify import Threadify, ThreadOptions

async def main():
    conn = await Threadify.connect(os.environ["E2E_URL"], os.environ["E2E_KEY"], service_name="gql-auth-seeder")
    try:
        t = await conn.thread(
            os.environ["E2E_THREAD_KEY"],
            ThreadOptions(
                label="GQL auth check",
                refs={"invoice_id": os.environ["E2E_REF_VAL"], "region": "eu-west"},
            ),
        )
        async with t.step("record_invoice") as ctx:
            ctx.idempotency_key("inv-1")
            ctx.add_context({"amount": 4200})
        print("JSON_OUT:" + json.dumps({"thread_id": t.thread_id}))
    finally:
        await conn.close()

asyncio.run(main())
"""


def verify_graphql_auth(
    *,
    engine_url: str,
    api_key: str,
    local_python_sdk: Path | None,
) -> dict[str, Any]:
    admin = EngineClient(engine_url, api_key)
    tag = f"gqlauth_{int(time.time()) % 100000}"
    venv_py = ensure_sdk_python(local_python_sdk)

    # 1. Unauthenticated requests must fail with 401 across GraphQL, MCP, and REST write routes.
    unauth_checks = [
        ("POST", "/graphql", {"query": "{ threads(limit: 1) { threads { id } } }"}),
        ("POST", "/mcp", {"jsonrpc": "2.0", "id": 1, "method": "tools/list", "params": {}}),
        ("POST", "/v1/teams", {"name": "noauth", "slug": f"noauth-{tag}"}),
        ("POST", "/v1/threads/delete", {"ids": ["00000000-0000-0000-0000-000000000000"]}),
        ("POST", "/v1/rulebooks", {"name": f"noauth-{tag}"}),
    ]
    for method, path, body in unauth_checks:
        st, _ = admin.request(method, path, body, auth=False)
        assert st == 401, f"Expected 401 for unauthenticated {method} {path}, got {st}"

    # 2. Seed one thread and create a temporary `reader` service account.
    ref_val = f"INV-{tag}"
    seeded = run_py_snippet(
        venv_py,
        _SEED_SCRIPT,
        env={"E2E_URL": engine_url, "E2E_KEY": api_key, "E2E_THREAD_KEY": f"gql:{tag}", "E2E_REF_VAL": ref_val},
    )
    thread_id = seeded["thread_id"]
    sa_id, key_id, reader_key = admin.create_sa_key(f"e2e-reader-{tag}", "reader")
    reader = EngineClient(engine_url, reader_key)

    try:
        # 3. GraphQL read queries & filters (thread, threads, threadsByRef key+val & val-only, negative offset clamp)
        d_thread = reader.gql_ok(
            "query($id: ID!) { thread(id: $id) { id status label steps { stepName status } } }",
            {"id": thread_id},
        )
        assert d_thread["thread"] and d_thread["thread"]["id"] == thread_id, f"thread(id) miss: {d_thread}"
        step_names = [s["stepName"] for s in (d_thread["thread"].get("steps") or [])]
        assert "record_invoice" in step_names, f"Expected step record_invoice, got {step_names}"

        d_by_ref_kv = reader.gql_ok(
            "query($k: String, $v: String!) { threadsByRef(refKey: $k, refValue: $v, offset: -5, limit: 10) { threads { id } totalCount } }",
            {"k": "invoice_id", "v": ref_val},
        )
        ids_kv = [t["id"] for t in d_by_ref_kv["threadsByRef"]["threads"]]
        assert thread_id in ids_kv, f"threadsByRef(key+val) missed {thread_id}: {d_by_ref_kv}"

        d_by_ref_v = reader.gql_ok(
            "query($v: String!) { threadsByRef(refValue: $v, limit: 10) { threads { id } } }",
            {"v": ref_val},
        )
        assert thread_id in [t["id"] for t in d_by_ref_v["threadsByRef"]["threads"]], f"threadsByRef(val-only) missed: {d_by_ref_v}"

        d_threads = reader.gql_ok(
            "query($refs: Map) { threads(refs: $refs, offset: -10, limit: 5) { threads { id } totalCount } }",
            {"refs": {"invoice_id": ref_val}},
        )
        assert thread_id in [t["id"] for t in d_threads["threads"]["threads"]], f"threads(refs) missed: {d_threads}"

        # stepHistory, validationResults, checkCredits, resolveActors
        d_hist = reader.gql_ok(
            "query($tid: String!) { stepHistory(threadId: $tid, stepName: \"record_invoice\", offset: -1, limit: 10) { attempt status actorService } }",
            {"tid": thread_id},
        )
        assert isinstance(d_hist["stepHistory"], list)

        d_val = reader.gql_ok(
            "query($tid: String!) { validationResults(threadId: $tid, stepName: \"record_invoice\", idempotencyKey: \"inv-1\") { validationId overallStatus } }",
            {"tid": thread_id},
        )
        assert isinstance(d_val["validationResults"], list)

        d_cred = reader.gql_ok("query { checkCredits }")
        assert isinstance(d_cred["checkCredits"], bool)

        d_actors = reader.gql_ok(
            "query($ids: [String!]!) { resolveActors(ids: $ids) { id name } }",
            {"ids": [sa_id, "not-a-uuid"]},
        )
        assert isinstance(d_actors["resolveActors"], list)

        # 4. Management GraphQL reads + retired legacy REST GET routes must all return plain 404.
        mgmt_reads = [
            ("{ engineSettings }", "engineSettings", "public_url", "/v1/engine/settings"),
            ("{ aiSettings }", "aiSettings", "enabled", "/v1/engine/settings/ai"),
            ("{ engineUsers }", "engineUsers", "users", "/v1/users"),
            ("{ serviceAccounts }", "serviceAccounts", "service_accounts", "/v1/service-accounts"),
            ('{ roles(level: "app_level") }', "roles", "admin", "/v1/roles/app_level"),
            ("{ apiKeys }", "apiKeys", "key_prefix", "/v1/api-keys"),
            ('{ codeSamples(codeType: "basic_instrumentation") }', "codeSamples", "samples", "/v1/code-samples"),
            ("{ billingPlan }", "billingPlan", "entitlements", "/v1/billing/plan"),
            ("{ profileDefinitions { totalCount } }", "profileDefinitions", "totalCount", "/v1/entity-profile-types"),
            ("{ rulebooks { totalCount } }", "rulebooks", "totalCount", "/v1/rulebooks"),
        ]
        for q, field, needle, old_path in mgmt_reads:
            data = admin.gql_ok(q)
            assert needle in str(data.get(field)), f"{q}: expected {needle!r} in {data}"
            st_old, body_old = admin.request("GET", old_path)
            assert st_old == 404 and str(body_old) == "404 page not found", (
                f"Retired GET {old_path} must return plain 404, got {st_old}: {body_old!r}"
            )
        for extra_old in ("/v1/no-such-route", "/v1/roles", "/v1/service-accounts/missing", "/v1/user/profile", "/v1/agent/status"):
            st_old, body_old = admin.request("GET", extra_old)
            assert st_old == 404 and str(body_old) == "404 page not found", (
                f"Retired GET {extra_old} must return plain 404, got {st_old}: {body_old!r}"
            )

        # 5. RBAC: `reader` MUST be denied (403) on every write route (teams, rulebooks, thread end, thread delete).
        forbidden_writes = [
            ("POST", "/v1/teams", {"name": f"forbid-{tag}", "slug": f"forbid-{tag}"}),
            ("POST", "/v1/rulebooks", {"name": f"forbid-{tag}", "rules": []}),
            ("POST", f"/v1/threads/{thread_id}/end", {"status": "completed", "reason": "forbid"}),
            ("POST", "/v1/threads/delete", {"ids": [thread_id], "includeRunning": True}),
        ]
        for method, path, body in forbidden_writes:
            st, resp = reader.request(method, path, body)
            assert st == 403, f"reader must get 403 on {method} {path}, got {st}: {resp}"

        return {
            "unauth_401s": len(unauth_checks),
            "mgmt_reads_and_retired_404s": len(mgmt_reads) + 5,
            "reader_403s": len(forbidden_writes),
            "thread_id": thread_id,
        }
    finally:
        admin.delete_threads([thread_id], include_running=True)
        admin.cleanup_sa_key(sa_id, key_id)
