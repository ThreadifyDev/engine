"""Run the six compiled process tools against the Engine protocol."""

import asyncio
from collections import Counter
import copy
from datetime import datetime, timedelta, timezone
import json
from uuid import uuid4

import pytest


@pytest.fixture
def workspace(process, caller, monkeypatch):
    """Only replace model responses. Scheduling, validation and HTTP run in Go."""
    process.prompts = []
    process.active = set()

    async def run(handle, name, prompt, instruction, integrations, timeout):
        payload = json.loads(prompt)
        assert timeout == 180
        process.prompts.append((name, payload))
        process.active.add(handle)
        await asyncio.sleep(0.01)
        if "passages" in payload:
            source = payload["passages"][0]["source"]
            reply = {"summary": "Reviewed", "questions": [], "gaps": [], "requirements": [
                {"text": "Verify the supplier", "sources": [source]}]}
        elif "reports" in payload:
            ids = [key for report in payload["reports"] for r in report["requirements"] for key in r["ids"]]
            if "sourceInventory" in payload:
                reply = copy.deepcopy(process.understanding)
                reply["requirements"][0].update(covers=ids, sources=["description"])
            else:
                reply = {"summary": "Combined", "questions": [], "gaps": [], "requirements": [
                    {"text": "Merged policy", "sources": ["description"], "ids": ids}]}
        elif "existingUnderstanding" in payload:
            reply = copy.deepcopy(process.understanding)
            reply["requirements"][0]["sources"] = ["user-correction"]
        elif "assignment" in payload:
            assert integrations == ("requestedChanges" not in payload)
            reply = {"source": "updated " + payload["assignment"]["name"], "summary": "Implemented", "notes": ""}
        else:
            reply = {"review": "Complete review"}
        return {"output": json.dumps(reply)}

    async def finish(handle):
        process.active.discard(handle)

    monkeypatch.setattr(caller.host, "run_specialist", run)
    monkeypatch.setattr(caller.host, "finish", finish)
    return process


def invoke(tools, workspace, name="analyze_process", **kwargs):
    result = asyncio.run(tools[name](design_id=workspace.id, **kwargs))
    assert not workspace.active
    assert all(r.headers["Authorization"] == "Bearer same-request-token" for r in workspace.engine.calls)
    return result


def test_analysis_specialists_resume_and_preserve_original_facts(tools, workspace):
    p = workspace.process
    p["documents"] = [{"id": "doc", "name": "Policy", "text": "x" * 11000, "warnings": ["OCR"]}]
    p["description"] = "y" * 2000
    first = invoke(tools, workspace)
    assert first["completed"] == 4 and first["total"] == 11
    assert all(payload["passages"][0]["source"] == "description" for _, payload in workspace.prompts)
    assert invoke(tools, workspace)["completed"] == 8
    assert invoke(tools, workspace)["completed"] == 10
    out = invoke(tools, workspace)
    assert out["status"] == "understanding_ready" and out["requirementCount"] == 2
    assert "Verify the supplier" not in json.dumps(out)
    assert len(set(name for name, _ in workspace.prompts)) == 11
    final = workspace.prompts[-1][1]
    assert final["sourceInventory"] == [{"id": "description", "name": "User explanation"}, {"id": "doc", "name": "Policy"}]
    assert final["sourceWarnings"] == [{"name": "Policy", "warnings": ["OCR"]}]
    assert {r["text"] for r in p["understanding"]["requirements"]} == {"Verify the supplier"}
    assert invoke(tools, workspace) == out
    assert workspace.started == 1
    p["description"] = "z" * 2000
    assert invoke(tools, workspace)["status"] == "in_progress"
    assert workspace.started == 2


def test_reanalysis_persists_manual_corrections_once(tools, workspace):
    u = workspace.understanding
    u["requirements"][0]["sources"] = ["user-defined", "user-correction"]
    workspace.approve()
    assert invoke(tools, workspace)["completed"] == 4
    assert workspace.edits[0][0] == 1
    assert workspace.process["description"].endswith("r1: Verify registration before activation")
    assert workspace.prompts[0][1]["passages"][0]["text"] == workspace.process["description"]
    assert invoke(tools, workspace)["status"] == "understanding_ready"
    assert invoke(tools, workspace, restart=True)["completed"] == 4
    assert workspace.started == 2
    assert len(workspace.edits) == 1


def test_approval_and_stale_revision_block_writes(tools, workspace):
    assert "confirm" in invoke(tools, workspace, "generate_process_resources")["message"]
    workspace.approve()
    assert "changed" in invoke(tools, workspace, "revise_process_design", expected_revision=2, instructions="Correct")["message"]
    assert not workspace.prompts and not workspace.edits and not workspace.started


@pytest.mark.parametrize("single", [True, False])
@pytest.mark.parametrize("interruption", ["completion", "validation"])
def test_generation_resumes_without_rewriting_completed_drafts(tools, workspace, single, interruption):
    if single:
        workspace.understanding["artifacts"] = workspace.understanding["artifacts"][1:2]
    workspace.approve()
    def generate():
        return invoke(tools, workspace, "generate_process_resources")

    n = 1 if single else 3
    first = generate()
    assert first["completed"] == n
    assert first["total"] == (2 if single else 7)
    assert len(workspace.candidate_checks) == n
    if not single:
        assert generate()["completed"] == 6
    workspace.lose_completion_response = interruption == "completion"
    workspace.lose_validation_response = interruption == "validation"
    assert generate()["status"] == "error"
    assert workspace.completed == 1
    result = generate()
    assert result["status"] == "resources_ready_for_review"
    assert result["review"] == "Complete review"
    assert all("validation" not in a and "repairAttempts" not in a for a in workspace.process["artifacts"])
    assert len(workspace.prompts) == first["total"]
    assert all(len(p["artifacts"]) == 1 for _, p in workspace.prompts if "artifacts" in p)
    assert len([r for r in workspace.engine.calls if r.path.endswith("/references")]) == 1
    assert not any("approve" in r.path or "apply" in r.path for r in workspace.engine.calls)


def test_competing_waves_do_not_replace_claims(tools, workspace):
    async def run():
        return await asyncio.gather(*(tools["analyze_process"](design_id=workspace.id) for _ in range(2)))

    invoke(tools, workspace)
    tasks = workspace.process["run"]["tasks"]
    for task in tasks[:3]:
        task.update(status="queued")
    tasks[3].update(status="running", claim=str(uuid4()),
                    leaseExpiresAt=(datetime.now(timezone.utc) + timedelta(minutes=3)).isoformat())
    workspace.prompts.clear()
    asyncio.run(run())
    assert len(Counter(name for name, _ in workspace.prompts)) == len(workspace.prompts) == 3
    assert invoke(tools, workspace)["status"] == "running_elsewhere"
    tasks[3]["leaseExpiresAt"] = "2000-01-01T00:00:00Z"
    assert invoke(tools, workspace)["completed"] == 4
    assert len(workspace.prompts) == 4
    writes = [r for r in workspace.engine.calls if r.method == "PATCH"]
    assert all(r.path.endswith("?progress=1") and r.body.get("claim") for r in writes)


def test_revision_is_scoped_and_preserves_other_sources(tools, workspace):
    workspace.approve()
    u = workspace.understanding
    u["requirements"].append({"id": "other", "text": "Private statement", "sources": ["description"]})
    workspace.process["artifacts"] = [dict(a, source="original", summary="old", notes="") for a in u["artifacts"]]
    result = invoke(tools, workspace, "revise_process_design", expected_revision=1, instructions="Adjust", artifact_id="verify")
    assert result["status"] == "revised" and result["revision"] == 2
    assert [a["source"] for a in workspace.process["artifacts"]] == ["original", "updated verify_supplier", "original"]
    assert "Private statement" not in json.dumps(workspace.prompts)
    result = invoke(tools, workspace, "revise_process_design", expected_revision=2, instructions="New policy")
    assert result["status"] == "revised"
    assert workspace.process["description"].endswith("New policy")
    assert workspace.process["understanding"]["requirements"][0]["sources"] == ["description"]


def test_read_bounds_intake_and_artifacts(tools, workspace):
    p = workspace.process
    p.update(description="a" * 20000 + "latest answer",
             documents=[{"name": "doc", "text": "private", "warnings": ["w" * 3000] * 12}],
             artifacts=[{"id": "a", "source": "private"}, {"id": "b", "source": "alternate"}])
    result = invoke(tools, workspace, "get_process_design")
    assert "intake" not in result and "private" not in json.dumps(result)
    assert len(result["documents"][0]["warnings"]["preview"]) == 10
    assert len(result["documents"][0]["warnings"]["preview"][0]) == 1000
    result = invoke(tools, workspace, "get_process_design", include_intake=True)
    assert result["intake"]["truncated"] and result["intake"]["excerpt"].endswith("latest answer")
    result = invoke(tools, workspace, "get_process_design", artifact_id="b")
    assert result["artifact"] == p["artifacts"][1]
    assert "private" not in json.dumps(result)


@pytest.mark.parametrize("status, matches, expected", [(200, 1, "created"), (404, 0, "not_saved"), (403, 0, "not_saved"),
                                                       (502, 1, "recovered"), (502, 0, "unknown"), (502, 2, "unknown"),
                                                       (200, 0, "unknown")])
def test_create_never_repeats_an_uncertain_write(tools, caller, status, matches, expected):
    draft = {"id": str(uuid4()), "revision": 1, "title": "Policy", "description": "exact explanation 🐝"}
    def respond(req):
        if req.method == "POST":
            return status, draft if status == 200 and matches else b"proxy failure"
        if req.path.endswith(draft["id"]):
            return 200, draft
        return 200, {"items": [draft] * matches}
    caller.respond = respond
    result = asyncio.run(tools["create_process_design"](title=draft["title"], description=draft["description"]))
    assert result.get("save_state", result["status"]) == expected
    assert all(r.headers["Authorization"] == "Bearer same-request-token" for r in caller.calls)
    assert [r.method for r in caller.calls].count("POST") == 1
    assert caller.calls[0].body["description"] == draft["description"]
    assert "exact explanation" not in json.dumps(result)
    if expected == "not_saved":
        assert len(caller.calls) == 1 and result["http_status"] == status


def test_process_list_filters_without_returning_private_fields(tools, caller):
    caller.respond = lambda req: (200, {"items": [{"id": str(uuid4()), "title": "POLICY", "description": "private"}] * 5})
    result = asyncio.run(tools["list_process_designs"](search=" policy ", limit=2))
    assert len(result["items"]) == 2 and result["more_matches"]
    assert "private" not in json.dumps(result)


def test_engine_cancellation_closes_all_specialists(application, tools, process, caller, monkeypatch):
    from harnest.context import activate_context, create_agent_context
    from harnest.lib import native

    started, closed = set(), set()

    class WaitingChild:
        def __init__(self, agent, request_timeout):
            self.session_id = agent.name

        async def start(self):
            return self

        async def run(self, prompt):
            started.add(self.session_id)
            if len(started) == 4:
                process.cancel_run()
            await asyncio.Event().wait()

        async def close(self):
            closed.add(self.session_id)

    monkeypatch.setattr(native, "SubAgent", WaitingChild)
    active = create_agent_context(
        framework=application.framework, agent_name="threadify_agent", invocation_id="cancel-process",
        user_id="user", session_id="session", metadata={}, resources={})

    async def run():
        with activate_context(active):
            return await asyncio.wait_for(tools["analyze_process"](design_id=process.id), timeout=10)

    result = asyncio.run(run())
    assert "cancelled" in result["message"]
    assert len(started) == 4 and started == closed
    assert process.progress_reads and not caller.host._running
