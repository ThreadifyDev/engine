from typing import Any

from harnest.agent import client_tool


@client_tool
def test_rulebook_draft(
    name: str,
    source: str,
    since: str = "7d",
    limit: int = 50,
) -> dict[str, Any]:
    """Validate and optionally backtest a complete @threadify/rules TypeScript rulebook in the CLI.

    The CLI compiles the rulebook source against the Engine's rulebook compiler
    and, when matching historical threads exist, evaluates it against recent
    threads without saving, writing, activating, or publishing any resource.

    Args:
        name: Logical rulebook name (used for compilation diagnostics and backtest matching).
        source: Complete TypeScript rulebook source importing from "@threadify/rules" and exporting rulebook(...).
        since: Lookback window for optional historical thread backtesting (default "7d").
        limit: Maximum number of historical threads to evaluate (default 50).
    """
    ...
