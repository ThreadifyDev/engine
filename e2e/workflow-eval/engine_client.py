"""Shared HTTP, GraphQL, CLI, and Python-SDK helpers for focused Engine E2E suites."""

from __future__ import annotations

import json
import os
import re
import subprocess
import tempfile
import urllib.error
import urllib.request
from dataclasses import dataclass
from pathlib import Path
from typing import Any

HERE = Path(__file__).resolve().parent
REPO_ROOT = HERE.parents[1]


@dataclass
class EngineClient:
    engine_url: str
    api_key: str

    def request(
        self,
        method: str,
        path: str,
        body: dict[str, Any] | None = None,
        *,
        auth: bool = True,
        headers: dict[str, str] | None = None,
        timeout: int = 30,
    ) -> tuple[int, Any]:
        url = self.engine_url.rstrip("/") + path
        req_headers = {"Accept": "application/json"}
        if auth and self.api_key:
            req_headers["X-API-Key"] = self.api_key
        if headers:
            req_headers.update(headers)
        data = None
        if body is not None:
            req_headers["Content-Type"] = "application/json"
            data = json.dumps(body).encode("utf-8")
        req = urllib.request.Request(url, data=data, method=method, headers=req_headers)
        try:
            with urllib.request.urlopen(req, timeout=timeout) as resp:
                raw = resp.read().decode("utf-8", errors="replace")
                return resp.status, _parse_json_or_text(raw)
        except urllib.error.HTTPError as exc:
            raw = exc.read().decode("utf-8", errors="replace")
            return exc.code, _parse_json_or_text(raw)

    def graphql(
        self,
        query: str,
        variables: dict[str, Any] | None = None,
        *,
        auth: bool = True,
    ) -> tuple[int, Any]:
        payload: dict[str, Any] = {"query": query}
        if variables is not None:
            payload["variables"] = variables
        return self.request("POST", "/graphql", payload, auth=auth)

    def gql_ok(self, query: str, variables: dict[str, Any] | None = None) -> dict[str, Any]:
        status, body = self.graphql(query, variables)
        assert status == 200, f"GraphQL HTTP {status}: {body}"
        assert isinstance(body, dict) and not body.get("errors"), f"GraphQL errors: {body}"
        return body.get("data") or {}

    def create_team(self, name: str, slug: str, description: str = "e2e temp team") -> dict[str, Any]:
        status, body = self.request("POST", "/v1/teams", {"name": name, "slug": slug, "description": description})
        assert status == 201, f"create_team failed ({status}): {body}"
        return body

    def delete_team(self, team_id: str) -> None:
        self.request("DELETE", f"/v1/teams/{team_id}")

    def create_sa_key(
        self,
        name: str,
        role: str,
        team_id: str | None = None,
    ) -> tuple[str, str, str]:
        """Create a service account + API key; returns (service_account_id, key_id, raw_key)."""
        payload: dict[str, Any] = {
            "name": name,
            "create_service_account": True,
            "service_account_role": role,
        }
        if team_id:
            payload["team_id"] = team_id
        status, body = self.request("POST", "/v1/api-keys", payload)
        assert status == 201, f"create_sa_key({name}, {role}) failed ({status}): {body}"
        raw_key = body["key"]
        api_key_obj = body.get("api_key") or {}
        key_id = api_key_obj.get("id", "")
        sa_id = api_key_obj.get("service_account_id") or ""
        return sa_id, key_id, raw_key

    def cleanup_sa_key(self, sa_id: str, key_id: str) -> None:
        if key_id:
            self.request("DELETE", f"/v1/api-keys/{key_id}")
        if sa_id:
            self.request("DELETE", f"/v1/service-accounts/{sa_id}")

    def delete_threads(self, ids: list[str], *, include_running: bool = True, dry_run: bool = False) -> tuple[int, Any]:
        return self.request(
            "POST",
            "/v1/threads/delete",
            {"ids": ids, "includeRunning": include_running, "dryRun": dry_run},
        )

    def end_thread(self, thread_id: str, status: str = "completed", reason: str = "e2e") -> tuple[int, Any]:
        return self.request("POST", f"/v1/threads/{thread_id}/end", {"status": status, "reason": reason})

    def create_invite(self, thread_id: str, role: str = "support", access_level: str = "participant") -> tuple[int, Any]:
        return self.request(
            "POST",
            f"/v1/threads/{thread_id}/invites",
            {"role": role, "accessLevel": access_level},
        )


def _parse_json_or_text(raw: str) -> Any:
    try:
        return json.loads(raw)
    except json.JSONDecodeError:
        return raw


def pg_url_from_config() -> str | None:
    """Return the local Engine's Postgres URL from ~/.config/threadify/config.yaml if present."""
    env_url = os.environ.get("E2E_POSTGRES_URL", "").strip()
    if env_url:
        return env_url
    cfg = Path.home() / ".config" / "threadify" / "config.yaml"
    if not cfg.exists():
        return None
    text = cfg.read_text(encoding="utf-8")
    m = re.search(r"postgres:\s*\n(?:\s+.*\n)*?\s+url:\s*[\"']?([^\"'\n]+)", text)
    return m.group(1).strip() if m else None


def ensure_sdk_python(local_python_sdk: Path | None) -> Path:
    """Return a cached Python interpreter with local threadify-sdk installed for focused suites."""
    cache_dir = Path(tempfile.gettempdir()) / "threadify-e2e-sdk-venv"
    venv_py = cache_dir / "bin" / "python"
    marker = cache_dir / ".sdk-source"
    desired = str(local_python_sdk.resolve()) if (local_python_sdk and local_python_sdk.exists()) else "pypi"

    if venv_py.exists() and marker.exists() and marker.read_text().strip() == desired:
        probe = subprocess.run([str(venv_py), "-c", "import threadify"], capture_output=True)
        if probe.returncode == 0:
            return venv_py

    subprocess.run(["uv", "venv", "--python", "3.12", "--clear", str(cache_dir)], check=True, capture_output=True)
    if local_python_sdk and local_python_sdk.exists():
        subprocess.run(
            ["uv", "pip", "install", "--python", str(venv_py), "-e", str(local_python_sdk)],
            check=True,
            capture_output=True,
        )
    else:
        subprocess.run(
            ["uv", "pip", "install", "--python", str(venv_py), "threadify-sdk"],
            check=True,
            capture_output=True,
        )
    marker.write_text(desired)
    return venv_py


def run_py_snippet(
    venv_py: Path,
    code: str,
    *,
    env: dict[str, str],
    timeout: int = 60,
) -> dict[str, Any]:
    """Run a Python snippet expecting a `JSON_OUT:<json>` line on stdout."""
    proc = subprocess.run(
        [str(venv_py), "-c", code],
        env={**os.environ, **env},
        capture_output=True,
        text=True,
        timeout=timeout,
    )
    if proc.returncode != 0:
        raise RuntimeError(
            f"Python SDK helper exited {proc.returncode}\n--- stdout ---\n{proc.stdout}\n--- stderr ---\n{proc.stderr}"
        )
    line = next((ln[len("JSON_OUT:"):] for ln in proc.stdout.splitlines() if ln.startswith("JSON_OUT:")), None)
    assert line is not None, f"Missing JSON_OUT line:\n{proc.stdout}\n{proc.stderr}"
    return json.loads(line)
