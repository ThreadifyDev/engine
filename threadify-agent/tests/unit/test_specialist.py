"""Exercise the Go host's specialist binding with a real ADK child session."""

import asyncio


def test_specialist_uses_private_session_and_restores_caller(application, monkeypatch):
    from google.adk.models.base_llm import BaseLlm
    from google.adk.models.llm_response import LlmResponse
    from google.genai import types
    from harnest import context
    from harnest._subagent import SubAgentOwner, SubAgentHost
    from harnest.lib import ai_gateway, native

    class Stub(BaseLlm):
        model: str = "child-stub"

        async def generate_content_async(self, llm_request, stream=False):
            assert context.current().session_id != "parent"
            yield LlmResponse(
                content=types.Content(role="model", parts=[types.Part(text="done")]),
                partial=False, turn_complete=True,
            )

    monkeypatch.setattr(ai_gateway, "configured_model", Stub)

    async def exercise():
        owner = SubAgentOwner("invocation")
        active = context.create_agent_context(
            framework=application.framework, agent_name=application.target.name,
            invocation_id="check", user_id="alice", session_id="parent", metadata={},
            resources={}, subagent_host=SubAgentHost(application), subagent_owner=owner,
        )
        host = native.HarnestHost()
        with context.activate_context(active):
            try:
                reply = await host.run_specialist("test", "helper", "Assist.", [], "Test", 5)
                assert reply["output"] == "done"
                assert context.current().session_id == "parent"
                child = host._children[host._key("test")]
            finally:
                await owner.aclose()
            assert not child.is_open

    asyncio.run(exercise())
