import asyncio

from harnest.lib.native import hook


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


def test_rulebook_reads_reject_path_injection_and_invalid_versions(tools):
    for value in ("../users", "https://external.test", "not-a-uuid"):
        assert asyncio.run(tools["get_rulebook"](id=value))["errors"]
    assert asyncio.run(tools["get_rulebook"](id="11111111-1111-4111-8111-111111111111", version=-1))["errors"]


def test_json_schema_results_survive_harnest_media_inspection(tools, caller):
    import json
    from harnest.transient_media import transient_media_placeholders

    def mcp_ok(data):
        return 200, {
            "jsonrpc": "2.0",
            "id": 1,
            "result": {"content": [{"type": "text", "text": json.dumps(data)}]},
        }

    payload = {"data": {"rulebooks": [
        {"schema": {"type": ["object", "null"]}},
        {"schema": {"properties": {"type": {"type": "string"}}}},
    ]}}
    caller.respond = lambda req: mcp_ok(payload)
    result = asyncio.run(tools["list_rulebooks"]())
    assert result == payload
    assert not transient_media_placeholders(result)
    ordinary = {"data": {"type": "workflow", "items": []}}
    caller.respond = lambda req: mcp_ok(ordinary)
    assert asyncio.run(tools["list_rulebooks"]()) == ordinary


def test_rulebook_reads_use_the_shared_mcp_tools(tools, caller):
    asyncio.run(tools["get_rulebook"](id="11111111-1111-4111-8111-111111111111", version=2))
    asyncio.run(tools["get_rulebook"](id="11111111-1111-4111-8111-111111111111"))
    asyncio.run(tools["list_rulebooks"](search="  refunds ", limit=500, offset=-3))
    asyncio.run(tools["list_rulebooks"]())

    calls = [(r.body["params"]["name"], r.body["params"]["arguments"]) for r in caller.calls]
    assert calls[0] == ("get_rulebook", {"id": "11111111-1111-4111-8111-111111111111", "version": 2})
    assert calls[1] == ("get_rulebook", {"id": "11111111-1111-4111-8111-111111111111"})
    assert calls[2] == ("list_rulebooks", {"search": "refunds", "limit": 100, "offset": 0})
    assert calls[3] == ("list_rulebooks", {"limit": 20, "offset": 0})
