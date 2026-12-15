"""Loopback Engine for the real compiled-unit and authentication protocols."""

import copy
from datetime import datetime, timedelta, timezone
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
from threading import Lock, Thread
from types import SimpleNamespace
from uuid import UUID, uuid4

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
    state = SimpleNamespace(calls=[], respond=lambda request: (200, {"data": {}}))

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
        monkeypatch.setenv("THREADIFY_GRAPHQL_URL", state.url + "/graphql")
        try:
            yield state
        finally:
            server.shutdown()
            thread.join()


@pytest.fixture
def caller(engine, monkeypatch):
    host = HarnestHost()

    async def resolve(audience, scopes):
        assert (audience, scopes) in (("threadify-graphql", ("graphql:query",)),
                                     ("threadify-process", ("process:design",)))
        return Credential("Bearer same-request-token")

    monkeypatch.setitem(vars(context), "storage", {"threadify": host}.__getitem__)
    monkeypatch.setitem(vars(context), "credentials", SimpleNamespace(resolve=resolve))
    engine.host = host
    return engine



class ProcessError(Exception):
    pass


class ProcessConflict(ProcessError):
    pass


def understanding():
    return {
        "summary": "Verify a supplier before activating it.",
        "process": "Operations verifies the supplier; failed checks require review.",
        "contracts": "supplier_id links every step. registration_verified records verified: boolean.",
        "requirements": [{"id": "r1", "text": "Verify registration before activation", "sources": ["description"]}],
        "artifacts": [
            {"id": "policy", "kind": "rulebook", "name": "supplier_verification", "area": "Operations", "purpose": "Gate activation", "requirementIds": ["r1"], "dependsOn": ["verify"]},
            {"id": "verify", "kind": "job", "name": "verify_supplier", "area": "Operations", "purpose": "Verify registration", "requirementIds": ["r1"], "dependsOn": []},
            {"id": "supplier", "kind": "profile", "name": "supplier", "area": "Operations", "purpose": "Track supplier identity", "requirementIds": ["r1"], "dependsOn": []},
        ], "questions": [], "gaps": [],
    }


class MemoryClient:
    """Engine double with atomic claims, revisions, immutable results, and durable commits."""
    def __init__(self):
        self.process = {"id": "11111111-1111-4111-8111-111111111111", "revision": 1,
                        "title": "Suppliers", "description": "Verify suppliers", "documents": [],
                        "artifacts": [], "receipts": []}
        self.started = 0
        self.completed = 0
        self.progress_reads = 0
        self.lose_completion_response = False
        self.lose_validation_response = False
        self.edits = []
        self.understanding = understanding()
        self.candidate_checks = []
        self.id = self.process["id"]

    def approve(self):
        self.process.update(understanding=self.understanding, approval={"hash": "accepted"})

    def get(self):
        return copy.deepcopy(self.process)

    def progress(self):
        self.progress_reads += 1
        run = copy.deepcopy(self.process.get("run"))
        if run:
            for task in run["tasks"]:
                task.pop("result", None)
        return {"id": self.id, "revision": self.process["revision"], "run": run}

    def start(self, revision, phase, tasks):
        if revision != self.process["revision"] or (self.process.get("run") or {}).get("status") == "running":
            raise ProcessConflict("Stale revision or active run")
        if phase == "generation" and not self.process.get("approval"):
            raise ProcessConflict("Confirm the understanding first")
        self.started += 1
        self.process["run"] = {"id": str(uuid4()), "phase": phase, "status": "running",
                               "tasks": [{**t, "status": "queued"} for t in tasks]}
        if phase == "analysis":
            self.process.pop("approval", None)
        else:
            self.process["run"]["approvalHash"] = self.process["approval"]["hash"]
        return self.get()

    def task(self, run_id, task_id, status, **extra):
        run = self.process["run"]
        if run["id"] != run_id or run["status"] != "running":
            raise ProcessConflict("Stale run")
        claim = extra.get("claim")
        try:
            UUID(claim)
        except (ValueError, TypeError, AttributeError):
            raise ProcessError("Task writes require a claim UUID") from None
        assert status in ("running", "completed", "failed")
        task = next(t for t in run["tasks"] if t["id"] == task_id)
        if task["status"] == "completed":
            if status == "completed" and claim == task.get("claim") and extra.get("result") == task.get("result"):
                return self.get()
            raise ProcessConflict("Completed task results cannot be replaced")
        expires = datetime.fromisoformat(task["leaseExpiresAt"].replace("Z", "+00:00")) if task.get("leaseExpiresAt") else datetime.min.replace(tzinfo=timezone.utc)
        active = task["status"] == "running" and expires > datetime.now(timezone.utc)
        if status == "running":
            if active and task.get("claim") != claim:
                raise ProcessConflict("This task is running in another invocation")
            task["leaseExpiresAt"] = (datetime.now(timezone.utc) + timedelta(minutes=5)).isoformat()
        elif not active or claim != task.get("claim"):
            raise ProcessConflict("Task claim expired or belongs to another invocation")
        if status == "completed":
            assert "result" in extra
            json.dumps(extra["result"], allow_nan=False)
        task.update(status=status, claim=claim)
        for field in ("result", "error"):
            task.pop(field, None)
            if field in extra:
                task[field] = copy.deepcopy(extra[field])
        return self.get()

    def complete(self, run_id, **result):
        if self.process["run"]["id"] != run_id or self.process["run"]["status"] != "running":
            raise ProcessConflict("Stale run")
        assert all(t["status"] == "completed" for t in self.process["run"]["tasks"])
        self.process.update(copy.deepcopy(result))
        if self.process["run"]["phase"] == "analysis":
            self.process.pop("approval", None)
            self.process["artifacts"] = []
        self.process["run"]["status"] = "completed"
        self.process["revision"] += 1
        self.completed += 1
        if self.lose_completion_response:
            self.lose_completion_response = False
            raise ProcessError("The Engine connection was interrupted. Retry to continue from saved process results.")
        return self.get()

    def edit(self, revision, **fields):
        if revision != self.process["revision"]:
            raise ProcessConflict("Stale revision")
        self.edits.append((revision, copy.deepcopy(fields)))
        if "description" in fields or "understanding" in fields:
            self.process.pop("approval", None)
            self.process.pop("understanding", None)
            self.process["artifacts"] = []
        self.cancel_run()
        self.process.update(copy.deepcopy(fields))
        self.process["revision"] += 1
        return self.get()

    def cancel_run(self):
        run = self.process.get("run")
        if run and run["status"] == "running":
            run["status"] = "cancelled"
            for task in run["tasks"]:
                if task["status"] != "completed":
                    task["status"] = "cancelled"

    def references(self):
        return {kind: "actual SDK " + kind for kind in ("rulebook", "job", "profile", "webhook")}

    def validate_candidate(self, revision, artifact):
        if revision != self.process["revision"]:
            raise ProcessConflict("Stale revision")
        self.candidate_checks.append(copy.deepcopy(artifact))
        return {"valid": True, "artifacts": [{"id": artifact["id"], "valid": True, "errors": []}]}

    def validate(self, revision):
        assert revision == self.process["revision"]
        if self.lose_validation_response:
            self.lose_validation_response = False
            raise ProcessError("The Engine connection was interrupted. Retry to continue from saved process results.")
        return {"valid": True, "artifacts": []}



@pytest.fixture
def process(engine, monkeypatch):
    """Exercise actual HTTP routes, atomic claims and durable task results."""
    client = MemoryClient()
    client.host = HarnestHost()
    client.engine = engine
    lock = Lock()
    base = "/v1/process-designs/" + client.id

    def dispatch(req):
        path = req.path.removeprefix(base)
        data = req.body or {}
        if req.path == "/v1/process-designs/references":
            return client.references()
        if req.path == "/v1/connectors/fused/openapi":
            return {"operations": ["verify_registration"]}
        if path == "/runs":
            return client.start(**data)
        if path == "/validate":
            return client.validate_candidate(**data) if "artifact" in data else client.validate(**data)
        if req.method == "PUT" and not path:
            return client.edit(**data)
        if req.method == "PATCH":
            assert path.endswith("?progress=1")
            _, runs, run, tasks, task = path.partition("?")[0].split("/")
            assert (runs, tasks) == ("runs", "tasks")
            return client.task(run, task, **data)
        if path.endswith("/complete"):
            return client.complete(path.split("/")[2], **data)
        if path == "?progress=1":
            return client.progress()
        assert req.method == "GET" and not path
        return client.get()

    def respond(req):
        with lock:
            try:
                return 200, dispatch(req)
            except ProcessConflict as exc:
                return 409, {"message": str(exc)}
            except ProcessError as exc:
                return 503, {"message": str(exc)}

    engine.respond = respond
    monkeypatch.setenv("THREADIFY_PROCESS_CONCURRENCY", "4")
    return client
