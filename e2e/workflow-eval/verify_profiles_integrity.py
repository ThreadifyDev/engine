"""Focused E2E: Complete Entity Profile lifecycle (DSL, CLI, REST, SDK, GraphQL, MCP, rulebook `can` gates, RBAC/teams) + PQ cryptographic integrity."""

from __future__ import annotations

import json
import shutil
import subprocess
import tempfile
import time
from pathlib import Path
from typing import Any

from engine_client import EngineClient, ensure_sdk_python, pg_url_from_config, run_py_snippet
from mcp_client import MCPClient
from verify_workflow import _cli_env, _run

_PROFILE_V1_TS = """import { profile, section, query, agg, col, view } from "@threadify/profiles";

const purchaseCount = query
  .steps("record_purchase")
  .select({
    value: agg.count(),
  });

const totalSpendCents = query
  .steps("record_purchase")
  .select({
    value: agg.sum(col.contextNumber("amount")),
  });

const latestPurchase = query
  .steps("record_purchase")
  .select({
    plan: col.context("plan"),
    amount: col.contextNumber("amount"),
    at: col.finishedAt,
  })
  .orderBy("at", "desc")
  .limit(1);

const recentPurchases = query
  .steps("record_purchase")
  .select({
    plan: col.context("plan"),
    amount: col.contextNumber("amount"),
    at: col.finishedAt,
  })
  .orderBy("at", "desc")
  .limit(5);

export default profile("__SLUG__", {
  name: "E2E Buyers __TAG__",
  description: "End-to-end sectioned buyer profile",
  refs: ["__REF_KEY__"],
  sections: {
    billing: section({
      label: "Billing",
      description: "Purchase volume and spend",
      fields: {
        purchase_count: {
          label: "Purchase count",
          query: purchaseCount,
        },
        total_spend_cents: {
          label: "Total spend",
          unit: "USD",
          query: totalSpendCents,
        },
        latest_purchase: {
          label: "Latest purchase",
          query: latestPurchase,
        },
      },
    }),
    activity: section({
      label: "Activity",
      fields: {
        recent_purchases: {
          label: "Recent purchases",
          query: recentPurchases,
        },
      },
    }),
  },
  overview: view({
    title: "Buyer Overview",
    range: "30d",
    columns: 2,
    blocks: [
      { field: "purchase_count", display: "stat", title: "Purchases" },
      { source: "details", title: "Buyer details" },
    ],
  }),
});
"""

_PROFILE_V2_TS = """import { profile, section, query, agg, col, view } from "@threadify/profiles";

const purchaseCount = query
  .steps("record_purchase")
  .select({
    value: agg.count(),
  });

const totalSpendCents = query
  .steps("record_purchase")
  .select({
    value: agg.sum(col.contextNumber("amount")),
  });

const latestPurchase = query
  .steps("record_purchase")
  .select({
    plan: col.context("plan"),
    amount: col.contextNumber("amount"),
    at: col.finishedAt,
  })
  .orderBy("at", "desc")
  .limit(1);

const spendByPlan = query
  .steps("record_purchase")
  .select({
    plan: col.context("plan"),
    spend: agg.sum(col.contextNumber("amount")),
  })
  .groupBy("plan")
  .orderBy("spend", "desc");

const recentPurchases = query
  .steps("record_purchase")
  .select({
    plan: col.context("plan"),
    amount: col.contextNumber("amount"),
    at: col.finishedAt,
  })
  .orderBy("at", "desc")
  .limit(5);

export default profile("__SLUG__", {
  name: "E2E Buyers __TAG__",
  description: "End-to-end sectioned buyer profile v2",
  refs: ["__REF_KEY__"],
  sections: {
    billing: section({
      label: "Billing",
      description: "Purchase volume, spend, and plan breakdown",
      fields: {
        purchase_count: {
          label: "Purchase count",
          query: purchaseCount,
        },
        total_spend_cents: {
          label: "Total spend",
          unit: "USD",
          query: totalSpendCents,
        },
        latest_purchase: {
          label: "Latest purchase",
          query: latestPurchase,
        },
        spend_by_plan: {
          label: "Spend by plan",
          unit: "USD",
          query: spendByPlan,
        },
      },
    }),
    activity: section({
      label: "Activity",
      fields: {
        recent_purchases: {
          label: "Recent purchases",
          query: recentPurchases,
        },
      },
    }),
  },
  overview: view({
    title: "Buyer Overview",
    range: "30d",
    columns: 2,
    blocks: [
      { field: "purchase_count", display: "stat", title: "Purchases" },
      { field: "spend_by_plan", display: "ranking", title: "Plans" },
      { source: "details", title: "Buyer details" },
    ],
  }),
});
"""

_CAP_RULEBOOK_TS = """import { rulebook, buildRule } from "@threadify/rules";

const enforcePurchaseCap = buildRule("Enforce 30d buyer purchase cap", {
  before: "record_purchase",
  severity: "major",
  check(ctx) {
    const count = ctx.profiles["__SLUG__"].purchase_count.within("30d");
    if (count >= 2) {
      ctx.deny("Buyer reached 30d purchase cap of 2");
    }
  },
});

export default rulebook("__RULEBOOK__", [enforcePurchaseCap]);
"""

_RECORD_TWO_PURCHASES_SCRIPT = """
import asyncio, json, os
from threadify import Threadify, ThreadOptions

async def main():
    conn = await Threadify.connect(os.environ["E2E_URL"], os.environ["E2E_KEY"], service_name="profile-integ-svc")
    try:
        t1 = await conn.thread(
            os.environ["E2E_KEY_PREFIX"] + ":1",
            ThreadOptions(label="Buyer purchase 1", refs={os.environ["E2E_REF_KEY"]: os.environ["E2E_REF_VAL"]}),
        )
        async with t1.step("record_purchase") as ctx:
            ctx.add_context({"amount": 4500, "currency": "USD", "plan": "pro"})
        await t1.complete("purchase 1 done")

        t2 = await conn.thread(
            os.environ["E2E_KEY_PREFIX"] + ":2",
            ThreadOptions(label="Buyer purchase 2", refs={os.environ["E2E_REF_KEY"]: os.environ["E2E_REF_VAL"]}),
        )
        async with t2.step("record_purchase") as ctx:
            ctx.add_context({"amount": 5400, "currency": "USD", "plan": "team"})
        await t2.complete("purchase 2 done")

        print("JSON_OUT:" + json.dumps({"thread_ids": [t1.thread_id, t2.thread_id]}))
    finally:
        await conn.close()

asyncio.run(main())
"""

_SDK_READ_AND_CAN_GATE_SCRIPT = """
import asyncio, json, os
from threadify import Threadify, ThreadOptions

async def main():
    conn = await Threadify.connect(os.environ["E2E_URL"], os.environ["E2E_KEY"], service_name="profile-sdk-verifier")
    slug = os.environ["E2E_SLUG"]
    ref_key = os.environ["E2E_REF_KEY"]
    ref_val = os.environ["E2E_REF_VAL"]
    fresh_val = os.environ["E2E_FRESH_VAL"]
    rb_name = os.environ["E2E_RULEBOOK"]
    out = {}
    try:
        full = await conn.get_profile(slug, ref_val, range="30d")
        sec = await conn.get_profile_section(slug, ref_val, "billing", range="30d")
        export = await conn.list_profile_entities(slug, sections=["billing"], limit=10)
        out["sdk_full_count"] = full["data"]["billing"]["purchase_count"]
        out["sdk_full_spend"] = full["data"]["billing"]["total_spend_cents"]
        out["sdk_section_key"] = sec["section"]["key"]
        out["sdk_section_count"] = sec["section"]["data"]["purchase_count"]
        out["sdk_export_total"] = export["totalCount"]
        out["sdk_export_refs"] = [item["entity"]["ref"] for item in export["items"]]

        # Rulebook `before` gate backed by ctx.profiles[slug].purchase_count.within("30d"):
        # 1) Existing buyer with 2 purchases triggers deny (rejected in `enforce` mode, recorded as `observed_denied` in default `observe` mode).
        t_denied = await conn.thread(
            f"cap-denied:{ref_val}",
            ThreadOptions(rulebook=rb_name, label="Capped buyer attempt", refs={ref_key: ref_val}),
        )
        out["denied_thread_id"] = t_denied.thread_id
        try:
            g_denied = await t_denied.can("record_purchase")
            if hasattr(g_denied, "cancel"):
                await g_denied.cancel()
            out["capped_decision"] = "observed_allow"
        except BaseException as exc:
            out["capped_decision"] = f"denied:{getattr(exc, 'code', '')}:{exc}"

        # 2) Fresh buyer with 0 purchases MUST be allowed in both modes.
        t_fresh = await conn.thread(
            f"cap-allowed:{fresh_val}",
            ThreadOptions(rulebook=rb_name, label="Fresh buyer attempt", refs={ref_key: fresh_val}),
        )
        out["fresh_thread_id"] = t_fresh.thread_id
        grant = await t_fresh.can("record_purchase")
        if hasattr(grant, "cancel"):
            await grant.cancel()
        out["fresh_decision"] = "allowed"

        print("JSON_OUT:" + json.dumps(out))
    finally:
        await conn.close()

asyncio.run(main())
"""

_TEAM_B_STEP_SCRIPT = """
import asyncio, json, os
from threadify import Threadify, ThreadOptions

async def main():
    conn = await Threadify.connect(os.environ["E2E_URL"], os.environ["E2E_KEY"], service_name="team-b-profile-svc")
    try:
        t = await conn.thread(
            os.environ["E2E_THREAD_KEY"],
            ThreadOptions(label="Team B purchase", refs={os.environ["E2E_REF_KEY"]: os.environ["E2E_REF_VAL"]}),
        )
        async with t.step("record_purchase") as ctx:
            ctx.add_context({"amount": 7700, "plan": "enterprise"})
        await t.complete("team b done")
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
    init_slug = f"e2e-init-{tag}"
    rb_name = f"e2e-buyer-cap-{tag}"
    ref_key = f"buyer_id_{tag}"
    ref_val = f"BUYER-{tag}"
    fresh_val = f"BUYER-FRESH-{tag}"
    team_b_ref_val = f"BUYER-TEAMB-{tag}"
    venv_py = ensure_sdk_python(local_python_sdk)
    env = _cli_env(engine_url, api_key)
    workdir = Path(tempfile.mkdtemp(prefix="threadify-e2e-pi-"))
    prof_dir = workdir / "threadify" / "profiles"
    rb_dir = workdir / "threadify" / "rules"
    prof_dir.mkdir(parents=True, exist_ok=True)
    rb_dir.mkdir(parents=True, exist_ok=True)

    created_threads: list[str] = []
    sa_cleanup: list[tuple[str, str]] = []
    team_b_id = ""
    rulebook_created = False
    profile_archived = False

    try:
        # 1. Public PQ signing keys endpoint must publish at least one signing key (Ed25519 + ML-DSA-65).
        st_keys, body_keys = admin.request("GET", "/.well-known/threadify-keys.json", auth=False)
        assert st_keys == 200 and isinstance(body_keys, dict), f"well-known keys failed ({st_keys}): {body_keys}"
        keys = body_keys.get("keys") or []
        assert keys, f"Expected published signing keys at /.well-known/threadify-keys.json, got: {body_keys}"

        # 2. CLI `profile init` scaffolds a valid sectioned starter, and `profile sync` (without --publish) creates Draft v1.
        _run([cli_bin, "profile", "init", init_slug, "--json"], cwd=workdir, env=env)
        assert (prof_dir / f"{init_slug}.profile.ts").exists(), "profile init did not create starter file"

        prof_file = prof_dir / f"{slug}.profile.ts"
        prof_file.write_text(
            _PROFILE_V1_TS.replace("__SLUG__", slug).replace("__TAG__", tag).replace("__REF_KEY__", ref_key),
            encoding="utf-8",
        )
        _run([cli_bin, "profile", "sync", str(prof_file), "--yes", "--json"], cwd=workdir, env=env)

        # Draft isolation: before publishing, live REST reads MUST return 404 and liveVersion must be None.
        st_draft, body_draft = admin.request("GET", f"/v1/profiles/{slug}/entities/{ref_val}")
        assert st_draft == 404, f"Draft profile must not serve live entity reads until published ({st_draft}): {body_draft}"
        vers_v1_draft = admin.gql_ok(
            "query($s: String!) { profileVersions(slug: $s) { profile { id liveVersion latestVersion status } versions { version status sections { key fields { key } } } } }",
            {"s": slug},
        )["profileVersions"]
        type_id = vers_v1_draft["profile"]["id"]
        assert vers_v1_draft["profile"]["liveVersion"] is None, f"Draft profile should have liveVersion=None: {vers_v1_draft}"
        assert vers_v1_draft["versions"][0]["status"] == "draft", f"Expected v1 draft status: {vers_v1_draft}"
        section_keys = [s["key"] for s in vers_v1_draft["versions"][0]["sections"]]
        assert section_keys == ["billing", "activity"], f"Unexpected v1 sections: {section_keys}"

        # Promote v1 to live via `threadify profile publish`.
        _run([cli_bin, "profile", "publish", slug, "--version", "1", "--json"], cwd=workdir, env=env)

        # 3. Record 2 purchase threads carrying ref_key=ref_val -> profile auto-materializes & threads seal.
        res = run_py_snippet(
            venv_py,
            _RECORD_TWO_PURCHASES_SCRIPT,
            env={
                "E2E_URL": engine_url,
                "E2E_KEY": api_key,
                "E2E_KEY_PREFIX": f"purchase:{tag}",
                "E2E_REF_KEY": ref_key,
                "E2E_REF_VAL": ref_val,
            },
        )
        tid1, tid2 = res["thread_ids"]
        created_threads.extend([tid1, tid2])

        profile_id = _poll_materialized_profile(admin, slug, ref_val)

        # Upsert entity display name via PUT /v1/entity-profiles (idempotent on existing entity ID + 400 validation check).
        st_bad_put, _ = admin.request("PUT", "/v1/entity-profiles", {})
        assert st_bad_put == 400, f"Malformed PUT /v1/entity-profiles expected 400, got {st_bad_put}"
        st_put, body_put = admin.request(
            "PUT",
            "/v1/entity-profiles",
            {"type_id": type_id, "ref_value": ref_val, "name": "Acme Buyer Corp"},
        )
        assert st_put == 200 and body_put["data"]["id"] == profile_id, (
            f"PUT /v1/entity-profiles failed or changed entity ID ({st_put}): {body_put}"
        )
        assert body_put["data"]["name"] == "Acme Buyer Corp", f"Unexpected entity name: {body_put}"

        hist = admin.gql_ok(
            "query($pid: ID!) { entityProfileHistory(profileID: $pid) { threads { id } totalCount } }",
            {"pid": profile_id},
        )["entityProfileHistory"]
        hist_ids = {t["id"] for t in hist["threads"]}
        assert {tid1, tid2}.issubset(hist_ids), f"Purchase threads missing from entityProfileHistory: {hist}"

        # 4. Author v2 (adds grouped `spend_by_plan`), verify `profile test --show-sql` + `profile diff`, then publish v2.
        prof_file.write_text(
            _PROFILE_V2_TS.replace("__SLUG__", slug).replace("__TAG__", tag).replace("__REF_KEY__", ref_key),
            encoding="utf-8",
        )
        bt_out = _run(
            [cli_bin, "profile", "test", str(prof_file), "--ref", ref_val, "--range", "30d", "--show-sql", "--json"],
            cwd=workdir,
            env=env,
        )
        bt_json = json.loads(bt_out.stdout)
        bt_metrics = {m["key"]: m for m in (bt_json.get("metrics") or [])}
        assert "spend_by_plan" in bt_metrics and bt_metrics["spend_by_plan"].get("explainOk") is True, (
            f"Backtest did not validate spend_by_plan SQL: {bt_json}"
        )
        assert "SELECT" in (bt_metrics["spend_by_plan"].get("sql") or "").upper(), (
            f"Expected --show-sql to emit SQL: {bt_metrics['spend_by_plan']}"
        )

        diff_out = _run([cli_bin, "profile", "diff", str(prof_file)], cwd=workdir, env=env)
        assert "spend_by_plan" in diff_out.stdout, f"Expected profile diff to report spend_by_plan: {diff_out.stdout}"

        _run([cli_bin, "profile", "sync", str(prof_file), "--publish", "--yes", "--json"], cwd=workdir, env=env)
        vers_v2 = admin.gql_ok(
            "query($s: String!) { profileVersions(slug: $s) { profile { liveVersion latestVersion } versions { version status } } }",
            {"s": slug},
        )["profileVersions"]
        assert vers_v2["profile"]["liveVersion"] == 2, f"Expected liveVersion=2 after v2 publish: {vers_v2}"
        by_ver = {v["version"]: v["status"] for v in vers_v2["versions"]}
        assert by_ver.get(2) == "live" and by_ver.get(1) == "replaced", f"Expected v2=live, v1=replaced: {by_ver}"

        # 5. Sectioned REST API reads (30d, range=all, single section, ETL export, and 400/404 unhappy paths).
        _verify_rest_profile_api(admin, slug, ref_val, tag)

        # 6. GraphQL (`profileData` + `entityProfile.data`) and MCP (`list_entity_profile_types` + `get_entity_profile`).
        _verify_graphql_and_mcp_profiles(admin, engine_url, api_key, slug, ref_val)

        # 7. Python SDK (`get_profile`, `get_profile_section`, `list_profile_entities`) + Rulebook `ctx.profiles` `before` gate.
        rb_file = rb_dir / f"{rb_name}. rules.ts".replace(" ", "")
        rb_file.write_text(
            _CAP_RULEBOOK_TS.replace("__SLUG__", slug).replace("__RULEBOOK__", rb_name),
            encoding="utf-8",
        )
        _run([cli_bin, "rule", "sync", str(rb_file), "--publish", "--yes", "--json"], cwd=workdir, env=env)
        rulebook_created = True

        sdk_res = run_py_snippet(
            venv_py,
            _SDK_READ_AND_CAN_GATE_SCRIPT,
            env={
                "E2E_URL": engine_url,
                "E2E_KEY": api_key,
                "E2E_SLUG": slug,
                "E2E_REF_KEY": ref_key,
                "E2E_REF_VAL": ref_val,
                "E2E_FRESH_VAL": fresh_val,
                "E2E_RULEBOOK": rb_name,
            },
        )
        created_threads.extend([sdk_res["denied_thread_id"], sdk_res["fresh_thread_id"]])
        assert sdk_res["sdk_full_count"] == 2 and sdk_res["sdk_full_spend"] == 9900, f"SDK get_profile mismatch: {sdk_res}"
        assert sdk_res["sdk_section_key"] == "billing" and sdk_res["sdk_section_count"] == 2, (
            f"SDK get_profile_section mismatch: {sdk_res}"
        )
        assert sdk_res["sdk_export_total"] >= 1 and ref_val in sdk_res["sdk_export_refs"], (
            f"SDK list_profile_entities mismatch: {sdk_res}"
        )
        assert sdk_res["fresh_decision"] == "allowed", f"Expected fresh buyer to pass ctx.profiles gate: {sdk_res}"

        # Verify immutable `profileDecisions` audit trail on both capped and fresh threads.
        decisions = _poll_profile_decisions(admin, sdk_res["denied_thread_id"])
        assert decisions and decisions[0]["stepName"] == "record_purchase", (
            f"Expected recorded profileDecisions audit entry on capped thread: {decisions}"
        )
        if sdk_res["capped_decision"].startswith("denied:"):
            assert "purchase cap" in sdk_res["capped_decision"] and decisions[0]["decision"] == "denied", (
                f"Expected enforced denied profileDecision: {sdk_res} / {decisions}"
            )
        else:
            assert decisions[0]["decision"] == "observed_denied" and "purchase cap" in (decisions[0].get("message") or ""), (
                f"Expected observed_denied profileDecision with cap message: {decisions}"
            )
        inp = decisions[0]["inputs"][0]
        assert inp["profile"] == slug and inp["profileVersion"] == 2 and inp["metric"] == "purchase_count" and inp["value"] == 2, (
            f"Unexpected capped profileDecisions input snapshot: {inp}"
        )

        fresh_decisions = _poll_profile_decisions(admin, sdk_res["fresh_thread_id"])
        assert fresh_decisions and fresh_decisions[0]["decision"] == "allowed" and fresh_decisions[0]["inputs"][0]["value"] == 0, (
            f"Expected allowed profileDecision with value=0 on fresh thread: {fresh_decisions}"
        )

        # 8. Multi-team isolation & RBAC (`reader` vs cross-team `standard_service`).
        team_b = admin.create_team(f"E2E Profile Team B {tag}", f"e2e-prof-b-{tag}")
        team_b_id = team_b["id"]
        sa_b, key_b_id, key_b = admin.create_sa_key(f"prof-b-{tag}", "standard_service", team_id=team_b_id)
        sa_cleanup.append((sa_b, key_b_id))
        sa_reader, key_reader_id, key_reader = admin.create_sa_key(f"prof-reader-{tag}", "reader")
        sa_cleanup.append((sa_reader, key_reader_id))

        _verify_rbac_and_team_isolation(
            admin=admin,
            engine_url=engine_url,
            venv_py=venv_py,
            key_b=key_b,
            key_reader=key_reader,
            slug=slug,
            type_id=type_id,
            ref_key=ref_key,
            ref_val=ref_val,
            team_b_ref_val=team_b_ref_val,
            created_threads=created_threads,
        )

        # 9. Cryptographic integrity & adversarial DB tamper detection on completed thread `tid1`.
        integ, tamper_detected = _verify_pq_integrity_and_tamper(admin, cli_bin, workdir, env, tid1)

        # 10. Archive profile type (`DELETE /v1/entity-profile-types/{slug}`) -> subsequent live reads return 404.
        st_del, body_del = admin.request("DELETE", f"/v1/entity-profile-types/{slug}")
        assert st_del in (200, 204), f"Archive entity profile type failed ({st_del}): {body_del}"
        profile_archived = True
        st_after_del, _ = admin.request("GET", f"/v1/profiles/{slug}/entities/{ref_val}")
        assert st_after_del == 404, f"Archived profile must return 404 on live reads, got {st_after_del}"

        return {
            "public_keys_count": len(keys),
            "profile_slug": slug,
            "profile_id": profile_id,
            "live_version": 2,
            "thread_id": tid1,
            "rulebook_gate": rb_name,
            "algorithm": integ.get("algorithm"),
            "signature_verified": integ.get("signatureVerified"),
            "tamper_detected": tamper_detected,
        }
    finally:
        if created_threads:
            admin.delete_threads(created_threads, include_running=True)
        if rulebook_created:
            admin.request("DELETE", f"/v1/rulebooks/{rb_name}")
        if not profile_archived:
            admin.request("DELETE", f"/v1/entity-profile-types/{slug}")
        for sa_id, key_id in sa_cleanup:
            admin.cleanup_sa_key(sa_id, key_id)
        if team_b_id:
            admin.delete_team(team_b_id)
        shutil.rmtree(workdir, ignore_errors=True)


def _verify_rest_profile_api(admin: EngineClient, slug: str, ref_val: str, tag: str) -> None:
    # Full sectioned read (30d)
    st_full, full = admin.request("GET", f"/v1/profiles/{slug}/entities/{ref_val}?range=30d")
    assert st_full == 200 and isinstance(full, dict), f"GET entity profile failed ({st_full}): {full}"
    assert full["profile"]["slug"] == slug and full["profile"]["version"] == 2, f"Unexpected profile meta: {full}"
    assert full["entity"]["ref"] == ref_val and full["entity"]["name"] == "Acme Buyer Corp", f"Unexpected entity meta: {full}"

    billing = full["data"]["billing"]
    activity = full["data"]["activity"]
    assert billing["purchase_count"] == 2, f"Expected purchase_count=2: {billing}"
    assert billing["total_spend_cents"] == 9900, f"Expected total_spend_cents=9900: {billing}"
    assert isinstance(billing["latest_purchase"], dict) and billing["latest_purchase"]["amount"] in (4500, 5400), (
        f"Expected single-row limit(1) latest_purchase object: {billing['latest_purchase']}"
    )
    assert isinstance(billing["spend_by_plan"], list) and len(billing["spend_by_plan"]) == 2, (
        f"Expected 2 grouped plan rows in spend_by_plan: {billing['spend_by_plan']}"
    )
    assert isinstance(activity["recent_purchases"], list) and len(activity["recent_purchases"]) == 2, (
        f"Expected 2 recent_purchases rows: {activity['recent_purchases']}"
    )

    # All-time range (`range=all` regression test against removed 92-day metric cap)
    st_all, body_all = admin.request("GET", f"/v1/profiles/{slug}/entities/{ref_val}?range=all")
    assert st_all == 200 and body_all["range"] == "all" and body_all["data"]["billing"]["purchase_count"] == 2, (
        f"GET entity profile range=all failed ({st_all}): {body_all}"
    )

    # Single-section read
    st_sec, sec = admin.request("GET", f"/v1/profiles/{slug}/entities/{ref_val}/sections/billing")
    assert st_sec == 200 and sec["section"]["key"] == "billing" and sec["section"]["data"]["purchase_count"] == 2, (
        f"GET single section failed ({st_sec}): {sec}"
    )

    # Bulk ETL export with section filter + `updated_since` watermark
    st_exp, exp = admin.request(
        "GET",
        f"/v1/profiles/{slug}/entities?sections=billing&updated_since=2020-01-01T00:00:00Z&limit=10",
    )
    assert st_exp == 200 and exp["totalCount"] >= 1, f"GET entities ETL export failed ({st_exp}): {exp}"
    matched = [it for it in exp["items"] if it["entity"]["ref"] == ref_val]
    assert matched and list(matched[0]["sections"].keys()) == ["billing"], f"ETL section filter mismatch: {exp}"
    assert matched[0]["data"]["billing"]["purchase_count"] == 2, f"ETL entity data mismatch: {matched[0]}"

    st_future, exp_future = admin.request(
        "GET",
        f"/v1/profiles/{slug}/entities?updated_since=2999-01-01T00:00:00Z&limit=10",
    )
    assert st_future == 200 and exp_future["items"] == [], f"Future updated_since should return 0 items: {exp_future}"

    # Unhappy paths (404 & 400)
    st_404_sec, _ = admin.request("GET", f"/v1/profiles/{slug}/entities/{ref_val}/sections/nonexistent")
    assert st_404_sec == 404, f"Unknown section expected 404, got {st_404_sec}"
    st_404_prof, _ = admin.request("GET", f"/v1/profiles/unknown-{tag}/entities/{ref_val}")
    assert st_404_prof == 404, f"Unknown profile expected 404, got {st_404_prof}"
    st_400_rng, _ = admin.request("GET", f"/v1/profiles/{slug}/entities/{ref_val}?range=bogus")
    assert st_400_rng == 400, f"Invalid range expected 400, got {st_400_rng}"
    st_400_ver, _ = admin.request("GET", f"/v1/profiles/{slug}/entities/{ref_val}?version=0")
    assert st_400_ver == 400, f"Invalid version=0 expected 400, got {st_400_ver}"
    st_400_since, _ = admin.request("GET", f"/v1/profiles/{slug}/entities?updated_since=not-a-timestamp")
    assert st_400_since == 400, f"Invalid updated_since expected 400, got {st_400_since}"


def _verify_graphql_and_mcp_profiles(
    admin: EngineClient,
    engine_url: str,
    api_key: str,
    slug: str,
    ref_val: str,
) -> None:
    gql = admin.gql_ok(
        """
        query($s: String!, $r: String!) {
          profileData(slug: $s, refValue: $r, sections: ["billing"], range: "30d") {
            slug
            version
            entityName
            sections { key label data }
            data
          }
          entityProfile(refKey: $r, type: $s) {
            id
            name
            profileType { slug name }
            data(sections: ["billing"], range: "30d") {
              version
              data
            }
          }
        }
        """,
        {"s": slug, "r": ref_val},
    )
    pd = gql["profileData"]
    assert pd["slug"] == slug and pd["version"] == 2 and pd["entityName"] == "Acme Buyer Corp", f"GraphQL profileData mismatch: {pd}"
    assert pd["data"]["billing"]["purchase_count"] == 2, f"GraphQL profileData billing mismatch: {pd}"
    ep = gql["entityProfile"]
    assert ep and ep["profileType"]["slug"] == slug and ep["data"]["data"]["billing"]["total_spend_cents"] == 9900, (
        f"GraphQL entityProfile.data mismatch: {ep}"
    )

    mcp = MCPClient(engine_url=engine_url, api_key=api_key)
    types_text, types_err = mcp.call_tool("list_entity_profile_types", {})
    assert not types_err and slug in types_text, f"MCP list_entity_profile_types missing {slug}: err={types_err} text={types_text[:400]}"

    prof_text, prof_err = mcp.call_tool(
        "get_entity_profile",
        {"type": slug, "refKey": ref_val, "sections": ["billing"], "range": "30d"},
    )
    assert not prof_err and "Acme Buyer Corp" in prof_text and "9900" in prof_text, (
        f"MCP get_entity_profile mismatch: err={prof_err} text={prof_text[:500]}"
    )


def _verify_rbac_and_team_isolation(
    *,
    admin: EngineClient,
    engine_url: str,
    venv_py: Path,
    key_b: str,
    key_reader: str,
    slug: str,
    type_id: str,
    ref_key: str,
    ref_val: str,
    team_b_ref_val: str,
    created_threads: list[str],
) -> None:
    client_b = EngineClient(engine_url, key_b)
    reader = EngineClient(engine_url, key_reader)

    # Reader key (same team/default scope) CAN read, but MUST get 403 on every mutation.
    st_r_get, _ = reader.request("GET", f"/v1/profiles/{slug}/entities/{ref_val}")
    assert st_r_get == 200, f"Reader service account should be allowed to GET profile data ({st_r_get})"
    st_r_sync, _ = reader.request("POST", "/v1/profiles/sync", {"slug": slug, "compiled": ""})
    assert st_r_sync == 403, f"Reader must be denied POST /v1/profiles/sync, got {st_r_sync}"
    st_r_put, _ = reader.request("PUT", "/v1/entity-profiles", {"type_id": type_id, "ref_value": ref_val, "name": "Nope"})
    assert st_r_put == 403, f"Reader must be denied PUT /v1/entity-profiles, got {st_r_put}"
    st_r_del, _ = reader.request("DELETE", f"/v1/entity-profile-types/{slug}")
    assert st_r_del == 403, f"Reader must be denied DELETE /v1/entity-profile-types, got {st_r_del}"

    # Team B service account MUST NOT access Team A's profile or leak entities across teams.
    st_b_get, _ = client_b.request("GET", f"/v1/profiles/{slug}/entities/{ref_val}")
    assert st_b_get in (403, 404), f"Cross-team REST GET entity profile leak! status={st_b_get}"
    st_b_list, _ = client_b.request("GET", f"/v1/profiles/{slug}/entities")
    assert st_b_list in (403, 404), f"Cross-team REST list entities leak! status={st_b_list}"

    st_b_gql, body_b_gql = client_b.graphql(
        "query($rk: String, $t: String) { entityProfile(refKey: $rk, type: $t) { id } }",
        {"rk": ref_val, "t": slug},
    )
    b_ep = (body_b_gql.get("data") or {}).get("entityProfile") if isinstance(body_b_gql, dict) else None
    assert b_ep is None, f"Cross-team GraphQL entityProfile leak ({st_b_gql}): {body_b_gql}"

    # A thread recorded by Team B carrying Team A's `ref_key` MUST NOT materialize an entity in Team A's profile.
    res_b = run_py_snippet(
        venv_py,
        _TEAM_B_STEP_SCRIPT,
        env={
            "E2E_URL": engine_url,
            "E2E_KEY": key_b,
            "E2E_THREAD_KEY": f"teamb-purchase:{team_b_ref_val}",
            "E2E_REF_KEY": ref_key,
            "E2E_REF_VAL": team_b_ref_val,
        },
    )
    created_threads.append(res_b["thread_id"])
    time.sleep(1.0)
    ep_leak = admin.gql_ok(
        "query($rk: String, $t: String) { entityProfile(refKey: $rk, type: $t) { id } }",
        {"rk": team_b_ref_val, "t": slug},
    )
    assert ep_leak.get("entityProfile") is None, (
        f"Cross-team thread materialized an entity inside Team A's profile! {ep_leak}"
    )


def _verify_pq_integrity_and_tamper(
    admin: EngineClient,
    cli_bin: str,
    workdir: Path,
    env: dict[str, str],
    tid: str,
) -> tuple[dict[str, Any], bool]:
    integ = _poll_verified_integrity(admin, tid)
    assert integ["verified"] is True, f"Clean completed thread must verify true: {integ}"

    cli_ver = _run([cli_bin, "threads", "verify", "--id", tid, "--json"], cwd=workdir, env=env)
    assert "true" in cli_ver.stdout.lower(), f"CLI threads verify unexpected output: {cli_ver.stdout}"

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

    return integ, tamper_detected


def _poll_materialized_profile(admin: EngineClient, slug: str, ref_val: str, timeout_s: float = 15.0) -> str:
    deadline = time.monotonic() + timeout_s
    while time.monotonic() < deadline:
        ep = admin.gql_ok(
            "query($rk: String, $t: String) { entityProfile(refKey: $rk, type: $t) { id refKey } }",
            {"rk": ref_val, "t": slug},
        )
        if ep.get("entityProfile"):
            return ep["entityProfile"]["id"]
        time.sleep(0.5)
    raise AssertionError(f"Entity profile {slug}/{ref_val} was not auto-materialized within {timeout_s}s")


def _poll_profile_decisions(admin: EngineClient, thread_id: str, timeout_s: float = 10.0) -> list[dict[str, Any]]:
    deadline = time.monotonic() + timeout_s
    while time.monotonic() < deadline:
        res = admin.gql_ok(
            """
            query($id: ID!) {
              thread(id: $id) {
                profileDecisions {
                  stepName
                  decision
                  message
                  inputs { profile profileVersion metric value }
                }
              }
            }
            """,
            {"id": thread_id},
        )
        decisions = ((res.get("thread") or {}).get("profileDecisions")) or []
        if decisions:
            return decisions
        time.sleep(0.3)
    return []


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
