from typing import Any

from harnest.agent import client_tool


@client_tool
def propose_code_change(
    summary: str = "",
    files: list[dict[str, Any]] | None = None,
) -> dict[str, Any]:
    """Propose a scoped Threadify instrumentation or integration change to one or more repository files.

    Use ONLY for Threadify-related edits in user code or config: initializing the
    Threadify SDK connection, wrapping actions in `conn.step` / `thread.step` /
    `threadify.RunStep` / `threadify.RunStepAs` / `can` / `waitFor`, adding OpenTelemetry threadify.* span attributes, configuring
    threadify-otel.toml or threadify/otel/<service>.toml, creating/updating Threadify jobs or profiles, or aligning
    drifted step/context names with a rulebook. For .rulebook.ts files, always use
    propose_rulebook instead so the CLI compiles and validates TypeScript.

    The agent never writes files directly. Put every file of one logical change in
    `files` (for example a thin startup module exporting the shared Threadify
    connection plus the business handlers that call the SDK directly—do not invent
    a wrapper class or custom recordStep abstraction, and check your diff so no
    wrapped call drops or shadows return values or IDs): the CLI shows one diff,
    builds a `git apply`-compatible `.patch`, and applies, saves, or reverts
    (`/undo`) the whole change atomically after the user approves.

    Args:
        summary: Short summary of why this Threadify change is recommended.
        files: Non-empty list of file entries. Each entry is an object with a
            repository-relative `path` (not a .rulebook.ts file), an optional
            `summary`, and either `edits` (for an existing file) or `new_content`
            (for a brand-new file). `edits` is a list of objects with exact
            `old_text` and `new_text`; each `old_text` must match exactly once, and
            edits apply in order. One entry per path.
    """
    ...
