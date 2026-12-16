import asyncio
import importlib.util
from pathlib import Path
from types import SimpleNamespace

from harnest.lib.native import hook


def test_workspace_tools_are_discovered_and_client_stubs_are_not_server_actions(tools):
    for name in ("list_rulebooks", "get_rulebook", "list_entity_profiles", "list_entity_profile_types"):
        assert name in tools
    for removed in ("analyze_process", "create_process_design", "generate_process_resources", "get_process_design", "list_process_designs", "revise_process_design", "open_rulebook_draft"):
        assert removed not in tools
    for name in (
        "get_page_context", "get_engine_settings", "navigate_ui",
        "preview_draft", "get_chat_drafts", "ask_question",
        "repo_list_files", "repo_search", "repo_read_file", "read_pdf", "fetch_url", "test_rulebook_draft", "propose_rulebook",
    ):
        assert getattr(tools[name], "__harnest_client_tool__", False)


def test_engine_identity_is_verified_and_scoped_by_tenant(monkeypatch, engine):
    monkeypatch.setenv("THREADIFY_AUTH_MODE", "engine")
    engine.respond = lambda req: (200, {"user_id": "user-1", "company_id": "company-1"})
    result = hook("authenticate", authorization="Bearer synthetic-opaque-session")
    assert result["user_id"] == "company-1:user-1"
    assert result["claims"] == {"threadify_user_id": "user-1", "company_id": "company-1"}
    assert "synthetic" not in repr(result)
    assert engine.calls[0].path == "/v1/agent/identity"
    assert engine.calls[0].headers["Authorization"] == "Bearer synthetic-opaque-session"
    assert "cookie" not in engine.calls[0].headers


def test_revoked_engine_session_does_not_fall_back_to_jwks(monkeypatch, engine):
    monkeypatch.setenv("THREADIFY_AUTH_MODE", "engine")
    monkeypatch.setenv("THREADIFY_JWKS_URL", engine.url + "/keys")
    engine.respond = lambda req: (401, {})
    assert hook("authenticate", authorization="Bearer revoked-synthetic-token") is None
    assert hook("authenticate", authorization="not-bearer") is None
    assert [req.path for req in engine.calls] == ["/v1/agent/identity"]


def test_management_credential_scope_cannot_request_writes():
    root = Path(__file__).resolve().parents[2]
    spec = importlib.util.spec_from_file_location("tested_credentials", root / "lifecycle/credentials.py")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    provider = module.ThreadifyCredentialProvider()
    token = object()
    request = SimpleNamespace(audience="threadify-management", scopes=("rulebooks:read",), principal=SimpleNamespace(credentials={"threadify_bearer": token}))
    assert asyncio.run(provider.resolve(request)) is token
    request.scopes = ("rulebooks:write",)
    assert asyncio.run(provider.resolve(request)) is None
    request.audience = "unrelated-api"
    assert asyncio.run(provider.resolve(request)) is None


def test_rulebook_reads_reject_path_injection_and_invalid_versions(tools):
    for value in ("../users", "https://external.test", "not-a-uuid"):
        assert asyncio.run(tools["get_rulebook"](id=value))["errors"]
    assert asyncio.run(tools["get_rulebook"](id="11111111-1111-4111-8111-111111111111", version=-1))["errors"]


def test_json_schema_results_survive_harnest_media_inspection(tools, caller):
    from harnest.transient_media import transient_media_placeholders

    payload = {"data": {"rulebooks": [
        {"schema": {"type": ["object", "null"]}},
        {"schema": {"properties": {"type": {"type": "string"}}}},
    ]}}
    caller.respond = lambda req: (200, payload)
    result = asyncio.run(tools["list_rulebooks"]())
    assert result == payload
    assert not transient_media_placeholders(result)
    ordinary = {"data": {"type": "workflow", "items": []}}
    caller.respond = lambda req: (200, ordinary)
    assert asyncio.run(tools["list_rulebooks"]()) == ordinary


def test_rulebook_reads_use_the_shared_graphql_queries(tools, caller):
    asyncio.run(tools["get_rulebook"](id="11111111-1111-4111-8111-111111111111", version=2))
    asyncio.run(tools["get_rulebook"](id="11111111-1111-4111-8111-111111111111"))
    asyncio.run(tools["list_rulebooks"](search="  refunds ", limit=500, offset=-3))
    asyncio.run(tools["list_rulebooks"]())

    calls = [(r.body["query"], r.body["variables"]) for r in caller.calls]
    assert "rulebook(id: $id, version: $version)" in calls[0][0]
    assert calls[0][1] == {"id": "11111111-1111-4111-8111-111111111111", "version": 2}
    assert calls[1][1] == {"id": "11111111-1111-4111-8111-111111111111"}
    assert "rulebooks(search: $search" in calls[2][0]
    assert calls[2][1] == {"search": "refunds", "limit": 100, "offset": 0}
    assert calls[3][1] == {"limit": 20, "offset": 0}
