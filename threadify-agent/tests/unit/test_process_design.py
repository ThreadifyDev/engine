import asyncio
import copy
import json
from datetime import datetime, timedelta, timezone
from types import SimpleNamespace
from uuid import UUID, uuid4

import httpx
import pytest

from harnest.lib import process_design as design
from harnest.lib.process_client import ProcessConflict, ProcessError, ProcessClient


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


def test_generated_overview_is_bounded_without_rejecting_legacy_or_losing_details():
    value = understanding()
    value["summary"] = "A long saved overview. " * 40
    before = copy.deepcopy(value)
    assert design.validate_understanding(value) == before
    with pytest.raises(ProcessError, match="Overview summary must fit 600 characters"):
        design.generated_understanding(value)
    assert value == before

    value["summary"] = "- **Goal:** Activate verified suppliers.\n- **Flow:** Operations checks registration.\n- **Exception:** Failed checks need review."
    assert design.generated_understanding(value) == value
    assert {k: v for k, v in value.items() if k != "summary"} == {k: v for k, v in before.items() if k != "summary"}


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
        self.candidate_checks = []
        self.id = self.process["id"]

    async def get(self):
        return copy.deepcopy(self.process)

    async def progress(self):
        self.progress_reads += 1
        run = copy.deepcopy(self.process.get("run"))
        if run:
            for task in run["tasks"]:
                task.pop("result", None)
        return {"id": self.id, "revision": self.process["revision"], "run": run}

    async def start(self, revision, phase, tasks):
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
        return await self.get()

    async def task(self, run_id, task_id, status, **extra):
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
                return await self.get()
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
        return await self.get()

    async def complete(self, run_id, **result):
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
        return await self.get()

    async def edit(self, revision, **fields):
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
        return await self.get()

    def cancel_run(self):
        run = self.process.get("run")
        if run and run["status"] == "running":
            run["status"] = "cancelled"
            for task in run["tasks"]:
                if task["status"] != "completed":
                    task["status"] = "cancelled"

    async def references(self):
        return {kind: "actual SDK " + kind for kind in ("rulebook", "job", "profile", "webhook")}

    async def validate_candidate(self, revision, artifact):
        if revision != self.process["revision"]:
            raise ProcessConflict("Stale revision")
        self.candidate_checks.append(copy.deepcopy(artifact))
        return {"valid": True, "artifacts": [{"id": artifact["id"], "valid": True, "errors": []}]}

    async def validate(self, revision):
        assert revision == self.process["revision"]
        if self.lose_validation_response:
            self.lose_validation_response = False
            raise ProcessError("The Engine connection was interrupted. Retry to continue from saved process results.")
        return {"valid": True, "artifacts": []}


def test_large_analysis_covers_all_content_with_bounded_parallel_inputs():
    body = "\n".join(f"policy-{i}: " + "x" * 200 for i in range(500))
    work = design.analysis_work({"description": body, "documents": []})
    leaves = [w for w in work if w.role == "analysis"]
    assert len(leaves) > 4
    assert any(w.role == "synthesis" for w in work)
    covered = {specialty: set() for specialty in design.ANALYSIS_SPECIALTIES}
    for item in leaves:
        assert sum(len(p["text"]) for p in item.passages) <= design.CHUNK_SIZE
        for part in item.passages:
            covered[item.specialty].update(range(part["offset"], part["offset"] + len(part["text"])))
    assert all(offsets == set(range(len(body))) for offsets in covered.values())
    done = set()
    for item in work:
        assert set(item.dependencies).issubset(done)
        done.add(item.id)


def test_paragraph_documents_are_packed_and_source_locations_preserved():
    sections = [{"label": f"paragraph-{i}", "text": "A short business policy."} for i in range(300)]
    work = design.analysis_work({"description": "", "documents": [{"id": "doc1", "name": "SOP.docx", "sections": sections}]})
    leaves = [w for w in work if w.role == "analysis"]
    assert len(leaves) == len(design.ANALYSIS_SPECIALTIES)
    assert {p["source"] for w in leaves for p in w.passages} == {"doc1:" + s["label"] for s in sections}


def test_analysis_rejects_excess_scope_without_silently_truncating(monkeypatch):
    monkeypatch.setattr(design, "MAX_ANALYSIS_CHUNKS", 2)
    with pytest.raises(ProcessError, match="no content has been omitted"):
        design.analysis_work({"description": "x" * 100_000, "documents": []})


def test_specialty_plan_fits_document_limit_and_rejects_excess_tasks():
    documents = [{"id": f"doc{i}", "name": f"Policy {i}", "text": "x" * 10_000} for i in range(64)]
    work = design.analysis_work({"description": "", "documents": documents})
    assert len(work) <= design.MAX_ANALYSIS_TASKS
    for specialty in design.ANALYSIS_SPECIALTIES:
        leaves = [w for w in work if w.specialty == specialty]
        assert len(leaves) == 64
        assert {p["source"] for w in leaves for p in w.passages} == {f"doc{i}:text" for i in range(64)}
    with pytest.raises(ProcessError, match="512 specialist tasks.*no content has been omitted"):
        design.analysis_work({"description": "x" * 1_200_000})


def test_specialty_analysis_is_parallel_scoped_and_resumable(monkeypatch):
    async def scenario():
        client = MemoryClient()
        # Two bounded source sections produce two independent analysts per lens.
        client.process["documents"] = [
            {"id": "finance", "name": "Finance.md", "text": "Approval policy. " * 600},
            {"id": "operations", "name": "Operations.md", "text": "Review procedure. " * 500},
        ]
        planned = design.analysis_work(client.process)
        assert all(sum(w.specialty == specialty for w in planned) == 2 for specialty in design.ANALYSIS_SPECIALTIES)
        calls, instructions, in_flight = [], {}, set()
        first_wave_entered = asyncio.Event()
        async def fake(role, instruction, payload, validate, tools=(), check=None):
            calls.append(role)
            if role.startswith("analysis_"):
                specialty = role.split("_")[1]
                label, focus = design.ANALYSIS_SPECIALTIES[specialty]
                assert f"Your specialty is {label}" in instruction
                assert focus in instruction
                assert sum(len(p["text"]) for p in payload["passages"]) <= design.CHUNK_SIZE
                instructions[specialty] = instruction
                if len(calls) <= 3:
                    in_flight.add(role)
                    if len(in_flight) == 3:
                        first_wave_entered.set()
                    await asyncio.wait_for(first_wave_entered.wait(), 1)
            return _analysis_response(role, payload, validate)
        monkeypatch.setattr(design, "specialist", fake)
        monkeypatch.setenv("THREADIFY_PROCESS_CONCURRENCY", "3")
        first = await design.analyze(client)
        assert first["completed"] == 3
        assert len(in_flight) == 3
        assert first["status"] == "in_progress"
        await finish_analysis(client)
        assert len(calls) == len(set(calls)) == len(client.process["run"]["tasks"])
        assert set(instructions) == set(design.ANALYSIS_SPECIALTIES)
        assert len(set(instructions.values())) == 4
        assert client.started == client.completed == 1
        assert all(t["result"].get("specialty") for t in client.process["run"]["tasks"] if t["role"] == "analysis")
        assert client.process["receipts"] == []
    asyncio.run(scenario())


@pytest.mark.parametrize("completed", [False, True])
def test_legacy_analysis_resumes_original_plan_until_explicit_reanalysis(monkeypatch, completed):
    async def scenario():
        client = MemoryClient()
        legacy = design.analysis_work(client.process, specialties=False)
        leaf = legacy[0]
        await client.start(1, "analysis", [w.task() for w in legacy])
        result = {"summary": "Saved analysis", "requirements": [
            {"text": "Verify suppliers", "sources": ["description"], "ids": [f"req_{leaf.id}_0"]}], "questions": [], "gaps": []}
        client.process["run"]["tasks"][0].update(status="completed", result=result)
        calls = []
        async def fake(role, instruction, payload, validate, tools=(), check=None):
            calls.append(role)
            return _analysis_response(role, payload, validate)
        monkeypatch.setattr(design, "specialist", fake)
        if completed:
            client.process.update(understanding=understanding())
            client.process["run"]["status"] = "completed"
        assert (await design.analyze(client))["status"] == "understanding_ready"
        assert calls == ([] if completed else ["understanding"])
        assert {t["id"] for t in client.process["run"]["tasks"]} == {w.id for w in legacy}
        calls.clear()
        await finish_analysis(client, restart=True)
        assert {w.id for w in design.analysis_work(client.process)} == {t["id"] for t in client.process["run"]["tasks"]}
        assert leaf.id not in calls
        assert all(any(role.startswith(f"analysis_{specialty}_") for role in calls) for specialty in design.ANALYSIS_SPECIALTIES)
    asyncio.run(scenario())


def test_invalid_provenance_and_dependency_cycles_are_rejected():
    finding = {"summary": "A policy", "requirements": [{"text": "Verify", "sources": ["invented-page"]}], "questions": [], "gaps": []}
    with pytest.raises(ProcessError, match="unknown or missing source"):
        design.validate_finding(finding, {"description"})
    value = understanding()
    value["artifacts"][1]["dependsOn"] = ["policy"]
    with pytest.raises(ProcessError, match="cycle"):
        design.validate_understanding(value)
    with pytest.raises(ProcessError, match="JSON"):
        design.object_reply('Here is your code: {"source": "malicious"}')


def test_generation_requires_user_approval_before_any_specialist(monkeypatch):
    client = MemoryClient()
    client.process["understanding"] = understanding()
    async def unexpected(*args, **kwargs):
        pytest.fail("No specialist may start before understanding approval")
    monkeypatch.setattr(design, "specialist", unexpected)
    with pytest.raises(ProcessError, match="confirm"):
        asyncio.run(design.generate(client))
    assert client.started == 0


def test_coverage_gap_is_stable_and_removed_when_requirement_is_assigned():
    value = understanding()
    value["requirements"].append({"id": "r2", "text": "Record human review", "sources": ["description"]})
    value["gaps"] = ["Configure the verification provider."]
    once = design.validate_understanding(value)
    assert design.validate_understanding(once) == once
    assert len(once["gaps"]) == 2
    once["artifacts"][0]["requirementIds"].append("r2")
    assert design.validate_understanding(once)["gaps"] == value["gaps"]


def test_progress_continues_ready_work_while_another_invocation_holds_a_claim():
    client = MemoryClient()
    work = [design.Work("slow", "job", "Slow author"),
            design.Work("done", "profile", "Completed author"),
            design.Work("review", "review_artifact", "Ready review", ("done",)),
            design.Work("blocked", "review_artifact", "Blocked review", ("slow",))]
    client.process["run"] = {"tasks": [
        {"id": "slow", "status": "running", "leaseExpiresAt": (datetime.now(timezone.utc) + timedelta(minutes=5)).isoformat()},
        {"id": "done", "status": "completed"},
        {"id": "review", "status": "queued"},
        {"id": "blocked", "status": "queued"},
    ]}
    result = design.progress(client.process, "generate_process_resources", work)
    assert result["status"] == "in_progress"
    assert "Call generate_process_resources" in result["next"]
    client.process["run"]["tasks"][2]["status"] = "completed"
    assert design.progress(client.process, "generate_process_resources", work)["status"] == "running_elsewhere"
    client.process["run"]["tasks"][0]["leaseExpiresAt"] = (datetime.now(timezone.utc) - timedelta(seconds=1)).isoformat()
    assert design.progress(client.process, "generate_process_resources", work)["status"] == "in_progress"


def test_synthesis_receives_complete_source_inventory(monkeypatch):
    async def scenario():
        client = MemoryClient()
        client.process["documents"] = [
            {"id": "operations", "name": "Operations.md", "text": "Verify suppliers."},
            {"id": "finance", "name": "Finance.md", "text": "Require human finance approval."},
        ]
        async def fake(role, instruction, payload, validate, tools=(), check=None):
            if role == "understanding":
                assert payload["sourceInventory"] == [
                    {"id": "description", "name": "User explanation"},
                    {"id": "operations", "name": "Operations.md"},
                    {"id": "finance", "name": "Finance.md"},
                ]
            return _analysis_response(role, payload, validate)
        monkeypatch.setattr(design, "specialist", fake)
        for _ in range(3):
            result = await design.analyze(client)
            if result["status"] == "understanding_ready":
                break
        assert result["status"] == "understanding_ready"
    asyncio.run(scenario())


def test_generation_runs_authors_concurrently_and_resumes_without_repeating(monkeypatch):
    async def scenario():
        client = MemoryClient()
        client.process.update(understanding=understanding(), approval={"hash": "approved"})
        client.process["rejectedSpeculation"] = "Activate everyone without verification"
        entered = []
        all_entered = asyncio.Event()
        async def fake(role, instruction, payload, validate, tools=(), check=None):
            if role.startswith("artifact_"):
                entered.append(role)
                assert "rejectedSpeculation" not in json.dumps(payload)
                assert payload["approvedUnderstanding"]["contracts"] == understanding()["contracts"]
                assert payload["sdk"].startswith("actual SDK")
                if len(entered) == 3:
                    all_entered.set()
                # A sequential implementation deadlocks here and fails the test.
                await asyncio.wait_for(all_entered.wait(), 1)
                result = validate({"source": "export default {}", "summary": "Checks supplier registration before activation. Provider setup remains required.", "notes": "Draft only"})
                assert check is not None
                return {**result, "validation": await check(result), "repairAttempts": 0}
            assert set(entered) == {design.artifact_task_id(id) for id in ("policy", "verify", "supplier")}
            return validate({"review": "Provider binding must be configured."})
        monkeypatch.setattr(design, "specialist", fake)
        monkeypatch.setenv("THREADIFY_PROCESS_CONCURRENCY", "3")
        first = await design.generate(client)
        assert first["status"] == "in_progress"
        assert first["completed"] == 3
        second = await design.generate(client)
        assert second["status"] == "in_progress"
        third = await design.generate(client)
        assert third["status"] == "resources_ready_for_review"
        assert client.started == 1
        assert len(entered) == 3
        assert {a["id"] for a in client.candidate_checks} == {"policy", "verify", "supplier"}
        assert len(client.process["artifacts"]) == 3
        assert client.process["receipts"] == []
    asyncio.run(scenario())


def test_source_analysis_continues_from_completed_tasks(monkeypatch):
    async def scenario():
        client = MemoryClient()
        calls = []
        leaves = [w for w in design.analysis_work(client.process) if w.role == "analysis"]
        async def fake(role, instruction, payload, validate, tools=(), check=None):
            calls.append(role)
            return _analysis_response(role, payload, validate)
        monkeypatch.setattr(design, "specialist", fake)
        assert (await design.analyze(client))["status"] == "in_progress"
        assert (await finish_analysis(client))["status"] == "understanding_ready"
        assert calls == [leaf.id for leaf in leaves] + ["understanding"]
        assert "approval" not in client.process
        assert client.process["artifacts"] == []
    asyncio.run(scenario())


def test_cancelled_wave_closes_all_children(monkeypatch):
    async def scenario():
        client = MemoryClient()
        work = [design.Work(str(i), "analysis", str(i)) for i in range(3)]
        process = await client.start(1, "analysis", [w.task() for w in work])
        started, closed = [], []
        all_started = asyncio.Event()
        async def execute(item, results):
            started.append(item.id)
            if len(started) == 3:
                all_started.set()
            try:
                await asyncio.Event().wait()
            finally:
                closed.append(item.id)
        monkeypatch.setenv("THREADIFY_PROCESS_CONCURRENCY", "3")
        parent = asyncio.create_task(design._wave(client, process, work, execute))
        await asyncio.wait_for(all_started.wait(), 1)
        parent.cancel()
        with pytest.raises(asyncio.CancelledError):
            await parent
        assert set(closed) == set(started)
        assert not any(t["status"] == "completed" for t in client.process["run"]["tasks"])
    asyncio.run(scenario())


def test_each_source_is_reviewed_individually_before_group_synthesis():
    u = understanding()
    u["artifacts"] += [{**u["artifacts"][0], "id": "extra1"}, {**u["artifacts"][0], "id": "extra2"}]
    tasks = design.generation_work(u)
    reviews = [w for w in tasks if w.role == "review_artifact"]
    assert len(reviews) == 5
    assert all(len(w.dependencies) == 1 for w in reviews)
    assert all(id.startswith("artifact_") for w in reviews for id in w.dependencies)
    assert tasks[-1].id == "review_process"


def test_process_client_exposes_no_approval_or_apply_method():
    client = ProcessClient("11111111-1111-4111-8111-111111111111")
    assert not hasattr(client, "approve")
    assert not hasattr(client, "apply")
    with pytest.raises(ProcessError):
        ProcessClient("../approve")


def test_synthesis_cannot_drop_leaf_policies_and_final_catalog_keeps_original_text():
    catalog = {"leaf1": {"text": "Reject expired registrations", "sources": ["description"]},
               "leaf2": {"text": "Escalate inconclusive checks to Operations", "sources": ["description"]}}
    summarized = {"summary": "Verify suppliers", "requirements": [{"text": "Verify registration", "sources": ["description"], "ids": ["leaf1"]}], "questions": [], "gaps": []}
    with pytest.raises(ProcessError, match="omitted"):
        design.validate_finding(summarized, {"description"}, set(catalog))
    value = understanding()
    value["requirements"][0]["covers"] = ["leaf1", "leaf2"]
    result = design.final_understanding(value, {"description"}, catalog)
    assert result["requirements"] == [{"id": id, **req} for id, req in catalog.items()]
    assert result["artifacts"][0]["requirementIds"] == ["leaf1", "leaf2"]
    assert len(design.artifact_task_id("a" * 100)) <= 100


def test_specialty_duplicates_merge_but_conflicts_and_distinct_sources_survive():
    catalog = {"policy": {"text": "Require Finance approval", "sources": ["description"]},
               "operation": {"text": "Require Finance approval", "sources": ["description"]},
               "exception": {"text": "Activate without Finance approval", "sources": ["description"]},
               "other_source": {"text": "Require Finance approval", "sources": ["finance:text"]}}
    value = understanding()
    value["requirements"][0]["covers"] = list(catalog)
    result = design.final_understanding(value, {"description", "finance:text"}, catalog)
    assert [r["id"] for r in result["requirements"]] == ["policy", "exception", "other_source"]
    assert all(a["requirementIds"] == ["policy", "exception", "other_source"] for a in result["artifacts"])
    value["requirements"][0]["covers"].remove("operation")
    with pytest.raises(ProcessError, match="omitted original policies"):
        design.final_understanding(value, {"description", "finance:text"}, catalog)


def test_active_task_claim_is_not_dispatched_again():
    async def scenario():
        client = MemoryClient()
        work = [design.Work("one", "analysis", "One")]
        process = await client.start(1, "analysis", [w.task() for w in work])
        await client.task(process["run"]["id"], "one", "running", claim=str(uuid4()))
        async def execute(*args):
            pytest.fail("An actively claimed task must not be run twice")
        result = await design._wave(client, await client.get(), work, execute)
        assert design.progress(result, "analyze_process")["status"] == "running_elsewhere"
    asyncio.run(scenario())


def test_process_transport_is_caller_scoped_and_errors_are_resumable(monkeypatch):
    from harnest.lib import process_client
    seen = []
    class Credentials:
        async def resolve(self, audience, scopes):
            assert audience == "threadify-process"
            assert scopes == ("process:design",)
            return SimpleNamespace(reveal=lambda: "Bearer test-caller")
    def handler(request):
        seen.append(request)
        assert request.headers["authorization"] == "Bearer test-caller"
        assert "cookie" not in request.headers
        raise httpx.ConnectError("internal sensitive transport details", request=request)
    original = httpx.AsyncClient
    monkeypatch.setattr(process_client, "context", SimpleNamespace(credentials=Credentials()))
    monkeypatch.setattr(process_client, "engine_url", lambda: "http://engine.test")
    monkeypatch.setattr(process_client.httpx, "AsyncClient", lambda **kw: original(transport=httpx.MockTransport(handler), **kw))
    with pytest.raises(ProcessError, match="Retry to continue") as error:
        asyncio.run(ProcessClient("11111111-1111-4111-8111-111111111111").get())
    assert "sensitive" not in str(error.value)
    assert len(seen) == 1


def _analysis_response(role, payload, validate, requirement="Verify before activation"):
    if role == "understanding":
        value = understanding()
        value["requirements"][0]["covers"] = [id for report in payload["reports"]
                                               for finding in report["requirements"] for id in finding["ids"]]
        value["requirements"][0]["sources"] = sorted({source for report in payload["reports"]
                                                     for finding in report["requirements"] for source in finding["sources"]})
        return validate(value)
    if role.startswith("synthesis_"):
        return validate({"summary": "Combined findings", "requirements": [
            {"text": requirement, "sources": sorted({source for report in payload["reports"] for finding in report["requirements"] for source in finding["sources"]}),
             "ids": [id for report in payload["reports"] for finding in report["requirements"] for id in finding["ids"]]}],
            "questions": [], "gaps": []})
    return validate({"summary": "Verify suppliers", "requirements": [
        {"text": requirement, "sources": [payload["passages"][0]["source"]]}], "questions": [], "gaps": []})


async def finish_analysis(client, *, restart=False):
    for i in range(100):
        result = await design.analyze(client, restart=restart and i == 0)
        if result["status"] == "understanding_ready":
            return result
        assert result["status"] == "in_progress", result
    pytest.fail("Analysis did not finish within its bounded task plan")


@pytest.mark.parametrize("phase,lost_response", [("analysis", "completion"),
                                                 ("generation", "completion"),
                                                 ("generation", "validation")])
def test_lost_finalization_response_resumes_saved_result_without_repeating_specialists(monkeypatch, phase, lost_response):
    async def scenario():
        client = MemoryClient()
        if phase == "generation":
            client.process.update(understanding=understanding(), approval={"hash": "approved"})
        setattr(client, f"lose_{lost_response}_response", True)
        calls = []

        async def fake(role, instruction, payload, validate, tools=(), check=None):
            calls.append(role)
            if phase == "analysis":
                return _analysis_response(role, payload, validate)
            return validate({"source": "export default {}", "summary": "Checks supplier registration before activation. Provider setup remains required.", "notes": "Draft only"} if role.startswith("artifact_")
                            else {"review": "Compilation does not prove business behavior."})

        monkeypatch.setattr(design, "specialist", fake)
        operation = design.analyze if phase == "analysis" else design.generate
        with pytest.raises(ProcessError, match="Retry to continue"):
            for _ in range(10):
                await operation(client)
            pytest.fail("The simulated committed response was not lost")
        assert client.process["run"]["status"] == "completed"
        saved = copy.deepcopy(client.process)
        original_calls = list(calls)
        result = await operation(client)
        assert result["status"] == ("understanding_ready" if phase == "analysis" else "resources_ready_for_review")
        assert client.started == 1
        assert client.completed == 1
        assert calls == original_calls
        assert client.process == saved
    asyncio.run(scenario())


def test_analysis_task_identity_changes_with_same_length_source_edits():
    initial = {"description": "Verify active registrations", "documents": []}
    changed = {"description": "Verify lapsed registrations", "documents": []}
    assert len(initial["description"]) == len(changed["description"])
    initial_tasks = [w.id for w in design.analysis_work(initial) if w.role == "analysis"]
    assert initial_tasks == [w.id for w in design.analysis_work(copy.deepcopy(initial)) if w.role == "analysis"]
    assert initial_tasks != [w.id for w in design.analysis_work(changed) if w.role == "analysis"]


def test_completed_analysis_requires_explicit_restart_and_source_changes_start_fresh(monkeypatch):
    async def scenario():
        client = MemoryClient()

        async def fake(role, instruction, payload, validate, tools=(), check=None):
            return _analysis_response(role, payload, validate)

        monkeypatch.setattr(design, "specialist", fake)
        assert (await finish_analysis(client))["status"] == "understanding_ready"
        await design.analyze(client)
        assert client.started == 1
        assert (await design.analyze(client, restart=True))["status"] == "in_progress"
        assert client.started == 2
        await finish_analysis(client)
        before = {task["id"] for task in client.process["run"]["tasks"]}
        await client.edit(client.process["revision"], description="Reject expired registrations")
        assert (await design.analyze(client))["status"] == "in_progress"
        assert client.started == 3
        assert before != {task["id"] for task in client.process["run"]["tasks"]}
    asyncio.run(scenario())


def test_racing_waves_acquire_each_task_once(monkeypatch):
    async def scenario():
        both_snapshots_ready = asyncio.Event()

        class RacingClient(MemoryClient):
            def __init__(self):
                super().__init__()
                self.claim_attempts = 0

            async def task(self, run_id, task_id, status, **extra):
                if status == "running":
                    self.claim_attempts += 1
                    if self.claim_attempts == 4:
                        both_snapshots_ready.set()
                    await both_snapshots_ready.wait()
                return await super().task(run_id, task_id, status, **extra)

        client = RacingClient()
        work = [design.Work(id, "analysis", id) for id in ("one", "two")]
        snapshot = await client.start(1, "analysis", [w.task() for w in work])
        executed = []

        async def execute(item, results):
            executed.append(item.id)
            return {"finding": item.id}

        monkeypatch.setenv("THREADIFY_PROCESS_CONCURRENCY", "2")
        await asyncio.wait_for(asyncio.gather(
            design._wave(client, copy.deepcopy(snapshot), work, execute),
            design._wave(client, copy.deepcopy(snapshot), work, execute)), 2)
        assert client.claim_attempts == 4
        assert sorted(executed) == ["one", "two"]
        assert all(t["status"] == "completed" for t in client.process["run"]["tasks"])
    asyncio.run(scenario())


def test_losing_one_claim_does_not_cancel_other_owned_tasks(monkeypatch):
    async def scenario():
        client = MemoryClient()
        work = [design.Work(id, "analysis", id) for id in ("elsewhere", "ours")]
        stale_snapshot = await client.start(1, "analysis", [w.task() for w in work])
        await client.task(stale_snapshot["run"]["id"], "elsewhere", "running", claim=str(uuid4()))
        executed = []

        async def execute(item, results):
            executed.append(item.id)
            return {"finding": item.id}

        monkeypatch.setenv("THREADIFY_PROCESS_CONCURRENCY", "2")
        result = await design._wave(client, stale_snapshot, work, execute)
        assert executed == ["ours"]
        assert {t["id"]: t["status"] for t in result["run"]["tasks"]} == {"elsewhere": "running", "ours": "completed"}
        assert design.progress(result, "analyze_process")["status"] == "running_elsewhere"
    asyncio.run(scenario())


def test_expired_claim_is_resumed_and_old_owner_cannot_replace_result():
    async def scenario():
        client = MemoryClient()
        work = [design.Work("one", "analysis", "One")]
        process = await client.start(1, "analysis", [w.task() for w in work])
        old_claim = str(uuid4())
        await client.task(process["run"]["id"], "one", "running", claim=old_claim)
        client.process["run"]["tasks"][0]["leaseExpiresAt"] = (datetime.now(timezone.utc) - timedelta(seconds=1)).isoformat()

        async def execute(item, results):
            return {"finding": "resumed"}

        result = await design._wave(client, await client.get(), work, execute)
        task = result["run"]["tasks"][0]
        assert task["status"] == "completed"
        assert task["claim"] != old_claim
        with pytest.raises(ProcessConflict):
            await client.task(process["run"]["id"], "one", "completed", claim=old_claim, result={"finding": "late"})
        assert client.process["run"]["tasks"][0]["result"] == {"finding": "resumed"}
    asyncio.run(scenario())


def test_engine_cancellation_monitor_closes_children_and_uses_bounded_progress(monkeypatch):
    async def scenario():
        client = MemoryClient()
        work = [design.Work(str(i), "analysis", str(i)) for i in range(2)]
        snapshot = await client.start(1, "analysis", [w.task() for w in work])
        started, closed = [], []
        all_started, poll_now = asyncio.Event(), asyncio.Event()

        async def poll_delay(_seconds):
            await poll_now.wait()

        # Preserve asyncio's other behavior while making the poll point deterministic.
        monkeypatch.setattr(design, "asyncio", SimpleNamespace(**{**vars(asyncio), "sleep": poll_delay}))

        async def execute(item, results):
            started.append(item.id)
            if len(started) == 2:
                all_started.set()
            try:
                await asyncio.Event().wait()
            finally:
                closed.append(item.id)

        monkeypatch.setenv("THREADIFY_PROCESS_CONCURRENCY", "2")
        wave = asyncio.create_task(design._wave(client, snapshot, work, execute))
        await asyncio.wait_for(all_started.wait(), 1)
        client.cancel_run()
        poll_now.set()
        with pytest.raises(ProcessError, match="cancelled|superseded"):
            await asyncio.wait_for(wave, 1)
        assert client.progress_reads > 0
        assert sorted(closed) == sorted(started) == ["0", "1"]
        assert all(t["status"] == "cancelled" for t in client.process["run"]["tasks"])
        assert not any("result" in t for t in client.process["run"]["tasks"])
    asyncio.run(scenario())


def _implementation(tool):
    while hasattr(tool, "__wrapped__"):
        tool = tool.__wrapped__
    return tool


def test_slow_wave_renews_only_its_own_claim(monkeypatch):
    async def scenario():
        client = MemoryClient()
        work = [design.Work('owned', 'analysis', 'Owned'), design.Work('elsewhere', 'analysis', 'Elsewhere')]
        await client.start(1, 'analysis', [w.task() for w in work])
        run_id = client.process['run']['id']
        await client.task(run_id, 'elsewhere', 'running', claim=str(uuid4()))
        other_claim = copy.deepcopy(client.process['run']['tasks'][1])
        started, renewed = asyncio.Event(), asyncio.Event()
        original_task = client.task
        renewals = []

        async def record(run_id, task_id, status, **extra):
            before = next(t for t in client.process['run']['tasks'] if t['id'] == task_id)
            refreshing = status == 'running' and before['status'] == 'running'
            result = await original_task(run_id, task_id, status, **extra)
            if refreshing:
                renewals.append(task_id)
                renewed.set()
            return result

        async def poll_delay(_seconds):
            await started.wait()
            await asyncio.sleep(0)

        async def execute(item, _results):
            assert item.id == 'owned'
            started.set()
            await renewed.wait()
            return {'finding': 'Completed after claim renewal'}

        client.task = record
        monkeypatch.setattr(design, 'CLAIM_RENEWAL_SECONDS', 0)
        monkeypatch.setattr(design, 'asyncio', SimpleNamespace(**{**vars(asyncio), 'sleep': poll_delay}))
        result = await asyncio.wait_for(design._wave(client, await client.get(), work, execute), 2)
        assert renewals and set(renewals) == {'owned'}
        assert result['run']['tasks'][0]['status'] == 'completed'
        assert result['run']['tasks'][1] == other_claim
    asyncio.run(scenario())


def test_process_read_returns_bounded_summary_and_explicit_single_artifact(tools, monkeypatch):
    client = MemoryClient()
    client.process["description"] = "PRIVATE_DESCRIPTION " * 30_000
    client.process["documents"] = [{"id": "doc1", "name": "SOP.txt", "mediaType": "text/plain", "size": 500_000,
                                    "status": "ready", "warnings": [], "text": "PRIVATE_DOCUMENT " * 30_000,
                                    "sections": [{"label": "paragraph-1", "text": "PRIVATE_DOCUMENT"}]}]
    value = understanding()
    value["requirements"] = [{"id": f"r{i}", "text": "PRIVATE_REQUIREMENT " * 40, "sources": ["description"]} for i in range(500)]
    value["questions"] = [f"Question {i}: " + "q" * 2000 for i in range(100)]
    client.process["understanding"] = value
    client.process["artifacts"] = [{**a, "source": f"PRIVATE_SOURCE_{a['id']} " * 2000, "notes": "PRIVATE_NOTES"} for a in value["artifacts"]]
    client.process["run"] = {"id": str(uuid4()), "phase": "generation", "status": "completed", "tasks": [
        {"id": "one", "role": "job", "label": "Draft", "status": "completed", "result": {"source": "PRIVATE_TASK " * 10000}}]}
    implementation = _implementation(tools["get_process_design"])
    monkeypatch.setitem(implementation.__globals__, "ProcessClient", lambda _id: client)
    summary = asyncio.run(tools["get_process_design"](client.id))
    serialized = json.dumps(summary)
    assert len(serialized) < 50_000
    assert "PRIVATE_" not in serialized
    assert summary["understanding"]["requirementCount"] == 500
    assert summary["understanding"]["questions"]["count"] == 100
    assert summary["understanding"]["questions"]["completeInDesigner"] is True
    assert summary["descriptionCharacters"] == len(client.process["description"])
    selected = asyncio.run(tools["get_process_design"](client.id, artifact_id="verify"))
    assert selected["artifact"] == client.process["artifacts"][1]
    assert "PRIVATE_SOURCE_policy" not in json.dumps(selected)


def test_analysis_completion_returns_summary_without_original_requirement_text(monkeypatch):
    async def scenario():
        client = MemoryClient()
        original = "PRIVATE_POLICY " + "x" * 950

        async def fake(role, instruction, payload, validate, tools=(), check=None):
            return _analysis_response(role, payload, validate, requirement=original)

        monkeypatch.setattr(design, "specialist", fake)
        result = await finish_analysis(client)
        assert result["status"] == "understanding_ready"
        assert result["requirementCount"] == 1
        assert "understanding" not in result
        assert "PRIVATE_POLICY" not in json.dumps(result)
        assert len(json.dumps(result)) < 5000
        assert client.process["understanding"]["requirements"][0]["text"] == original
    asyncio.run(scenario())


def test_understanding_revision_persists_correction_as_source_for_fresh_analysis(tools, monkeypatch):
    async def scenario():
        client = MemoryClient()
        client.process.update(understanding=understanding(), approval={"hash": "approved"})
        original = client.process["description"]
        correction = "Never activate expired registrations; send them to Compliance."
        revision_tool = tools["revise_process_design"]
        implementation = _implementation(revision_tool)
        monkeypatch.setitem(implementation.__globals__, "ProcessClient", lambda _id: client)

        async def revise(role, instruction, payload, validate, tools=(), check=None):
            assert payload["userCorrections"] == correction
            value = understanding()
            value["requirements"][0]["text"] = correction
            value["requirements"][0]["sources"] = ["user-correction"]
            return validate(value)

        monkeypatch.setitem(implementation.__globals__, "specialist", revise)
        result = await revision_tool(client.id, expected_revision=1, instructions=correction)
        assert result["status"] == "revised"
        assert "approval" not in client.process
        assert original in client.process["description"]
        assert correction in client.process["description"]
        assert client.edits[0][0] == 1
        assert client.edits[0][1]["understanding"]["requirements"][0]["text"] == correction
        assert client.edits[0][1]["understanding"]["requirements"][0]["sources"] == ["description"]
        before_reanalysis = copy.deepcopy(client.process["understanding"])
        seen_sources = []

        async def analyze(role, instruction, payload, validate, tools=(), check=None):
            if role != "understanding":
                seen_sources.extend(payload["passages"])
                assert correction in "".join(p["text"] for p in payload["passages"])
            return _analysis_response(role, payload, validate, requirement=correction)

        monkeypatch.setattr(design, "specialist", analyze)
        assert (await finish_analysis(client, restart=True))["status"] == "understanding_ready"
        assert seen_sources
        final_requirements = client.process["understanding"]["requirements"]
        assert any(r["text"] == correction and r["sources"] == ["description"] for r in final_requirements)
        assert before_reanalysis["requirements"][0]["text"] == correction
    asyncio.run(scenario())


def _mock_process_transport(monkeypatch, handler):
    from harnest.lib import process_client

    class Credentials:
        async def resolve(self, audience, scopes):
            assert audience == "threadify-process"
            assert scopes == ("process:design",)
            return SimpleNamespace(reveal=lambda: "Bearer process-caller")

    original = httpx.AsyncClient
    monkeypatch.setattr(process_client, "context", SimpleNamespace(credentials=Credentials()))
    monkeypatch.setattr(process_client, "engine_url", lambda: "http://engine.test")
    monkeypatch.setattr(process_client.httpx, "AsyncClient", lambda **kw: original(transport=httpx.MockTransport(handler), **kw))


def test_create_process_tool_preserves_full_explanation_uses_caller_auth_and_returns_metadata(tools, monkeypatch):
    title = "Supplier onboarding"
    description = "First verify the supplier's registration.\n" + ("PRIVATE_PROCESS: café; verify every exception — do not assume success.\n" * 5000) + "Final decision: ask Operations."
    requests = []
    process_id = "11111111-1111-4111-8111-111111111111"

    def handler(request):
        requests.append(request)
        assert request.method == "POST"
        assert str(request.url) == "http://engine.test/v1/process-designs"
        assert request.headers["authorization"] == "Bearer process-caller"
        assert "cookie" not in request.headers
        assert json.loads(request.content) == {"title": title, "description": description}
        return httpx.Response(201, json={"id": process_id, "revision": 1, "title": title,
                                        "description": description, "documents": [], "artifacts": [], "receipts": []})

    _mock_process_transport(monkeypatch, handler)
    result = asyncio.run(tools["create_process_design"](title, description))
    assert result["status"] == "created"
    assert result["design_id"] == process_id
    assert result["path"] == "/u/processes/" + process_id
    assert result["revision"] == 1
    assert result["title"] == title
    assert len(json.dumps(result)) < 1500
    assert "PRIVATE_PROCESS" not in json.dumps(result)
    assert "description" not in result
    assert len(requests) == 1


def test_task_updates_request_bounded_progress_with_exact_claim_and_result(monkeypatch):
    process_id, run_id, claim = str(uuid4()), str(uuid4()), str(uuid4())
    result = {"source": "export default {};", "notes": "Review before creating."}
    requests = []

    def handler(request):
        requests.append(request)
        assert request.method == "PATCH"
        assert request.url.path == f"/v1/process-designs/{process_id}/runs/{run_id}/tasks/artifact_one"
        assert dict(request.url.params) == {"progress": "1"}
        assert request.headers["authorization"] == "Bearer process-caller"
        assert "cookie" not in request.headers
        assert json.loads(request.content) == {"status": "completed", "claim": claim, "result": result}
        return httpx.Response(200, json={"id": process_id, "revision": 3, "run": {"id": run_id, "status": "running", "tasks": []}})

    _mock_process_transport(monkeypatch, handler)
    response = asyncio.run(ProcessClient(process_id).task(run_id, "artifact_one", "completed", claim=claim, result=result))
    assert response["id"] == process_id
    assert "artifacts" not in response
    assert len(requests) == 1


def test_manual_requirements_become_exact_durable_sources_before_analysis_and_retry_is_stable(monkeypatch):
    async def scenario():
        client = MemoryClient()
        client.process["revision"] = 7
        original_description = client.process["description"]
        requirements = [
            {"id": "manual_new", "text": 'New policy: café suppliers need Operations approval.\nRecord "pending" until approved.', "sources": ["user-defined"]},
            {"id": "manual_correction", "text": "Correction: reject expired registration — never activate provisionally.", "sources": ["description", "user-correction"]},
        ]
        value = understanding()
        value["requirements"] = copy.deepcopy(requirements)
        for artifact in value["artifacts"]:
            artifact["requirementIds"] = [r["id"] for r in requirements]
        client.process.update(understanding=value, approval={"hash": "old-approval"})
        calls = []

        async def fake(role, instruction, payload, validate, tools=(), check=None):
            calls.append(role)
            if role == "understanding":
                return _analysis_response(role, payload, validate)
            # Persistence occurs before planning or dispatch, so the first child
            # sees the exact same corrected input that a resumed run will read.
            assert len(client.edits) == 1
            assert client.edits[0][0] == 7
            passage_text = "\n".join(p["text"] for p in payload["passages"])
            assert original_description in passage_text
            for requirement in requirements:
                assert requirement["text"] in passage_text
            return validate({"summary": "Apply the reviewed supplier policies", "requirements": [
                {"text": r["text"], "sources": ["description"]} for r in requirements], "questions": [], "gaps": []})

        monkeypatch.setattr(design, "specialist", fake)
        assert (await design.analyze(client))["status"] == "in_progress"
        saved_edit = client.edits[0][1]
        assert all(r["sources"] == ["description"] for r in saved_edit["understanding"]["requirements"])
        assert all(r["text"] in saved_edit["description"] for r in requirements)
        assert (await finish_analysis(client))["status"] == "understanding_ready"
        completed_state, completed_calls = copy.deepcopy(client.process), list(calls)
        assert (await design.analyze(client))["status"] == "understanding_ready"
        assert client.process == completed_state
        assert calls == completed_calls
        assert len(calls) == len(design.ANALYSIS_SPECIALTIES) + 1
        assert client.started == client.completed == len(client.edits) == 1
        assert "approval" not in client.process
        assert [r["text"] for r in client.process["understanding"]["requirements"]] == [r["text"] for r in requirements]
        assert all(r["sources"] == ["description"] for r in client.process["understanding"]["requirements"])
    asyncio.run(scenario())


def test_artifact_revision_scopes_large_understanding_and_preserves_revision_and_other_sources(tools, monkeypatch):
    async def scenario():
        client = MemoryClient()
        client.process["revision"] = 42
        value = understanding()
        unrelated = [{"id": f"other_{i}", "text": "UNRELATED_UNIT_POLICY " + "x" * 950, "sources": ["description"]}
                     for i in range(250)]
        value["requirements"].extend(unrelated)
        value["artifacts"][0]["requirementIds"] = [r["id"] for r in unrelated]
        assert len(design.encoded(value)) > design.MAX_CONTEXT
        old_source = "// User's reviewed checkpoint handling must be preserved.\nexport default {};"
        artifacts = [{**plan, "source": old_source if plan["id"] == "verify" else f"// Unchanged {plan['id']}\nexport default {{}};",
                      "notes": "Existing review notes"} for plan in value["artifacts"]]
        client.process.update(understanding=value, approval={"hash": "approved-large-process"}, artifacts=artifacts)
        before = copy.deepcopy(client.process)
        revision_tool = tools["revise_process_design"]
        implementation = _implementation(revision_tool)
        monkeypatch.setitem(implementation.__globals__, "ProcessClient", lambda _id: client)
        instructions = "Add an explicit explanation of the required registration check."
        new_source = old_source + "\n// Registration verification is required before activation."
        specialist_calls, validated_revisions = [], []

        async def revise(role, instruction, payload, validate, tools=(), check=None):
            specialist_calls.append(role)
            serialized = design.encoded(payload)
            assert len(serialized) < design.MAX_CONTEXT
            assert "UNRELATED_UNIT_POLICY" not in serialized
            approved = payload["approvedUnderstanding"]
            assert approved["requirements"] == [before["understanding"]["requirements"][0]]
            assert approved["contracts"] == before["understanding"]["contracts"]
            assert {a["id"] for a in approved["artifacts"]} == {a["id"] for a in artifacts}
            assert all("requirementIds" not in a and "purpose" not in a for a in approved["artifacts"])
            assert payload["assignment"] == before["artifacts"][1]
            assert payload["assignment"]["source"] == old_source
            assert payload["requestedChanges"] == instructions
            assert payload["sdk"] == "actual SDK job"
            result = validate({"source": new_source, "summary": "Verifies supplier registration before activation.", "notes": "Clarified the required check."})
            assert check is not None
            assert (await check(result))["valid"]
            return result

        original_validate = client.validate

        async def validate(revision):
            validated_revisions.append(revision)
            return await original_validate(revision)

        monkeypatch.setitem(implementation.__globals__, "specialist", revise)
        monkeypatch.setattr(client, "validate", validate)
        result = await revision_tool(client.id, expected_revision=42, instructions=instructions, artifact_id="verify")
        assert result["status"] == "revised"
        assert result["revision"] == 43
        assert result["validation"]["valid"] is True
        assert specialist_calls == [design.artifact_task_id("verify")]
        assert validated_revisions == [43]
        assert len(client.edits) == 1 and client.edits[0][0] == 42
        assert set(client.edits[0][1]) == {"artifacts"}
        assert client.process["artifacts"][1]["source"] == new_source
        assert client.process["artifacts"][1]["summary"] == "Verifies supplier registration before activation."
        assert result["summary"] == client.process["artifacts"][1]["summary"]
        assert client.process["artifacts"][0] == before["artifacts"][0]
        assert client.process["artifacts"][2] == before["artifacts"][2]
        assert client.process["understanding"] == before["understanding"]
        assert client.process["approval"] == before["approval"]
    asyncio.run(scenario())


def test_completed_legacy_drafts_route_feedback_to_authors_but_exhausted_repairs_stop():
    async def scenario():
        client = MemoryClient()
        client.process["run"] = {"tasks": []}
        async def invalid(revision):
            return {"valid": False, "artifacts": [{"id": "policy", "valid": False,
                     "errors": ["Use literal job names"]}]}
        client.validate = invalid
        first = await design.resources_ready(client, client.process)
        assert first["corrections"] == [{"artifact_id": "policy", "errors": ["Use literal job names"]}]
        client.process["run"]["tasks"] = [{"id": design.artifact_task_id("policy"), "result": {
            "source": "saved draft", "repairAttempts": design.MAX_CODE_REPAIRS,
            "validation": await invalid(1)}}]
        client.process["artifacts"] = [{"id": "policy", "name": "Supplier policy", "kind": "rulebook", "source": "saved draft"}]
        exhausted = await design.resources_ready(client, client.process)
        assert exhausted["corrections"] == []
        assert exhausted["validation"]["valid"] is False
        assert "remaining validation errors" in exhausted["next"]
        client.process["artifacts"][0]["source"] = "a later user edit with a new error"
        edited = await design.resources_ready(client, client.process)
        assert edited["corrections"] == first["corrections"]
    asyncio.run(scenario())


def test_author_summary_is_required_and_bounded_separately_from_details():
    value = {"source": "export default {};", "summary": "Defines supplier identity. Provider integration remains untested.",
             "notes": "Detailed implementation reference. " * 50}
    assert design.artifact_output(value) == value
    for summary in (None, "", "x" * 601):
        with pytest.raises(ProcessError, match="implementation summary"):
            design.artifact_output({**value, "summary": summary})
    assert len(design.artifact_output({**value, "summary": "界" * 600})["summary"]) == 600


@pytest.mark.parametrize('status', [401, 403, 404, 405, 422])
def test_create_plain_text_rejection_is_not_an_ambiguous_save(tools, monkeypatch, status):
    requests = []
    def handler(request):
        requests.append(request)
        return httpx.Response(status, text='plain text rejection')
    _mock_process_transport(monkeypatch, handler)
    result = asyncio.run(tools['create_process_design']('Support lookup', 'Check Jira first.'))
    assert result['save_state'] == 'not_saved'
    assert result['http_status'] == status
    assert 'unreadable' not in result['message']
    assert 'may already be saved' not in result['next']
    assert len(requests) == 1


@pytest.mark.parametrize('failure', ['timeout', 'invalid_json', 'invalid_receipt', 'server_error'])
def test_create_recovers_exact_saved_draft_without_duplicate_post(tools, monkeypatch, failure):
    process_id = str(uuid4())
    saved = {'id': process_id, 'title': 'Support lookup', 'description': 'Check Jira first.', 'revision': 1}
    requests = []
    def handler(request):
        requests.append(request)
        if request.method == 'POST':
            if failure == 'timeout':
                raise httpx.ReadTimeout('private network detail', request=request)
            if failure == 'invalid_json':
                return httpx.Response(201, text='interrupted receipt')
            if failure == 'invalid_receipt':
                return httpx.Response(201, json={})
            return httpx.Response(502, text='upstream failed after commit')
        if request.url.path == '/v1/process-designs':
            return httpx.Response(200, json={'items': [{'id': process_id, 'title': saved['title']}]})
        return httpx.Response(200, json=saved)
    _mock_process_transport(monkeypatch, handler)
    result = asyncio.run(tools['create_process_design'](saved['title'], saved['description']))
    assert result['status'] == 'recovered'
    assert result['design_id'] == process_id
    assert [r.method for r in requests] == ['POST', 'GET', 'GET']
    assert all(r.headers['authorization'] == 'Bearer process-caller' for r in requests)
    assert 'private network' not in json.dumps(result)
    assert 'description' not in result


@pytest.mark.parametrize('scenario', ['different_description', 'multiple_matches', 'list_unavailable', 'no_match'])
def test_create_does_not_guess_or_retry_when_recovery_is_inconclusive(tools, monkeypatch, scenario):
    requests = []
    saved = {'id': str(uuid4()), 'title': 'Support lookup', 'description': 'Check Jira first.', 'revision': 1}
    def handler(request):
        requests.append(request)
        if request.method == 'POST':
            raise httpx.ReadTimeout('lost receipt', request=request)
        if request.url.path == '/v1/process-designs':
            if scenario == 'list_unavailable':
                return httpx.Response(503, text='not ready')
            items = [saved, {**saved, 'id': str(uuid4())}] if scenario == 'multiple_matches' else [saved]
            return httpx.Response(200, json={'items': [] if scenario == 'no_match' else items})
        return httpx.Response(200, json={**saved, 'description': 'Different explanation' if scenario == 'different_description' else saved['description']})
    _mock_process_transport(monkeypatch, handler)
    result = asyncio.run(tools['create_process_design'](saved['title'], saved['description']))
    assert result['save_state'] == 'unknown'
    assert 'design_id' not in result
    assert sum(r.method == 'POST' for r in requests) == 1


def test_list_process_designs_is_bounded_and_excludes_private_content(tools, monkeypatch):
    def handler(request):
        assert request.method == 'GET'
        assert request.url.path == '/v1/process-designs'
        assert request.headers['authorization'] == 'Bearer process-caller'
        items = [{'id': str(uuid4()), 'title': f'Support lookup {i}', 'revision': 1,
                  'description': 'PRIVATE', 'documents': ['PRIVATE'], 'artifacts': ['PRIVATE']} for i in range(100)]
        items.append({'id': str(uuid4()), 'title': 'Supplier onboarding', 'revision': 1})
        return httpx.Response(200, json={'items': items})
    _mock_process_transport(monkeypatch, handler)
    result = asyncio.run(tools['list_process_designs'](search=' SUPPORT ', limit=2))
    assert len(result['items']) == 2
    assert result['more_matches']
    assert 'PRIVATE' not in json.dumps(result)
    assert all(item['path'] == '/u/processes/' + item['design_id'] for item in result['items'])


def test_intake_read_is_opt_in_and_keeps_the_latest_answer(tools, monkeypatch):
    client = MemoryClient()
    client.process.pop("understanding", None)
    client.process["description"] = "Trigger " + "details " * 3000 + "Only managers approve."
    client.process["intakeQuestion"] = {"question": "What happens next?", "options": []}
    client.process["documents"] = [{"id": "doc1", "name": "SOP.txt", "size": 25, "status": "ready",
                                    "text": "Private uploaded document"}]
    read = tools["get_process_design"]
    monkeypatch.setitem(_implementation(read).__globals__, "ProcessClient", lambda _id: client)
    assert "intake" not in asyncio.run(read(client.id))
    saved = asyncio.run(read(client.id, include_intake=True))
    intake = saved["intake"]
    assert intake["truncated"] and len(intake["excerpt"]) < 12100
    assert intake["excerpt"].startswith("Trigger") and intake["excerpt"].endswith("Only managers approve.")
    assert intake["pendingQuestion"] == client.process["intakeQuestion"]
    assert saved["documents"][0]["name"] == "SOP.txt"
    assert "Private uploaded document" not in json.dumps(saved)


@pytest.mark.parametrize("legacy", [False, True])
def test_single_file_review_and_recovery_keep_diagnostics_out_of_completion(monkeypatch, legacy):
    async def scenario():
        client = MemoryClient()
        u = understanding()
        u["artifacts"] = [u["artifacts"][1]]
        plan = u["artifacts"][0]
        client.process.update(understanding=u, approval={"hash": "approved"})
        source = {"source": "export default {}", "summary": "Check registration", "notes": ""}
        result = {**plan, **source, "validation": {"valid": True}, "repairAttempts": 1, "repairBlocked": ""}
        calls = []
        repairs = []
        original = client.task

        async def task(*args, **kwargs):
            if "repairAttempt" in kwargs:
                repairs.append(kwargs["repairAttempt"])
            return await original(*args, **kwargs)

        async def invalid(revision, artifact):
            return {"valid": False}

        async def fake(role, instruction, payload, validate, tools=(), check=None):
            calls.append(role)
            if check:
                await check(validate(source))
                return result
            return validate({"review": "File reviewed"})

        monkeypatch.setattr(client, "task", task)
        monkeypatch.setattr(client, "validate_candidate", invalid)
        monkeypatch.setattr(design, "specialist", fake)
        if legacy:
            # A rejected /complete left the old three-task plan fully persisted.
            work = design.generation_work(u, resume_single_synthesis=True)
            await client.start(client.process["revision"], "generation", [item.task() for item in work])
            for task_info, data in zip(client.process["run"]["tasks"], [
                result, {"review": "File reviewed"}, {"review": "Combined review"}
            ], strict=True):
                task_info.update(status="completed", result=data)
        else:
            progress = await design.generate(client)
            assert (progress["completed"], progress["total"]) == (1, 2)
        async def unexpected_refs():
            pytest.fail("No SDK download needed for review or recovery")
        monkeypatch.setattr(client, "references", unexpected_refs)
        outcome = await design.generate(client)
        assert outcome["status"] == "resources_ready_for_review"
        assert calls == ([] if legacy else [design.artifact_task_id(plan["id"]), "review_artifact_0"])
        assert repairs == ([] if legacy else [1])
        assert client.process["artifacts"] == [{**plan, **source}]
        assert client.process["run"]["tasks"][0]["result"] == result
        assert client.process["review"] == ("Combined review" if legacy else "File reviewed")
        assert client.process["receipts"] == []

    asyncio.run(scenario())
