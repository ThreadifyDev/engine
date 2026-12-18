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


def _find_canonical_skills(source: Path) -> Path:
    for base in (source.parent, Path.cwd(), Path.cwd().parent):
        candidate = base / "threadify-go" / "skills"
        if candidate.is_dir():
            return candidate
    raise FileNotFoundError(f"canonical threadify-go/skills directory not found from {source} or {Path.cwd()}")


def test_embedded_guidance_matches_authoring_files(application):
    source = Path(__file__).resolve().parents[2]
    guidance_source = source / "guidance"
    expected = (guidance_source / "instructions.md").read_text(encoding="utf-8").strip()
    assert application.target.instruction == expected
    assert (source / "instructions.md").read_text(encoding="utf-8").strip() != expected
    skills = _find_canonical_skills(source)
    authored = FilesystemSkillSource(
        sorted(path for path in skills.iterdir() if path.is_dir() and not path.name.startswith((".", "_")))
    )

    async def compare():
        with invocation(application):
            catalog = await context.skills.list()
            assert catalog.items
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
            assert references > 0

    asyncio.run(compare())


def test_search_pagination_and_resource_isolation(application):
    async def check():
        with invocation(application):
            first = await context.skills.list(limit=2)
            second = await context.skills.list(source="threadify", cursor=first.next_cursors["threadify"], limit=2)
            assert first.items + second.items == (await context.skills.list(limit=4)).items
            otel_matches = await context.skills.list(query="opentelemetry")
            assert any(item.descriptor.id == "otel-guidance" for item in otel_matches.items)
            with pytest.raises(SkillValidationError):
                await context.skills.list(source="threadify", cursor="invalid")
            with pytest.raises(SkillNotFoundError):
                await context.skills.load("unknown")
            with pytest.raises(SkillNotFoundError):
                await context.skills.load("sdk-guidance", version="wrong")
            for path in ("../instructions.md", "/etc/passwd", "references/../../sdk-guidance/SKILL.md",
                         "references/record-steps.md", "references\\wait-for.md"):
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
