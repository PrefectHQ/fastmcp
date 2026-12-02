import copy
import json

import pytest
from mcp_types import Annotations, ImageContent, TextContent
from pydantic import BaseModel, TypeAdapter, create_model

from fastmcp import Client, FastMCP
from fastmcp.prompts import Message, PromptResult
from fastmcp.resources import ResourceContent, ResourceResult
from fastmcp.tools import ToolResult


@pytest.fixture(params=["tool", "resource", "message", "prompt"])
def result_model(request: pytest.FixtureRequest) -> BaseModel:
    if request.param == "tool":
        return ToolResult(
            content=[
                TextContent(
                    type="text",
                    text="hello",
                    annotations=Annotations(audience=["assistant"], priority=0.7),
                    meta={"source": {"name": "stored"}},
                )
            ],
            structured_content={"answer": 42},
            meta={"owner": "docs"},
            is_error=True,
        )
    if request.param == "resource":
        return ResourceResult(
            [
                ResourceContent(
                    "hello", mime_type="text/markdown", meta={"owner": "docs"}
                )
            ],
            meta={"revision": 1},
            ttl_ms=50,
            cache_scope="public",
        )
    if request.param == "message":
        return Message("hello", role="assistant")
    return PromptResult(
        [
            Message("hello"),
            Message(
                ImageContent(type="image", data="aGVsbG8=", mime_type="image/png"),
                role="assistant",
            ),
        ],
        description="Stored conversation",
        meta={"owner": "docs"},
    )


@pytest.mark.parametrize(
    "mode",
    [
        "python",
        "json",
        "adapter_python",
        "adapter_json",
        "nested_python",
        "nested_json",
    ],
)
def test_result_model_serialization_roundtrip(result_model: BaseModel, mode: str):
    model_type = type(result_model)
    serialized = result_model.model_dump()
    original = copy.deepcopy(serialized)
    if mode == "python":
        restored = model_type.model_validate(serialized)
    elif mode == "json":
        restored = model_type.model_validate_json(result_model.model_dump_json())
    elif mode == "adapter_python":
        restored = TypeAdapter(model_type).validate_python(serialized)
    elif mode == "adapter_json":
        restored = TypeAdapter(model_type).validate_json(result_model.model_dump_json())
    else:
        envelope = create_model("StoredResult", result=(model_type, ...))
        if mode == "nested_python":
            restored = getattr(
                envelope.model_validate({"result": serialized}), "result"
            )
        else:
            restored = getattr(
                envelope.model_validate_json(json.dumps({"result": serialized})),
                "result",
            )

    assert type(restored) is model_type
    assert restored.model_dump() == original
    assert serialized == original


def test_resource_result_python_roundtrip_keeps_binary_content():
    result = ResourceResult([ResourceContent(b"\x00\xff")])
    restored = ResourceResult.model_validate(result.model_dump())
    assert type(restored.contents[0].content) is bytes
    assert restored.contents[0].content == b"\x00\xff"


@pytest.mark.parametrize("payload", [{"value": 1}, [{"type": "text", "text": "raw"}]])
def test_direct_constructor_still_serializes_arbitrary_payload(payload):
    message_content = Message(payload).content
    tool_content = ToolResult(content=payload).content[0]
    assert isinstance(message_content, TextContent)
    assert isinstance(tool_content, TextContent)
    assert json.loads(message_content.text) == payload
    assert json.loads(tool_content.text) == payload


def test_direct_constructor_still_requires_wrapped_resource_and_prompt_items():
    with pytest.raises(TypeError, match="must be ResourceContent"):
        ResourceResult([{"content": "raw"}])  # ty: ignore[invalid-argument-type]
    with pytest.raises(TypeError, match="must be Message"):
        PromptResult([{"content": "raw"}])  # ty: ignore[invalid-argument-type]


def test_validating_arbitrary_payload_still_uses_constructor_normalization():
    payload = {"value": [1, 2]}
    message = Message.model_validate({"content": payload})
    tool = ToolResult.model_validate({"content": [payload]})
    assert isinstance(message.content, TextContent)
    assert isinstance(tool.content[0], TextContent)
    assert json.loads(message.content.text) == payload
    assert json.loads(tool.content[0].text) == [payload]


async def test_restored_results_reach_clients_without_reencoding_content():
    server = FastMCP("Stored results")
    stored_tool = ToolResult(
        content=[TextContent(type="text", text="tool")]
    ).model_dump_json()
    stored_resource = ResourceResult("resource").model_dump_json()
    stored_prompt = PromptResult(
        [Message("prompt", role="assistant")]
    ).model_dump_json()

    @server.tool
    def stored() -> ToolResult:
        return ToolResult.model_validate_json(stored_tool)

    @server.resource("data://stored")
    def resource() -> ResourceResult:
        return ResourceResult.model_validate_json(stored_resource)

    @server.prompt
    def prompt() -> PromptResult:
        return PromptResult.model_validate_json(stored_prompt)

    async with Client(server) as client:
        tool = await client.call_tool("stored")
        (resource_content,) = await client.read_resource("data://stored")
        rendered = await client.get_prompt("prompt")

    assert tool.content == [TextContent(type="text", text="tool")]
    assert resource_content.text == "resource"
    assert rendered.messages[0].content == TextContent(type="text", text="prompt")
    assert rendered.messages[0].role == "assistant"
