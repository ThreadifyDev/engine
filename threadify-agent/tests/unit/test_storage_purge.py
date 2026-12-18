"""Unit tests for Threadify session policy hooks, hidden CLI sessions, and sliding TTL expiry."""

from __future__ import annotations

import asyncio
import importlib.util
from pathlib import Path

from harnest.auth import AuthPrincipal
from harnest.lifecycle import (
    SessionCreateRequest,
    SessionListQuery,
    SessionPolicyContext,
)
from harnest.runtime_auth import _activate_authenticated_principal
from harnest.session import SessionStore
from harnest.store import MemoryStore


_ROOT = Path(__file__).resolve().parents[2]


def _load_storage():
    """Load threadify-agent/lifecycle/storage.py directly from source for unit testing."""
    path = _ROOT / "lifecycle" / "storage.py"
    spec = importlib.util.spec_from_file_location("tested_lifecycle_storage", path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def _policy_context(user_id: str) -> SessionPolicyContext:
    """Create a SessionPolicyContext bound to the given user_id."""
    return SessionPolicyContext(framework="adk", agent_name="threadify_agent", user_id=user_id)


def test_configured_store_is_standard_harnest_session_store():
    """Verify lifecycle/storage.py exports a standard Harnest SessionStore with protected keys."""
    storage_mod = _load_storage()
    assert isinstance(storage_mod.store, SessionStore)
    assert isinstance(storage_mod.store, MemoryStore)
    filtered = storage_mod.store.filter_client_state(
        {
            "title": "ok",
            "_threadify_verified_surface": "cli",
            "_threadify_cli_model": "forged",
        }
    )
    assert filtered == {"title": "ok"}


def test_ephemeral_cli_sessions_hidden_from_browser_and_reaped_after_ttl(monkeypatch):
    """Ephemeral CLI sessions stay hidden from browser lists, refresh on activity, and expire when idle."""
    storage_mod = _load_storage()
    monkeypatch.setenv("THREADIFY_CLI_SESSION_TTL_SECONDS", "60")

    async def scenario():
        """Drive Harnest's built-in hidden + TTL session store with Threadify's policy hooks."""
        clock_now = [1000.0]
        store = MemoryStore(
            protected_state_keys=storage_mod._RESERVED_STATE_KEYS,
            clock=lambda: clock_now[0],
        )
        await store.start()
        try:
            cli_principal = AuthPrincipal(
                user_id="u1",
                claims={"company_id": "acme", "client_surface": "cli", "cli_model": "coder-m"},
            )
            browser_principal = AuthPrincipal(user_id="u1", claims={"company_id": "acme"})
            policy_ctx = _policy_context("u1")

            # Browser session stays visible and non-expiring.
            with _activate_authenticated_principal(browser_principal):
                browser_req = storage_mod.enforce_session_creation_policy(
                    policy_ctx,
                    SessionCreateRequest(
                        session_id="browser-1",
                        user_id="u1",
                        state={"title": "Web chat", "_threadify_verified_surface": "cli"},
                    ),
                )
            browser_rec = await store.create(
                session_id=browser_req.session_id,
                user_id=browser_req.user_id,
                state=browser_req.state,
                server_state=browser_req.server_state,
                ttl_seconds=browser_req.ttl_seconds,
                hidden=browser_req.hidden,
            )
            assert browser_rec.hidden is False
            assert "_threadify_verified_surface" not in browser_rec.state

            # CLI ephemeral session is marked hidden, given the configured idle TTL, and stamped in server_state.
            with _activate_authenticated_principal(cli_principal):
                cli_req = storage_mod.enforce_session_creation_policy(
                    policy_ctx,
                    SessionCreateRequest(
                        session_id="cli-1",
                        user_id="u1",
                        state={"ephemeral": True, "source": "threadify-cli"},
                    ),
                )
            cli_rec = await store.create(
                session_id=cli_req.session_id,
                user_id=cli_req.user_id,
                state=cli_req.state,
                server_state=cli_req.server_state,
                ttl_seconds=cli_req.ttl_seconds,
                hidden=cli_req.hidden,
            )
            assert cli_rec.hidden is True
            assert cli_req.ttl_seconds == 60.0
            assert cli_req.server_state["_threadify_verified_surface"] == "cli"
            assert cli_req.server_state["_threadify_cli_model"] == "coder-m"

            # Browser listing excludes hidden ephemeral sessions; CLI listing includes them.
            with _activate_authenticated_principal(browser_principal):
                browser_query = storage_mod.enforce_session_list_visibility(
                    policy_ctx, SessionListQuery(user_id="u1")
                )
            with _activate_authenticated_principal(cli_principal):
                cli_query = storage_mod.enforce_session_list_visibility(
                    policy_ctx, SessionListQuery(user_id="u1")
                )
            browser_ids = [s.id for s in await store.list(user_id="u1", include_hidden=browser_query.include_hidden)]
            cli_ids = [s.id for s in await store.list(user_id="u1", include_hidden=cli_query.include_hidden)]
            assert browser_ids == ["browser-1"]
            assert set(cli_ids) == {"browser-1", "cli-1"}

            # Active lease prevents reaping past TTL, and release resets the idle window.
            async with store.acquire(session_id="cli-1", user_id="u1"):
                clock_now[0] += 120.0
                assert await store.reap_expired() == 0
                assert await store.get(session_id="cli-1", user_id="u1") is not None

            # After lease release, advancing past TTL reaps cli-1 while preserving browser-1.
            clock_now[0] += 65.0
            assert await store.reap_expired() == 1
            assert await store.get(session_id="cli-1", user_id="u1") is None
            assert await store.get(session_id="browser-1", user_id="u1") is not None
        finally:
            await store.close()

    asyncio.run(scenario())


def test_delete_cancels_active_lease_without_deadlocking_or_affecting_siblings():
    """Deleting a session with an active lease cancels cleanly while leaving sibling sessions intact."""
    storage_mod = _load_storage()

    async def scenario():
        """Verify active-lease cancellation on delete in the configured Harnest store."""
        store = MemoryStore(protected_state_keys=storage_mod._RESERVED_STATE_KEYS)
        await store.start()
        try:
            await store.create(session_id="active-cli", user_id="u1", state={"ephemeral": True})
            await store.create(session_id="sibling", user_id="u1", state={"title": "Keep"})

            entered = asyncio.Event()
            cancelled = False

            async def worker():
                """Hold an execution lease until cancelled by session deletion."""
                nonlocal cancelled
                async with store.acquire(session_id="active-cli", user_id="u1"):
                    entered.set()
                    try:
                        await asyncio.sleep(60)
                    except asyncio.CancelledError:
                        cancelled = True
                        raise

            task = asyncio.create_task(worker())
            await entered.wait()
            deleted = await asyncio.wait_for(store.delete(session_id="active-cli", user_id="u1"), timeout=3.0)
            assert deleted is True
            await asyncio.gather(task, return_exceptions=True)
            assert cancelled is True
            assert await store.get(session_id="active-cli", user_id="u1") is None
            assert await store.get(session_id="sibling", user_id="u1") is not None
        finally:
            await store.close()

    asyncio.run(scenario())
