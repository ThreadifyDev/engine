"""Threadify session visibility, trusted surface metadata and ephemeral CLI expiry."""

from __future__ import annotations

import asyncio
from collections.abc import AsyncIterator, Callable, Mapping, Sequence
from contextlib import asynccontextmanager
from datetime import datetime, timezone
import os
import time
from typing import Any

from harnest import lifecycle
from harnest.lib.native import HarnestHost
from harnest.runtime_auth import _active_authenticated_principal
from harnest.runtime_contract import SessionRecord
from harnest.session import SessionLease
from harnest.store import MemoryStore, PostgresStore


DEFAULT_CLI_SESSION_TTL_SECONDS = 1800.0
_RESERVED_STATE_KEYS = ("_threadify_verified_surface", "_threadify_cli_model")


def _sanitize_state(mapping: Mapping[str, Any] | None) -> dict[str, Any]:
    if not isinstance(mapping, Mapping):
        return {}
    return {k: v for k, v in mapping.items() if k not in _RESERVED_STATE_KEYS}


def _is_ephemeral_state(state: Mapping[str, Any] | None) -> bool:
    if not isinstance(state, Mapping):
        return False
    return state.get("ephemeral") is True or state.get("source") == "threadify-cli"


def _is_cli_surface() -> bool:
    principal = _active_authenticated_principal()
    return principal is not None and principal.claims.get("client_surface") == "cli"


def _configured_ttl_seconds() -> float:
    raw = os.getenv("THREADIFY_CLI_SESSION_TTL_SECONDS", "").strip()
    if not raw:
        return DEFAULT_CLI_SESSION_TTL_SECONDS
    try:
        value = float(raw)
    except ValueError:
        return DEFAULT_CLI_SESSION_TTL_SECONDS
    return value if value > 0 else DEFAULT_CLI_SESSION_TTL_SECONDS


def _parse_iso_timestamp(value: str | None) -> float | None:
    if not value:
        return None
    try:
        parsed = datetime.fromisoformat(value.replace("Z", "+00:00"))
    except ValueError:
        return None
    if parsed.tzinfo is None:
        parsed = parsed.replace(tzinfo=timezone.utc)
    return parsed.timestamp()


class ThreadifySessions:
    """Add Threadify session policy to the configured Harnest backend."""

    def __init__(
        self,
        *args,
        ttl_seconds: float | None = None,
        sweep_interval_seconds: float | None = None,
        clock: Callable[[], float] = time.time,
        **kwargs,
    ) -> None:
        super().__init__(*args, **kwargs)
        self._ttl_override = ttl_seconds
        self._sweep_interval_override = sweep_interval_seconds
        self._clock = clock
        self._ephemeral: dict[tuple[str, str], float] = {}
        self._reaper: asyncio.Task[None] | None = None

    def _effective_ttl(self) -> float:
        if self._ttl_override is not None:
            return self._ttl_override
        return _configured_ttl_seconds()

    def _sweep_interval(self) -> float:
        if self._sweep_interval_override is not None:
            return self._sweep_interval_override
        return min(60.0, max(0.05, self._effective_ttl() / 2.0))

    def _touch_ephemeral(self, user_id: str, session_id: str) -> None:
        self._ephemeral[(user_id, session_id)] = self._clock()

    def _is_expired(self, user_id: str, session_id: str) -> bool:
        key = (user_id, session_id)
        if self.session_active(user_id=user_id, session_id=session_id):
            return False
        last_seen = self._ephemeral.get(key)
        if last_seen is None:
            return False
        return last_seen <= self._clock() - self._effective_ttl()

    async def start(self) -> None:
        """Start the backend and launch the ephemeral-session idle reaper."""
        await super().start()
        if self._reaper is None or self._reaper.done():
            self._reaper = asyncio.create_task(self._reap_forever())

    async def close(self) -> None:
        """Stop the idle reaper before closing the backend."""
        reaper, self._reaper = self._reaper, None
        if reaper is not None:
            reaper.cancel()
            await asyncio.gather(reaper, return_exceptions=True)
        await super().close()

    async def _reap_forever(self) -> None:
        while True:
            try:
                await asyncio.sleep(self._sweep_interval())
                await self.reap_expired()
            except asyncio.CancelledError:
                raise
            except Exception:
                continue

    async def reap_expired(self) -> int:
        """Delete idle ephemeral CLI sessions and purge all associated durability state."""
        ttl = self._effective_ttl()
        cutoff = self._clock() - ttl
        candidates = {key for key, last_seen in self._ephemeral.items() if last_seen <= cutoff}
        candidates.update(await self._persisted_expired(cutoff))

        removed = 0
        for user_id, session_id in candidates:
            key = (user_id, session_id)
            if self.session_active(user_id=user_id, session_id=session_id):
                continue
            last_seen = self._ephemeral.get(key)
            if last_seen is not None and last_seen > self._clock() - ttl:
                continue
            if await self.delete(session_id=session_id, user_id=user_id):
                removed += 1
        return removed

    async def _persisted_expired(self, cutoff: float) -> Sequence[tuple[str, str]]:
        # In-memory sessions cannot outlive the process that tracks their activity.
        return ()

    async def create(
        self, *, session_id: str, user_id: str, state: Mapping[str, Any]
    ) -> SessionRecord:
        await self.reap_expired()
        cleaned = _sanitize_state(state)
        principal = _active_authenticated_principal()
        if principal is not None and principal.claims.get("client_surface") == "cli":
            cleaned["_threadify_verified_surface"] = "cli"
            cli_model = principal.claims.get("cli_model")
            if isinstance(cli_model, str) and cli_model.strip():
                cleaned["_threadify_cli_model"] = cli_model.strip()
        record = await super().create(
            session_id=session_id, user_id=user_id, state=cleaned
        )
        if _is_ephemeral_state(record.state):
            self._touch_ephemeral(user_id, session_id)
        return record

    async def get(
        self, *, session_id: str, user_id: str
    ) -> SessionRecord | None:
        if self._is_expired(user_id, session_id):
            await self.delete(session_id=session_id, user_id=user_id)
            return None
        key = (user_id, session_id)
        record = await super().get(session_id=session_id, user_id=user_id)
        if record is None:
            return None
        if _is_ephemeral_state(record.state):
            if key not in self._ephemeral and not self.session_active(user_id=user_id, session_id=session_id):
                updated_ts = _parse_iso_timestamp(record.updated_at)
                if updated_ts is not None and updated_ts <= self._clock() - self._effective_ttl():
                    await self.delete(session_id=session_id, user_id=user_id)
                    return None
            self._touch_ephemeral(user_id, session_id)
        return record

    async def list(
        self,
        *,
        user_id: str,
        after: str | None = None,
        limit: int | None = None,
    ) -> Sequence[SessionRecord]:
        await self.reap_expired()
        page = await super().list(user_id=user_id, after=after, limit=limit)
        if _is_cli_surface():
            return page
        visible = [record for record in page if not _is_ephemeral_state(record.state)]
        while limit is not None and len(visible) < limit and len(page) == limit:
            page = await super().list(user_id=user_id, after=page[-1].id, limit=limit)
            visible.extend(record for record in page if not _is_ephemeral_state(record.state))
        return tuple(visible[:limit])

    async def update(
        self,
        *,
        session_id: str,
        user_id: str,
        state_delta: Mapping[str, Any],
    ) -> SessionRecord | None:
        cleaned = _sanitize_state(state_delta)
        record = await super().update(
            session_id=session_id, user_id=user_id, state_delta=cleaned
        )
        if record is not None and _is_ephemeral_state(record.state):
            self._touch_ephemeral(user_id, session_id)
        return record

    @asynccontextmanager
    async def acquire(
        self, *, session_id: str, user_id: str
    ) -> AsyncIterator[SessionLease]:
        """Start the CLI idle countdown when an execution releases its lease."""
        async with super().acquire(session_id=session_id, user_id=user_id) as lease:
            try:
                yield lease
            finally:
                if _is_ephemeral_state(lease.record.state):
                    self._touch_ephemeral(user_id, session_id)

    async def delete(self, *, session_id: str, user_id: str) -> bool:
        """Forget the idle timestamp once Harnest has removed the session."""
        deleted = await super().delete(session_id=session_id, user_id=user_id)
        self._ephemeral.pop((user_id, session_id), None)
        return deleted


class ThreadifyMemoryStore(ThreadifySessions, MemoryStore):
    """Harnest in-memory sessions with Threadify visibility and cleanup."""


class ThreadifyPostgresStore(ThreadifySessions, PostgresStore):
    """Recover idle CLI sessions persisted by a previous process."""

    async def _persisted_expired(self, cutoff: float) -> Sequence[tuple[str, str]]:
        async with self._connection() as connection:
            rows = await connection.fetch(
                """
                SELECT user_id, session_id FROM harnest_sessions
                WHERE (state->'ephemeral' = 'true'::jsonb OR state->>'source' = 'threadify-cli')
                  AND updated_at <= $1
                LIMIT 100
                """,
                datetime.fromtimestamp(cutoff, tz=timezone.utc),
            )
        return [(row["user_id"], row["session_id"]) for row in rows]


_database_url = os.getenv("HARNEST_DATABASE_URL", "").strip()
_host = HarnestHost()
store = ThreadifyPostgresStore(_database_url) if _database_url else ThreadifyMemoryStore()


@lifecycle.storage.sessions
@lifecycle.storage.durability
def session_store():
    """Share session and execution state in the configured Harnest store."""

    return store


@lifecycle.storage.custom("threadify")
def threadify():
    return _host
