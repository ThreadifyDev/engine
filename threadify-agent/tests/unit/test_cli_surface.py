"""Unit tests for CLI authentication, gateway cli_model, CLI tools, and portable surface policy."""

from __future__ import annotations

import asyncio
from contextlib import nullcontext
import importlib.util
import inspect
from pathlib import Path
from types import SimpleNamespace

import pytest
import yaml
from harnest import context
from harnest.auth import AuthPrincipal, AuthenticationError, ConnectionContext
from harnest.credentials import Credential
from harnest.lib import ai_gateway
from harnest.lib.ai_gateway import active_gateway_settings, load_gateway
from harnest.lib.native import HarnestHost
from harnest.lifecycle import (
    ModelCallRequest,
    ModelLifecycleContext,
    SessionCreateRequest,
    SessionListQuery,
    SessionPolicyContext,
)
from harnest.runtime_auth import _activate_authenticated_principal
from harnest.store import MemoryStore


_ROOT = Path(__file__).resolve().parents[2]


def _load_lifecycle(name: str):
    """Load one Threadify lifecycle module directly from source for unit testing."""
    path = _ROOT / "lifecycle" / f"{name}.py"
    spec = importlib.util.spec_from_file_location(f"tested_lifecycle_{name}", path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def _write_gateway_config(tmp_path: Path, gateway: dict, **extra) -> Path:
    """Write a temporary Engine YAML containing an ai.gateway block."""
    path = tmp_path / "engine.yaml"
    doc = {"server": {"port": 8081}, "ai": {"gateway": gateway}, **extra}
    path.write_text(yaml.safe_dump(doc), encoding="utf-8")
    return path


def _make_model_request(
    tool_names: list[str],
    *,
    model: str = "openai/default-model",
    directives: tuple[str, ...] = (),
) -> ModelCallRequest:
    """Construct a portable ModelCallRequest with the given tools and model."""
    return ModelCallRequest(
        model=model,
        messages=(),
        tools=tuple(tool_names),
        system_directives=directives,
    )


def _with_claims(claims: dict | None, *, user_id: str = "acme:user"):
    """Activate an authenticated principal context when claims are supplied."""
    # Unauthenticated background recovery runs without an ambient principal.
    if claims is None:
        return nullcontext()
    return _activate_authenticated_principal(AuthPrincipal(user_id=user_id, claims=dict(claims)))


def _make_model_context(
    *,
    user_id: str = "acme:user",
    state: dict | None = None,
    server_state: dict | None = None,
) -> ModelLifecycleContext:
    """Construct a portable ModelLifecycleContext carrying session state and server_state."""
    return ModelLifecycleContext(
        framework="adk",
        agent_name="threadify_agent",
        invocation_id="inv-1",
        user_id=user_id,
        session_id="sess-1",
        state=dict(state or {}),
        server_state=dict(server_state or {}),
    )


def test_surface_policy_covers_all_registered_client_tools(tools):
    """Every registered @client_tool must be categorized as CLI-only, browser-only, or ask_question."""
    policy = _load_lifecycle("surface_policy")
    assert policy.CLI_ONLY_TOOLS | policy.BROWSER_ONLY_TOOLS | {"ask_question"} == {
        name for name, tool in tools.items() if getattr(tool, "__harnest_client_tool__", False)
    }


def test_ask_question_allows_thirty_minutes_to_answer(tools):
    """Interactive ask_question prompts stay valid for 30 minutes rather than the 5-minute default."""
    timeout = inspect.getclosurevars(tools["ask_question"]).nonlocals["timeout_seconds"]
    assert timeout == 1800


def test_api_key_auth_engine_mode_and_rejections(monkeypatch, engine):
    """Verify X-API-Key CLI auth, browser Bearer auth, header validation, and dual-header rejection."""
    auth_mod = _load_lifecycle("authentication")
    monkeypatch.setenv("THREADIFY_AUTH_MODE", "engine")
    engine.respond = lambda req: (200, {"user_id": "cli-user", "company_id": "acme"})

    # Valid X-API-Key authenticates as CLI surface and stores threadify_api_key.
    conn = ConnectionContext(
        transport="http",
        method="POST",
        path="/sessions",
        headers={
            "x-api-key": "th_live_valid_key",
            "x-threadify-agent-model": "anthropic/claude-sonnet-4",
        },
        cookies={},
        query={},
    )
    principal = asyncio.run(auth_mod.authenticate(conn, None))
    assert principal.user_id == "acme:cli-user"
    assert principal.claims == {
        "threadify_user_id": "cli-user",
        "company_id": "acme",
        "client_surface": "cli",
        "cli_model": "anthropic/claude-sonnet-4",
    }
    assert "threadify_api_key" in principal.credentials
    assert "threadify_bearer" not in principal.credentials
    assert principal.credentials["threadify_api_key"].reveal() == "th_live_valid_key"
    assert engine.calls[-1].path == "/v1/agent/identity"
    assert engine.calls[-1].headers.get("X-API-Key") == "th_live_valid_key"
    assert engine.calls[-1].headers.get("Authorization") is None

    # Browser Bearer ignores X-Threadify-Agent-Model header and has no client_surface claim.
    browser_conn = ConnectionContext(
        transport="http",
        method="POST",
        path="/sessions",
        headers={
            "authorization": "Bearer synthetic-browser-token",
            "x-threadify-agent-model": "evil/model",
        },
        cookies={},
        query={},
    )
    browser_principal = asyncio.run(auth_mod.authenticate(browser_conn, None))
    assert browser_principal.claims == {"threadify_user_id": "cli-user", "company_id": "acme"}
    assert "cli_model" not in browser_principal.claims
    assert "client_surface" not in browser_principal.claims
    assert "threadify_bearer" in browser_principal.credentials

    # Invalid model header (whitespace / control / >200 chars) is ignored even on CLI.
    for bad_model in ("bad model", "bad\nmodel", "bad\x00model", "m" * 201):
        bad_model_conn = ConnectionContext(
            transport="http",
            method="POST",
            path="/sessions",
            headers={"x-api-key": "th_live_valid_key", "x-threadify-agent-model": bad_model},
            cookies={},
            query={},
        )
        p = asyncio.run(auth_mod.authenticate(bad_model_conn, None))
        assert "cli_model" not in p.claims

    # Both Authorization and X-API-Key -> rejected with exact error message.
    both_conn = ConnectionContext(
        transport="http",
        method="POST",
        path="/sessions",
        headers={"authorization": "Bearer tok", "x-api-key": "th_live_valid_key"},
        cookies={},
        query={},
    )
    with pytest.raises(AuthenticationError, match="A valid Threadify bearer token is required"):
        asyncio.run(auth_mod.authenticate(both_conn, None))

    # X-API-Key is NEVER accepted in jwks mode.
    monkeypatch.setenv("THREADIFY_AUTH_MODE", "jwks")
    with pytest.raises(AuthenticationError, match="A valid Threadify bearer token is required"):
        asyncio.run(auth_mod.authenticate(conn, None))


def test_api_key_credential_propagates_to_graphql_without_authorization_header(tools, engine, monkeypatch):
    """Verify threadify_api_key resolves only for allowed audiences/scopes and reaches MCP calls."""
    creds_mod = _load_lifecycle("credentials")
    provider = creds_mod.ThreadifyCredentialProvider()
    api_principal = AuthPrincipal(
        user_id="acme:cli-user",
        claims={"threadify_user_id": "cli-user", "company_id": "acme", "client_surface": "cli"},
        credentials={"threadify_api_key": Credential("th_live_graphql_key")},
    )

    valid_req = SimpleNamespace(
        audience="threadify-mcp", scopes=("mcp:call",), principal=api_principal
    )
    resolved = asyncio.run(provider.resolve(valid_req))
    assert resolved is not None and resolved.reveal() == "th_live_graphql_key"

    invalid_scope = SimpleNamespace(
        audience="threadify-mcp", scopes=("mcp:admin",), principal=api_principal
    )
    assert asyncio.run(provider.resolve(invalid_scope)) is None
    unknown_audience = SimpleNamespace(
        audience="unrelated-api", scopes=("mcp:call",), principal=api_principal
    )
    assert asyncio.run(provider.resolve(unknown_audience)) is None

    host = HarnestHost()

    async def resolve(audience, scopes):
        """Delegate credential lookup to the tested provider."""
        req = SimpleNamespace(audience=audience, scopes=scopes, principal=api_principal)
        return await provider.resolve(req)

    monkeypatch.setitem(vars(context), "storage", {"threadify": host}.__getitem__)
    monkeypatch.setitem(vars(context), "credentials", SimpleNamespace(resolve=resolve))

    result = asyncio.run(tools["list_rulebooks"]())
    assert result == {"data": {}}
    assert len(engine.calls) == 1
    assert engine.calls[0].path == "/mcp"
    assert engine.calls[0].headers.get("X-API-Key") == "th_live_graphql_key"
    assert engine.calls[0].headers.get("Authorization") is None


def test_gateway_cli_model_and_active_gateway_settings_cache(tmp_path, monkeypatch):
    """Verify active_gateway_settings caches parsed gateway settings by file stat signature."""
    monkeypatch.delenv("THREADIFY_CONFIG_PATH", raising=False)
    assert active_gateway_settings() is None

    path = _write_gateway_config(
        tmp_path,
        {"base_url": "https://gateway.test/v1", "model": "default-m", "cli_model": "cli-m"},
    )
    monkeypatch.setenv("THREADIFY_CONFIG_PATH", str(path))

    first = active_gateway_settings()
    assert first is not None
    assert first.model == "default-m"
    assert first.cli_model == "cli-m"
    assert first.auth == "custom"

    calls = 0
    real_load = ai_gateway.load_gateway

    def counting_load(p):
        """Count cache misses that invoke load_gateway."""
        nonlocal calls
        calls += 1
        return real_load(p)

    monkeypatch.setattr(ai_gateway, "load_gateway", counting_load)
    second = active_gateway_settings()
    assert second is first
    assert calls == 0

    bad_path = _write_gateway_config(
        tmp_path,
        {"base_url": "https://gateway.test/v1", "model": "default-m", "cli_model": "bad model"},
    )
    with pytest.raises(ValueError, match="cli_model"):
        load_gateway(bad_path)


def test_surface_policy_hook_registered_on_compiled_app(application):
    """Verify the portable @lifecycle.model.before hook and thinking output policy are registered."""
    phases = [listener.phase for listener in application.lifecycle_extensions]
    assert "before_model" in phases
    assert "before_create_session" in phases
    assert "before_list_sessions" in phases
    assert application.output_policy.thinking is True


def test_surface_policy_browser_disables_cli_tools():
    """Browser sessions must hide CLI-only tools without altering model or directives."""
    policy_mod = _load_lifecycle("surface_policy")
    all_tools = [
        *sorted(policy_mod.CLI_ONLY_TOOLS),
        *sorted(policy_mod.BROWSER_ONLY_TOOLS),
        "ask_question",
        "list_rulebooks",
        "get_developer_reference",
        "search_docs",
    ]
    ctx = _make_model_context()
    req = _make_model_request(all_tools, model="openai/default-model")
    with _with_claims({"threadify_user_id": "browser-user", "company_id": "acme"}):
        updated = policy_mod.enforce_surface_policy(ctx, req)

    assert policy_mod.CLI_ONLY_TOOLS.isdisjoint(updated.tools)
    assert policy_mod.BROWSER_ONLY_TOOLS.issubset(updated.tools)
    assert {"ask_question", "list_rulebooks", "get_developer_reference", "search_docs"}.issubset(
        updated.tools
    )
    assert updated.model == "openai/default-model"
    assert updated.system_directives == ()


def test_surface_policy_cli_disables_browser_tools_injects_directive_and_overrides_model(
    tmp_path, monkeypatch
):
    """CLI sessions hide browser tools, inject CLI directives, and respect gateway model policy."""
    policy_mod = _load_lifecycle("surface_policy")
    all_tools = [
        *sorted(policy_mod.CLI_ONLY_TOOLS),
        *sorted(policy_mod.BROWSER_ONLY_TOOLS),
        "ask_question",
        "list_rulebooks",
        "get_developer_reference",
        "search_docs",
    ]

    # 1. Custom gateway with cli_model fallback, no client header override.
    custom_cfg = _write_gateway_config(
        tmp_path,
        {"base_url": "https://gw.test/v1", "model": "default-m", "cli_model": "yaml-cli-model"},
    )
    monkeypatch.setenv("THREADIFY_CONFIG_PATH", str(custom_cfg))
    ctx = _make_model_context()
    with _with_claims({"threadify_user_id": "cli-user", "company_id": "acme", "client_surface": "cli"}):
        req = _make_model_request(all_tools, model="openai/default-m")
        updated = policy_mod.enforce_surface_policy(ctx, req)
        assert policy_mod.BROWSER_ONLY_TOOLS.isdisjoint(updated.tools)
        assert policy_mod.CLI_ONLY_TOOLS.issubset(updated.tools)
        assert {"ask_question", "list_rulebooks", "get_developer_reference", "search_docs"}.issubset(
            updated.tools
        )
        assert updated.model == "openai/yaml-cli-model"
        assert policy_mod.CLI_RUNTIME_DIRECTIVE in updated.system_directives
        # Idempotent on repeated application.
        again = policy_mod.enforce_surface_policy(ctx, updated)
        assert again.system_directives == updated.system_directives

    # 2. Client header override wins on custom gateway (preserving openai/ prefix when present).
    for requested, expected in (
        ("org/custom-cli-model", "openai/org/custom-cli-model"),
        ("openai/gpt-5", "openai/gpt-5"),
    ):
        with _with_claims({"client_surface": "cli", "cli_model": requested}):
            res = policy_mod.enforce_surface_policy(
                ctx, _make_model_request(all_tools, model="openai/default-m")
            )
            assert res.model == expected

    # 3. Hosted threadify_license gateway IGNORES client header override.
    monkeypatch.setenv("THREADIFY_LICENSE_KEY", "test-license")
    hosted_cfg = _write_gateway_config(
        tmp_path,
        {"base_url": "https://ai.example.test/v1", "model": "hosted-default", "auth": "threadify_license"},
    )
    monkeypatch.setenv("THREADIFY_CONFIG_PATH", str(hosted_cfg))
    with _with_claims({"client_surface": "cli", "cli_model": "client-attempted-override"}):
        res_hosted = policy_mod.enforce_surface_policy(
            ctx, _make_model_request(all_tools, model="openai/hosted-default")
        )
        assert res_hosted.model == "openai/hosted-default"


def test_surface_policy_server_state_and_anti_spoofing(tmp_path, monkeypatch):
    """Protected keys are stripped from client state while trusted server_state survives recovery."""
    policy_mod = _load_lifecycle("surface_policy")
    storage_mod = _load_lifecycle("storage")
    all_tools = [
        *sorted(policy_mod.CLI_ONLY_TOOLS),
        *sorted(policy_mod.BROWSER_ONLY_TOOLS),
        "ask_question",
    ]
    custom_cfg = _write_gateway_config(
        tmp_path,
        {"base_url": "https://gw.test/v1", "model": "default-m"},
    )
    monkeypatch.setenv("THREADIFY_CONFIG_PATH", str(custom_cfg))

    async def exercise():
        """Verify protected_state_keys filtering and trusted server_state policy hooks."""
        store = MemoryStore(protected_state_keys=storage_mod._RESERVED_STATE_KEYS)
        await store.start()
        try:
            # Browser session attempting to forge reserved keys must have them stripped.
            forged = await store.create(
                session_id="b-sess",
                user_id="acme:b1",
                state={"_threadify_verified_surface": "cli", "_threadify_cli_model": "evil"},
            )
            assert "_threadify_verified_surface" not in forged.state
            assert "_threadify_cli_model" not in forged.state
            updated = await store.update(
                session_id="b-sess",
                user_id="acme:b1",
                state_delta={"_threadify_verified_surface": "cli"},
            )
            assert "_threadify_verified_surface" not in updated.state

            # Active browser claims always override any state passed to the model hook.
            browser_ctx = _make_model_context(
                user_id="acme:b1",
                state={"_threadify_verified_surface": "cli"},
            )
            with _with_claims({"company_id": "acme"}, user_id="acme:b1"):
                res = policy_mod.enforce_surface_policy(
                    browser_ctx, _make_model_request(all_tools, model="openai/default-m")
                )
            assert policy_mod.CLI_ONLY_TOOLS.isdisjoint(res.tools)
            assert res.model == "openai/default-m"

            # Session before_create stamps verified CLI keys into hidden server_state.
            cli_policy_ctx = SessionPolicyContext(
                framework="adk",
                agent_name="threadify_agent",
                user_id="acme:c1",
            )
            with _with_claims(
                {"company_id": "acme", "client_surface": "cli", "cli_model": "coder-m"},
                user_id="acme:c1",
            ):
                create_req = storage_mod.enforce_session_creation_policy(
                    cli_policy_ctx,
                    SessionCreateRequest(
                        session_id="c-sess",
                        user_id="acme:c1",
                        state={"source": "threadify-cli", "ephemeral": True},
                    ),
                )
            assert create_req.hidden is True
            assert create_req.ttl_seconds == storage_mod.DEFAULT_CLI_SESSION_TTL_SECONDS
            assert create_req.server_state["_threadify_verified_surface"] == "cli"
            assert create_req.server_state["_threadify_cli_model"] == "coder-m"

            # Background recovery (no active HTTP claims) preserves CLI surface and model via server_state.
            recovered_ctx = _make_model_context(
                user_id="acme:c1", server_state=dict(create_req.server_state)
            )
            res_recovered = policy_mod.enforce_surface_policy(
                recovered_ctx, _make_model_request(all_tools, model="openai/default-m")
            )
            assert policy_mod.BROWSER_ONLY_TOOLS.isdisjoint(res_recovered.tools)
            assert policy_mod.CLI_ONLY_TOOLS.issubset(res_recovered.tools)
            assert res_recovered.model == "openai/coder-m"

            # Session before_list exposes hidden sessions only to CLI callers.
            with _with_claims({"company_id": "acme", "client_surface": "cli"}, user_id="acme:c1"):
                cli_list = storage_mod.enforce_session_list_visibility(
                    cli_policy_ctx, SessionListQuery(user_id="acme:c1")
                )
            assert cli_list.include_hidden is True
            browser_policy_ctx = SessionPolicyContext(
                framework="adk",
                agent_name="threadify_agent",
                user_id="acme:c1",
            )
            with _with_claims({"company_id": "acme"}, user_id="acme:c1"):
                browser_list = storage_mod.enforce_session_list_visibility(
                    browser_policy_ctx, SessionListQuery(user_id="acme:c1")
                )
            assert browser_list.include_hidden is False
        finally:
            await store.close()

    asyncio.run(exercise())


def test_cli_auto_approve_disables_ask_question_and_adds_directive():
    """CLI --auto sessions strip ask_question and repo_run_command and add the auto directive."""
    policy_mod = _load_lifecycle("surface_policy")
    all_tools = [
        *sorted(policy_mod.CLI_ONLY_TOOLS),
        *sorted(policy_mod.BROWSER_ONLY_TOOLS),
        "ask_question",
        "list_rulebooks",
    ]
    auto_ctx = _make_model_context(
        state={"source": "threadify-cli", "ephemeral": True, "auto_approve": True}
    )
    with _with_claims({"threadify_user_id": "cli-user", "company_id": "acme", "client_surface": "cli"}):
        updated = policy_mod.enforce_surface_policy(
            auto_ctx, _make_model_request(all_tools, model="openai/default-m")
        )
    assert "ask_question" not in updated.tools
    assert "repo_run_command" not in updated.tools
    assert (policy_mod.CLI_ONLY_TOOLS - {"repo_run_command"}).issubset(updated.tools)
    assert any("Auto-Approve Mode (--auto)" in d for d in updated.system_directives)
    assert any("do NOT apply edits or write files" in d for d in updated.system_directives)

    # Browser sessions must NOT disable ask_question or get CLI auto-approve directives.
    with _with_claims({"threadify_user_id": "browser-user", "company_id": "acme", "client_surface": "browser"}):
        browser_updated = policy_mod.enforce_surface_policy(
            auto_ctx, _make_model_request(all_tools, model="openai/default-m")
        )
    assert "ask_question" in browser_updated.tools
    assert not any("Auto-Approve Mode" in d for d in browser_updated.system_directives)
