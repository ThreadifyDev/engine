from typing import Any
from harnest.agent import tool
from harnest.lib.process_client import ProcessClient, ProcessError


@tool
async def list_process_designs(search: str = "", limit: int = 20) -> dict[str, Any]:
    """Find the caller's saved process drafts by title, including after a save error.

    Returns bounded metadata from the 100 most recently updated drafts. Use the
    returned design_id with get_process_design or navigate_ui; never ask the user
    to copy an internal ID. Search is a case-insensitive title substring.
    """
    try:
        query = search.strip().casefold()[:200]
        limit = max(1, min(limit, 100))
        recent = await ProcessClient.list()
        matches = [p for p in recent if query in p.get("title", "").casefold()]
        return {"status": "ok", "items": [
            {"design_id": p["id"], "title": p["title"], "revision": p["revision"],
             "updated_at": p.get("updatedAt"), "path": "/u/processes/" + p["id"],
             "has_understanding": bool(p.get("hasUnderstanding")), "artifact_count": p.get("artifactCount", 0)}
            for p in matches[:limit]],
            "more_matches": len(matches) > limit, "scope": "Up to 100 most recently updated drafts owned by this caller."}
    except ProcessError as error:
        return {"status": "error", "http_status": error.status_code, "message": str(error)}
