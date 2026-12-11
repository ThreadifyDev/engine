from typing import Any
from harnest.agent import tool
from harnest.lib.process_client import ProcessClient, ProcessError
from harnest.lib.process_design import text


@tool
async def create_process_design(title: str, description: str) -> dict[str, Any]:
    """Save a new process explanation from this conversation for analysis and review.

    Creates only an intake draft, never an approval or executable resource.
    Use an existing design ID for follow-up work instead of creating another draft.

    Args:
        title: Short name for the business process, up to 200 characters.
        description: The user's complete process explanation, preserving details and uncertainties.
    """
    try:
        text(title, "process name", 200)
        text(description, "process explanation", 2 * 1024 * 1024)
        if len(description.encode("utf-8")) > 2 * 1024 * 1024:
            raise ProcessError("The explanation exceeds 2 MiB. Upload separate process documents in the designer.")
        process = await ProcessClient.create(title, description)
        return {"status": "created", "design_id": process["id"], "revision": process["revision"],
                "title": process["title"], "path": "/u/processes/" + process["id"],
                "next": "Open this process for review or call analyze_process with its design_id. Documents can be uploaded in the designer."}
    except ProcessError as error:
        return {"status": "error", "message": str(error),
                "next": "If the connection was interrupted, check the process list before retrying creation; the draft may already be saved."}
