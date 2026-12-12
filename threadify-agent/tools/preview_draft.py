from typing import Any, Literal

from harnest.agent import client_tool


@client_tool
def preview_draft(kind: Literal["rulebook", "profile"], source: str) -> dict[str, Any]:
    """Compile a complete TypeScript draft and render an editable preview card in chat.

    Uses the Engine's bounded rulebook/profile compiler and shared React renderers.
    A rulebook preview shows parsed rules, severity, timing and imports. A profile
    preview shows its overview layout, metric presentations and identity refs,
    without fabricated entity data. No resource is saved, published or activated.
    The frontend displays source editing, preview refresh and copy controls.
    Each call adds a new draft; it never overwrites an earlier card or page draft.
    Before revising a previous chat draft, call get_chat_drafts to recover edits.

    Args:
        kind: rulebook for @threadify/rules or profile for @threadify/profiles.
        source: Complete TypeScript source, at most 100000 bytes. Never JSX or HTML.
    """
    ...
