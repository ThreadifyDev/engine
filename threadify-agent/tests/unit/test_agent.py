import asyncio
from inspect import signature

import pytest


def test_compiled_agent_has_threadify_tool(agent, tools):
    assert agent.name == "threadify_agent"
    direct = {
        "search_threads",
        "get_oldest_thread",
        "get_thread",
        "get_entity_profile",
        "get_rulebook_violations",
        "get_developer_reference",
        "list_rulebooks",
        "get_rulebook",
        "list_entity_profile_types",
        "list_entity_profiles",
    }
    assert direct.issubset(tools)
    assert all(callable(tools[name]) for name in direct)


def test_threadify_tools_match_mcp_argument_names(agent, tools):
    expected = {
        "search_threads": {
            "rulebookName",
            "rulebookVersion",
            "status",
            "actor",
            "tags",
            "startedAfter",
            "startedBefore",
            "completedAfter",
            "completedBefore",
            "limit",
            "offset",
        },
        "get_oldest_thread": {
            "rulebookName",
            "rulebookVersion",
            "status",
            "actor",
            "tags",
            "startedAfter",
            "startedBefore",
            "completedAfter",
            "completedBefore",
        },
        "get_thread": {"id"},
        "get_entity_profile": {"refKey", "type", "range"},
        "get_rulebook_violations": {
            "rulebookName",
            "refKey",
            "refValue",
            "severity",
            "startedAfter",
            "startedBefore",
            "limit",
        },
    }
    compiled = {item.__name__: item for item in agent.tools}
    implementations = {**tools, **compiled}
    assert {
        name: set(signature(implementations[name]).parameters)
        for name in expected
    } == expected


def test_oldest_thread_uses_bounded_count_then_exact_offset(tools, caller):
    def page(request):
        thread = "oldest" if request.body["variables"]["offset"] == 2 else "newest"
        return 200, {"data": {"threads": {"threads": [{"id": thread}], "totalCount": 3}}}

    caller.respond = page
    result = asyncio.run(tools["get_oldest_thread"](status="COMPLETED"))
    calls = [r.body["variables"] for r in caller.calls]
    assert [call["offset"] for call in calls] == [0, 2]
    assert all(call["limit"] == 1 for call in calls)
    assert result["data"]["threads"]["threads"][0]["id"] == "oldest"
