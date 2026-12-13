"""Exercise process specialists through the pinned, real Harnest/ADK runtime.

Only the model response boundary is controlled: SubAgent construction, context
inheritance, private sessions, tool dispatch, and repair all execute normally.
"""
import asyncio
import importlib.util
import json
from pathlib import Path
from types import SimpleNamespace
import pytest

from google.adk.models.base_llm import BaseLlm
from google.adk.models.llm_response import LlmResponse
from google.genai import types

from harnest import context
from harnest.context import activate_context, create_agent_context
from harnest.credentials import Credential, _activate_credential_provider
from harnest.runtime_auth import AuthPrincipal, _activate_authenticated_principal
from harnest._subagent import SubAgentHost
from harnest._subagent_owner import SubAgentOwner
from harnest.lib import process_design as design


def test_process_skill_selected_only_for_requested_turn(request, agent):
    application = next(plugin.compiled_application for plugin in request.config.pluginmanager.get_plugins()
                       if hasattr(plugin, "compiled_application"))

    async def instructions(task):
        parts = []
        callback = SimpleNamespace(user_content=types.Content(role="user", parts=[types.Part(text=task)]),
                                   state=SimpleNamespace(to_dict=lambda: {}))
        await agent.before_model_callback(callback, SimpleNamespace(append_instructions=parts.extend))
        return "".join(parts)

    async def scenario():
        active = create_agent_context(
            framework=application.framework, agent_name=agent.name, invocation_id="process-selection",
            user_id="synthetic-user", session_id="process-session", metadata={}, resources={},
            skill_registry=application.skill_registry)
        with activate_context(active):
            catalog = await context.skills.list(query="onboarding")
            assert "process-design" in [item.descriptor.id for item in catalog.items]
            skill = await context.skills.load("process-design")
            for action in ("intake", "analysis", "generation", "review"):
                payload = json.dumps({"action": action, "design_id": "saved-id"})
                selected = await instructions(f"User request:\n$process-design {payload}")
                assert skill.instructions in selected
            assert skill.instructions in await instructions("$process-design")
            assert skill.instructions not in await instructions("What is a thread?")
            standalone = await instructions("$rulebook-design Check a single rule")
            assert "Skill rulebook-design " in standalone
            assert skill.instructions not in standalone

    asyncio.run(scenario())


@pytest.mark.parametrize("unresolved", [False, True])
def test_actual_specialist_runtime_parallel_repair_tools_and_caller_inheritance(request, monkeypatch, unresolved):
    application = next(plugin.compiled_application for plugin in request.config.pluginmanager.get_plugins()
                       if hasattr(plugin, "compiled_application"))
    provider_path = Path(__file__).resolve().parents[2] / "lifecycle" / "credentials.py"
    spec = importlib.util.spec_from_file_location("process_runtime_credentials", provider_path)
    provider_module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(provider_module)

    async def scenario():
        principal = AuthPrincipal("synthetic-company:synthetic-user", credentials={
            "threadify_bearer": Credential("Bearer synthetic-runtime-caller")})
        owner = SubAgentOwner("process runtime test")
        active = create_agent_context(
            framework=application.framework, agent_name="threadify_agent", invocation_id="process-runtime-test",
            user_id=principal.user_id, session_id="root-private-context", metadata={"test": "process-runtime"},
            resources={}, subagent_host=SubAgentHost(application), subagent_owner=owner)
        both_entered = asyncio.Event()
        calls, tool_calls, private_sessions = {}, [], set()
        in_flight, maximum_in_flight = 0, 0

        async def inspect_integration_operations() -> dict:
            """Return verified operation metadata without running an external action."""
            current = context.current()
            credential = await context.credentials.resolve("threadify-process", scopes=("process:design",))
            assert credential.reveal() == "Bearer synthetic-runtime-caller"
            assert current.user_id == principal.user_id
            assert current.agent_name == "process_tools"
            assert current.session_id != active.session_id
            assert current.parent_agent_name == "threadify_agent"
            tool_calls.append(current.agent_name)
            return {"available": True, "operations": ["verify_registration"]}

        class ControlledModel(BaseLlm):
            async def generate_content_async(self, llm_request, stream=False):
                nonlocal in_flight, maximum_in_flight
                current = context.current()
                assert current.user_id == principal.user_id
                assert current.agent_name in ("process_repair", "process_tools")
                assert current.session_id != active.session_id
                assert current.parent_agent_name == "threadify_agent"
                assert current.metadata["test"] == "process-runtime"
                private_sessions.add(current.session_id)
                texts = [part.text for content in llm_request.contents for part in content.parts or [] if part.text]
                assert "Bearer synthetic-runtime-caller" not in json.dumps(texts)
                assert active.session_id not in json.dumps(texts)
                other_assignment = "Inspect the connected registration operation" if current.agent_name == "process_repair" else "Produce a reviewable resource"
                assert other_assignment not in json.dumps(texts)
                history = calls.setdefault(current.agent_name, [])
                history.append(texts)
                attempt = len(history)
                in_flight += 1
                maximum_in_flight = max(maximum_in_flight, in_flight)
                try:
                    if attempt == 1:
                        if len(calls) == 2:
                            both_entered.set()
                        await asyncio.wait_for(both_entered.wait(), 5)
                    if current.agent_name == "process_repair":
                        if attempt == 1:
                            part = types.Part(text="This is not a JSON object.")
                        elif attempt == 2:
                            assert any("correction" in text and "valid JSON" in text for text in texts)
                            part = types.Part(text='{"source":"export default {};","summary":"Defines the supplier draft.","notes":"Repaired JSON"}')
                        else:
                            assert any("validationErrors" in text and "Source declares" in text and "previousDraft" in text for text in texts)
                            part = types.Part(text='{"source":"export default {}; // corrected name","summary":"Defines the supplier draft with its approved name.","notes":"Corrected validation"}')
                    elif attempt == 1:
                        part = types.Part(function_call=types.FunctionCall(name="inspect_integration_operations", args={}, id="read_operations"))
                    else:
                        responses = [part.function_response for content in llm_request.contents
                                     for part in content.parts or [] if part.function_response]
                        assert responses and responses[-1].name == "inspect_integration_operations"
                        assert "verify_registration" in json.dumps(responses[-1].response)
                        part = types.Part(text='{"source":"export default {};","summary":"Defines a supplier check with the verified operation schema.","notes":"Verified operation schema"}')
                    response = LlmResponse(content=types.Content(role="model", parts=[part]))
                finally:
                    in_flight -= 1
                yield response

        monkeypatch.setattr(design, "configured_model", lambda: ControlledModel(model="controlled-process-test"))

        def validate(value):
            return design.artifact_output(value)

        checks = []
        async def check(value):
            checks.append(value["source"])
            valid = not unresolved and len(checks) > 1
            return {"valid": valid, "artifacts": [{"id": "resource", "valid": valid,
                    "errors": [] if valid else ['Source declares "wrong" but the reviewed resource is named "approved"']}]}

        try:
            with activate_context(active), _activate_authenticated_principal(principal), _activate_credential_provider(provider_module.ThreadifyCredentialProvider()):
                repaired, inspected = await asyncio.wait_for(asyncio.gather(
                    design.specialist("repair", design.AUTHOR, {"assignment": "Produce a reviewable resource"}, validate, check=check),
                    design.specialist("tools", design.AUTHOR, {"assignment": "Inspect the connected registration operation"}, validate,
                                      tools=(inspect_integration_operations,))), 15)
                assert context.current() is active
                assert context.session_id == "root-private-context"
            assert repaired["notes"] == "Corrected validation"
            assert repaired["validation"]["valid"] is (not unresolved)
            assert repaired["repairAttempts"] == (2 if unresolved else 1)
            assert len(checks) == (3 if unresolved else 2)
            assert inspected["notes"] == "Verified operation schema"
            assert maximum_in_flight == 2
            assert {name: len(history) for name, history in calls.items()} == {"process_repair": 4 if unresolved else 3, "process_tools": 2}
            assert tool_calls == ["process_tools"]
            assert len(private_sessions) == 2
            assert not owner._children
        finally:
            await owner.aclose()

    asyncio.run(scenario())
