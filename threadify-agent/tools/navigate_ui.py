from typing import Any
from harnest.agent import client_tool


@client_tool
def navigate_ui(page: str, id: str = "", profile_type: str = "", ref_key: str = "") -> dict[str, Any]:
    """Navigate the connected Threadify UI to an allowlisted workspace page.

    Use processes to open setup and saved drafts in the agent sidebar.
    Use process with the saved ID to open a specific review.

    Args:
        page: One of dashboard, threads, thread, rulebooks, rulebook, profiles, entity_profile, trace_settings, processes, process.
        id: Exact resource UUID, required for thread, rulebook and process pages.
        profile_type: Exact entity profile type name, required for entity_profile.
        ref_key: Entity identifier value (not field name), required for entity_profile.
    """
    ...
