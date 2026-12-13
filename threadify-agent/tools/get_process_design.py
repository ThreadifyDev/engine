from typing import Any
from harnest.agent import tool
from harnest.lib.process_client import ProcessClient, ProcessError


@tool
async def get_process_design(design_id: str, artifact_id: str = "", include_intake: bool = False) -> dict[str, Any]:
    """Read a saved process understanding, artifacts, approval and task progress.

    Args:
        design_id: Exact saved process UUID from list_process_designs, creation, or current page context.
        include_intake: Read a bounded explanation and recent answers during onboarding.
        artifact_id: Optional exact artifact ID to read that file's source; otherwise returns metadata only.
    """
    try:
        process = await ProcessClient(design_id).get()
        # Large document bodies and task outputs belong in bounded specialist
        # contexts, never in the universal agent's conversation.
        if artifact_id:
            artifact = next((a for a in process.get("artifacts", []) if a["id"] == artifact_id), None)
            if artifact is None:
                raise ProcessError("Artifact not found in this process draft.")
            return {"id": process["id"], "revision": process["revision"], "artifact": artifact}
        understanding = process.get("understanding")
        def preview(items):
            return {"count": len(items), "preview": [item[:1000] for item in items[:10]],
                    "completeInDesigner": True}
        intake = {}
        if include_intake and not understanding:
            source = process.get("description", "")
            intake = {"intake": {"excerpt": source if len(source) <= 12000 else source[:6000] + "\n…\n" + source[-6000:],
                                 "truncated": len(source) > 12000, "pendingQuestion": process.get("intakeQuestion")}}
        return {**intake, "id": process["id"], "title": process["title"], "revision": process["revision"],
                "descriptionCharacters": len(process.get("description", "")),
                "approval": process.get("approval"), "receipts": process.get("receipts", []),
                "understanding": {"summary": understanding["summary"],
                                  "requirementCount": len(understanding["requirements"]),
                                  "questions": preview(understanding["questions"]), "gaps": preview(understanding["gaps"])} if understanding else None,
                "artifacts": [{"id": a["id"], "kind": a["kind"], "name": a["name"], "area": a["area"],
                               "summary": a.get("summary", ""),
                               "requirementCount": len(a["requirementIds"]), "dependencyCount": len(a["dependsOn"])}
                              for a in process.get("artifacts", [])],
                "documents": [{"id": d["id"], "name": d["name"], "size": d["size"], "status": d["status"],
                               "warnings": preview(d.get("warnings", []))} for d in process.get("documents", [])],
                "run": {"id": process["run"]["id"], "phase": process["run"]["phase"], "status": process["run"]["status"],
                        "total": len(process["run"]["tasks"]),
                        "completed": sum(t["status"] == "completed" for t in process["run"]["tasks"]),
                        "failed": preview([t["id"] + ": " + t.get("error", "Task failed")
                                           for t in process["run"]["tasks"] if t["status"] == "failed"])} if process.get("run") else None}
    except ProcessError as error:
        return {"status": "error", "message": str(error)}
