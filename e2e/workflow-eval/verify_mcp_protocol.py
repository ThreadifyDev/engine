"""Live MCP 2026-07-28 protocol, skills extension, stub version, and mutation-guard verification."""

from __future__ import annotations

import hashlib
import re
from typing import Any

from mcp_client import MCPClient


def verify_mcp_protocol(client: MCPClient) -> dict[str, Any]:
    """Run live checks against /mcp and return a summary dict. Raises AssertionError on failure."""
    # 1. server/discover advertises skills extension
    disc = client.discover()
    result = disc.get("result", {})
    exts = result.get("capabilities", {}).get("extensions", {})
    assert "io.modelcontextprotocol/skills" in exts, f"Missing skills extension in discover: {disc}"

    # 2. tools/list exposes read tools + skill_overview + search_skill
    tools = {t["name"]: t for t in client.tools_list()}
    for required in (
        "skill_overview",
        "search_skill",
        "search_threads",
        "get_thread",
        "list_rulebooks",
        "get_rulebook",
        "query",
    ):
        assert required in tools, f"Missing MCP tool {required!r}; got {sorted(tools)}"
        ann = tools[required].get("annotations") or {}
        assert ann.get("readOnlyHint") is True, f"Tool {required!r} must have readOnlyHint=true"

    # 3. skills/list + skills/get + resources/read digest & size verification
    skills = client.skills_list()
    skill_uris = {s["uri"]: s for s in skills}
    assert "skill://sdk-guidance/SKILL.md" in skill_uris, f"Missing sdk-guidance skill: {sorted(skill_uris)}"
    assert "skill://cli-guidance/SKILL.md" in skill_uris, f"Missing cli-guidance skill: {sorted(skill_uris)}"

    sdk_skill_res = client.skills_get("skill://sdk-guidance/SKILL.md")
    sdk_skill = sdk_skill_res.get("result", {}).get("skill", {})
    files = sdk_skill.get("resources", [])
    assert len(files) >= 9, f"Expected sdk-guidance guides + stubs, got {len(files)} files"

    verified_files = 0
    for f in files:
        uri = f["uri"]
        text = client.resources_read(uri)
        raw = text.encode("utf-8")
        digest = "sha256:" + hashlib.sha256(raw).hexdigest()
        assert len(raw) == f["size"], f"Size mismatch for {uri}: {len(raw)} != {f['size']}"
        assert digest == f["digest"], f"Digest mismatch for {uri}: {digest} != {f['digest']}"
        verified_files += 1

    # 4. Unknown skill URI returns JSON-RPC -32602
    unknown = client.skills_get("skill://does-not-exist/SKILL.md")
    assert unknown.get("error", {}).get("code") == -32602, f"Expected -32602 for unknown skill: {unknown}"

    # 5. skill_overview and search_skill surface SDK stub version tags and new triggered_step API
    overview, is_err = client.call_tool("skill_overview", {"topic": "sdk-guidance"})
    assert not is_err, f"skill_overview failed: {overview}"
    assert re.search(
        r"references/types-python\.pyi \(v\d+\.\d+\.\d+, \d+ declarations; search with search_skill\)",
        overview,
    ), f"Expected versioned Python stub entry in skill_overview:\n{overview}"

    stub_out, is_err = client.call_tool(
        "search_skill", {"section": "sdk-guidance/types-python/triggered-step"}
    )
    assert not is_err, f"search_skill failed: {stub_out}"
    assert re.search(
        r"^\[sdk-guidance/types-python/triggered-step\] \(v\d+\.\d+\.\d+, \d+ chars\)",
        stub_out,
    ), f"Expected versioned header for triggered-step stub:\n{stub_out}"
    assert "def triggered_step(" in stub_out, f"Expected triggered_step signature:\n{stub_out}"

    # 6. query tool rejects GraphQL mutations
    mut_out, mut_err = client.call_tool(
        "query", {"query": 'mutation { recordLLMUsage(input: { model: "x" }) { ok } }'}
    )
    assert mut_err or "mutation" in mut_out.lower() or "read-only" in mut_out.lower() or "error" in mut_out.lower(), (
        f"Expected query tool to reject GraphQL mutation, got err={mut_err} out={mut_out}"
    )

    return {
        "skills_count": len(skills),
        "tools_count": len(tools),
        "sdk_guidance_files_verified": verified_files,
        "mutation_rejected": True,
    }
