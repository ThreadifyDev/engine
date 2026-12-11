from typing import Any
from harnest.agent import client_tool


@client_tool
def open_rulebook_draft(source: str, expected_revision: int) -> dict[str, Any]:
    """Open and populate the frontend rulebook draft editor. Does not save or publish.

    The draft is a TypeScript code rulebook that the user copies into their repo and uploads
    with the CLI.

    Args:
        source: A complete TypeScript rulebook importing from "@threadify/rules" and exporting rulebook(...).
        expected_revision: Exact local draft revision from get_page_context; conflicts preserve newer user edits.
    """
    ...
