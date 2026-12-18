"""Threadify session visibility, trusted surface metadata and ephemeral CLI expiry."""

from __future__ import annotations

from collections.abc import Mapping
from dataclasses import replace
import os
from typing import Any

from harnest import lifecycle
from harnest.lib.native import HarnestHost
from harnest.lifecycle import SessionCreateRequest, SessionListQuery, SessionPolicyContext
from harnest.store import MemoryStore, PostgresStore


DEFAULT_CLI_SESSION_TTL_SECONDS = 1800.0
_RESERVED_STATE_KEYS = ("_threadify_verified_surface", "_threadify_cli_model")


def _is_ephemeral_state(state: Mapping[str, Any] | None) -> bool:
    """Return True when session state opts into ephemeral CLI lifetime and visibility."""
    # Non-mapping inputs cannot carry ephemeral markers.
    if not isinstance(state, Mapping):
        return False
    return state.get("ephemeral") is True or state.get("source") == "threadify-cli"


def _configured_ttl_seconds() -> float:
    """Read the positive CLI idle session TTL override, falling back to the default."""
    raw = os.getenv("THREADIFY_CLI_SESSION_TTL_SECONDS", "").strip()
    # Fall back to the default when unset so deployments need no extra env var.
    if not raw:
        return DEFAULT_CLI_SESSION_TTL_SECONDS
    try:
        value = float(raw)
    except ValueError:
        return DEFAULT_CLI_SESSION_TTL_SECONDS
    # Ignore non-positive values so sessions cannot expire immediately by misconfiguration.
    return value if value > 0 else DEFAULT_CLI_SESSION_TTL_SECONDS


@lifecycle.session.before_create
def enforce_session_creation_policy(
    context: SessionPolicyContext,
    request: SessionCreateRequest,
) -> SessionCreateRequest:
    """Stamp verified CLI server_state and apply hidden/TTL policy to ephemeral sessions."""
    server_state = dict(request.server_state)
    # Persist verified CLI identity and model override in client-unwritable server_state.
    if context.claims.get("client_surface") == "cli":
        server_state["_threadify_verified_surface"] = "cli"
        cli_model = context.claims.get("cli_model")
        # Only record non-empty string model overrides from verified claims.
        if isinstance(cli_model, str) and cli_model.strip():
            server_state["_threadify_cli_model"] = cli_model.strip()

    ttl_seconds = request.ttl_seconds
    hidden = request.hidden
    # Ephemeral CLI sessions are hidden from browser session lists and expire after idle TTL.
    if _is_ephemeral_state(request.state):
        hidden = True
        if ttl_seconds is None:
            ttl_seconds = _configured_ttl_seconds()

    return replace(
        request,
        server_state=server_state,
        ttl_seconds=ttl_seconds,
        hidden=hidden,
    )


@lifecycle.session.before_list
def enforce_session_list_visibility(
    context: SessionPolicyContext,
    query: SessionListQuery,
) -> SessionListQuery:
    """Allow CLI callers to see hidden ephemeral sessions while hiding them from browser callers."""
    # Verified CLI sessions may inspect their own hidden ephemeral sessions.
    if context.claims.get("client_surface") == "cli":
        return replace(query, include_hidden=True)
    return query


_database_url = os.getenv("HARNEST_DATABASE_URL", "").strip()
_host = HarnestHost()
# Strip reserved keys from any untrusted client create/update payloads at the store boundary.
store = (
    PostgresStore(_database_url, protected_state_keys=_RESERVED_STATE_KEYS)
    if _database_url
    else MemoryStore(protected_state_keys=_RESERVED_STATE_KEYS)
)


@lifecycle.storage.sessions
def session_store():
    """Own conversation sessions in the configured Harnest store."""
    return store


@lifecycle.storage.custom("threadify")
def threadify():
    """Expose the trusted Threadify credential host to compiled Go tools."""
    return _host
