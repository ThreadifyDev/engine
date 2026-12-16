from typing import Any

from harnest.agent import client_tool


@client_tool
def propose_rulebook(
    name: str,
    source: str,
    summary: str = "",
    path: str = "",
) -> dict[str, Any]:
    """Propose a complete @threadify/rules TypeScript rulebook file for user review in the CLI.

    The agent never edits application files directly. This tool hands a complete
    @threadify/rules TypeScript rulebook to the CLI, which compiles it, shows the
    user the diff or proposed file contents, and writes the .rulebook.ts file to
    disk only after explicit user confirmation.

    Args:
        name: Logical rulebook name.
        source: Complete TypeScript rulebook source importing from "@threadify/rules" and exporting rulebook(...).
        summary: Concise summary of the rules, steps, and invariants proposed.
        path: Optional repository-relative destination path for the .rulebook.ts file.
    """
    ...
