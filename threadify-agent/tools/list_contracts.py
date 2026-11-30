from typing import Any
from harnest.agent import tool
from harnest.lib.threadify_tooling import bounded_limit, bounded_offset, execute_threadify_query


# The same rulebook list the dashboard and the CLI use.
_QUERY = """
query ListRulebooks($search: String, $limit: Int, $offset: Int) {
  rulebooks(search: $search, limit: $limit, offset: $offset) {
    totalCount
    items { id name description latestVersion liveVersion createdAt updatedAt }
  }
}
"""


@tool
async def list_contracts(search: str = "", limit: int = 20, offset: int = 0) -> dict[str, Any]:
    """Find accessible rulebooks (contracts) and their exact IDs before reading or opening one.

    Args:
        search: Rulebook name search text; empty lists accessible rulebooks.
        limit: Page size, bounded to 1..100.
        offset: Zero-based result offset.
    """
    variables: dict[str, Any] = {"limit": bounded_limit(limit), "offset": bounded_offset(offset)}
    text = search.strip()[:500] if isinstance(search, str) else ""
    if text:
        variables["search"] = text
    return await execute_threadify_query(_QUERY, variables)
