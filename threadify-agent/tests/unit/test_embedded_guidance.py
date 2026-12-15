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
            assert len(catalog.items) == 6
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
            assert references == 7

    asyncio.run(compare())


def test_search_pagination_and_resource_isolation(application):
    async def check():
        with invocation(application):
            first = await context.skills.list(limit=2)
            second = await context.skills.list(source="threadify", cursor=first.next_cursors["threadify"], limit=2)
            assert first.items + second.items == (await context.skills.list(limit=4)).items
            assert (await context.skills.list(query="onboarding", limit=1)).items[0].descriptor.id == "process-design"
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
