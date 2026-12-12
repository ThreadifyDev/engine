import asyncio
import importlib.util
from pathlib import Path
from types import SimpleNamespace

import httpx
import harnest.lib.identity as identity


def test_workspace_tools_are_discovered_and_client_stubs_are_not_server_actions(tools):
    for name in ("list_rulebooks", "get_rulebook", "list_entity_profiles", "list_entity_profile_types", "list_process_designs"):
        assert name in tools
    for name in ("get_page_context", "get_engine_settings", "navigate_ui", "open_rulebook_draft", "preview_draft", "get_chat_drafts", "ask_question"):
        assert getattr(tools[name], "__harnest_client_tool__", False)


def test_engine_identity_is_verified_and_scoped_by_tenant(monkeypatch):
    seen = []
    original = httpx.AsyncClient

    def handler(request):
        seen.append(request)
        return httpx.Response(200, json={"user_id": "user-1", "company_id": "company-1"})

    monkeypatch.setenv("THREADIFY_AUTH_MODE", "engine")
    monkeypatch.setenv("THREADIFY_ENGINE_URL", "http://engine.test")
    monkeypatch.setattr(identity.httpx, "AsyncClient", lambda **kwargs: original(transport=httpx.MockTransport(handler), **kwargs))
    result = asyncio.run(identity.verify_threadify_bearer("Bearer synthetic-opaque-session"))
    assert result.user_id == "company-1:user-1"
    assert result.claims == {"threadify_user_id": "user-1", "company_id": "company-1"}
    assert "synthetic" not in repr(result)
    assert str(seen[0].url) == "http://engine.test/v1/agent/identity"
    assert seen[0].headers["Authorization"] == "Bearer synthetic-opaque-session"
    assert "cookie" not in seen[0].headers


def test_revoked_engine_session_does_not_fall_back_to_jwks(monkeypatch):
    original = httpx.AsyncClient
    monkeypatch.setenv("THREADIFY_AUTH_MODE", "engine")
    monkeypatch.setattr(identity.httpx, "AsyncClient", lambda **kwargs: original(transport=httpx.MockTransport(lambda request: httpx.Response(401)), **kwargs))
    monkeypatch.setattr(identity, "_decode", lambda token: (_ for _ in ()).throw(AssertionError("must not fall back")))
    assert asyncio.run(identity.verify_threadify_bearer("Bearer revoked-synthetic-token")) is None
    assert asyncio.run(identity.verify_threadify_bearer("not-bearer")) is None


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
        assert asyncio.run(tools["get_rulebook"](value))["errors"]
    assert asyncio.run(tools["get_rulebook"]("11111111-1111-4111-8111-111111111111", version=-1))["errors"]


def test_json_schema_results_survive_harnest_media_inspection():
    import json
    from harnest.lib.threadify_tooling import runtime_safe_result
    from harnest.transient_media import transient_media_placeholders

    payload = {"data": {"rulebooks": [{"schema": {"type": ["object", "null"]}}]}}
    result = runtime_safe_result(payload)
    assert json.loads(result["data_json"]) == payload
    assert not transient_media_placeholders(result)
    ordinary = {"data": {"type": "workflow", "items": []}}
    assert runtime_safe_result(ordinary) is ordinary


def test_rulebook_reads_use_the_shared_graphql_queries(tools, monkeypatch):
    calls = []

    async def execute(query, variables):
        calls.append((query, dict(variables)))
        return {"data": {}}

    for name in ("get_rulebook", "list_rulebooks"):
        implementation = tools[name]
        while hasattr(implementation, "__wrapped__"):
            implementation = implementation.__wrapped__
        monkeypatch.setitem(implementation.__globals__, "execute_threadify_query", execute)

    asyncio.run(tools["get_rulebook"]("11111111-1111-4111-8111-111111111111", version=2))
    asyncio.run(tools["get_rulebook"]("11111111-1111-4111-8111-111111111111"))
    asyncio.run(tools["list_rulebooks"](search="  refunds ", limit=500, offset=-3))
    asyncio.run(tools["list_rulebooks"]())

    assert "rulebook(id: $id, version: $version)" in calls[0][0]
    assert calls[0][1] == {"id": "11111111-1111-4111-8111-111111111111", "version": 2}
    assert calls[1][1] == {"id": "11111111-1111-4111-8111-111111111111"}
    assert "rulebooks(search: $search" in calls[2][0]
    assert calls[2][1] == {"search": "refunds", "limit": 100, "offset": 0}
    assert calls[3][1] == {"limit": 20, "offset": 0}
