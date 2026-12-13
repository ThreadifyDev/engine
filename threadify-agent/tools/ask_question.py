from typing import Any

from harnest.agent import client_tool


@client_tool
def ask_question(question: str, options: list[str] | None = None, multiple: bool = False, design_id: str = "") -> dict[str, Any]:
    """Ask the user a focused question in an interactive chat card and await their answer.

    Use whenever you need clarification, a preference, or a missing business
    decision. The card always supports a free-text answer; no choice is selected
    or submitted automatically. The result contains the user's submitted answer.
    Do not also repeat the question or its choices in prose. Do not continue
    dependent work before this tool returns. This is not resource approval or
    authorization to bypass the designer's explicit review controls.

    Args:
        question: One self-contained question, 1–600 characters.
        options: Zero to eight distinct choices, each at most 200 characters.
        design_id: Saved process UUID only for an intake question. Its answer becomes source evidence.
        multiple: True to allow multiple selections; false for one choice.
    """
    ...
