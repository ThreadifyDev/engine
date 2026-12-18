"""Harnest bindings for the packaged Threadify Go program."""

import json
import os
from pathlib import Path
import subprocess

from harnest import context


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
    """Expose Harnest-owned credentials to the trusted Go unit."""

    async def start(self):
        pass

    async def close(self):
        pass

    async def connection(self, audience, scope):
        credential = await context.credentials.resolve(audience, scopes=(scope,))
        return {
            "authorization": credential.reveal(),
            "engine": os.getenv("THREADIFY_ENGINE_URL"),
            "mcp": os.getenv("THREADIFY_MCP_URL"),
            "timeout": os.getenv("THREADIFY_MCP_TIMEOUT_SECONDS") or os.getenv("THREADIFY_GRAPHQL_TIMEOUT_SECONDS"),
            "maxBytes": os.getenv("THREADIFY_MCP_MAX_RESPONSE_BYTES") or os.getenv("THREADIFY_GRAPHQL_MAX_RESPONSE_BYTES"),
        }
