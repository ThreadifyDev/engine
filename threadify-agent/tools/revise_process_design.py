from typing import Any
from harnest.agent import tool
from harnest.lib.process_client import ProcessClient, ProcessError
from harnest.lib.process_design import AUTHOR, UNDERSTANDING, artifact_context, artifact_task_id, specialist, validate_understanding, text, source_text


@tool
async def revise_process_design(design_id: str, expected_revision: int, instructions: str,
                                artifact_id: str = "") -> dict[str, Any]:
    """Revise an understanding or one resource draft while preserving concurrent user edits.

    Understanding changes clear approval and need user confirmation again. Resource
    changes preserve the approved plan and affect source/notes only. No save/publish.

    Args:
        design_id: Exact saved process UUID.
        expected_revision: Current revision from get_process_design; stale edits are rejected.
        instructions: User's requested changes, without inventing new business policy.
        artifact_id: Exact artifact ID to revise its code; omit to revise understanding.
    """
    try:
        client = ProcessClient(design_id)
        process = await client.get()
        if type(expected_revision) is not int or process["revision"] != expected_revision:
            raise ProcessError("The process changed. Read the current draft before revising it.")
        text(instructions, "revision instructions", 12000)
        if (process.get("run") or {}).get("status") == "running":
            raise ProcessError("Cancel or finish the active process run before revising its understanding or code.")
        if not process.get("understanding"):
            raise ProcessError("Analyze the saved process first.")
        if artifact_id:
            artifact = next((a for a in process["artifacts"] if a["id"] == artifact_id), None)
            if not artifact:
                raise ProcessError("Artifact not found in this process draft.")
            refs = await client.references()
            async def check(value):
                return await client.validate_candidate(expected_revision, {**artifact, **value})

            result = await specialist(artifact_task_id(artifact_id), AUTHOR,
                                     {"approvedUnderstanding": artifact_context(process["understanding"], artifact), "assignment": artifact,
                                      "requestedChanges": instructions, "sdk": refs.get(artifact["kind"])},
                                     lambda value: {"source": source_text(value.get("source")),
                                                    "notes": text(value.get("notes", ""), "notes", 12000, empty=True)}, check=check)
            artifacts = [{**a, "source": result["source"], "notes": result["notes"]} if a["id"] == artifact_id else a for a in process["artifacts"]]
            updated = await client.edit(expected_revision, artifacts=artifacts)
        else:
            result = await specialist("understanding_revision", UNDERSTANDING,
                                     {"existingUnderstanding": process["understanding"], "userCorrections": instructions,
                                      "instruction": "Preserve existing requirements except those explicitly corrected. User corrections may cite source 'user-correction'."},
                                     validate_understanding)
            # Preserve the user's exact clarification as source evidence for a
            # later reanalysis, instead of reverting to an older document.
            description = process.get("description", "") + "\n\nUser clarification (supersedes conflicting earlier material):\n" + instructions
            for requirement in result["requirements"]:
                requirement["sources"] = ["description" if s == "user-correction" else s for s in requirement["sources"]]
            updated = await client.edit(expected_revision, description=description, understanding=result)
        validation = await client.validate(updated["revision"]) if artifact_id else None
        return {"status": "revised", "design_id": design_id, "revision": updated["revision"], "validation": validation,
                "repairAttempts": result.get("repairAttempts", 0),
                "next": "Review the changed understanding/code in the process designer. Any remaining validation errors need review after bounded author repairs; do not repeat repairs indefinitely. No resources were saved or activated."}
    except ProcessError as error:
        return {"status": "error", "message": str(error)}
