"""Unit tests for ThreadifySessions: full durability purge, Postgres path, and ephemeral CLI TTL."""

from __future__ import annotations

import asyncio
from contextlib import asynccontextmanager
from datetime import datetime, timezone
import importlib.util
import json
from pathlib import Path
from types import SimpleNamespace

import pytest
from harnest._journal import prefix as journal_prefix
from harnest._record_checkpoints import digest
from harnest._wake import timer_kind
from harnest.checkpoint import (
    A2ATaskPersistence,
    A2ATaskRecord,
    CheckpointRecord,
    CheckpointStore,
    HarnestStore,
    MemoryStore,
    PendingAction,
    RunScope,
)
from harnest.continuation import ContinuationRecord
from harnest.durability import ControlledDurabilityStore, durability_tier
from harnest.runtime_auth import AuthPrincipal, _activate_authenticated_principal
from harnest.runtime_run_ownership import RUN_KIND, run_key_for
from harnest.session import SessionStore
from harnest.store import PostgresStore


_ROOT = Path(__file__).resolve().parents[2]


def _load_storage():
    path = _ROOT / "lifecycle" / "storage.py"
    spec = importlib.util.spec_from_file_location("tested_lifecycle_storage", path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def _checkpoint(run_id: str, cid: str, payload: bytes = b"secret-repo-snippet") -> CheckpointRecord:
    return CheckpointRecord(
        run_id=run_id,
        checkpoint_id=cid,
        namespace="events",
        framework="adk",
        type_name="json",
        payload=payload,
        metadata_type="json",
        metadata=b"{}",
        versions_type="json",
        versions=b"{}",
    )


async def _seed_session_artifacts(store, *, app_id: str, user_id: str, session_id: str, state: dict | None = None):
    await store.create(session_id=session_id, user_id=user_id, state=state or {})

    # First run: completed and then archived when second run starts
    run1_id = f"run-1-{session_id}"
    scope1 = RunScope(app_id, user_id, session_id, run1_id)
    await store.begin_run(
        application_id=app_id, user_id=user_id, session_id=session_id, run_id=run1_id, framework="adk"
    )
    await store.put(_checkpoint(run1_id, "cp-1", b"archived-secret"), scope=scope1, expected_revision=None)
    await store.transition(scope=scope1, expected_status="running", status="completed")

    # Second run: active with checkpoint + continuation wait + durable wait + journal + run lease + event log
    run2_id = f"run-2-{session_id}"
    scope2 = RunScope(app_id, user_id, session_id, run2_id)
    await store.begin_run(
        application_id=app_id, user_id=user_id, session_id=session_id, run_id=run2_id, framework="adk"
    )
    await store.put(_checkpoint(run2_id, "cp-2", b"active-secret"), scope=scope2, expected_revision=None)

    # Provider continuation wait (writes wait + wait_external indexes)
    cont = ContinuationRecord(
        application_id=app_id,
        user_id=user_id,
        session_id=session_id,
        run_id=run2_id,
        continuation_id=f"cont-{session_id}",
        provider="cli-provider",
        capability="wait",
        schema_id="v1",
    )
    await store.suspend_continuation(record=cont, external_id=f"ext-{session_id}")

    # Run ownership lease
    await store.put_record(
        RUN_KIND,
        run_key_for(app_id, user_id, session_id, run2_id),
        {
            "application_id": app_id,
            "user_id": user_id,
            "session_id": session_id,
            "run_id": run2_id,
            "request": {"input": "secret"},
            "attempts": 0,
        },
    )

    # Durable wait (run_wait.<hash>) + wait_lookup alias
    jpref1 = journal_prefix(app_id, user_id, session_id, run1_id, task=False)
    jpref2 = journal_prefix(app_id, user_id, session_id, run2_id, task=False)
    wait_key = jpref2 + digest("wait", "tool")
    wkind = timer_kind(app_id, False)
    wait_id = f"dur_{session_id}"
    await store.put_record(
        wkind,
        wait_key,
        {
            "id": wait_id,
            "type": "client_tool",
            "name": "repo_read_file",
            "key": wait_key,
            "binding": "b",
            "app": app_id,
            "user": user_id,
            "session": session_id,
            "run": run2_id,
            "task": False,
            "public": {"id": wait_id},
            "deadline": None,
            "schema": None,
        },
    )
    await store.put_record(
        "wait_lookup",
        digest(app_id, user_id, wait_id),
        {"kind": wkind, "key": wait_key},
    )

    # Journal records across all 5 kinds for BOTH archived run1 and active run2
    for jpref in (jpref1, jpref2):
        for kind in ("tool", "model", "step", "unit", "wait_result"):
            await store.put_record(kind, jpref + digest(kind, "0"), {"name": kind, "result": "secret"})

    # Streamed response event log frames
    await store.put_record(
        "event",
        run_key_for(app_id, user_id, session_id, run2_id) + "/0000000000",
        {"frames": [["response.text.delta", {"text": "secret"}]]},
    )

    # A2A task scoped to this session
    await store.put_a2a_task(
        A2ATaskRecord(
            application_id=app_id,
            user_id=user_id,
            task_id=f"task-{session_id}",
            context_id=session_id,
            status=1,
            payload=b"secret-a2a",
        )
    )

    return run1_id, run2_id


def test_purging_store_implements_all_harnest_protocols():
    storage_mod = _load_storage()
    mem_store = storage_mod.ThreadifyMemoryStore()
    assert isinstance(mem_store, HarnestStore)
    assert isinstance(mem_store, SessionStore)
    assert isinstance(mem_store, CheckpointStore)
    assert isinstance(mem_store, ControlledDurabilityStore)
    assert isinstance(mem_store, A2ATaskPersistence)
    assert durability_tier(mem_store) == 3
    assert isinstance(mem_store, MemoryStore)

    pg_store = storage_mod.ThreadifyPostgresStore("postgresql://localhost/unused")
    assert isinstance(pg_store, HarnestStore)
    assert isinstance(pg_store, SessionStore)
    assert durability_tier(pg_store) == 3
    assert isinstance(pg_store, PostgresStore)


def test_memory_store_delete_purges_all_durability_records_without_affecting_siblings():
    storage_mod = _load_storage()

    async def scenario():
        store = storage_mod.ThreadifyMemoryStore()
        await store.start()
        try:
            # Seed target session (using threadify-agent app_id) and sibling session (using threadify_agent)
            t_run1, t_run2 = await _seed_session_artifacts(
                store, app_id="threadify-agent", user_id="u1", session_id="sess-target",
                state={"ephemeral": True, "source": "threadify-cli"},
            )
            s_run1, s_run2 = await _seed_session_artifacts(
                store, app_id="threadify_agent", user_id="u1", session_id="sess-keep",
                state={"title": "Browser session"},
            )

            deleted = await store.delete(session_id="sess-target", user_id="u1")
            assert deleted is True

            # Target session and EVERY durability/A2A artifact must be completely gone
            assert await store.get(session_id="sess-target", user_id="u1") is None
            target_skey = digest("threadify-agent", "u1", "sess-target")
            assert await store.get_record("run_state", target_skey) is None
            assert (await store.list_records("run_archive", target_skey + "/", limit=50)).records == ()
            assert (await store.list_records("checkpoint", target_skey + "/", limit=50)).records == ()
            assert (
                await store.get_record(
                    RUN_KIND, run_key_for("threadify-agent", "u1", "sess-target", t_run2)
                )
                is None
            )
            assert (
                await store.get_record(
                    "wait_external", digest("threadify-agent", "cli-provider", "ext-sess-target")
                )
                is None
            )
            assert (
                await store.get_record(
                    "wait_lookup", digest("threadify-agent", "u1", "dur_sess-target")
                )
                is None
            )
            wkind_target = timer_kind("threadify-agent", False)
            assert (await store.list_records(wkind_target, "", limit=50)).records == ()
            for run_id in (t_run1, t_run2):
                jpref = journal_prefix("threadify-agent", "u1", "sess-target", run_id, task=False)
                for jkind in ("tool", "model", "step", "unit", "wait_result"):
                    assert (await store.list_records(jkind, jpref, limit=50)).records == ()
                assert (
                    await store.list_records(
                        "event", run_key_for("threadify-agent", "u1", "sess-target", run_id) + "/", limit=50
                    )
                ).records == ()
            assert (
                await store.get_a2a_task(
                    application_id="threadify-agent", user_id="u1", task_id="task-sess-target"
                )
                is None
            )

            # Sibling session and all its durability/A2A artifacts must remain intact
            assert await store.get(session_id="sess-keep", user_id="u1") is not None
            keep_skey = digest("threadify_agent", "u1", "sess-keep")
            assert await store.get_record("run_state", keep_skey) is not None
            assert len((await store.list_records("run_archive", keep_skey + "/", limit=50)).records) == 1
            assert len((await store.list_records("checkpoint", keep_skey + "/", limit=50)).records) == 2
            assert (
                await store.get_record(
                    RUN_KIND, run_key_for("threadify_agent", "u1", "sess-keep", s_run2)
                )
                is not None
            )
            assert (
                await store.get_record(
                    "wait_lookup", digest("threadify_agent", "u1", "dur_sess-keep")
                )
                is not None
            )
            for jkind in ("tool", "model", "step", "unit", "wait_result"):
                jpref = journal_prefix("threadify_agent", "u1", "sess-keep", s_run2, task=False)
                assert len((await store.list_records(jkind, jpref, limit=50)).records) == 1
            assert (
                await store.get_a2a_task(
                    application_id="threadify_agent", user_id="u1", task_id="task-sess-keep"
                )
                is not None
            )
        finally:
            await store.close()

    asyncio.run(scenario())


def test_purge_recovers_archived_runs_and_scopes_cleanup_to_the_owner():
    async def scenario():
        store = _load_storage().ThreadifyMemoryStore()
        await store.start()
        try:
            app = "threadify_agent"
            session = "shared-id"
            for user in ("alice", "bob"):
                await store.create(session_id=session, user_id=user, state={})
                for run in ("archived", "current"):
                    scope = RunScope(app, user, session, run)
                    await store.begin_run(
                        application_id=app, user_id=user, session_id=session,
                        run_id=run, framework="adk",
                    )
                    await store.put(_checkpoint(run, "cp"), scope=scope, expected_revision=None)
                    await store.transition(scope=scope, expected_status="running", status="completed")
                prefix = journal_prefix(app, user, session, "archived", task=False)
                for index in range(101):
                    await store.put_record("tool", prefix + str(index), {"result": "private"})

            assert await store.delete(user_id="alice", session_id=session)
            for user, count in (("alice", 0), ("bob", 101)):
                prefix = journal_prefix(app, user, session, "archived", task=False)
                assert len((await store.list_records("tool", prefix, limit=200)).records) == count
                for run in ("archived", "current"):
                    saved = await store.get_run(scope=RunScope(app, user, session, run))
                    assert (saved is None) == (user == "alice")
        finally:
            await store.close()

    asyncio.run(scenario())


def test_ephemeral_cli_sessions_hidden_from_browser_and_reaped_after_ttl():
    storage_mod = _load_storage()

    async def scenario():
        now = [1000.0]
        store = storage_mod.ThreadifyMemoryStore(
            ttl_seconds=60.0,
            sweep_interval_seconds=0.02,
            clock=lambda: now[0],
        )
        await store.start()
        try:
            # Create mixed browser and ephemeral CLI sessions
            await store.create(session_id="s1", user_id="u1", state={"title": "Browser 1"})
            await _seed_session_artifacts(
                store,
                app_id="threadify_agent",
                user_id="u1",
                session_id="s2-cli",
                state={"ephemeral": True},
            )
            await store.create(session_id="s3-cli", user_id="u1", state={"source": "threadify-cli"})
            await store.create(session_id="s4", user_id="u1", state={"title": "Browser 2"})
            await store.create(session_id="s5", user_id="u1", state={"title": "Browser 3"})

            # Browser principal sees only non-ephemeral sessions, including across keyset pagination
            browser_principal = AuthPrincipal(user_id="u1", claims={"threadify_user_id": "u1"})
            with _activate_authenticated_principal(browser_principal):
                all_browser = await store.list(user_id="u1")
                assert [s.id for s in all_browser] == ["s1", "s4", "s5"]
                page1 = await store.list(user_id="u1", limit=2)
                assert [s.id for s in page1] == ["s1", "s4"]
                page2 = await store.list(user_id="u1", after=page1[-1].id, limit=2)
                assert [s.id for s in page2] == ["s5"]

            # CLI principal sees all sessions including ephemeral ones
            cli_principal = AuthPrincipal(user_id="u1", claims={"client_surface": "cli"})
            with _activate_authenticated_principal(cli_principal):
                all_cli = await store.list(user_id="u1")
                assert [s.id for s in all_cli] == ["s1", "s2-cli", "s3-cli", "s4", "s5"]

            # Hold an active lease on s3-cli while clock advances past TTL -> s2-cli reaped, s3-cli protected!
            async with store.acquire(session_id="s3-cli", user_id="u1"):
                now[0] = 1061.0
                # Wait briefly for background reaper
                await asyncio.sleep(0.06)
                assert await store.get(session_id="s2-cli", user_id="u1") is None
                # Durability records for reaped s2-cli were purged too!
                s2_key = digest("threadify_agent", "u1", "s2-cli")
                assert await store.get_record("run_state", s2_key) is None
                assert (await store.list_records("checkpoint", s2_key + "/", limit=20)).records == ()
                # Active lease protected s3-cli from reaper
                assert await store.get(session_id="s3-cli", user_id="u1") is not None

            # Immediately after lease ends, s3-cli is still alive (timestamp refreshed to 1061.0)
            assert await store.get(session_id="s3-cli", user_id="u1") is not None

            # After lease ends, s3-cli timestamp was refreshed to 1061.0; advancing past 1121.0 reaps it
            now[0] = 1122.0
            await store.list(user_id="u1")  # opportunistic sweep
            assert await store.get(session_id="s3-cli", user_id="u1") is None
            # Browser sessions are NEVER reaped by CLI TTL
            assert [s.id for s in await store.list(user_id="u1")] == ["s1", "s4", "s5"]
        finally:
            await store.close()

    asyncio.run(scenario())


class _FakePostgresConn:
    """Minimal in-memory SQL interpreter for PostgresStore + PostgresDurabilityStore unit tests."""

    def __init__(self, db: dict) -> None:
        self.db = db

    @asynccontextmanager
    async def transaction(self):
        yield

    async def execute(self, sql: str, *args):
        q = " ".join(sql.split())
        if q.startswith("SELECT pg_advisory_") or "CREATE TABLE" in q or "INSERT INTO harnest_schema_migrations" in q:
            return "OK"
        if q.startswith("DELETE FROM harnest_a2a_tasks WHERE user_id=$1 AND context_id=$2"):
            keys = [key for key, row in self.db["a2a"].items()
                    if (row["user_id"], row["context_id"]) == args]
            for key in keys:
                del self.db["a2a"][key]
            return f"DELETE {len(keys)}"
        if q.startswith("DELETE FROM harnest_durable_records WHERE kind=$1 AND key=$2"):
            kind, key, now, expected_version = args
            row = self.db["durable"].get((kind, key))
            if row is None:
                return "DELETE 0"
            if row["expires_at"] is not None and row["expires_at"] <= now:
                return "DELETE 0"
            if expected_version is not None and row["version"] != expected_version:
                return "DELETE 0"
            del self.db["durable"][(kind, key)]
            return "DELETE 1"
        raise AssertionError(f"Unexpected execute SQL: {q}")

    async def fetchval(self, sql: str, *args):
        q = " ".join(sql.split())
        if "FROM harnest_schema_migrations" in q:
            return 6
        if "SELECT count(*) FROM harnest_a2a_tasks" in q:
            return len(self._filter_a2a(*args))
        raise AssertionError(f"Unexpected fetchval SQL: {q}")

    async def fetchrow(self, sql: str, *args):
        q = " ".join(sql.split())
        if q.startswith("INSERT INTO harnest_sessions"):
            user_id, session_id, state_json = args
            if (user_id, session_id) in self.db["sessions"]:
                return None
            now = self.db["now"]()
            row = {
                "user_id": user_id,
                "session_id": session_id,
                "state": state_json,
                "application_data": "{}",
                "created_at": now,
                "updated_at": now,
            }
            self.db["sessions"][(user_id, session_id)] = row
            return row
        if q.startswith("SELECT * FROM harnest_sessions WHERE user_id=$1 AND session_id=$2"):
            return self.db["sessions"].get((args[0], args[1]))
        if q.startswith("DELETE FROM harnest_sessions WHERE user_id=$1 AND session_id=$2"):
            row = self.db["sessions"].pop((args[0], args[1]), None)
            return {"session_id": row["session_id"]} if row else None
        if q.startswith("INSERT INTO harnest_durable_records"):
            kind, key, val, due_at, lease_token, lease_expires_at, expires_at, if_absent, now = args
            existing = self.db["durable"].get((kind, key))
            live = existing is not None and (existing["expires_at"] is None or existing["expires_at"] > now)
            if if_absent and live:
                return None
            ver = 1 if existing is None else existing["version"] + 1
            row = {
                "kind": kind, "key": key, "value": val, "version": ver,
                "due_at": due_at, "lease_token": lease_token,
                "lease_expires_at": lease_expires_at, "expires_at": expires_at,
            }
            self.db["durable"][(kind, key)] = row
            return row
        if q.startswith("UPDATE harnest_durable_records SET value=$3"):
            kind, key, val, due_at, lease_token, lease_expires_at, expires_at, expected_ver, now = args
            existing = self.db["durable"].get((kind, key))
            if existing is None or existing["version"] != expected_ver:
                return None
            if existing["expires_at"] is not None and existing["expires_at"] <= now:
                return None
            row = {
                "kind": kind, "key": key, "value": val, "version": existing["version"] + 1,
                "due_at": due_at, "lease_token": lease_token,
                "lease_expires_at": lease_expires_at, "expires_at": expires_at,
            }
            self.db["durable"][(kind, key)] = row
            return row
        if q.startswith("SELECT kind, key, value, version,") and "WHERE kind=$1 AND key=$2" in q:
            kind, key, now = args
            row = self.db["durable"].get((kind, key))
            if row is None or (row["expires_at"] is not None and row["expires_at"] <= now):
                return None
            return row
        if q.startswith("INSERT INTO harnest_a2a_tasks"):
            app_id, user_id, task_id, ctx_id, status, status_ts, payload, created_at = args
            row = {
                "application_id": app_id, "user_id": user_id, "task_id": task_id,
                "context_id": ctx_id, "status": status, "status_timestamp": status_ts,
                "payload": payload, "created_at": created_at, "updated_at": self.db["now"](),
            }
            self.db["a2a"][(app_id, user_id, task_id)] = row
            return row
        if q.startswith("DELETE FROM harnest_a2a_tasks"):
            app_id, user_id, task_id = args
            row = self.db["a2a"].pop((app_id, user_id, task_id), None)
            return {"task_id": row["task_id"]} if row else None
        raise AssertionError(f"Unexpected fetchrow SQL: {q}")

    async def fetch(self, sql: str, *args):
        q = " ".join(sql.split())
        if "SELECT user_id, session_id FROM harnest_sessions" in q and "ephemeral" in q:
            cutoff_dt = args[0]
            out = []
            for row in self.db["sessions"].values():
                state = json.loads(row["state"])
                if (state.get("ephemeral") is True or state.get("source") == "threadify-cli") and row["updated_at"] <= cutoff_dt:
                    out.append({"user_id": row["user_id"], "session_id": row["session_id"]})
            return out
        if "FROM harnest_durable_records WHERE kind=$1 AND key >= $2" in q:
            kind, lower, cursor, upper, now, lim = args
            rows = [
                r for (k, _), r in self.db["durable"].items()
                if k == kind
                and r["key"] >= lower
                and (cursor is None or r["key"] > cursor)
                and (upper is None or r["key"] < upper)
                and (r["expires_at"] is None or r["expires_at"] > now)
            ]
            rows.sort(key=lambda r: r["key"])
            return rows[:lim]
        if "SELECT * FROM harnest_a2a_tasks" in q:
            app_id, user_id, ctx_id, status, ts_after, _cur_ts, _cur_id, lim = args
            return self._filter_a2a(app_id, user_id, ctx_id, status, ts_after)[:lim]
        raise AssertionError(f"Unexpected fetch SQL: {q}")

    def _filter_a2a(self, app_id, user_id, ctx_id, status, ts_after):
        return [
            r for r in self.db["a2a"].values()
            if r["application_id"] == app_id
            and r["user_id"] == user_id
            and (ctx_id is None or r["context_id"] == ctx_id)
            and (status is None or r["status"] == status)
        ]


class _FakePool:
    def __init__(self, db: dict) -> None:
        self.db = db

    @asynccontextmanager
    async def acquire(self):
        yield _FakePostgresConn(self.db)

    async def close(self):
        pass


def test_postgres_store_purge_and_reaper_path():
    storage_mod = _load_storage()

    async def scenario():
        clock_now = [1_700_000_000.0]
        db = {
            "sessions": {},
            "durable": {},
            "a2a": {},
            "now": lambda: datetime.fromtimestamp(clock_now[0], tz=timezone.utc),
        }
        pool = _FakePool(db)
        store = storage_mod.ThreadifyPostgresStore(
            "postgresql://fake/test", _pool=pool,
            ttl_seconds=30.0,
            sweep_interval_seconds=60.0,
            clock=lambda: clock_now[0],
        )
        await store.start()
        try:
            await _seed_session_artifacts(
                store,
                app_id="threadify-agent",
                user_id="pg-user",
                session_id="pg-cli-1",
                state={"ephemeral": True, "source": "threadify-cli"},
            )
            await _seed_session_artifacts(
                store,
                app_id="threadify_agent",
                user_id="pg-user",
                session_id="pg-browser-1",
                state={"title": "Keep me"},
            )

            # Reopen the database with a fresh process-local store.
            await store.close()
            store = storage_mod.ThreadifyPostgresStore(
                "postgresql://fake/test", _pool=pool, ttl_seconds=30.0,
                sweep_interval_seconds=60.0, clock=lambda: clock_now[0],
            )
            await store.start()
            clock_now[0] += 35.0

            reaped = await store.reap_expired()
            assert reaped == 1

            # Expired CLI session and ALL its Postgres durable records & A2A rows are purged
            assert ("pg-user", "pg-cli-1") not in db["sessions"]
            assert ("pg-user", "pg-browser-1") in db["sessions"]
            assert ("threadify-agent", "pg-user", "task-pg-cli-1") not in db["a2a"]
            assert ("threadify_agent", "pg-user", "task-pg-browser-1") in db["a2a"]
            # No remaining durable record references pg-cli-1
            for (kind, key), row in db["durable"].items():
                assert "pg-cli-1" not in row["value"], (kind, key, row["value"])
            # Browser session durable records survived
            keep_skey = digest("threadify_agent", "pg-user", "pg-browser-1")
            assert ("run_state", keep_skey) in db["durable"]
        finally:
            await store.close()

    asyncio.run(scenario())


def test_delete_cancels_active_lease_without_deadlocking_or_affecting_siblings():
    storage_mod = _load_storage()

    async def scenario():
        store = storage_mod.ThreadifyMemoryStore()
        await store.start()
        try:
            await store.create(
                session_id="sess-active",
                user_id="u1",
                state={"ephemeral": True, "source": "threadify-cli"},
            )
            await store.create(
                session_id="sess-sibling",
                user_id="u1",
                state={"ephemeral": True, "source": "threadify-cli"},
            )

            target_entered = asyncio.Event()
            sibling_entered = asyncio.Event()
            target_cancelled = False
            sibling_release = asyncio.Event()

            async def parked_target_run():
                nonlocal target_cancelled
                try:
                    async with store.acquire(session_id="sess-active", user_id="u1"):
                        target_entered.set()
                        # Simulate an in-flight LLM stream or parked client-tool wait
                        # holding the per-session lock indefinitely.
                        await asyncio.Future()
                except asyncio.CancelledError:
                    target_cancelled = True
                    raise

            async def sibling_run():
                async with store.acquire(session_id="sess-sibling", user_id="u1"):
                    sibling_entered.set()
                    await sibling_release.wait()

            t_target = asyncio.create_task(parked_target_run())
            t_sibling = asyncio.create_task(sibling_run())
            await asyncio.wait_for(target_entered.wait(), timeout=1.0)
            await asyncio.wait_for(sibling_entered.wait(), timeout=1.0)

            # get() while acquire() is held must not deadlock (ADK calls get() before delete()).
            snap = await asyncio.wait_for(
                store.get(session_id="sess-active", user_id="u1"),
                timeout=1.0,
            )
            assert snap is not None and snap.id == "sess-active"

            # Deleting sess-active must immediately cancel parked_target_run,
            # release its session lock, and delete without deadlocking.
            deleted = await asyncio.wait_for(
                store.delete(session_id="sess-active", user_id="u1"),
                timeout=1.0,
            )
            assert deleted is True
            assert target_cancelled is True
            assert ("u1", "sess-active") not in store._ephemeral
            assert not store.session_active(user_id="u1", session_id="sess-active")
            assert await store.get(session_id="sess-active", user_id="u1") is None

            # Sibling session's active lease is untouched.
            assert not t_sibling.done()
            assert store.session_active(user_id="u1", session_id="sess-sibling")
            sibling_release.set()
            await asyncio.wait_for(t_sibling, timeout=1.0)
            with pytest.raises(asyncio.CancelledError):
                await t_target
        finally:
            await store.close()

    asyncio.run(scenario())
