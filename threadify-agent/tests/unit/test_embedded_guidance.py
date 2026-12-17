"""Compare the compiled Harnest provider with the original authoring files."""

import asyncio
from pathlib import Path

import pytest
from harnest import context
from harnest.context import activate_context, create_agent_context
from harnest.skills import FilesystemSkillSource, SkillNotFoundError, SkillValidationError


def invocation(application):
    return activate_context(create_agent_context(
        framework=application.framework, agent_name=application.target.name, invocation_id="guidance-test",
        user_id="user", session_id="session", metadata={}, resources={}, skill_registry=application.skill_registry))


def test_embedded_guidance_matches_authoring_files(application):
    source = Path(__file__).resolve().parents[2]
    guidance_source = source / "guidance"
    expected = (guidance_source / "instructions.md").read_text(encoding="utf-8").strip()
    assert application.target.instruction == expected
    assert (source / "instructions.md").read_text(encoding="utf-8").strip() != expected
    skills = guidance_source / "skills"
    authored = FilesystemSkillSource(sorted(path for path in skills.iterdir() if path.is_dir()))

    async def compare():
        with invocation(application):
            catalog = await context.skills.list()
            assert len(catalog.items) == 9
            assert all(item.source == "threadify" for item in catalog.items)
            assert tuple(item.descriptor for item in catalog.items) == authored.descriptors
            references = 0
            for descriptor in authored.descriptors:
                root = skills / descriptor.id
                skill = await context.skills.load(descriptor.id, version=descriptor.version)
                assert skill.descriptor == descriptor
                assert skill.instructions == (root / "SKILL.md").read_text(encoding="utf-8")
                for path in root.rglob("*"):
                    if not path.is_file() or path.name == "SKILL.md":
                        continue
                    resource = await context.skills.load_resource(descriptor.id, path.relative_to(root).as_posix())
                    assert resource.content == path.read_text(encoding="utf-8")
                    assert resource.version == descriptor.version
                    references += 1
            assert references == 8

    asyncio.run(compare())


def test_search_pagination_and_resource_isolation(application):
    async def check():
        with invocation(application):
            first = await context.skills.list(limit=2)
            second = await context.skills.list(source="threadify", cursor=first.next_cursors["threadify"], limit=2)
            assert first.items + second.items == (await context.skills.list(limit=4)).items
            assert (await context.skills.list(query="onboarding", limit=1)).items[0].descriptor.id == "process-design"
            assert (await context.skills.list(query="audit", limit=1)).items[0].descriptor.id == "process-audit"
            assert (await context.skills.list(query="jobs", limit=1)).items[0].descriptor.id == "job-design"
            otel_matches = await context.skills.list(query="opentelemetry")
            assert any(item.descriptor.id == "otel-guidance" for item in otel_matches.items)
            otel_attrs = await context.skills.load_resource("otel-guidance", "references/attributes.md")
            assert "threadify.step_name" in otel_attrs.content
            assert "threadify.run.complete" in otel_attrs.content
            with pytest.raises(SkillValidationError):
                await context.skills.list(source="threadify", cursor="invalid")
            with pytest.raises(SkillNotFoundError):
                await context.skills.load("unknown")
            with pytest.raises(SkillNotFoundError):
                await context.skills.load("sdk-guidance", version="wrong")
            for path in ("../instructions.md", "/etc/passwd", "references/../../sdk-guidance/SKILL.md",
                         "references/python.md", "references\\wait-for.md"):
                with pytest.raises(SkillNotFoundError):
                    await context.skills.load_resource("rulebook-design", path)

    asyncio.run(check())


def test_process_skill_selected_only_for_requested_turn(application, agent):
    from types import SimpleNamespace
    from google.genai import types

    async def instructions(task):
        parts = []
        callback = SimpleNamespace(
            user_content=types.Content(role="user", parts=[types.Part(text=task)]),
            state=SimpleNamespace(to_dict=lambda: {}),
        )
        await agent.before_model_callback(callback, SimpleNamespace(append_instructions=parts.extend))
        return "".join(parts)

    async def scenario():
        with invocation(application):
            skill = await context.skills.load("process-design")
            assert skill.instructions in await instructions("$process-design")
            assert skill.instructions not in await instructions("What is a thread?")
            standalone = await instructions("$rulebook-design Check a single rule")
            assert "Skill rulebook-design " in standalone
            assert skill.instructions not in standalone

    asyncio.run(scenario())
