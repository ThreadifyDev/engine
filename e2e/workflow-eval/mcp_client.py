"""MCP 2026-07-28 HTTP client for Threadify Engine E2E verification and agent drivers."""

from __future__ import annotations

import json
import os
import re
import urllib.error
import urllib.request
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any

PROTOCOL_VERSION = "2026-07-28"


def load_cli_auth() -> tuple[str, str]:
    """Load (engine_url, api_key) following Threadify CLI precedence:
    E2E_API_KEY / E2E_ENGINE_URL > ~/.config/threadify/cli.yaml > THREADIFY_ENGINE_URL/THREADIFY_API_KEY.
    """
    override_url = os.environ.get("E2E_ENGINE_URL", "").strip()
    override_key = os.environ.get("E2E_API_KEY", "").strip()
    if override_url and override_key:
        return override_url.rstrip("/"), override_key

    cfg_path = Path(
        os.environ.get(
            "THREADIFY_CLI_CONFIG",
            str(Path.home() / ".config" / "threadify" / "cli.yaml"),
        )
    )
    cfg_url = ""
    cfg_key = ""
    if cfg_path.exists():
        text = cfg_path.read_text(encoding="utf-8")
        url_m = re.search(r"^\s*engine_url:\s*['\"]?([^'\"\n]+)['\"]?", text, re.M)
        key_m = re.search(r"^\s*api_key:\s*['\"]?([^'\"\n]+)['\"]?", text, re.M)
        if url_m:
            cfg_url = url_m.group(1).strip()
        if key_m:
            cfg_key = key_m.group(1).strip()

    env_url = (os.environ.get("THREADIFY_ENGINE_URL") or os.environ.get("THREADIFY_API_URL") or "").strip()
    env_key = os.environ.get("THREADIFY_API_KEY", "").strip()

    url = (override_url or cfg_url or env_url or "http://localhost:8080").rstrip("/")
    key = override_key or cfg_key or env_key
    if not key:
        raise RuntimeError(
            f"Missing Threadify API key ({cfg_path}, E2E_API_KEY, or THREADIFY_API_KEY)"
        )
    return url, key


@dataclass
class MCPClient:
    engine_url: str
    api_key: str
    protocol_version: str = PROTOCOL_VERSION
    trace: list[dict[str, Any]] = field(default_factory=list)
    _req_id: int = 0

    @property
    def endpoint(self) -> str:
        return self.engine_url.rstrip("/") + "/mcp"

    def rpc(self, method: str, params: dict[str, Any] | None = None) -> dict[str, Any]:
        self._req_id += 1
        req_params: dict[str, Any] = dict(params) if params is not None else {}
        req_params["_meta"] = {
            "io.modelcontextprotocol/protocolVersion": self.protocol_version,
            "io.modelcontextprotocol/clientCapabilities": {},
        }
        payload = {
            "jsonrpc": "2.0",
            "id": self._req_id,
            "method": method,
            "params": req_params,
        }
        headers = {
            "Content-Type": "application/json",
            "Accept": "application/json, text/event-stream",
            "X-API-Key": self.api_key,
            "MCP-Protocol-Version": self.protocol_version,
            "Mcp-Method": method,
        }
        if method == "tools/call" and params and "name" in params:
            headers["Mcp-Name"] = str(params["name"])
        elif method in {"resources/read", "skills/get"} and params and "uri" in params:
            headers["Mcp-Name"] = str(params["uri"])

        body = json.dumps(payload).encode("utf-8")
        req = urllib.request.Request(self.endpoint, data=body, method="POST", headers=headers)
        try:
            with urllib.request.urlopen(req, timeout=30) as resp:
                raw = resp.read().decode("utf-8")
                ct = resp.headers.get("Content-Type", "")
        except urllib.error.HTTPError as exc:
            err_body = exc.read().decode("utf-8", errors="replace")
            try:
                parsed_err = json.loads(err_body)
                if isinstance(parsed_err, dict) and "error" in parsed_err:
                    return parsed_err
            except json.JSONDecodeError:
                pass
            raise RuntimeError(f"MCP {method} failed (HTTP {exc.code}): {err_body}") from exc

        if "text/event-stream" in ct:
            data_lines = [line[5:].strip() for line in raw.splitlines() if line.startswith("data:")]
            parsed = json.loads(data_lines[-1]) if data_lines else {"raw": raw}
        else:
            parsed = json.loads(raw)

        self.trace.append(
            {
                "method": method,
                "name": (params or {}).get("name") or (params or {}).get("uri"),
                "response_bytes": len(raw),
            }
        )
        return parsed

    def discover(self) -> dict[str, Any]:
        return self.rpc("server/discover", {})

    def tools_list(self) -> list[dict[str, Any]]:
        res = self.rpc("tools/list", {})
        return res.get("result", {}).get("tools", [])

    def skills_list(self) -> list[dict[str, Any]]:
        res = self.rpc("skills/list", {})
        return res.get("result", {}).get("skills", [])

    def skills_get(self, uri: str) -> dict[str, Any]:
        return self.rpc("skills/get", {"uri": uri})

    def resources_read(self, uri: str) -> str:
        res = self.rpc("resources/read", {"uri": uri})
        if "error" in res:
            raise RuntimeError(f"resources/read {uri} error: {res['error']}")
        contents = res.get("result", {}).get("contents", [])
        return contents[0].get("text", "") if contents else ""

    def call_tool(self, name: str, arguments: dict[str, Any] | None = None) -> tuple[str, bool]:
        res = self.rpc("tools/call", {"name": name, "arguments": arguments or {}})
        if "error" in res:
            return json.dumps(res["error"]), True
        result = res.get("result", {})
        is_error = bool(result.get("isError", False))
        texts = [
            item.get("text", "")
            for item in result.get("content", [])
            if isinstance(item, dict) and item.get("type") == "text"
        ]
        return "\n".join(texts), is_error
