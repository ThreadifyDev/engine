"""Loopback Engine for the real compiled-unit and authentication protocols."""

from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
from threading import Thread
from types import SimpleNamespace

import pytest
from harnest import context
from harnest.credentials import Credential
from harnest.lib.native import HarnestHost


@pytest.fixture(scope="session")
def application(pytestconfig, agent):
    """Use the running agent's skill registry and subagent host in runtime tests."""
    for plugin in pytestconfig.pluginmanager.get_plugins():
        app = getattr(plugin, "compiled_application", None)
        if getattr(app, "target", None) is agent:
            return app
    pytest.fail("Run the agent tests with harnest test threadify-agent --smoke")


@pytest.fixture
def engine(monkeypatch):
    def default_respond(request):
        if request.path == "/mcp":
            return 200, {
                "jsonrpc": "2.0",
                "id": 1,
                "result": {"content": [{"type": "text", "text": json.dumps({"data": {}})}]},
            }
        return 200, {"data": {}}

    state = SimpleNamespace(calls=[], respond=default_respond)

    class Handler(BaseHTTPRequestHandler):
        def serve(self):
            data = self.rfile.read(int(self.headers.get("content-length", 0)))
            request = SimpleNamespace(method=self.command, path=self.path, headers=self.headers,
                                      body=json.loads(data) if data else None)
            state.calls.append(request)
            status, result = state.respond(request)
            body = result if isinstance(result, bytes) else json.dumps(result).encode()
            self.send_response(status)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

        do_GET = do_POST = do_PATCH = do_PUT = serve

        def log_message(self, *args):
            pass

    with ThreadingHTTPServer(("127.0.0.1", 0), Handler) as server:
        thread = Thread(target=server.serve_forever, args=(0.02,), daemon=True)
        thread.start()
        state.url = f"http://127.0.0.1:{server.server_port}"
        monkeypatch.setenv("THREADIFY_ENGINE_URL", state.url)
        monkeypatch.setenv("THREADIFY_MCP_URL", state.url + "/mcp")
        try:
            yield state
        finally:
            server.shutdown()
            thread.join()


@pytest.fixture
def caller(engine, monkeypatch):
    host = HarnestHost()

    async def resolve(audience, scopes):
        assert (audience, scopes) == ("threadify-mcp", ("mcp:call",))
        return Credential("Bearer same-request-token")

    monkeypatch.setitem(vars(context), "storage", {"threadify": host}.__getitem__)
    monkeypatch.setitem(vars(context), "credentials", SimpleNamespace(resolve=resolve))
    engine.host = host
    return engine
