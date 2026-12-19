from typing import Any

from harnest.agent import client_tool


@client_tool(timeout_seconds=1800)
def ask_question(question: str, options: list[str] | None = None, multiple: bool = False) -> dict[str, Any]:
    """Ask the user a focused question in an interactive chat card and await their answer.

    Use whenever you need clarification, a preference, or a missing business
    decision. The card always supports a free-text answer; no choice is selected
    or submitted automatically. The result contains the user's submitted answer.
    Do not also repeat the question or its choices in prose. Do not continue
    dependent work before this tool returns. Question answers never grant
    approval to save, activate, or publish resources.

    Args:
        question: One self-contained question, 1–600 characters.
        options: Zero to eight distinct choices, each at most 200 characters.
        multiple: True to allow multiple selections; false for one choice.
    """
    ...
