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
        "search_docs",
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


def test_oldest_thread_calls_mcp_tool_with_filters(tools, caller):
    import json

    def respond_mcp(request):
        assert request.path == "/mcp"
        assert request.body["method"] == "tools/call"
        assert request.body["params"]["name"] == "get_oldest_thread"
        assert request.body["params"]["arguments"] == {"status": "COMPLETED"}
        payload = {"data": {"threads": {"threads": [{"id": "oldest"}], "totalCount": 3}}}
        return 200, {
            "jsonrpc": "2.0",
            "id": 1,
            "result": {"content": [{"type": "text", "text": json.dumps(payload)}]},
        }

    caller.respond = respond_mcp
    result = asyncio.run(tools["get_oldest_thread"](status="COMPLETED"))
    assert len(caller.calls) == 1
    assert result["data"]["threads"]["threads"][0]["id"] == "oldest"
