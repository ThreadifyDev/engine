from typing import Any
from harnest.agent import tool
from harnest.lib.process_client import ProcessClient, ProcessError
from harnest.lib.process_design import analyze


@tool
async def analyze_process(design_id: str, restart: bool = False) -> dict[str, Any]:
    """Analyze source sections with parallel policy, integration, entity, and operations specialists.

    Runs a bounded wave and resumes the current saved analysis. When the result
    says in_progress, call this tool again with the same ID until understanding_ready.
    Hierarchical synthesis reconciles all specialties before resource planning.
    Never approves the resulting understanding or creates executable resources.

    Args:
        design_id: Exact saved process UUID from the process designer route or user.
        restart: Start a new analysis after completion only when the user explicitly requests reanalysis.
    """
    try:
        return await analyze(ProcessClient(design_id), restart=restart)
    except ProcessError as error:
        return {"status": "error", "message": str(error)}
