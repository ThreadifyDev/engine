from typing import Any

from harnest.agent import client_tool


@client_tool
def propose_code_change(
    path: str,
    summary: str,
    edits: list[dict[str, str]] | None = None,
    new_content: str = "",
) -> dict[str, Any]:
    """Propose a scoped Threadify instrumentation or integration change to a repository file.

    Use ONLY for Threadify-related edits in user code or config: initializing the
    Threadify SDK connection, wrapping actions in thread.step(...) / thread.can(...) /
    waitFor(...), adding OpenTelemetry threadify.* span attributes, configuring
    threadify-otel.yaml, creating/updating Threadify jobs or profiles, or aligning
    drifted step/context names with a rulebook. For .rulebook.ts files, always use
    propose_rulebook instead so the CLI compiles and validates TypeScript.

    The agent never writes files directly. For existing files, pass surgical
    search/replace hunks in `edits` (each with exact `old_text`, `new_text`, and
    optional `description`) so only the relevant lines change. For brand-new files
    (such as a Threadify helper module or threadify-otel.yaml), pass `new_content`.
    The CLI validates the patch, renders the diff and a clickable local review UI,
    and writes only the hunks the user explicitly approves.

    Args:
        path: Repository-relative target file path (not a .rulebook.ts file).
        summary: Short summary of why this Threadify change is recommended.
        edits: Surgical search/replace hunks for an existing file. Each item is an
            object with exact `old_text`, `new_text`, and optional `description`.
        new_content: Complete content when creating a brand-new file (ignored if
            the file already exists).
    """
    ...
