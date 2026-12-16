"""Harnest bindings for the packaged Threadify Go program."""

import asyncio
from dataclasses import replace
import json
import os
from pathlib import Path
import subprocess
from weakref import WeakValueDictionary

from harnest import context
from harnest.agent import Agent, SubAgent
from harnest.context import AgentInvocationTimeout, activate_context


_ROOT = Path(__file__).resolve().parents[1]
_PROGRAM = _ROOT / (".harnest/units/go" if (_ROOT / "tools/get_developer_reference.unit").exists()
                   else "bin") / "threadify-tools.exe"


def hook(op, **inputs):
    """Invoke a lifecycle callback without putting secrets on the command line."""
    try:
        result = subprocess.run([str(_PROGRAM), "hook"], input=json.dumps({"op": op, **inputs}).encode(),
                                stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                                timeout=35, check=True)
        value = json.loads(result.stdout)
    except (OSError, subprocess.SubprocessError, ValueError):
        raise ValueError("Threadify native lifecycle callback failed") from None
    if isinstance(value, dict) and "error" in value:
        raise ValueError(value["error"])
    return value


class HarnestHost:
    """Expose Harnest-owned credentials and child sessions to the trusted Go unit."""

    def __init__(self):
        # Harnest owns the child lifetime, including cleanup after cancellation.
        self._children = WeakValueDictionary()
        self._running = {}
        self._sessions = {}

    async def start(self):
        pass

    async def close(self):
        self._children.clear()
        self._sessions.clear()

    async def connection(self, audience, scope):
        credential = await context.credentials.resolve(audience, scopes=(scope,))
        return {
            "authorization": credential.reveal(),
            "engine": os.getenv("THREADIFY_ENGINE_URL"),
            "graphql": os.getenv("THREADIFY_GRAPHQL_URL"),
            "timeout": os.getenv("THREADIFY_GRAPHQL_TIMEOUT_SECONDS"),
            "maxBytes": os.getenv("THREADIFY_GRAPHQL_MAX_RESPONSE_BYTES"),
            "concurrency": os.getenv("THREADIFY_PROCESS_CONCURRENCY"),
        }

    @staticmethod
    def _key(handle):
        active = context.current()
        return active.user_id, active.invocation_id, handle

    async def run_specialist(self, handle, name, instruction, integrations, prompt, timeout):
        from harnest.lib.ai_gateway import configured_model

        key = self._key(handle)
        active = context.current()
        self._sessions[key] = (active.user_id, active.session_id)
        self._running[key] = asyncio.current_task()
        try:
            child = self._children.get(key)
            if child is None:
                agent = Agent(name=name, model=configured_model(), history="turn", instruction=instruction)
                child = await SubAgent(agent, request_timeout=timeout).start()
                self._children[key] = child
            # ADK checks the session identity when resolving caller credentials.
            with activate_context(replace(context.current(), session_id=child.session_id)):
                reply = await child.run(prompt)
            return {"output": reply.output_text}
        except AgentInvocationTimeout:
            return {"timeout": True}
        finally:
            self._running.pop(key, None)

    async def finish(self, handle):
        key = self._key(handle)
        await self._close_key(key)

    async def close_session(self, *, user_id: str, session_id: str) -> None:
        """Cancel and close any running specialists associated with a deleted session."""
        matching = [
            key for key, owner in list(self._sessions.items())
            if owner == (user_id, session_id)
        ]
        for key in matching:
            await self._close_key(key)

    async def _close_key(self, key) -> None:
        self._sessions.pop(key, None)
        task = self._running.pop(key, None)
        if task is not None and not task.done():
            task.cancel()
            await asyncio.gather(task, return_exceptions=True)
        child = self._children.pop(key, None)
        if child is not None:
            await child.close()
