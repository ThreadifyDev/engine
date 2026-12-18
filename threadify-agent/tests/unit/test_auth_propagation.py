import asyncio

def test_all_queries_are_read_only_and_forward_the_request_credential(tools, caller):
    actions = {
        "list_entity_profile_types": {},
        "list_entity_profiles": {"type": "user"},
        "get_entity_profile": {"type": "user", "refKey": "alice"},
        "search_threads": {"rulebookVersion": 0, "tags": []},
        "get_oldest_thread": {},
        "get_rulebook_violations": {},
        "get_thread": {"id": "specific"},
        "list_rulebooks": {},
        "get_rulebook": {"id": "11111111-1111-4111-8111-111111111111"},
    }
    for name, arguments in actions.items():
        assert asyncio.run(tools[name](**arguments)) == {"data": {}}, name
    assert len(caller.calls) == len(actions)
    for request, name in zip(caller.calls, actions):
        assert request.headers["Authorization"] == "Bearer same-request-token"
        assert request.path == "/mcp"
        assert request.body["method"] == "tools/call"
        assert request.body["params"]["name"] == name
    assert caller.calls[3].body["params"]["arguments"] == {"rulebookVersion": 0, "limit": 50, "offset": 0}
