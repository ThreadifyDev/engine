from typing import Any
from harnest.agent import tool
from harnest.lib.process_client import ProcessClient, ProcessError
from harnest.lib.process_design import generate


@tool
async def generate_process_resources(design_id: str, restart: bool = False) -> dict[str, Any]:
    """Draft resources concurrently from the user's approved process understanding.

    Requires server-recorded understanding approval. Every specialist starts with
    fresh context and real Engine SDK types. Resume in_progress results with the
    same ID. Produces editable code and validation; never saves or activates resources.

    Args:
        design_id: Exact saved process UUID from the process designer route or user.
        restart: Regenerate completed drafts only when the user explicitly asks to replace them.
    """
    try:
        return await generate(ProcessClient(design_id), restart=restart)
    except ProcessError as error:
        return {"status": "error", "message": str(error)}
