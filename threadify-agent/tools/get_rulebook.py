from typing import Any
from uuid import UUID
from harnest.agent import tool
from harnest.lib.threadify_tooling import execute_threadify_query, tool_error


# The same rulebook read the dashboard and the CLI use.
_QUERY = """
query GetRulebook($id: ID!, $version: Int) {
  rulebook(id: $id, version: $version) {
    rulebook { id name description latestVersion liveVersion isOwner createdAt updatedAt }
    version {
      version
      status
      origin
      gitCommit
      sourceFormat
      source
      contentHash
      createdAt
      createdBy
      publishedAt
      publishedBy
      imports { name version }
      rules { name description severity on before after { steps stepStatus wait waitMs } }
    }
    reach {
      followingLatest { name version status pinnedVersion }
      pinned { name version status pinnedVersion }
    }
  }
}
"""


@tool
async def get_rulebook(id: str, version: int | None = None) -> dict[str, Any]:
    """Read a rulebook's TypeScript source, rules and metadata, including an optional exact version.

    Args:
        id: Exact rulebook UUID from list_rulebooks or a thread's rulebookId.
        version: Positive version number; omit to read the latest version.
    """
    try:
        rulebook_id = str(UUID(id))
    except (ValueError, TypeError, AttributeError):
        return tool_error("id must be a rulebook UUID.")
    if version is not None and (isinstance(version, bool) or not isinstance(version, int) or version < 1):
        return tool_error("version must be a positive integer.")
    variables: dict[str, Any] = {"id": rulebook_id}
    if version is not None:
        variables["version"] = version
    return await execute_threadify_query(_QUERY, variables)
