"""Fixed-purpose, caller-authenticated access to saved process designs.

Approval and resource creation deliberately have no method on this client.
"""
from __future__ import annotations

import re
from typing import Any
from uuid import UUID

import httpx
from harnest import context
from harnest.lib.threadify_management import engine_url


class ProcessError(ValueError):
    """A bounded, user-facing process-design error."""

    def __init__(self, message: str, *, status_code: int | None = None, outcome_unknown: bool = False):
        super().__init__(message)
        self.status_code = status_code
        self.outcome_unknown = outcome_unknown


class ProcessConflict(ProcessError):
    """The Engine rejected a stale write or a competing task claim."""


def design_id(value: str) -> str:
    try:
        return str(UUID(value))
    except (ValueError, TypeError, AttributeError):
        raise ProcessError("Find the saved process with list_process_designs or current page context, then use its exact ID.") from None


def identifier(value: str) -> str:
    if not isinstance(value, str) or not re.fullmatch(r"[A-Za-z0-9_-]{1,100}", value):
        raise ProcessError("Invalid process task identifier.")
    return value


class ProcessClient:
    def __init__(self, id: str):
        self.id = design_id(id)
        self.path = "/v1/process-designs/" + self.id

    @classmethod
    async def _request(cls, method: str, path: str, body: Any = None) -> Any:
        try:
            return await cls._send(method, path, body)
        except httpx.HTTPError:
            raise ProcessError("The Engine connection was interrupted. Retry to continue from saved process results.",
                               outcome_unknown=method != "GET") from None

    @staticmethod
    async def _send(method: str, path: str, body: Any = None) -> Any:
        credential = await context.credentials.resolve("threadify-process", scopes=("process:design",))
        async with httpx.AsyncClient(timeout=30, follow_redirects=False, trust_env=False) as client:
            async with client.stream(method, engine_url() + path, json=body,
                                     headers={"Authorization": credential.reveal(), "Accept": "application/json"}) as response:
                # HTTP rejection is definitive even when a proxy returns plain text.
                # Do not turn a missing route or rejected credential into an ambiguous save.
                status = response.status_code
                if status in (401, 403):
                    raise ProcessError("The Engine rejected access to this process operation.", status_code=status)
                if status in (404, 405):
                    message = ("Process saving is unavailable on this Engine. The draft was not saved."
                               if method == "POST" and path == "/v1/process-designs" else
                               "The saved process or process service is unavailable on this Engine.")
                    raise ProcessError(message, status_code=status)
                content = bytearray()
                async for chunk in response.aiter_bytes():
                    content.extend(chunk)
                    if len(content) > 66 * 1024 * 1024:
                        raise ProcessError("Process response exceeded the supported size.", status_code=status,
                                           outcome_unknown=method != "GET" and (response.is_success or status >= 500))
                import json
                try:
                    data = json.loads(content)
                except (ValueError, UnicodeError):
                    data = None
                if status == 409:
                    message = data.get("message") if isinstance(data, dict) else None
                    raise ProcessConflict(str(message or "The process changed or this run was cancelled. Read the current draft before continuing.")[:500], status_code=status)
                if not response.is_success:
                    message = data.get("message") if isinstance(data, dict) else None
                    raise ProcessError(str(message or f"The process operation failed (HTTP {status}).")[:500],
                                       status_code=status, outcome_unknown=method != "GET" and status >= 500)
                if not isinstance(data, dict):
                    raise ProcessError("The Engine returned an unreadable process response.", status_code=status,
                                       outcome_unknown=method != "GET")
                return data

    @classmethod
    async def create(cls, title: str, description: str):
        result = await cls._request("POST", "/v1/process-designs", {"title": title, "description": description})
        try:
            design_id(result["id"])
            if not isinstance(result["revision"], int) or not isinstance(result["title"], str):
                raise ValueError()
        except (KeyError, ValueError, TypeError):
            raise ProcessError("The Engine did not return a valid save receipt.", outcome_unknown=True) from None
        return result

    @classmethod
    async def list(cls):
        result = await cls._request("GET", "/v1/process-designs")
        if not isinstance(result.get("items"), list):
            raise ProcessError("The Engine did not return a valid process list.")
        return result["items"]

    async def get(self):
        return await self._request("GET", self.path)

    async def progress(self):
        return await self._request("GET", self.path + "?progress=1")

    async def references(self):
        return await self._request("GET", "/v1/process-designs/references")

    async def integrations(self):
        return await self._request("GET", "/v1/connectors/fused/openapi")

    async def start(self, revision: int, phase: str, tasks: list[dict]):
        return await self._request("POST", self.path + "/runs", {
            "revision": revision, "phase": phase,
            "tasks": [{k: task[k] for k in ("id", "role", "label")} for task in tasks],
        })

    async def task(self, run_id: str, task_id: str, status: str, **extra):
        return await self._request("PATCH", self.path + "/runs/" + identifier(run_id) +
                                   "/tasks/" + identifier(task_id) + "?progress=1", {"status": status, **extra})

    async def complete(self, run_id: str, **result):
        return await self._request("POST", self.path + "/runs/" + identifier(run_id) + "/complete", result)

    async def edit(self, revision: int, **fields):
        return await self._request("PUT", self.path, {"revision": revision, **fields})

    async def validate(self, revision: int):
        return await self._request("POST", self.path + "/validate", {"revision": revision})

    async def validate_candidate(self, revision: int, artifact: dict):
        return await self._request("POST", self.path + "/validate", {"revision": revision, "artifact": artifact})
