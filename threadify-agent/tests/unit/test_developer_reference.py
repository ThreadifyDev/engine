import asyncio


def test_go_reference_tool_rejects_unlisted_sources(tools):
    reference = tools["get_developer_reference"]
    result = asyncio.run(reference(kind="other", topic="api"))
    assert result["status"] == "invalid_reference"
    assert result["valid"]["cli"] == ["commands"]
    assert "triggered" in result["valid"]["go"]
    assert "browser" in result["valid"]["javascript"]
    assert "browser" not in result["valid"]["python"]
