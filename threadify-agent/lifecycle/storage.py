"""One shared Harnest store with complete durability purging and ephemeral CLI TTL."""

from __future__ import annotations

import asyncio
from collections.abc import AsyncIterator, Callable, Mapping, Sequence
from contextlib import asynccontextmanager
from datetime import datetime, timezone
import os
import time
from types import SimpleNamespace
from typing import Any

from harnest import lifecycle
from harnest._durability_delegate import DurabilityDelegate
from harnest._durability_records import DurableRecords
from harnest._journal import prefix as journal_prefix
from harnest._record_checkpoints import digest
from harnest._record_waits import remove_indexes
from harnest._wake import consume as consume_wait, discard_waits, timer_kind
from harnest.checkpoint import (
    A2ATaskPage,
    A2ATaskPersistence,
    A2ATaskRecord,
    HarnestStore,
    RunRecord,
)
from harnest.lib.native import HarnestHost
from harnest.runtime_auth import _active_authenticated_principal
from harnest.runtime_contract import SessionRecord
from harnest.runtime_run_ownership import RUN_KIND, run_key_for
from harnest.session import (
    SessionLease,
    _record as _memory_session_record,
    _require_list_options,
)
from harnest.store import MemoryStore, PostgresStore


DEFAULT_CLI_SESSION_TTL_SECONDS = 1800.0
_DEFAULT_APPLICATION_IDS = frozenset({"threadify_agent", "threadify-agent"})
_JOURNAL_KINDS = ("tool", "model", "step", "unit", "wait_result")
_EVENT_KIND = "event"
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


class PurgingThreadifyStore(HarnestStore, DurabilityDelegate):
    """Wrap MemoryStore or PostgresStore to purge all durability records on session delete
    and enforce ephemeral CLI session visibility and idle TTL cleanup."""

    def __init__(
        self,
        inner: MemoryStore | PostgresStore,
        *,
        host: HarnestHost | None = None,
        application_ids: Sequence[str] = (),
        ttl_seconds: float | None = None,
        sweep_interval_seconds: float | None = None,
        clock: Callable[[], float] = time.time,
    ) -> None:
        self._inner = inner
        self._host = host
        self._known_application_ids: set[str] = set(_DEFAULT_APPLICATION_IDS) | {
            app_id for app_id in application_ids if isinstance(app_id, str) and app_id
        }
        self._ttl_override = ttl_seconds
        self._sweep_interval_override = sweep_interval_seconds
        self._clock = clock
        self._ephemeral: dict[tuple[str, str], float] = {}
        self._active_leases: set[tuple[str, str]] = set()
        self._lease_tasks: dict[
            tuple[str, str], set[tuple[asyncio.Task[Any], asyncio.Event]]
        ] = {}
        self._session_runs: dict[tuple[str, str], set[tuple[str, str]]] = {}
        self._reaper: asyncio.Task[None] | None = None
        self._started = False

    @property
    def spec(self) -> Any:
        """Preserve Harnest's memory-backend detection for MemoryStore wrappers."""
        if isinstance(self._inner, MemoryStore):
            return SimpleNamespace(store="memory")
        return getattr(self._inner, "spec", None)

    def _durable(self) -> Any:
        if hasattr(self._inner, "_durable"):
            return self._inner._durable()
        return self._inner

    def _durability_ready(self) -> bool:
        try:
            self._durable()
            return True
        except RuntimeError:
            return False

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
        if key in self._active_leases:
            return False
        last_seen = self._ephemeral.get(key)
        if last_seen is None:
            return False
        return last_seen <= self._clock() - self._effective_ttl()

    async def start(self) -> None:
        """Start the wrapped store and launch the ephemeral-session idle reaper."""
        await self._inner.start()
        self._started = True
        if self._reaper is None or self._reaper.done():
            self._reaper = asyncio.create_task(self._reap_forever())

    async def close(self) -> None:
        """Stop the idle reaper before closing the wrapped store."""
        reaper, self._reaper = self._reaper, None
        if reaper is not None:
            reaper.cancel()
            await asyncio.gather(reaper, return_exceptions=True)
        self._started = False
        await self._inner.close()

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
        candidates: list[tuple[str, str]] = []
        seen: set[tuple[str, str]] = set()

        for key, last_seen in list(self._ephemeral.items()):
            if key not in self._active_leases and last_seen <= cutoff:
                candidates.append(key)
                seen.add(key)

        if isinstance(self._inner, MemoryStore):
            for key, stored in list(getattr(self._inner, "_sessions", {}).items()):
                if key in seen or key in self._active_leases or key in self._ephemeral:
                    continue
                if not _is_ephemeral_state(getattr(stored, "state", None)):
                    continue
                updated_ts = _parse_iso_timestamp(getattr(stored, "updated_at", None))
                if updated_ts is not None and updated_ts <= cutoff:
                    candidates.append(key)
                    seen.add(key)

        if isinstance(self._inner, PostgresStore) and getattr(self._inner, "_pool", None) is not None:
            cutoff_dt = datetime.fromtimestamp(cutoff, tz=timezone.utc)
            try:
                async with self._inner._connection() as connection:
                    rows = await connection.fetch(
                        """
                        SELECT user_id, session_id FROM harnest_sessions
                        WHERE (state->'ephemeral' = 'true'::jsonb OR state->>'source' = 'threadify-cli')
                          AND updated_at <= $1
                        LIMIT 100
                        """,
                        cutoff_dt,
                    )
                for row in rows:
                    pair = (row["user_id"], row["session_id"])
                    if pair not in seen and pair not in self._active_leases:
                        candidates.append(pair)
                        seen.add(pair)
            except Exception:
                pass

        removed = 0
        for user_id, session_id in candidates:
            key = (user_id, session_id)
            if key in self._active_leases:
                continue
            last_seen = self._ephemeral.get(key)
            if last_seen is not None and last_seen > self._clock() - ttl:
                continue
            if await self.delete(session_id=session_id, user_id=user_id):
                removed += 1
        return removed

    # -- SessionStore ------------------------------------------------------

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
        record = await self._inner.create(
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
        if isinstance(self._inner, MemoryStore) and key in self._active_leases:
            # MemoryStore.get() acquires stored.lock, which deadlocks while an
            # active run or suspended client tool holds acquire() — including
            # when ADKRuntimeDriver.delete_session() calls get_session() before
            # delete_session(). Read a lock-free snapshot (matching MemoryStore.list
            # and PostgresStore.get).
            stored = getattr(self._inner, "_sessions", {}).get(key)
            record = None if stored is None else _memory_session_record(session_id, stored)
        else:
            record = await self._inner.get(session_id=session_id, user_id=user_id)
        if record is None:
            return None
        if _is_ephemeral_state(record.state):
            if key not in self._ephemeral and key not in self._active_leases:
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
        _require_list_options(after, limit)
        await self.reap_expired()
        if _is_cli_surface():
            return await self._inner.list(user_id=user_id, after=after, limit=limit)
        if limit is None:
            records = await self._inner.list(user_id=user_id, after=after, limit=None)
            return tuple(
                record for record in records if not _is_ephemeral_state(record.state)
            )
        visible: list[SessionRecord] = []
        cursor = after
        batch_size = max(limit, 50)
        while len(visible) < limit:
            page = await self._inner.list(
                user_id=user_id, after=cursor, limit=batch_size
            )
            if not page:
                break
            for record in page:
                if not _is_ephemeral_state(record.state):
                    visible.append(record)
                    if len(visible) >= limit:
                        break
            if len(page) < batch_size:
                break
            cursor = page[-1].id
        return tuple(visible[:limit])

    async def update(
        self,
        *,
        session_id: str,
        user_id: str,
        state_delta: Mapping[str, Any],
    ) -> SessionRecord | None:
        cleaned = _sanitize_state(state_delta)
        record = await self._inner.update(
            session_id=session_id, user_id=user_id, state_delta=cleaned
        )
        if record is not None and _is_ephemeral_state(record.state):
            self._touch_ephemeral(user_id, session_id)
        return record

    @asynccontextmanager
    async def acquire(
        self, *, session_id: str, user_id: str
    ) -> AsyncIterator[SessionLease]:
        key = (user_id, session_id)
        task = asyncio.current_task()
        released = asyncio.Event()
        entry = (task, released) if task is not None else None
        self._active_leases.add(key)
        if entry is not None:
            self._lease_tasks.setdefault(key, set()).add(entry)
        lease_ref: SessionLease | None = None
        try:
            async with self._inner.acquire(
                session_id=session_id, user_id=user_id
            ) as lease:
                lease_ref = lease
                if _is_ephemeral_state(lease.record.state):
                    self._touch_ephemeral(user_id, session_id)
                yield lease
        finally:
            if entry is not None:
                entries = self._lease_tasks.get(key)
                if entries is not None:
                    entries.discard(entry)
                    if not entries:
                        self._lease_tasks.pop(key, None)
            if key not in self._lease_tasks:
                self._active_leases.discard(key)
            released.set()
            if key in self._ephemeral and (
                lease_ref is None or _is_ephemeral_state(lease_ref.record.state)
            ):
                self._touch_ephemeral(user_id, session_id)

    async def _cancel_active_leases(
        self, *, user_id: str, session_id: str, timeout: float = 3.0
    ) -> None:
        """Cancel any active or client-tool-parked runs holding this session's
        lease so delete() closes upstream work immediately instead of deadlocking
        on the session advisory lock."""
        key = (user_id, session_id)
        current = asyncio.current_task()
        entries = [
            entry
            for entry in list(self._lease_tasks.get(key, ()))
            if entry[0] is not current
        ]
        for task, _ in entries:
            if not task.done():
                task.cancel("session deleted")
        if self._host is not None:
            await self._host.close_session(user_id=user_id, session_id=session_id)
        waiters = [released.wait() for _, released in entries if not released.is_set()]
        if waiters:
            try:
                await asyncio.wait_for(
                    asyncio.gather(*waiters, return_exceptions=True),
                    timeout=timeout,
                )
            except asyncio.TimeoutError:
                pass

    async def delete(self, *, session_id: str, user_id: str) -> bool:
        """Delete the session and purge every durability, checkpoint, wait, journal, and A2A record."""
        key = (user_id, session_id)
        self._ephemeral.pop(key, None)
        await self._cancel_active_leases(user_id=user_id, session_id=session_id)
        deleted = await self._inner.delete(session_id=session_id, user_id=user_id)
        await self._purge_session_artifacts(user_id=user_id, session_id=session_id)
        return deleted

    # -- Checkpoint run tracking -------------------------------------------

    async def begin_run(
        self,
        *,
        application_id: str,
        user_id: str,
        session_id: str,
        run_id: str,
        framework: Any,
    ) -> RunRecord:
        record = await super().begin_run(
            application_id=application_id,
            user_id=user_id,
            session_id=session_id,
            run_id=run_id,
            framework=framework,
        )
        self._known_application_ids.add(application_id)
        self._session_runs.setdefault((user_id, session_id), set()).add(
            (application_id, run_id)
        )
        return record

    # -- A2ATaskPersistence delegation -------------------------------------

    async def put_a2a_task(self, record: A2ATaskRecord) -> A2ATaskRecord:
        self._known_application_ids.add(record.application_id)
        return await self._inner.put_a2a_task(record)

    async def get_a2a_task(
        self, *, application_id: str, user_id: str, task_id: str
    ) -> A2ATaskRecord | None:
        return await self._inner.get_a2a_task(
            application_id=application_id, user_id=user_id, task_id=task_id
        )

    async def list_a2a_tasks(
        self,
        *,
        application_id: str,
        user_id: str,
        context_id: str | None = None,
        status: int | None = None,
        status_timestamp_after: str | None = None,
        cursor_task_id: str | None = None,
        limit: int = 51,
    ) -> A2ATaskPage:
        return await self._inner.list_a2a_tasks(
            application_id=application_id,
            user_id=user_id,
            context_id=context_id,
            status=status,
            status_timestamp_after=status_timestamp_after,
            cursor_task_id=cursor_task_id,
            limit=limit,
        )

    async def delete_a2a_task(
        self, *, application_id: str, user_id: str, task_id: str
    ) -> bool:
        return await self._inner.delete_a2a_task(
            application_id=application_id, user_id=user_id, task_id=task_id
        )

    # -- Complete durability + A2A purge -----------------------------------

    async def _purge_session_artifacts(self, *, user_id: str, session_id: str) -> None:
        app_ids: set[str] = set(self._known_application_ids)
        run_pairs: set[tuple[str, str]] = set(
            self._session_runs.pop((user_id, session_id), ())
        )
        for app_id, _ in run_pairs:
            app_ids.add(app_id)

        if self._durability_ready():
            records = self._records_api

            # 1. Active run ownership leases ("run", prefix "v1/")
            cursor = None
            while True:
                page = await records.list_records(RUN_KIND, "v1/", limit=100, cursor=cursor)
                for row in page.records:
                    val = row.value
                    if (
                        isinstance(val, Mapping)
                        and val.get("user_id") == user_id
                        and val.get("session_id") == session_id
                    ):
                        app_id = val.get("application_id")
                        run_id = val.get("run_id")
                        if isinstance(app_id, str) and app_id:
                            app_ids.add(app_id)
                            if isinstance(run_id, str) and run_id:
                                run_pairs.add((app_id, run_id))
                        await records.delete_record(RUN_KIND, row.key)
                cursor = page.next_cursor
                if cursor is None:
                    break

            # 2. run_state, run_archive, checkpoint blobs, wait indexes, and run_wait.* timers
            for app_id in list(app_ids):
                skey = digest(app_id, user_id, session_id)

                state_row = await records.get_record("run_state", skey)
                if state_row is not None:
                    await self._purge_run_document(
                        records, state_row, app_id=app_id, run_pairs=run_pairs
                    )

                cursor = None
                while True:
                    page = await records.list_records(
                        "run_archive", skey + "/", limit=100, cursor=cursor
                    )
                    for row in page.records:
                        await self._purge_run_document(
                            records, row, app_id=app_id, run_pairs=run_pairs
                        )
                    cursor = page.next_cursor
                    if cursor is None:
                        break

                # Catch any orphaned checkpoint blobs under this session key.
                await self._delete_prefix(records, "checkpoint", skey + "/")

                # Sweep durable waits for this application matching (user_id, session_id).
                wkind = timer_kind(app_id, False)
                cursor = None
                while True:
                    page = await records.list_records(wkind, "", limit=100, cursor=cursor)
                    for row in page.records:
                        val = row.value
                        if (
                            isinstance(val, Mapping)
                            and val.get("user") == user_id
                            and val.get("session") == session_id
                        ):
                            run_id = val.get("run")
                            if isinstance(run_id, str) and run_id:
                                run_pairs.add((app_id, run_id))
                            try:
                                await consume_wait(records, row)
                            except Exception:
                                pass
                            await records.delete_record(row.kind, row.key)
                    cursor = page.next_cursor
                    if cursor is None:
                        break

            # 3. Per-run leases, waits, journal records, and streamed event logs
            jprefixes: list[str] = []
            for app_id, run_id in run_pairs:
                await records.delete_record(
                    RUN_KIND, run_key_for(app_id, user_id, session_id, run_id)
                )
                jprefix = journal_prefix(
                    app_id, user_id, session_id, run_id, task=False
                )
                jprefixes.append(jprefix)
                await discard_waits(records, app_id, jprefix, task=False)
                for jkind in _JOURNAL_KINDS:
                    await self._delete_prefix(records, jkind, jprefix)
                await self._delete_prefix(
                    records,
                    _EVENT_KIND,
                    run_key_for(app_id, user_id, session_id, run_id) + "/",
                )

            # 4. Any orphaned wait_lookup aliases referencing collected journal prefixes
            if jprefixes:
                prefix_tuple = tuple(jprefixes)
                cursor = None
                while True:
                    page = await records.list_records(
                        "wait_lookup", "", limit=100, cursor=cursor
                    )
                    for row in page.records:
                        val = row.value
                        if (
                            isinstance(val, Mapping)
                            and isinstance(val.get("key"), str)
                            and val["key"].startswith(prefix_tuple)
                        ):
                            await records.delete_record("wait_lookup", row.key)
                    cursor = page.next_cursor
                    if cursor is None:
                        break

        # 5. A2A tasks bound to this session context
        if isinstance(self._inner, A2ATaskPersistence):
            if not (
                isinstance(self._inner, PostgresStore)
                and getattr(self._inner, "_pool", None) is None
            ):
                for app_id in app_ids:
                    try:
                        while True:
                            page = await self._inner.list_a2a_tasks(
                                application_id=app_id,
                                user_id=user_id,
                                context_id=session_id,
                                limit=100,
                            )
                            if not page.records:
                                break
                            for task in page.records:
                                await self._inner.delete_a2a_task(
                                    application_id=app_id,
                                    user_id=user_id,
                                    task_id=task.task_id,
                                )
                    except RuntimeError:
                        break

    async def _purge_run_document(
        self,
        records: DurableRecords,
        row: Any,
        *,
        app_id: str,
        run_pairs: set[tuple[str, str]],
    ) -> None:
        val = row.value if isinstance(row.value, Mapping) else {}
        run_info = val.get("run")
        if isinstance(run_info, Mapping):
            run_id = run_info.get("run_id")
            if isinstance(run_id, str) and run_id:
                run_pairs.add((app_id, run_id))
        waits = val.get("waits")
        if isinstance(waits, Mapping):
            for wait in waits.values():
                if isinstance(wait, Mapping):
                    try:
                        await remove_indexes(records, dict(wait))
                    except (KeyError, TypeError, ValueError):
                        pass
        await records.delete_record(row.kind, row.key)
        prefix = val.get("prefix")
        if isinstance(prefix, str) and prefix:
            await self._delete_prefix(records, "checkpoint", prefix)

    @staticmethod
    async def _delete_prefix(records: DurableRecords, kind: str, prefix: str) -> None:
        cursor = None
        while True:
            page = await records.list_records(kind, prefix, limit=100, cursor=cursor)
            for row in page.records:
                await records.delete_record(row.kind, row.key)
            cursor = page.next_cursor
            if cursor is None:
                break


_database_url = os.getenv("HARNEST_DATABASE_URL", "").strip()
_host = HarnestHost()
_inner_store = PostgresStore(_database_url) if _database_url else MemoryStore()
store = PurgingThreadifyStore(_inner_store, host=_host)


@lifecycle.storage.sessions
@lifecycle.storage.durability
def session_store():
    """Share session and execution state in the configured purging store."""

    return store


@lifecycle.storage.custom("threadify")
def threadify():
    return _host
