def test_health_is_public(client):
    response = client.get("/healthz")
    assert response.status_code == 200
    assert response.json() == {"status": "ok"}


def test_responses_require_a_bearer_token(client):
    response = client.post("/responses", json={"input": "Hello"})
    assert response.status_code == 401
    assert response.json() == {
        "detail": "A valid Threadify bearer token is required"
    }


def test_engine_session_scopes_harnest_history_and_honors_revocation(client, monkeypatch, engine):
    revoked = False
    headers = []

    def verify(request):
        headers.append(request.headers.get("authorization"))
        if revoked:
            return 401, {}
        company = "company-b" if request.headers["authorization"].endswith("other") else "company-a"
        return 200, {"user_id": "same-user", "company_id": company}

    monkeypatch.setenv("THREADIFY_AUTH_MODE", "engine")
    engine.respond = verify
    auth = {"Authorization": "Bearer synthetic-session"}
    response = client.post("/sessions", headers=auth, json={"state": {"title": "Authentication smoke"}})
    assert response.status_code in (200, 201), response.text
    session_id = response.json()["id"]
    assert "synthetic-session" not in response.text
    assert client.get(f"/sessions/{session_id}", headers=auth).status_code == 200
    assert client.get(f"/sessions/{session_id}", headers={"Authorization": "Bearer synthetic-other"}).status_code == 404
    revoked = True
    assert client.get(f"/sessions/{session_id}", headers=auth).status_code == 401
    assert headers[0] == "Bearer synthetic-session"


def _iter_routes(routes):
    for route in routes:
        nested = getattr(route, "original_router", None)
        if nested is not None:
            yield from _iter_routes(getattr(nested, "routes", ()))
        else:
            yield route


def _live_store_from_client(client):
    """Unwrap the live ThreadifySessions instance owned by the smoke TestClient app."""
    for route in _iter_routes(client.app.routes):
        if getattr(route, "path", None) == "/sessions/{session_id}" and "DELETE" in getattr(route, "methods", ()):
            closure = route.endpoint.__closure__ or ()
            for cell in closure:
                obj = cell.cell_contents
                while obj is not None:
                    if hasattr(obj, "_checkpoint_store") and obj._checkpoint_store is not None:
                        return obj._checkpoint_store
                    obj = getattr(obj, "_driver", None) or getattr(obj, "_inner", None)
    raise AssertionError("Unable to locate live ThreadifySessions on smoke TestClient")


def test_cli_api_key_ephemeral_visibility_and_delete_purges_durability(
    client, application, monkeypatch, engine
):
    import asyncio
    import time
    from harnest._journal import prefix as journal_prefix
    from harnest._record_checkpoints import digest
    from harnest.checkpoint import CheckpointRecord, RunScope

    def verify(request):
        if request.headers.get("x-api-key") == "th_live_cli_smoke":
            return 200, {"user_id": "same-user", "company_id": "company-a"}
        if request.headers.get("authorization") == "Bearer browser-smoke-token":
            return 200, {"user_id": "same-user", "company_id": "company-a"}
        return 401, {}

    monkeypatch.setenv("THREADIFY_AUTH_MODE", "engine")
    engine.respond = verify

    cli_headers = {"X-API-Key": "th_live_cli_smoke"}
    browser_headers = {"Authorization": "Bearer browser-smoke-token"}

    # Dual auth headers are rejected
    dual = client.post(
        "/sessions",
        headers={**cli_headers, **browser_headers},
        json={"state": {}},
    )
    assert dual.status_code == 401
    assert dual.json() == {"detail": "A valid Threadify bearer token is required"}

    # Create a browser session and an ephemeral CLI session for the same user
    browser_res = client.post(
        "/sessions", headers=browser_headers, json={"state": {"title": "Dashboard chat"}}
    )
    assert browser_res.status_code in (200, 201), browser_res.text
    browser_sid = browser_res.json()["id"]

    cli_res = client.post(
        "/sessions",
        headers=cli_headers,
        json={"state": {"ephemeral": True, "source": "threadify-cli"}},
    )
    assert cli_res.status_code in (200, 201), cli_res.text
    cli_sid = cli_res.json()["id"]
    assert "th_live_cli_smoke" not in cli_res.text

    # Browser GET /sessions hides ephemeral CLI sessions; CLI GET /sessions sees it
    browser_list = client.get("/sessions", headers=browser_headers)
    assert browser_list.status_code == 200
    browser_ids = [s["id"] for s in browser_list.json()["sessions"]]
    assert browser_sid in browser_ids
    assert cli_sid not in browser_ids

    cli_list = client.get("/sessions", headers=cli_headers)
    assert cli_list.status_code == 200
    assert cli_sid in [s["id"] for s in cli_list.json()["sessions"]]

    # Seed durability checkpoints & journal entries on the live server's store for the CLI session
    store = _live_store_from_client(client)
    user_id = "company-a:same-user"
    app_id = application.name
    run_id = "smoke-cli-run-1"
    scope = RunScope(app_id, user_id, cli_sid, run_id)

    async def seed_durability():
        await store.begin_run(
            application_id=app_id,
            user_id=user_id,
            session_id=cli_sid,
            run_id=run_id,
            framework="adk",
        )
        await store.put(
            CheckpointRecord(
                run_id=run_id,
                checkpoint_id="cp-smoke",
                namespace="events",
                framework="adk",
                type_name="json",
                payload=b"local-source-code",
                metadata_type="json",
                metadata=b"{}",
                versions_type="json",
                versions=b"{}",
            ),
            scope=scope,
            expected_revision=None,
        )
        jpref = journal_prefix(app_id, user_id, cli_sid, run_id, task=False)
        await store.put_record("tool", jpref + digest("tool", "0"), {"result": "local-code"})

    asyncio.run(seed_durability())

    # DELETE /sessions/{id} deletes session AND purges durability state
    delete_res = client.delete(f"/sessions/{cli_sid}", headers=cli_headers)
    assert delete_res.status_code == 204
    assert client.get(f"/sessions/{cli_sid}", headers=cli_headers).status_code == 404

    async def check_purged():
        skey = digest(app_id, user_id, cli_sid)
        assert await store.get_record("run_state", skey) is None
        assert (await store.list_records("checkpoint", skey + "/", limit=20)).records == ()
        jpref = journal_prefix(app_id, user_id, cli_sid, run_id, task=False)
        assert (await store.list_records("tool", jpref, limit=20)).records == ()

    asyncio.run(check_purged())

    # Ephemeral CLI session auto-purges after idle TTL
    monkeypatch.setenv("THREADIFY_CLI_SESSION_TTL_SECONDS", "0.05")
    ttl_res = client.post(
        "/sessions",
        headers=cli_headers,
        json={"state": {"ephemeral": True, "source": "threadify-cli"}},
    )
    assert ttl_res.status_code in (200, 201), ttl_res.text
    ttl_sid = ttl_res.json()["id"]
    time.sleep(0.08)
    assert client.get(f"/sessions/{ttl_sid}", headers=cli_headers).status_code == 404

    # X-API-Key rejected in jwks mode
    monkeypatch.setenv("THREADIFY_AUTH_MODE", "jwks")
    jwks_res = client.get("/sessions", headers=cli_headers)
    assert jwks_res.status_code == 401
    assert jwks_res.json() == {"detail": "A valid Threadify bearer token is required"}

    # Clean up browser session
    monkeypatch.setenv("THREADIFY_AUTH_MODE", "engine")
    assert client.delete(f"/sessions/{browser_sid}", headers=browser_headers).status_code == 204


def _live_root_agent_from_client(client):
    """Unwrap the live ADK root agent owned by the smoke TestClient app."""
    for route in _iter_routes(client.app.routes):
        if getattr(route, "path", None) == "/sessions/{session_id}" and "DELETE" in getattr(route, "methods", ()):
            closure = route.endpoint.__closure__ or ()
            for cell in closure:
                obj = cell.cell_contents
                while obj is not None:
                    app_obj = getattr(obj, "application", None)
                    fw = getattr(app_obj, "framework_app", None)
                    if fw is not None and getattr(fw, "root_agent", None) is not None:
                        return fw.root_agent
                    obj = getattr(obj, "_driver", None) or getattr(obj, "_inner", None)
    raise AssertionError("Unable to locate live root_agent on smoke TestClient")


def test_parallel_client_and_server_tools_retain_credentials(
    client, monkeypatch, engine
):
    """Mixed parallel batches of client tools and GraphQL tools must not lose request credentials."""
    import json
    import time
    from google.adk.models.base_llm import BaseLlm
    from google.adk.models.llm_response import LlmResponse
    from google.genai import types

    graphql_calls = []

    def handle_engine(request):
        lower = {k.lower(): v for k, v in request.headers.items()}
        if request.path == "/v1/agent/identity":
            if lower.get("x-api-key") == "th_live_parallel_test":
                return 200, {"user_id": "same-user", "company_id": "company-a"}
            if lower.get("authorization") == "Bearer browser-parallel-token":
                return 200, {"user_id": "same-user", "company_id": "company-a"}
            return 401, {}
        if request.path == "/graphql":
            graphql_calls.append(lower)
            return 200, {
                "data": {
                    "rulebooks": {
                        "items": [{"id": "rb-1", "name": "checkout_sequence_demo"}],
                        "totalCount": 1,
                    }
                }
            }
        return 404, {}

    monkeypatch.setenv("THREADIFY_AUTH_MODE", "engine")
    engine.respond = handle_engine

    # 1. CLI multi-turn SSE + chained /client-tools/{id} with 2 parallel repo_read_file + list_rulebooks
    seen_cli_responses = []

    class CliMultiTurnBatchLlm(BaseLlm):
        model: str = "cli-parallel-batch-stub"

        async def generate_content_async(self, llm_request, stream=False):
            del stream
            responses = []
            for content in llm_request.contents or []:
                for part in content.parts or []:
                    if part.function_response is not None:
                        responses.append(
                            (part.function_response.name, part.function_response.response)
                        )
            names = [n for n, _ in responses]
            if not names:
                # Turn 1: list_skills + repo_list_files in parallel
                yield LlmResponse(
                    content=types.Content(
                        role="model",
                        parts=[
                            types.Part(
                                function_call=types.FunctionCall(
                                    name="repo_list_files", args={}
                                )
                            ),
                            types.Part(
                                function_call=types.FunctionCall(
                                    name="list_skills", args={}
                                )
                            ),
                        ],
                    ),
                    partial=False,
                    turn_complete=True,
                )
                return
            if "list_rulebooks" not in names:
                # Turn 2: two repo_read_file calls + list_rulebooks in parallel
                yield LlmResponse(
                    content=types.Content(
                        role="model",
                        parts=[
                            types.Part(
                                function_call=types.FunctionCall(
                                    name="repo_read_file", args={"path": "run.mjs"}
                                )
                            ),
                            types.Part(
                                function_call=types.FunctionCall(
                                    name="repo_read_file", args={"path": "rulebook.ts"}
                                )
                            ),
                            types.Part(
                                function_call=types.FunctionCall(
                                    name="list_rulebooks", args={}
                                )
                            ),
                        ],
                    ),
                    partial=False,
                    turn_complete=True,
                )
                return
            seen_cli_responses.extend(responses)
            yield LlmResponse(
                content=types.Content(
                    role="model",
                    parts=[types.Part(text="CLI inspection complete.")],
                ),
                partial=False,
                turn_complete=True,
            )

    live_root_agent = _live_root_agent_from_client(client)
    monkeypatch.setattr(live_root_agent, "model", CliMultiTurnBatchLlm())

    cli_headers = {"X-API-Key": "th_live_parallel_test"}
    sess = client.post(
        "/sessions",
        headers=cli_headers,
        json={"state": {"ephemeral": True, "source": "threadify-cli"}},
    )
    assert sess.status_code in (200, 201), sess.text
    cli_sid = sess.json()["id"]

    try:
        # Start via SSE (matches threadify-cli's real transport)
        r1 = client.post(
            "/responses",
            headers={**cli_headers, "Accept": "text/event-stream"},
            json={"sessionId": cli_sid, "input": "Compare code and rulebooks", "stream": True},
        )
        assert r1.status_code == 200, r1.text
        completed_payload = None
        for line in r1.text.splitlines():
            if line.startswith("data: "):
                frame = json.loads(line[6:])
                if frame.get("type") == "response.completed":
                    completed_payload = frame
        assert completed_payload is not None and completed_payload["status"] == "requires_action"
        action = completed_payload["requiredAction"]
        assert action["name"] == "repo_list_files"

        time.sleep(0.05)
        r2 = client.post(
            f"/client-tools/{action['id']}",
            headers=cli_headers,
            json={"output": {"files": ["run.mjs", "rulebook.ts"]}},
        )
        assert r2.status_code == 200, r2.text
        body2 = r2.json()
        assert body2["status"] == "requires_action", body2
        assert body2["requiredAction"]["name"] == "repo_read_file"

        # Simulate disk read latency between the two chained repo_read_file submissions.
        time.sleep(0.08)
        r3 = client.post(
            f"/client-tools/{body2['requiredAction']['id']}",
            headers=cli_headers,
            json={"output": {"path": "run.mjs", "content": "console.log('ok')"}},
        )
        assert r3.status_code == 200, r3.text
        body3 = r3.json()
        assert body3["status"] == "requires_action", body3
        assert body3["requiredAction"]["name"] == "repo_read_file"

        time.sleep(0.05)
        r4 = client.post(
            f"/client-tools/{body3['requiredAction']['id']}",
            headers=cli_headers,
            json={"output": {"path": "rulebook.ts", "content": "export default {};"}},
        )
        assert r4.status_code == 200, r4.text
        assert r4.json()["status"] == "completed"

        by_name = dict(seen_cli_responses)
        assert "list_rulebooks" in by_name, seen_cli_responses
        assert "errors" not in by_name["list_rulebooks"], by_name["list_rulebooks"]
        assert by_name["list_rulebooks"]["data"]["rulebooks"]["totalCount"] == 1
        assert len(graphql_calls) == 1
        assert graphql_calls[0].get("x-api-key") == "th_live_parallel_test"
        assert "authorization" not in graphql_calls[0]
    finally:
        client.delete(f"/sessions/{cli_sid}", headers=cli_headers)

    # 2. Browser surface: get_page_context + list_rulebooks in parallel also retains Bearer auth
    seen_browser_responses = []

    class BrowserBatchLlm(BaseLlm):
        model: str = "browser-parallel-batch-stub"

        async def generate_content_async(self, llm_request, stream=False):
            del stream
            responses = []
            for content in llm_request.contents or []:
                for part in content.parts or []:
                    if part.function_response is not None:
                        responses.append(
                            (part.function_response.name, part.function_response.response)
                        )
            if not responses:
                yield LlmResponse(
                    content=types.Content(
                        role="model",
                        parts=[
                            types.Part(
                                function_call=types.FunctionCall(
                                    name="get_page_context", args={}
                                )
                            ),
                            types.Part(
                                function_call=types.FunctionCall(
                                    name="list_rulebooks", args={}
                                )
                            ),
                        ],
                    ),
                    partial=False,
                    turn_complete=True,
                )
                return
            seen_browser_responses.extend(responses)
            yield LlmResponse(
                content=types.Content(
                    role="model",
                    parts=[types.Part(text="Browser inspection complete.")],
                ),
                partial=False,
                turn_complete=True,
            )

    monkeypatch.setattr(live_root_agent, "model", BrowserBatchLlm())
    browser_headers = {"Authorization": "Bearer browser-parallel-token"}
    b_sess = client.post("/sessions", headers=browser_headers, json={"state": {"title": "Web"}})
    assert b_sess.status_code in (200, 201), b_sess.text
    b_sid = b_sess.json()["id"]
    try:
        br1 = client.post(
            "/responses",
            headers=browser_headers,
            json={"sessionId": b_sid, "input": "Check page and rulebooks", "stream": False},
        )
        assert br1.status_code == 200, br1.text
        bbody1 = br1.json()
        assert bbody1["status"] == "requires_action", bbody1
        assert bbody1["requiredAction"]["name"] == "get_page_context"

        time.sleep(0.06)
        br2 = client.post(
            f"/client-tools/{bbody1['requiredAction']['id']}",
            headers=browser_headers,
            json={"output": {"route": "/rulebooks"}},
        )
        assert br2.status_code == 200, br2.text
        assert br2.json()["status"] == "completed"

        b_by_name = dict(seen_browser_responses)
        assert "list_rulebooks" in b_by_name
        assert "errors" not in b_by_name["list_rulebooks"], b_by_name["list_rulebooks"]
        assert len(graphql_calls) == 2
        assert graphql_calls[1].get("authorization") == "Bearer browser-parallel-token"
    finally:
        client.delete(f"/sessions/{b_sid}", headers=browser_headers)


def test_delete_session_while_parked_on_client_tool_cancels_immediately(
    client, application, monkeypatch, engine
):
    """Regression: Ctrl+C while waiting on an interactive client tool (like
    propose_code_change or ask_question) sends DELETE /sessions/{id} while the
    suspended run still holds the session lease. Delete must cancel the parked
    run and return 204 immediately instead of deadlocking on get_session()."""
    import time
    from google.adk.models.base_llm import BaseLlm
    from google.adk.models.llm_response import LlmResponse
    from google.genai import types

    def verify(request):
        if request.headers.get("x-api-key") == "th_sigint_parked_test":
            return 200, {
                "user_id": "u-parked",
                "company_id": "c-parked",
                "permissions": ["*"],
                "client_surface": "cli",
            }
        return 401, {}

    monkeypatch.setenv("THREADIFY_AUTH_MODE", "engine")
    engine.respond = verify

    class ParkedToolLlm(BaseLlm):
        model: str = "parked-test-llm"

        async def generate_content_async(self, llm_request, stream=False):
            yield LlmResponse(
                content=types.Content(
                    role="model",
                    parts=[
                        types.Part(
                            function_call=types.FunctionCall(
                                id="call-parked-1",
                                name="propose_code_change",
                                args={
                                    "summary": "Wrap step",
                                    "files": [{"path": "src/orders.ts", "edits": [{"old_text": "a", "new_text": "b"}]}],
                                },
                            )
                        )
                    ],
                ),
                partial=False,
                turn_complete=True,
            )

    live_root_agent = _live_root_agent_from_client(client)
    monkeypatch.setattr(live_root_agent, "model", ParkedToolLlm())

    cli_headers = {"X-API-Key": "th_sigint_parked_test"}
    created = client.post(
        "/sessions",
        headers=cli_headers,
        json={"state": {"source": "threadify-cli", "ephemeral": True}},
    )
    assert created.status_code in (200, 201), created.text
    sid = created.json()["id"]

    resp = client.post(
        "/responses",
        headers=cli_headers,
        json={"sessionId": sid, "input": "Instrument src/orders.ts", "stream": False},
    )
    assert resp.status_code == 200, resp.text
    body = resp.json()
    assert body["status"] == "requires_action", body
    assert body["requiredAction"]["name"] == "propose_code_change"

    t0 = time.monotonic()
    deleted = client.delete(f"/sessions/{sid}", headers=cli_headers)
    elapsed = time.monotonic() - t0
    assert deleted.status_code == 204, deleted.text
    assert elapsed < 2.0, f"DELETE took {elapsed:.2f}s while parked on client tool"
    assert client.get(f"/sessions/{sid}", headers=cli_headers).status_code == 404

    # Reusing the public session ID must not revive an unanswered action.
    recreated = client.post("/sessions", json={"id": sid, "state": {}}, headers=cli_headers)
    assert recreated.status_code == 201, recreated.text
    try:
        poll = client.get(f"/responses/{body['id']}", params={"sessionId": sid}, headers=cli_headers)
        assert poll.status_code == 404, poll.text
        late = client.post(
            f"/client-tools/{body['requiredAction']['id']}", json={"output": "late"}, headers=cli_headers
        )
        assert late.status_code == 404, late.text
    finally:
        client.delete(f"/sessions/{sid}", headers=cli_headers)
