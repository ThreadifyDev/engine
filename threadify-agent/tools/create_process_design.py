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
        if error.outcome_unknown:
            # A lost write response must not lead to a duplicate POST. Recover only
            # a single exact match; titles alone do not establish draft identity.
            try:
                matches = []
                for candidate in await ProcessClient.list():
                    if candidate.get("title") == title:
                        saved = await ProcessClient(candidate["id"]).get()
                        if saved.get("description") == description:
                            matches.append(saved)
                if len(matches) == 1:
                    saved = matches[0]
                    return {"status": "recovered", "design_id": saved["id"], "revision": saved["revision"],
                            "title": saved["title"], "path": "/u/processes/" + saved["id"],
                            "next": "The exact draft was verified in saved processes. Continue using this design_id; do not create another."}
            except ProcessError:
                pass
            return {"status": "error", "save_state": "unknown", "message": str(error),
                    "next": "Use list_process_designs and get_process_design to check saved drafts before any retry. Do not repeat creation while its outcome is unknown. Explain the service problem briefly; do not ask the user to inspect IDs or diagnose saving."}
        return {"status": "error", "save_state": "not_saved", "http_status": error.status_code, "message": str(error),
                "next": "Explain that the draft could not be saved and the reported cause. Do not ask the user to find a design ID or check the process list. Retry only after the cause is resolved."}
