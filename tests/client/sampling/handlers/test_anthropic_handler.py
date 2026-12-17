import json
from typing import Any
from unittest.mock import MagicMock

import httpx
import httpx2
import pytest
from anthropic import AsyncAnthropic, DefaultAsyncHttpxClient
from anthropic.types import Message, TextBlock, ToolUseBlock, Usage
from mcp_types import (
    AudioContent,
    CreateMessageRequestParams,
    CreateMessageResult,
    CreateMessageResultWithTools,
    EmbeddedResource,
    ImageContent,
    ModelHint,
    ModelPreferences,
    SamplingMessage,
    TextContent,
    TextResourceContents,
    Tool,
    ToolChoice,
    ToolResultContent,
    ToolUseContent,
)

from fastmcp.client.sampling.handlers.anthropic import (
    AnthropicSamplingHandler,
    _image_content_to_anthropic_block,
)


def test_convert_sampling_messages_to_anthropic_messages():
    msgs = AnthropicSamplingHandler._convert_to_anthropic_messages(
        messages=[
            SamplingMessage(
                role="user", content=TextContent(type="text", text="hello")
            ),
            SamplingMessage(
                role="assistant", content=TextContent(type="text", text="ok")
            ),
        ],
    )

    assert msgs == [
        {"role": "user", "content": "hello"},
        {"role": "assistant", "content": "ok"},
    ]


def test_image_content_to_anthropic_block():
    block = _image_content_to_anthropic_block(
        ImageContent(type="image", data="YWJj", mime_type="image/png")
    )

    assert block == {
        "type": "image",
        "source": {
            "type": "base64",
            "media_type": "image/png",
            "data": "YWJj",
        },
    }


def test_image_content_unsupported_mime_type_raises():
    with pytest.raises(ValueError, match="Unsupported image MIME type"):
        _image_content_to_anthropic_block(
            ImageContent(type="image", data="YWJj", mime_type="image/bmp")
        )


def test_convert_single_image_content_to_anthropic_message():
    msgs = AnthropicSamplingHandler._convert_to_anthropic_messages(
        messages=[
            SamplingMessage(
                role="user",
                content=ImageContent(type="image", data="YWJj", mime_type="image/png"),
            )
        ],
    )

    assert len(msgs) == 1
    assert msgs[0] == {
        "role": "user",
        "content": [
            {
                "type": "image",
                "source": {
                    "type": "base64",
                    "media_type": "image/png",
                    "data": "YWJj",
                },
            }
        ],
    }


def test_convert_single_audio_content_raises():
    with pytest.raises(ValueError, match="AudioContent is not supported"):
        AnthropicSamplingHandler._convert_to_anthropic_messages(
            messages=[
                SamplingMessage(
                    role="user",
                    content=AudioContent(
                        type="audio", data="YWJj", mime_type="audio/wav"
                    ),
                )
            ],
        )


def test_convert_list_content_with_image_and_text():
    msgs = AnthropicSamplingHandler._convert_to_anthropic_messages(
        messages=[
            SamplingMessage(
                role="user",
                content=[
                    TextContent(type="text", text="Describe this image"),
                    ImageContent(type="image", data="YWJj", mime_type="image/jpeg"),
                ],
            )
        ],
    )

    assert len(msgs) == 1
    assert msgs[0] == {
        "role": "user",
        "content": [
            {"type": "text", "text": "Describe this image"},
            {
                "type": "image",
                "source": {
                    "type": "base64",
                    "media_type": "image/jpeg",
                    "data": "YWJj",
                },
            },
        ],
    }


def test_convert_list_content_with_audio_raises():
    with pytest.raises(ValueError, match="AudioContent is not supported"):
        AnthropicSamplingHandler._convert_to_anthropic_messages(
            messages=[
                SamplingMessage(
                    role="user",
                    content=[
                        TextContent(type="text", text="Listen to this"),
                        AudioContent(type="audio", data="YWJj", mime_type="audio/wav"),
                    ],
                )
            ],
        )


def test_convert_image_in_assistant_message_raises():
    with pytest.raises(ValueError, match="ImageContent is only supported in user"):
        AnthropicSamplingHandler._convert_to_anthropic_messages(
            messages=[
                SamplingMessage(
                    role="assistant",
                    content=ImageContent(
                        type="image", data="YWJj", mime_type="image/png"
                    ),
                )
            ],
        )


def test_convert_list_image_in_assistant_message_raises():
    with pytest.raises(ValueError, match="ImageContent is only supported in user"):
        AnthropicSamplingHandler._convert_to_anthropic_messages(
            messages=[
                SamplingMessage(
                    role="assistant",
                    content=[
                        TextContent(type="text", text="Here's the image"),
                        ImageContent(type="image", data="YWJj", mime_type="image/png"),
                    ],
                )
            ],
        )


@pytest.mark.parametrize(
    "prefs,expected",
    [
        ("claude-3-5-sonnet-20241022", "claude-3-5-sonnet-20241022"),
        (
            ModelPreferences(hints=[ModelHint(name="claude-3-5-sonnet-20241022")]),
            "claude-3-5-sonnet-20241022",
        ),
        (["claude-3-5-sonnet-20241022", "other"], "claude-3-5-sonnet-20241022"),
        (None, "fallback-model"),
        (["unknown-model"], "fallback-model"),
    ],
)
def test_select_model_from_preferences(prefs: Any, expected: str) -> None:
    mock_client = MagicMock(spec=AsyncAnthropic)
    handler = AnthropicSamplingHandler(
        default_model="fallback-model", client=mock_client
    )
    assert handler._select_model_from_preferences(prefs) == expected


def test_message_to_create_message_result():
    mock_client = MagicMock(spec=AsyncAnthropic)
    handler = AnthropicSamplingHandler(
        default_model="fallback-model", client=mock_client
    )

    message = Message(
        id="msg_123",
        type="message",
        role="assistant",
        content=[TextBlock(type="text", text="HELPFUL CONTENT FROM A VERY SMART LLM")],
        model="claude-3-5-sonnet-20241022",
        stop_reason="end_turn",
        stop_sequence=None,
        usage=Usage(input_tokens=10, output_tokens=20),
    )

    result: CreateMessageResult = handler._message_to_create_message_result(message)
    assert result == CreateMessageResult(
        content=TextContent(type="text", text="HELPFUL CONTENT FROM A VERY SMART LLM"),
        role="assistant",
        model="claude-3-5-sonnet-20241022",
        stop_reason="endTurn",
    )


@pytest.mark.parametrize(
    ("anthropic_stop_reason", "expected"),
    [
        ("end_turn", "endTurn"),
        ("stop_sequence", "stopSequence"),
        ("max_tokens", "maxTokens"),
    ],
)
def test_message_to_create_message_result_maps_stop_reason(
    anthropic_stop_reason: Any, expected: str
):
    """Without tools, a reply cut off at max_tokens must say so too."""
    message = Message(
        id="msg_123",
        type="message",
        role="assistant",
        content=[TextBlock(type="text", text="partial")],
        model="claude-3-5-sonnet-20241022",
        stop_reason=anthropic_stop_reason,
        stop_sequence="END" if anthropic_stop_reason == "stop_sequence" else None,
        usage=Usage(input_tokens=10, output_tokens=20),
    )

    result = AnthropicSamplingHandler._message_to_create_message_result(message)

    assert result.stop_reason == expected


def test_message_to_result_with_tools():
    message = Message(
        id="msg_123",
        type="message",
        role="assistant",
        content=[
            TextBlock(type="text", text="I'll help you with that."),
            ToolUseBlock(
                type="tool_use",
                id="toolu_123",
                name="get_weather",
                input={"location": "San Francisco"},
            ),
        ],
        model="claude-3-5-sonnet-20241022",
        stop_reason="tool_use",
        stop_sequence=None,
        usage=Usage(input_tokens=10, output_tokens=20),
    )

    result: CreateMessageResultWithTools = (
        AnthropicSamplingHandler._message_to_result_with_tools(message)
    )

    assert result.role == "assistant"
    assert result.model == "claude-3-5-sonnet-20241022"
    assert result.stop_reason == "toolUse"
    content = result.content_as_list
    assert len(content) == 2
    assert content[0] == TextContent(type="text", text="I'll help you with that.")
    assert content[1] == ToolUseContent(
        type="tool_use",
        id="toolu_123",
        name="get_weather",
        input={"location": "San Francisco"},
    )


@pytest.mark.parametrize(
    ("anthropic_stop_reason", "expected"),
    [
        ("end_turn", "endTurn"),
        ("stop_sequence", "stopSequence"),
        ("max_tokens", "maxTokens"),
        ("tool_use", "toolUse"),
    ],
)
def test_message_to_result_with_tools_maps_stop_reason(
    anthropic_stop_reason: Any, expected: str
):
    message = Message(
        id="msg_123",
        type="message",
        role="assistant",
        content=[TextBlock(type="text", text="done")],
        model="claude-3-5-sonnet-20241022",
        stop_reason=anthropic_stop_reason,
        stop_sequence="END" if anthropic_stop_reason == "stop_sequence" else None,
        usage=Usage(input_tokens=10, output_tokens=20),
    )

    result = AnthropicSamplingHandler._message_to_result_with_tools(message)

    assert result.stop_reason == expected


def test_convert_tool_choice_auto():
    result = AnthropicSamplingHandler._convert_tool_choice_to_anthropic(
        MagicMock(mode="auto")
    )
    assert result is not None
    assert result["type"] == "auto"


def test_convert_tool_choice_required():
    result = AnthropicSamplingHandler._convert_tool_choice_to_anthropic(
        MagicMock(mode="required")
    )
    assert result is not None
    assert result["type"] == "any"


def test_convert_tool_choice_none():
    result = AnthropicSamplingHandler._convert_tool_choice_to_anthropic(
        MagicMock(mode="none")
    )
    assert result == {"type": "none"}


def test_convert_tool_choice_without_mode_defaults_to_auto():
    """`mode` is optional in the MCP schema; leaving it out means auto."""
    result = AnthropicSamplingHandler._convert_tool_choice_to_anthropic(ToolChoice())
    assert result == {"type": "auto"}


def test_convert_tool_choice_unknown_raises():
    with pytest.raises(ValueError, match="Unsupported tool_choice mode"):
        AnthropicSamplingHandler._convert_tool_choice_to_anthropic(
            MagicMock(mode="unknown")
        )


def test_convert_tools_to_anthropic():
    from mcp_types import Tool

    tools = [
        Tool(
            name="get_weather",
            description="Get the current weather",
            input_schema={
                "type": "object",
                "properties": {"location": {"type": "string"}},
                "required": ["location"],
            },
        )
    ]

    result = AnthropicSamplingHandler._convert_tools_to_anthropic(tools)

    assert len(result) == 1
    assert result[0]["name"] == "get_weather"
    assert result[0]["description"] == "Get the current weather"
    assert result[0]["input_schema"] == {
        "type": "object",
        "properties": {"location": {"type": "string"}},
        "required": ["location"],
    }


def test_convert_messages_with_tool_use_content():
    """Test converting messages that include tool use content from assistant."""
    msgs = AnthropicSamplingHandler._convert_to_anthropic_messages(
        messages=[
            SamplingMessage(
                role="assistant",
                content=ToolUseContent(
                    type="tool_use",
                    id="toolu_123",
                    name="get_weather",
                    input={"location": "NYC"},
                ),
            ),
        ],
    )

    assert len(msgs) == 1
    assert msgs[0]["role"] == "assistant"
    assert msgs[0]["content"] == [
        {
            "type": "tool_use",
            "id": "toolu_123",
            "name": "get_weather",
            "input": {"location": "NYC"},
        }
    ]


def test_convert_messages_with_tool_result_content():
    """Test converting messages that include tool result content from user."""
    msgs = AnthropicSamplingHandler._convert_to_anthropic_messages(
        messages=[
            SamplingMessage(
                role="user",
                content=ToolResultContent(
                    type="tool_result",
                    tool_use_id="toolu_123",
                    content=[TextContent(type="text", text="72F and sunny")],
                ),
            ),
        ],
    )

    assert len(msgs) == 1
    assert msgs[0]["role"] == "user"
    assert msgs[0]["content"] == [
        {
            "type": "tool_result",
            "tool_use_id": "toolu_123",
            "content": "72F and sunny",
            "is_error": False,
        }
    ]


@pytest.mark.parametrize(
    ("result_content", "expected_content"),
    [
        pytest.param(
            [ImageContent(type="image", data="YWJj", mime_type="image/png")],
            [
                {
                    "type": "image",
                    "source": {
                        "type": "base64",
                        "media_type": "image/png",
                        "data": "YWJj",
                    },
                }
            ],
            id="image-only",
        ),
        pytest.param(
            [
                TextContent(type="text", text="caption"),
                ImageContent(type="image", data="YWJj", mime_type="image/jpeg"),
            ],
            [
                {"type": "text", "text": "caption"},
                {
                    "type": "image",
                    "source": {
                        "type": "base64",
                        "media_type": "image/jpeg",
                        "data": "YWJj",
                    },
                },
            ],
            id="text-and-image",
        ),
    ],
)
@pytest.mark.parametrize("as_block_list", [False, True], ids=["single", "list"])
def test_convert_tool_result_preserves_nested_images(
    result_content: list[TextContent | ImageContent],
    expected_content: list[dict[str, Any]],
    as_block_list: bool,
):
    tool_result = ToolResultContent(
        type="tool_result", tool_use_id="toolu_image", content=result_content
    )
    message_content = [tool_result] if as_block_list else tool_result

    messages = AnthropicSamplingHandler._convert_to_anthropic_messages(
        messages=[SamplingMessage(role="user", content=message_content)]
    )

    assert messages == [
        {
            "role": "user",
            "content": [
                {
                    "type": "tool_result",
                    "tool_use_id": "toolu_image",
                    "content": expected_content,
                    "is_error": False,
                }
            ],
        }
    ]


@pytest.mark.parametrize(
    "result_content",
    [
        pytest.param(
            [AudioContent(type="audio", data="YWJj", mime_type="audio/wav")],
            id="audio-only",
        ),
        pytest.param(
            [
                TextContent(type="text", text="caption"),
                AudioContent(type="audio", data="YWJj", mime_type="audio/wav"),
            ],
            id="text-and-audio",
        ),
    ],
)
@pytest.mark.parametrize("as_block_list", [False, True], ids=["single", "list"])
def test_convert_tool_result_rejects_audio(
    result_content: list[TextContent | AudioContent],
    as_block_list: bool,
):
    """Audio nested in a tool result must fail loudly instead of being dropped."""
    tool_result = ToolResultContent(
        type="tool_result", tool_use_id="toolu_audio", content=result_content
    )
    message_content = [tool_result] if as_block_list else tool_result

    with pytest.raises(
        ValueError, match="AudioContent in tool results is not supported by Anthropic"
    ):
        AnthropicSamplingHandler._convert_to_anthropic_messages(
            messages=[SamplingMessage(role="user", content=message_content)]
        )


def test_convert_messages_raises_on_unsupported_content_type():
    """Unsupported content types should raise ValueError.

    SamplingMessage validates content against a union of known types, so
    we use model_construct to bypass validation and simulate a future
    SDK content type that the handler doesn't know about yet.
    """
    embedded = EmbeddedResource(
        type="resource",
        resource=TextResourceContents(
            uri="file:///test.txt", text="hello", mime_type="text/plain"
        ),
    )
    # Must be inside a list content — single-content messages hit a
    # different check.  Use model_construct to bypass Pydantic's
    # union validation (EmbeddedResource is not in the content union).
    msg = SamplingMessage.model_construct(
        role="user",
        content=[TextContent(type="text", text="prefix"), embedded],
    )

    with pytest.raises(ValueError, match="Unsupported content type for Anthropic"):
        AnthropicSamplingHandler._convert_to_anthropic_messages([msg])


@pytest.mark.parametrize("temperature", [None, 0.0, 0.5])
async def test_handler_preserves_temperature_on_the_wire(temperature: float | None):
    requests: list[dict[str, Any]] = []
    # Anthropic 0.x uses httpx; 1.x uses httpx2. Exercise the installed SDK.
    http: Any = (
        httpx if issubclass(DefaultAsyncHttpxClient, httpx.AsyncClient) else httpx2
    )

    def capture(request):
        requests.append(json.loads(request.content))
        return http.Response(
            200,
            json={
                "id": "msg_123",
                "type": "message",
                "role": "assistant",
                "content": [{"type": "text", "text": "hi"}],
                "model": "claude-sonnet-4-5",
                "stop_reason": "end_turn",
                "stop_sequence": None,
                "usage": {"input_tokens": 1, "output_tokens": 1},
            },
        )

    async with AsyncAnthropic(
        api_key="test-key",
        http_client=DefaultAsyncHttpxClient(transport=http.MockTransport(capture)),
    ) as sdk:
        handler = AnthropicSamplingHandler(
            default_model="claude-sonnet-4-5", client=sdk
        )
        messages = [
            SamplingMessage(role="user", content=TextContent(type="text", text="hello"))
        ]
        params = CreateMessageRequestParams(
            messages=messages,
            max_tokens=100,
            temperature=temperature,
            system_prompt="Be concise",
            stop_sequences=["STOP"],
        )
        result = await handler(messages, params, context=None)

    expected = {
        "model": "claude-sonnet-4-5",
        "messages": [{"role": "user", "content": "hello"}],
        "max_tokens": 100,
        "system": "Be concise",
        "stop_sequences": ["STOP"],
    }
    if temperature is not None:
        expected["temperature"] = temperature
    assert requests == [expected]
    assert result.content == TextContent(type="text", text="hi")


async def test_handler_keeps_tools_when_tool_choice_is_none():
    """tool_choice "none" must not strip tools from the request.

    A history containing tool_use/tool_result blocks is only valid if the
    tools are still declared; dropping them made Anthropic reject the
    request with a 400.
    """
    requests: list[dict[str, Any]] = []
    # Anthropic 0.x uses httpx; 1.x uses httpx2. Exercise the installed SDK.
    http: Any = (
        httpx if issubclass(DefaultAsyncHttpxClient, httpx.AsyncClient) else httpx2
    )

    def capture(request):
        requests.append(json.loads(request.content))
        return http.Response(
            200,
            json={
                "id": "msg_123",
                "type": "message",
                "role": "assistant",
                "content": [{"type": "text", "text": "hi"}],
                "model": "claude-sonnet-4-5",
                "stop_reason": "end_turn",
                "stop_sequence": None,
                "usage": {"input_tokens": 1, "output_tokens": 1},
            },
        )

    async with AsyncAnthropic(
        api_key="test-key",
        http_client=DefaultAsyncHttpxClient(transport=http.MockTransport(capture)),
    ) as sdk:
        handler = AnthropicSamplingHandler(
            default_model="claude-sonnet-4-5", client=sdk
        )
        messages = [
            SamplingMessage(
                role="assistant",
                content=ToolUseContent(
                    type="tool_use",
                    id="toolu_123",
                    name="get_weather",
                    input={"location": "NYC"},
                ),
            ),
            SamplingMessage(
                role="user",
                content=ToolResultContent(
                    type="tool_result",
                    tool_use_id="toolu_123",
                    content=[TextContent(type="text", text="72F and sunny")],
                ),
            ),
            SamplingMessage(
                role="user", content=TextContent(type="text", text="now what?")
            ),
        ]
        params = CreateMessageRequestParams(
            messages=messages,
            max_tokens=100,
            tools=[
                Tool(
                    name="get_weather",
                    description="Get the current weather",
                    input_schema={
                        "type": "object",
                        "properties": {"location": {"type": "string"}},
                        "required": ["location"],
                    },
                )
            ],
            tool_choice=ToolChoice(mode="none"),
        )
        result = await handler(messages, params, context=None)

    assert len(requests) == 1
    assert requests[0]["tools"] == [
        {
            "name": "get_weather",
            "description": "Get the current weather",
            "input_schema": {
                "type": "object",
                "properties": {"location": {"type": "string"}},
                "required": ["location"],
            },
        }
    ]
    assert requests[0]["tool_choice"] == {"type": "none"}
    assert isinstance(result, CreateMessageResultWithTools)
    assert result.content_as_list[0] == TextContent(type="text", text="hi")


@pytest.mark.parametrize("tools", [None, []], ids=["tools-omitted", "tools-empty"])
async def test_handler_omits_tool_choice_none_without_tools(tools):
    """tool_choice "none" without tools must send neither field.

    Anthropic rejects tool_choice specified without tools with a 400, so a
    plain completion asking for toolChoice "none" (tools omitted or empty)
    has to go out with no tool_choice at all.
    """
    requests: list[dict[str, Any]] = []
    # Anthropic 0.x uses httpx; 1.x uses httpx2. Exercise the installed SDK.
    http: Any = (
        httpx if issubclass(DefaultAsyncHttpxClient, httpx.AsyncClient) else httpx2
    )

    def capture(request):
        requests.append(json.loads(request.content))
        return http.Response(
            200,
            json={
                "id": "msg_123",
                "type": "message",
                "role": "assistant",
                "content": [{"type": "text", "text": "hi"}],
                "model": "claude-sonnet-4-5",
                "stop_reason": "end_turn",
                "stop_sequence": None,
                "usage": {"input_tokens": 1, "output_tokens": 1},
            },
        )

    async with AsyncAnthropic(
        api_key="test-key",
        http_client=DefaultAsyncHttpxClient(transport=http.MockTransport(capture)),
    ) as sdk:
        handler = AnthropicSamplingHandler(
            default_model="claude-sonnet-4-5", client=sdk
        )
        messages = [
            SamplingMessage(role="user", content=TextContent(type="text", text="hello"))
        ]
        params = CreateMessageRequestParams(
            messages=messages,
            max_tokens=100,
            tools=tools,
            tool_choice=ToolChoice(mode="none"),
        )
        result = await handler(messages, params, context=None)

    assert len(requests) == 1
    assert "tools" not in requests[0]
    assert "tool_choice" not in requests[0]
    assert result.content == TextContent(type="text", text="hi")
