from typing import Any

from harnest.agent import client_tool


@client_tool
def test_rulebook_draft(
    name: str,
    source: str,
    since: str = "7d",
    limit: int = 50,
    rulebook: str = "",
    step: str = "",
    refs: list[str] | None = None,
    tag: str = "",
) -> dict[str, Any]:
    """Validate and optionally backtest a complete @threadify/rules TypeScript rulebook in the CLI.

    The CLI compiles the rulebook source against the Engine's rulebook compiler
    and, when matching historical threads exist, evaluates it against recent
    threads without saving, writing, activating, or publishing any resource.

    By default it selects threads that ran under the draft's own rulebook name. A
    new rulebook has none, so pass step, refs, tag, or rulebook to choose threads.
    Filters combine: a thread must match all of them. Once any filter is set, the
    draft's own name no longer limits the selection. The result returns the
    selectors used. Zero threads tested is not a pass.

    Args:
        name: Logical rulebook name (used for compilation diagnostics and backtest matching).
        source: Complete TypeScript rulebook source importing from "@threadify/rules" and exporting rulebook(...).
        since: Lookback window for optional historical thread backtesting (default "7d").
        limit: Maximum number of historical threads to evaluate (default 50, max 200).
        rulebook: Exact name of the rulebook the threads ran under, or "*" for every rulebook.
        step: Exact name of a step the threads contain.
        refs: Business references the threads carry, each as "key=value", for example "order_id=123".
        tag: Tag the threads carry.
    """
    ...
