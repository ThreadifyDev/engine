"""Check the packaged agent runtime and SDK in the isolated interpreter."""
import asyncio
import importlib
import os
from pathlib import Path
import sys


def check_native_tool(artifact):
    """Run the deployed tool offline, without access to a build toolchain."""
    from harnest.runtime import load_compiled_application

    os.environ["PATH"] = ""
    application = load_compiled_application(artifact)
    asyncio.run(check_guidance(artifact, application))
    tools = application.target.tools
    server = {t.__name__ for t in tools if not getattr(t, "__harnest_client_tool__", False)}
    server -= {"list_skills", "load_skill", "load_skill_resource"}
    folder = artifact / "source/tools"
    units = {path.stem for path in folder.glob("*.unit")}
    if server != units or len(units) != 16:
        raise AssertionError(f"Expected all 16 server tools in Go, got {units} for {server}")
    browser = {t.__name__ for t in tools if getattr(t, "__harnest_client_tool__", False)}
    if len(browser) != 7 or {p.stem for p in folder.glob("*.py")} != browser:
        raise AssertionError("Only browser tool declarations may use Python")
    reference = next(tool for tool in tools if tool.__name__ == "get_developer_reference")
    result = asyncio.run(reference(kind="unknown", topic="api"))
    if result.get("status") != "invalid_reference" or result["valid"]["cli"] != ["commands"]:
        raise AssertionError("Unexpected native reference tool result")
    print("All 16 server units loaded and offline Go lookup passed")


async def check_guidance(artifact, application):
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
    active = create_agent_context(
        framework=application.framework, agent_name=application.target.name, invocation_id="smoke",
        user_id="smoke", session_id="smoke", metadata={}, resources={}, skill_registry=application.skill_registry)
    with activate_context(active):
        catalog = await context.skills.list()
        skill = await context.skills.load("rulebook-design")
        reference = await context.skills.load_resource("rulebook-design", "references/wait-for.md")
        if len(catalog.items) != 6 or not skill.instructions or not reference.content:
            raise AssertionError("Incomplete embedded skill catalog")
    print("Embedded instructions, six skills and offline reference loading passed")


def main():
    sys.path.insert(0, sys.argv[1])
    os.environ["LITELLM_LOCAL_MODEL_COST_MAP"] = "True"
    for module in (
        "ssl", "harnest.runtime", "google.adk", "uvicorn", "httpx", "yaml",
        "openai", "pydantic_core", "cryptography.hazmat.bindings._rust",
        "grpc", "threadify._generated.sdk_pb2",
    ):
        importlib.import_module(module)

    from threadify import step

    @step("runtime_check", trigger_only=True)
    async def runtime_check(ctx):
        raise AssertionError("Registration ran the trigger-only callback")

    if runtime_check.name != "runtime_check" or not runtime_check.trigger_only:
        raise AssertionError("Unexpected SDK step definition")
    print("Agent runtime imports and trigger-only step registration passed")
    if len(sys.argv) > 2:
        check_native_tool(Path(sys.argv[2]))


if __name__ == "__main__":
    main()
