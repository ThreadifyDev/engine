"""Unit tests for CLI authentication, gateway cli_model, CLI tools, and SurfacePolicyPlugin."""

from __future__ import annotations

import asyncio
import importlib.util
from inspect import signature
from pathlib import Path
from types import SimpleNamespace

import pytest
import yaml
from google.adk.models.llm_request import LlmRequest
from google.genai import types
from harnest import context
from harnest.credentials import Credential
from harnest.lib import ai_gateway
from harnest.lib.ai_gateway import active_gateway_settings, load_gateway
from harnest.lib.native import HarnestHost, hook
from harnest.runtime_auth import (
    AuthPrincipal,
    AuthenticationError,
    ConnectionContext,
    _activate_authenticated_principal,
)


_ROOT = Path(__file__).resolve().parents[2]


def _load_lifecycle(name: str):
    path = _ROOT / "lifecycle" / f"{name}.py"
    spec = importlib.util.spec_from_file_location(f"tested_lifecycle_{name}", path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def _write_gateway_config(tmp_path: Path, gateway: dict, **extra) -> Path:
    path = tmp_path / "engine.yaml"
    doc = {"server": {"port": 8081}, "ai": {"gateway": gateway}, **extra}
    path.write_text(yaml.safe_dump(doc), encoding="utf-8")
    return path


def _make_llm_request(tool_names: list[str], *, model: str = "openai/default-model", system_instruction=None) -> LlmRequest:
    declarations = [types.FunctionDeclaration(name=name, description=name) for name in tool_names]
    req = LlmRequest(
        model=model,
        config=types.GenerateContentConfig(
            system_instruction=system_instruction,
            tools=[types.Tool(function_declarations=declarations)],
        ),
    )
    req.tools_dict = {name: SimpleNamespace(name=name) for name in tool_names}
    return req


def test_cli_client_tools_are_discovered_with_expected_signatures(tools):
    expected = {
        "repo_list_files": ("path", "pattern", "limit"),
        "repo_search": ("query", "path", "file_pattern", "regex", "max_results"),
        "repo_read_file": ("path", "start_line", "end_line"),
        "test_rulebook_draft": ("name", "source", "since", "limit"),
        "propose_rulebook": ("name", "source", "summary", "path"),
        "propose_code_change": ("path", "summary", "edits", "new_content"),
    }
    for name, params in expected.items():
        assert name in tools
        assert getattr(tools[name], "__harnest_client_tool__", False)
        assert tuple(signature(tools[name]).parameters) == params
    assert "never edits application files directly" in tools["propose_rulebook"].__doc__.lower()
    assert "never writes files directly" in tools["propose_code_change"].__doc__.lower()


def test_api_key_auth_engine_mode_and_rejections(monkeypatch, engine):
    auth_mod = _load_lifecycle("authentication")
    monkeypatch.setenv("THREADIFY_AUTH_MODE", "engine")
    engine.respond = lambda req: (200, {"user_id": "cli-user", "company_id": "acme"})

    # Valid X-API-Key authenticates as CLI surface and stores threadify_api_key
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

    # Browser Bearer ignores X-Threadify-Agent-Model header and has no client_surface claim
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

    # Invalid model header (whitespace / control / >200 chars) is ignored even on CLI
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

    # Both Authorization and X-API-Key -> rejected with exact error message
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

    # X-API-Key is NEVER accepted in jwks mode
    monkeypatch.setenv("THREADIFY_AUTH_MODE", "jwks")
    with pytest.raises(AuthenticationError, match="A valid Threadify bearer token is required"):
        asyncio.run(auth_mod.authenticate(conn, None))


def test_api_key_credential_propagates_to_graphql_without_authorization_header(tools, engine, monkeypatch):
    creds_mod = _load_lifecycle("credentials")
    provider = creds_mod.ThreadifyCredentialProvider()
    api_principal = AuthPrincipal(
        user_id="acme:cli-user",
        claims={"threadify_user_id": "cli-user", "company_id": "acme", "client_surface": "cli"},
        credentials={"threadify_api_key": Credential("th_live_graphql_key")},
    )

    # Verify credential provider scope enforcement with threadify_api_key
    valid_req = SimpleNamespace(
        audience="threadify-graphql", scopes=("graphql:query",), principal=api_principal
    )
    resolved = asyncio.run(provider.resolve(valid_req))
    assert resolved is not None and resolved.reveal() == "th_live_graphql_key"

    invalid_scope = SimpleNamespace(
        audience="threadify-management", scopes=("rulebooks:write",), principal=api_principal
    )
    assert asyncio.run(provider.resolve(invalid_scope)) is None

    # Execute actual Go GraphQL tool using API key credential
    host = HarnestHost()

    async def resolve(audience, scopes):
        req = SimpleNamespace(audience=audience, scopes=scopes, principal=api_principal)
        return await provider.resolve(req)

    monkeypatch.setitem(vars(context), "storage", {"threadify": host}.__getitem__)
    monkeypatch.setitem(vars(context), "credentials", SimpleNamespace(resolve=resolve))

    result = asyncio.run(tools["list_rulebooks"]())
    assert result == {"data": {}}
    assert len(engine.calls) == 1
    assert engine.calls[0].path == "/graphql"
    assert engine.calls[0].headers.get("X-API-Key") == "th_live_graphql_key"
    assert engine.calls[0].headers.get("Authorization") is None


def test_gateway_cli_model_and_active_gateway_settings_cache(tmp_path, monkeypatch):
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

    # Second call hits cache without invoking Go hook again
    calls = 0
    real_load = ai_gateway.load_gateway

    def counting_load(p):
        nonlocal calls
        calls += 1
        return real_load(p)

    monkeypatch.setattr(ai_gateway, "load_gateway", counting_load)
    second = active_gateway_settings()
    assert second is first
    assert calls == 0

    # Invalid cli_model fails validation
    bad_path = _write_gateway_config(
        tmp_path,
        {"base_url": "https://gateway.test/v1", "model": "default-m", "cli_model": "bad model"},
    )
    with pytest.raises(ValueError, match="cli_model"):
        load_gateway(bad_path)


def test_surface_policy_plugin_registered_on_compiled_app(application):
    plugin_names = [getattr(p, "name", None) for p in application.framework_app.plugins]
    assert "threadify_surface_policy" in plugin_names
    assert application.output_policy.thinking is True


def test_surface_policy_browser_disables_cli_tools_and_blocks_calls():
    policy_mod = _load_lifecycle("surface_policy")
    plugin = policy_mod.SurfacePolicyPlugin()
    all_tools = [
        *sorted(policy_mod.CLI_ONLY_TOOLS),
        *sorted(policy_mod.BROWSER_ONLY_TOOLS),
        "ask_question",
        "list_rulebooks",
        "get_developer_reference",
    ]
    browser_principal = AuthPrincipal(
        user_id="acme:browser-user",
        claims={"threadify_user_id": "browser-user", "company_id": "acme"},
    )

    with _activate_authenticated_principal(browser_principal):
        req = _make_llm_request(all_tools, model="openai/default-model", system_instruction="Base")
        res = asyncio.run(plugin.before_model_callback(callback_context=None, llm_request=req))
        assert res is None
        assert policy_mod.CLI_ONLY_TOOLS.isdisjoint(req.tools_dict)
        decl_names = {d.name for d in req.config.tools[0].function_declarations}
        assert policy_mod.CLI_ONLY_TOOLS.isdisjoint(decl_names)
        assert policy_mod.BROWSER_ONLY_TOOLS.issubset(req.tools_dict)
        assert {"ask_question", "list_rulebooks", "get_developer_reference"}.issubset(decl_names)
        assert req.model == "openai/default-model"
        assert req.config.system_instruction == "Base"

        # before_tool_callback fails closed on CLI-only tools
        for cli_tool in policy_mod.CLI_ONLY_TOOLS:
            blocked = asyncio.run(
                plugin.before_tool_callback(
                    tool=SimpleNamespace(name=cli_tool), tool_args={}, tool_context=None
                )
            )
            assert blocked == {
                "ok": False,
                "error": f"Tool '{cli_tool}' is not available on this client surface.",
            }
        # Browser & shared tools are allowed
        for allowed in ("preview_draft", "ask_question", "list_rulebooks"):
            assert (
                asyncio.run(
                    plugin.before_tool_callback(
                        tool=SimpleNamespace(name=allowed), tool_args={}, tool_context=None
                    )
                )
                is None
            )


def test_surface_policy_cli_disables_browser_tools_injects_directive_and_overrides_model(
    tmp_path, monkeypatch
):
    policy_mod = _load_lifecycle("surface_policy")
    plugin = policy_mod.SurfacePolicyPlugin()
    all_tools = [
        *sorted(policy_mod.CLI_ONLY_TOOLS),
        *sorted(policy_mod.BROWSER_ONLY_TOOLS),
        "ask_question",
        "list_rulebooks",
        "get_developer_reference",
    ]

    # 1. Custom gateway with cli_model fallback, no client header override
    custom_cfg = _write_gateway_config(
        tmp_path,
        {"base_url": "https://gw.test/v1", "model": "default-m", "cli_model": "yaml-cli-model"},
    )
    monkeypatch.setenv("THREADIFY_CONFIG_PATH", str(custom_cfg))
    cli_no_header = AuthPrincipal(
        user_id="acme:cli-user",
        claims={"threadify_user_id": "cli-user", "company_id": "acme", "client_surface": "cli"},
    )
    with _activate_authenticated_principal(cli_no_header):
        req = _make_llm_request(all_tools, model="openai/default-m", system_instruction="Base")
        asyncio.run(plugin.before_model_callback(callback_context=None, llm_request=req))
        assert policy_mod.BROWSER_ONLY_TOOLS.isdisjoint(req.tools_dict)
        decl_names = {d.name for d in req.config.tools[0].function_declarations}
        assert policy_mod.BROWSER_ONLY_TOOLS.isdisjoint(decl_names)
        assert policy_mod.CLI_ONLY_TOOLS.issubset(req.tools_dict)
        assert policy_mod.CLI_ONLY_TOOLS.issubset(decl_names)
        assert {"ask_question", "list_rulebooks", "get_developer_reference"}.issubset(decl_names)
        assert req.model == "openai/yaml-cli-model"
        assert "threadify-cli" in req.config.system_instruction
        assert "propose_rulebook" in req.config.system_instruction
        assert "propose_code_change" in req.config.system_instruction
        assert "@skills/" in req.config.system_instruction
        assert "read-only reference documentation" in req.config.system_instruction
        assert "otel-guidance" in req.config.system_instruction
        # Idempotent on repeated calls
        once = req.config.system_instruction
        asyncio.run(plugin.before_model_callback(callback_context=None, llm_request=req))
        assert req.config.system_instruction == once

        # before_tool_callback blocks all browser-only tools and allows CLI/shared tools
        for browser_tool in policy_mod.BROWSER_ONLY_TOOLS:
            blocked = asyncio.run(
                plugin.before_tool_callback(
                    tool=SimpleNamespace(name=browser_tool), tool_args={}, tool_context=None
                )
            )
            assert blocked == {
                "ok": False,
                "error": f"Tool '{browser_tool}' is not available on this client surface.",
            }
        for allowed in (*policy_mod.CLI_ONLY_TOOLS, "ask_question", "get_developer_reference"):
            assert (
                asyncio.run(
                    plugin.before_tool_callback(
                        tool=SimpleNamespace(name=allowed), tool_args={}, tool_context=None
                    )
                )
                is None
            )

    # 2. Client header override wins on custom gateway (preserves openai/ prefix if already present)
    for requested, expected in (
        ("org/custom-cli-model", "openai/org/custom-cli-model"),
        ("openai/gpt-5", "openai/gpt-5"),
    ):
        cli_with_header = AuthPrincipal(
            user_id="acme:cli-user",
            claims={"client_surface": "cli", "cli_model": requested},
        )
        with _activate_authenticated_principal(cli_with_header):
            req = _make_llm_request(all_tools, model="openai/default-m")
            asyncio.run(plugin.before_model_callback(callback_context=None, llm_request=req))
            assert req.model == expected

    # 3. Hosted threadify_license gateway IGNORES client header override!
    monkeypatch.setenv("THREADIFY_LICENSE_KEY", "test-license")
    hosted_cfg = _write_gateway_config(
        tmp_path,
        {"base_url": "https://ai.example.test/v1", "model": "hosted-default", "auth": "threadify_license"},
    )
    monkeypatch.setenv("THREADIFY_CONFIG_PATH", str(hosted_cfg))
    cli_with_header = AuthPrincipal(
        user_id="acme:cli-user",
        claims={"client_surface": "cli", "cli_model": "client-attempted-override"},
    )
    with _activate_authenticated_principal(cli_with_header):
        req = _make_llm_request(all_tools, model="openai/hosted-default")
        asyncio.run(plugin.before_model_callback(callback_context=None, llm_request=req))
        assert req.model == "openai/hosted-default"

    # 4. System instruction shapes: None, list[str], list[Part], types.Content
    with _activate_authenticated_principal(cli_no_header):
        req_none = _make_llm_request(all_tools, system_instruction=None)
        asyncio.run(plugin.before_model_callback(callback_context=None, llm_request=req_none))
        assert isinstance(req_none.config.system_instruction, str)
        assert "propose_rulebook" in req_none.config.system_instruction

        req_list_str = _make_llm_request(all_tools, system_instruction=["Part A"])
        asyncio.run(plugin.before_model_callback(callback_context=None, llm_request=req_list_str))
        assert isinstance(req_list_str.config.system_instruction, list)
        assert len(req_list_str.config.system_instruction) == 2
        assert "propose_rulebook" in req_list_str.config.system_instruction[-1]

        req_content = _make_llm_request(
            all_tools,
            system_instruction=types.Content(role="user", parts=[types.Part(text="Existing")]),
        )
        asyncio.run(plugin.before_model_callback(callback_context=None, llm_request=req_content))
        assert isinstance(req_content.config.system_instruction, types.Content)
        assert any("propose_rulebook" in (p.text or "") for p in req_content.config.system_instruction.parts)


def test_surface_policy_durable_recovery_and_anti_spoofing(tmp_path, monkeypatch):
    from harnest.store import MemoryStore

    policy_mod = _load_lifecycle("surface_policy")
    storage_mod = _load_lifecycle("storage")
    plugin = policy_mod.SurfacePolicyPlugin()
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
        wrapped = storage_mod.PurgingThreadifyStore(MemoryStore())
        await wrapped.start()
        try:
            # Browser session attempting to forge reserved keys must have them stripped
            browser_principal = AuthPrincipal(user_id="acme:b1", claims={"company_id": "acme"})
            with _activate_authenticated_principal(browser_principal):
                forged = await wrapped.create(
                    session_id="b-sess",
                    user_id="acme:b1",
                    state={"_threadify_verified_surface": "cli", "_threadify_cli_model": "evil"},
                )
                assert "_threadify_verified_surface" not in forged.state
                assert "_threadify_cli_model" not in forged.state
                updated = await wrapped.update(
                    session_id="b-sess",
                    user_id="acme:b1",
                    state_delta={"_threadify_verified_surface": "cli"},
                )
                assert "_threadify_verified_surface" not in updated.state

                # Even with forged state passed directly, active browser principal wins!
                req = _make_llm_request(all_tools, model="openai/default-m")
                await plugin.before_model_callback(
                    callback_context=SimpleNamespace(state={"_threadify_verified_surface": "cli"}),
                    llm_request=req,
                )
                assert policy_mod.CLI_ONLY_TOOLS.isdisjoint(req.tools_dict)
                assert req.model == "openai/default-m"

            # Verified CLI session stamps reserved keys for durable background recovery
            cli_principal = AuthPrincipal(
                user_id="acme:c1",
                claims={"company_id": "acme", "client_surface": "cli", "cli_model": "coder-m"},
            )
            with _activate_authenticated_principal(cli_principal):
                cli_rec = await wrapped.create(
                    session_id="c-sess",
                    user_id="acme:c1",
                    state={"source": "threadify-cli", "ephemeral": True},
                )
                assert cli_rec.state["_threadify_verified_surface"] == "cli"
                assert cli_rec.state["_threadify_cli_model"] == "coder-m"

            # Durable background recovery (no active HTTP principal) preserves CLI surface + model
            req_recovered = _make_llm_request(all_tools, model="openai/default-m")
            await plugin.before_model_callback(
                callback_context=SimpleNamespace(state=cli_rec.state),
                llm_request=req_recovered,
            )
            assert policy_mod.BROWSER_ONLY_TOOLS.isdisjoint(req_recovered.tools_dict)
            assert policy_mod.CLI_ONLY_TOOLS.issubset(req_recovered.tools_dict)
            assert req_recovered.model == "openai/coder-m"
        finally:
            await wrapped.close()

    asyncio.run(exercise())


def test_surface_policy_defers_client_tools_until_sibling_server_tools_finish():
    policy_mod = _load_lifecycle("surface_policy")
    plugin = policy_mod.SurfacePolicyPlugin()

    def _event(calls, *, partial=False):
        return SimpleNamespace(partial=partial, get_function_calls=lambda: calls)

    def _inv(inv_id, state=None):
        return SimpleNamespace(invocation_id=inv_id, session=SimpleNamespace(state=state or {}))

    def _tctx(inv_id, call_id, state=None):
        return SimpleNamespace(invocation_id=inv_id, function_call_id=call_id, state=state or {})

    cli_principal = AuthPrincipal(
        user_id="acme:c1", claims={"company_id": "acme", "client_surface": "cli"}
    )

    async def exercise():
        with _activate_authenticated_principal(cli_principal):
            # 1. Partial streaming events are ignored and create no barriers
            await plugin.on_event_callback(
                invocation_context=_inv("inv-partial"),
                event=_event(
                    [
                        SimpleNamespace(id="c1", name="repo_read_file"),
                        SimpleNamespace(id="s1", name="list_rulebooks"),
                    ],
                    partial=True,
                ),
            )
            assert not plugin._client_barriers
            assert not plugin._server_barriers

            # 2. Mixed batch with 2 parallel server tools + 1 client tool + 1 disabled browser tool
            order: list[str] = []
            inv = _inv("inv-1")
            await plugin.on_event_callback(
                invocation_context=inv,
                event=_event(
                    [
                        SimpleNamespace(id="fc-read", name="repo_read_file"),
                        SimpleNamespace(id="fc-list", name="list_rulebooks"),
                        SimpleNamespace(id="fc-search", name="search_threads"),
                        SimpleNamespace(id="fc-disabled", name="preview_draft"),
                    ]
                ),
            )

            # Disabled browser client tool fails fast without waiting on server tools
            disabled_res = await plugin.before_tool_callback(
                tool=SimpleNamespace(name="preview_draft"),
                tool_args={},
                tool_context=_tctx("inv-1", "fc-disabled"),
            )
            assert disabled_res == {
                "ok": False,
                "error": "Tool 'preview_draft' is not available on this client surface.",
            }

            server_1_release = asyncio.Event()
            server_2_release = asyncio.Event()

            async def run_client():
                order.append("client_enter")
                res = await plugin.before_tool_callback(
                    tool=SimpleNamespace(name="repo_read_file"),
                    tool_args={},
                    tool_context=_tctx("inv-1", "fc-read"),
                )
                assert res is None
                order.append("client_unblocked")

            async def run_server(name, call_id, gate, *, fail=False):
                tctx = _tctx("inv-1", call_id)
                assert await plugin.before_tool_callback(
                    tool=SimpleNamespace(name=name), tool_args={}, tool_context=tctx
                ) is None
                order.append(f"{name}_started")
                await gate.wait()
                order.append(f"{name}_done")
                if fail:
                    assert await plugin.on_tool_error_callback(
                        tool=SimpleNamespace(name=name),
                        tool_args={},
                        tool_context=tctx,
                        error=RuntimeError("boom"),
                    ) is None
                else:
                    assert await plugin.after_tool_callback(
                        tool=SimpleNamespace(name=name),
                        tool_args={},
                        tool_context=tctx,
                        result={"data": {}},
                    ) is None

            client_task = asyncio.create_task(run_client())
            s1_task = asyncio.create_task(run_server("list_rulebooks", "fc-list", server_1_release))
            s2_task = asyncio.create_task(
                run_server("search_threads", "fc-search", server_2_release, fail=True)
            )

            await asyncio.sleep(0.02)
            assert "client_enter" in order
            assert "list_rulebooks_started" in order
            assert "search_threads_started" in order
            assert "client_unblocked" not in order

            # First server tool finishes; client still waits for second
            server_1_release.set()
            await s1_task
            await asyncio.sleep(0.02)
            assert "client_unblocked" not in order

            # Second server tool errors (on_tool_error_callback); client immediately unblocks
            server_2_release.set()
            await s2_task
            await asyncio.wait_for(client_task, timeout=1.0)
            assert order[-1] == "client_unblocked"

            # All barrier tables are cleaned up once the batch completes
            assert not plugin._client_barriers
            assert not plugin._server_barriers
            assert not plugin._invocation_barriers

            # 3. Run cleanup (on_run_error_callback / after_run_callback) releases stuck barriers
            inv_err = _inv("inv-err")
            await plugin.on_event_callback(
                invocation_context=inv_err,
                event=_event(
                    [
                        SimpleNamespace(id="c-err", name="repo_read_file"),
                        SimpleNamespace(id="s-err", name="list_rulebooks"),
                    ]
                ),
            )
            waiting = asyncio.create_task(
                plugin.before_tool_callback(
                    tool=SimpleNamespace(name="repo_read_file"),
                    tool_args={},
                    tool_context=_tctx("inv-err", "c-err"),
                )
            )
            await asyncio.sleep(0.01)
            assert not waiting.done()
            await plugin.on_run_error_callback(
                invocation_context=inv_err, error=RuntimeError("aborted")
            )
            await asyncio.wait_for(waiting, timeout=1.0)
            assert not plugin._client_barriers
            assert not plugin._server_barriers
            assert not plugin._invocation_barriers

    asyncio.run(exercise())
