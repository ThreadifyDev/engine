"""Check the packaged agent runtime and SDK in the isolated interpreter."""
import importlib
import os
import sys


def main():
    sys.path.insert(0, sys.argv[1])
    os.environ["LITELLM_LOCAL_MODEL_COST_MAP"] = "True"
    for module in (
        "ssl", "harnest.runtime", "google.adk", "uvicorn", "httpx", "yaml",
        "graphql", "openai", "pydantic_core", "cryptography.hazmat.bindings._rust",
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


if __name__ == "__main__":
    main()
