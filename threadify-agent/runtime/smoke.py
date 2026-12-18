"""Check the packaged agent runtime in the isolated interpreter."""
import asyncio
import importlib
import os
from pathlib import Path
import sys


def check_native_tool(artifact):
    """Run the deployed tool offline, without access to a build toolchain."""
    from harnest.runtime import load_compiled_application

    root = Path(__file__).resolve().parent.parent
    os.environ["PATH"] = ""
    application = load_compiled_application(artifact)
    asyncio.run(check_guidance(artifact, application, root))
    tools = application.target.tools
    server = {t.__name__ for t in tools if not getattr(t, "__harnest_client_tool__", False)}
    server -= {"list_skills", "load_skill", "load_skill_resource"}
    folder = artifact / "source/tools"
    units = {path.stem for path in folder.glob("*.unit")}
    expected_units = {path.stem for path in (root / "tools").glob("*.unit")}
    if not units or server != units or (expected_units and units != expected_units):
        raise AssertionError(f"Expected all server tools in Go, got {units} for {server}")
    client_tools = {t.__name__ for t in tools if getattr(t, "__harnest_client_tool__", False)}
    expected_client = {path.stem for path in (root / "tools").glob("*.py")}
    if not expected_client or client_tools != expected_client or {p.stem for p in folder.glob("*.py")} != client_tools:
        raise AssertionError("Only client tool declarations may use Python")
    reference = next(tool for tool in tools if tool.__name__ == "get_developer_reference")
    result = asyncio.run(reference(kind="unknown", topic="api"))
    if result.get("status") != "invalid_reference" or result["valid"]["cli"] != ["commands"]:
        raise AssertionError("Unexpected native reference tool result")
    print(f"All {len(units)} server units loaded and offline Go lookup passed")


async def check_guidance(artifact, application, root):
    """Read a skill and its resource with only the packaged executable available."""
    from harnest import context
    from harnest.context import activate_context, create_agent_context

    source = artifact / "source"
    placeholder = (source / "instructions.md").read_text(encoding="utf-8").strip()
    if not placeholder or application.target.instruction == placeholder:
        raise AssertionError("Embedded root instructions unavailable")
    extra_markdown = any(path != source / "instructions.md" for path in source.rglob("*.md"))
    if extra_markdown or any(source.rglob("guidance.json.gz")):
        raise AssertionError("Unexpected loose guidance in the production agent")
    expected_skills = {
        path.name for path in (root.parent / "threadify-go/skills").iterdir()
        if path.is_dir() and not path.name.startswith((".", "_"))
    }
    active = create_agent_context(
        framework=application.framework, agent_name=application.target.name, invocation_id="smoke",
        user_id="smoke", session_id="smoke", metadata={}, resources={}, skill_registry=application.skill_registry)
    with activate_context(active):
        catalog = await context.skills.list()
        skill = await context.skills.load("rulebook-design")
        reference = await context.skills.load_resource("rulebook-design", "references/wait-for.md")
        loaded_skills = {item.descriptor.id for item in catalog.items}
        if not expected_skills or loaded_skills != expected_skills or not skill.instructions or not reference.content:
            raise AssertionError("Incomplete embedded skill catalog")
    print(f"Embedded instructions, {len(expected_skills)} skills and offline reference loading passed")


def main():
    sys.path.insert(0, sys.argv[1])
    os.environ["LITELLM_LOCAL_MODEL_COST_MAP"] = "True"
    for module in (
        "ssl", "harnest.runtime", "google.adk", "uvicorn", "httpx", "yaml",
        "openai", "pydantic_core", "cryptography.hazmat.bindings._rust",
    ):
        importlib.import_module(module)

    print("Agent runtime imports passed")
    if len(sys.argv) > 2:
        check_native_tool(Path(sys.argv[2]))


if __name__ == "__main__":
    main()
