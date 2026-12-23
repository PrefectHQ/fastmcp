from typing import Any
from unittest.mock import AsyncMock, MagicMock

import pytest
from mcp_types import (
    AudioContent,
    CreateMessageRequestParams,
    CreateMessageResult,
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
from openai import AsyncOpenAI
from openai.types.chat import (
    ChatCompletion,
    ChatCompletionAssistantMessageParam,
    ChatCompletionContentPartImageParam,
    ChatCompletionContentPartInputAudioParam,
    ChatCompletionContentPartTextParam,
    ChatCompletionMessage,
    ChatCompletionSystemMessageParam,
    ChatCompletionToolMessageParam,
    ChatCompletionUserMessageParam,
)
from openai.types.chat.chat_completion import Choice

from fastmcp.client.sampling.handlers.openai import (
    OpenAISamplingHandler,
    _audio_content_to_openai_part,
    _image_content_to_openai_part,
)


def test_convert_sampling_messages_to_openai_messages():
    msgs = OpenAISamplingHandler._convert_to_openai_messages(
        system_prompt="sys",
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
        ChatCompletionSystemMessageParam(content="sys", role="system"),
        ChatCompletionUserMessageParam(content="hello", role="user"),
        ChatCompletionAssistantMessageParam(content="ok", role="assistant"),
    ]


def test_image_content_to_openai_part():
    part = _image_content_to_openai_part(
        ImageContent(type="image", data="YWJj", mime_type="image/png")
    )

    assert part == ChatCompletionContentPartImageParam(
        type="image_url",
        image_url={"url": "data:image/png;base64,YWJj"},
    )


def test_audio_content_to_openai_part_wav():
    part = _audio_content_to_openai_part(
        AudioContent(type="audio", data="YWJj", mime_type="audio/wav")
    )

    assert part == ChatCompletionContentPartInputAudioParam(
        type="input_audio",
        input_audio={"data": "YWJj", "format": "wav"},
    )


def test_audio_content_to_openai_part_mp3():
    part = _audio_content_to_openai_part(
        AudioContent(type="audio", data="YWJj", mime_type="audio/mpeg")
    )

    assert part["input_audio"]["format"] == "mp3"


def test_audio_content_to_openai_part_unsupported_raises():
    with pytest.raises(ValueError, match="Unsupported audio MIME type"):
        _audio_content_to_openai_part(
            AudioContent(type="audio", data="YWJj", mime_type="audio/ogg")
        )


def test_image_content_to_openai_part_unsupported_raises():
    with pytest.raises(ValueError, match="Unsupported image MIME type"):
        _image_content_to_openai_part(
            ImageContent(type="image", data="YWJj", mime_type="image/bmp")
        )


def test_convert_single_image_content_to_openai_message():
    msgs = OpenAISamplingHandler._convert_to_openai_messages(
        system_prompt=None,
        messages=[
            SamplingMessage(
                role="user",
                content=ImageContent(type="image", data="YWJj", mime_type="image/png"),
            )
        ],
    )

    assert len(msgs) == 1
    assert msgs[0] == ChatCompletionUserMessageParam(
        role="user",
        content=[
            ChatCompletionContentPartImageParam(
                type="image_url",
                image_url={"url": "data:image/png;base64,YWJj"},
            )
        ],
    )


def test_convert_single_audio_content_to_openai_message():
    msgs = OpenAISamplingHandler._convert_to_openai_messages(
        system_prompt=None,
        messages=[
            SamplingMessage(
                role="user",
                content=AudioContent(type="audio", data="YWJj", mime_type="audio/wav"),
            )
        ],
    )

    assert len(msgs) == 1
    assert msgs[0] == ChatCompletionUserMessageParam(
        role="user",
        content=[
            ChatCompletionContentPartInputAudioParam(
                type="input_audio",
                input_audio={"data": "YWJj", "format": "wav"},
            )
        ],
    )


def test_convert_list_content_with_image_and_text():
    msgs = OpenAISamplingHandler._convert_to_openai_messages(
        system_prompt=None,
        messages=[
            SamplingMessage(
                role="user",
                content=[
                    TextContent(type="text", text="What is in this image?"),
                    ImageContent(type="image", data="YWJj", mime_type="image/jpeg"),
                ],
            )
        ],
    )

    assert len(msgs) == 1
    assert msgs[0] == ChatCompletionUserMessageParam(
        role="user",
        content=[
            ChatCompletionContentPartTextParam(
                type="text", text="What is in this image?"
            ),
            ChatCompletionContentPartImageParam(
                type="image_url",
                image_url={"url": "data:image/jpeg;base64,YWJj"},
            ),
        ],
    )


def test_convert_tool_result_preserves_text():
    msgs = OpenAISamplingHandler._convert_to_openai_messages(
        system_prompt=None,
        messages=[
            SamplingMessage(
                role="user",
                content=ToolResultContent(
                    type="tool_result",
                    tool_use_id="call_1",
                    content=[TextContent(type="text", text="result")],
                ),
            )
        ],
    )

    assert msgs == [
        {
            "role": "tool",
            "tool_call_id": "call_1",
            "content": "result",
        }
    ]


@pytest.mark.parametrize("as_block_list", [False, True], ids=["single", "list"])
@pytest.mark.parametrize(
    "result_content",
    [
        pytest.param(
            [ImageContent(type="image", data="YWJj", mime_type="image/png")],
            id="image-only",
        ),
        pytest.param(
            [
                TextContent(type="text", text="caption"),
                ImageContent(type="image", data="YWJj", mime_type="image/png"),
            ],
            id="text-and-image",
        ),
    ],
)
def test_convert_tool_result_rejects_unsupported_images(
    as_block_list: bool, result_content: list[TextContent | ImageContent]
):
    tool_result = ToolResultContent(
        type="tool_result", tool_use_id="call_1", content=result_content
    )
    message_content = [tool_result] if as_block_list else tool_result

    with pytest.raises(
        ValueError, match="ImageContent in tool results is not supported"
    ):
        OpenAISamplingHandler._convert_to_openai_messages(
            system_prompt=None,
            messages=[SamplingMessage(role="user", content=message_content)],
        )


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
    as_block_list: bool, result_content: list[TextContent | AudioContent]
):
    """Audio nested in a tool result must fail loudly instead of being dropped."""
    tool_result = ToolResultContent(
        type="tool_result", tool_use_id="call_1", content=result_content
    )
    message_content = [tool_result] if as_block_list else tool_result

    with pytest.raises(
        ValueError, match="AudioContent in tool results is not supported by OpenAI"
    ):
        OpenAISamplingHandler._convert_to_openai_messages(
            system_prompt=None,
            messages=[SamplingMessage(role="user", content=message_content)],
        )


def test_convert_image_in_assistant_message_raises():
    with pytest.raises(ValueError, match="ImageContent is only supported in user"):
        OpenAISamplingHandler._convert_to_openai_messages(
            system_prompt=None,
            messages=[
                SamplingMessage(
                    role="assistant",
                    content=ImageContent(
                        type="image", data="YWJj", mime_type="image/png"
                    ),
                )
            ],
        )


def test_convert_audio_in_assistant_message_raises():
    with pytest.raises(ValueError, match="AudioContent is only supported in user"):
        OpenAISamplingHandler._convert_to_openai_messages(
            system_prompt=None,
            messages=[
                SamplingMessage(
                    role="assistant",
                    content=AudioContent(
                        type="audio", data="YWJj", mime_type="audio/wav"
                    ),
                )
            ],
        )


def test_convert_list_image_in_assistant_message_raises():
    """Image/audio in an assistant list-content message should raise, not silently drop."""
    with pytest.raises(ValueError, match="only supported in user messages"):
        OpenAISamplingHandler._convert_to_openai_messages(
            system_prompt=None,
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


def test_convert_list_tool_calls_with_image_raises():
    """Image/audio alongside tool_calls in assistant list should raise."""
    with pytest.raises(ValueError, match="only supported in user messages"):
        OpenAISamplingHandler._convert_to_openai_messages(
            system_prompt=None,
            messages=[
                SamplingMessage(
                    role="assistant",
                    content=[
                        ToolUseContent(
                            type="tool_use",
                            id="call_1",
                            name="my_tool",
                            input={"arg": "val"},
                        ),
                        ImageContent(type="image", data="YWJj", mime_type="image/png"),
                    ],
                )
            ],
        )


@pytest.mark.parametrize(
    "prefs,expected",
    [
        ("gpt-4o-mini", "gpt-4o-mini"),
        (ModelPreferences(hints=[ModelHint(name="gpt-4o-mini")]), "gpt-4o-mini"),
        (["gpt-4o-mini", "other"], "gpt-4o-mini"),
        (None, "fallback-model"),
        (["unknown-model"], "fallback-model"),
    ],
)
def test_select_model_from_preferences(prefs: Any, expected: str) -> None:
    mock_client = MagicMock(spec=AsyncOpenAI)
    handler = OpenAISamplingHandler(default_model="fallback-model", client=mock_client)  # type: ignore[arg-type]  # ty:ignore[invalid-argument-type]
    assert handler._select_model_from_preferences(prefs) == expected


async def test_handler_passes_max_completion_tokens():
    """Verify the handler uses max_completion_tokens (not max_tokens)."""
    mock_client = MagicMock(spec=AsyncOpenAI)
    mock_client.chat = MagicMock()
    mock_client.chat.completions = MagicMock()
    mock_client.chat.completions.create = AsyncMock(
        return_value=ChatCompletion(
            id="123",
            created=123,
            model="gpt-4o-mini",
            object="chat.completion",
            choices=[
                Choice(
                    message=ChatCompletionMessage(content="hi", role="assistant"),
                    finish_reason="stop",
                    index=0,
                )
            ],
        )
    )
    handler = OpenAISamplingHandler(default_model="gpt-4o-mini", client=mock_client)
    messages = [
        SamplingMessage(role="user", content=TextContent(type="text", text="hello"))
    ]
    params = CreateMessageRequestParams(messages=messages, max_tokens=300)
    await handler(messages, params, context=None)  # type: ignore[arg-type]  # ty:ignore[invalid-argument-type]

    call_kwargs = mock_client.chat.completions.create.call_args
    assert "max_completion_tokens" in call_kwargs.kwargs
    assert call_kwargs.kwargs["max_completion_tokens"] == 300
    assert "max_tokens" not in call_kwargs.kwargs


async def test_chat_completion_to_create_message_result():
    mock_client = MagicMock(spec=AsyncOpenAI)
    handler = OpenAISamplingHandler(default_model="fallback-model", client=mock_client)  # type: ignore[arg-type]  # ty:ignore[invalid-argument-type]
    mock_client.chat.completions.create.return_value = ChatCompletion(
        id="123",
        created=123,
        model="gpt-4o-mini",
        object="chat.completion",
        choices=[
            Choice(
                message=ChatCompletionMessage(
                    content="HELPFUL CONTENT FROM A VERY SMART LLM", role="assistant"
                ),
                finish_reason="stop",
                index=0,
            )
        ],
    )
    result: CreateMessageResult = handler._chat_completion_to_create_message_result(
        chat_completion=mock_client.chat.completions.create.return_value
    )
    assert result == CreateMessageResult(
        content=TextContent(type="text", text="HELPFUL CONTENT FROM A VERY SMART LLM"),
        role="assistant",
        model="gpt-4o-mini",
        stop_reason="endTurn",
    )


@pytest.mark.parametrize(
    ("finish_reason", "expected"),
    [("stop", "endTurn"), ("length", "maxTokens")],
)
def test_chat_completion_to_create_message_result_maps_stop_reason(
    finish_reason: Any, expected: str
):
    """Without tools, a reply cut off at max_tokens must say so too."""
    chat_completion = ChatCompletion(
        id="123",
        created=123,
        model="gpt-4o-mini",
        object="chat.completion",
        choices=[
            Choice(
                message=ChatCompletionMessage(content="partial", role="assistant"),
                finish_reason=finish_reason,
                index=0,
            )
        ],
    )

    result = OpenAISamplingHandler._chat_completion_to_create_message_result(
        chat_completion
    )

    assert result.stop_reason == expected


@pytest.mark.parametrize(
    ("tool_choice", "expected"),
    [
        (ToolChoice(mode="auto"), "auto"),
        (ToolChoice(mode="required"), "required"),
        (ToolChoice(mode="none"), "none"),
        # `mode` is optional in the MCP schema; leaving it out means auto.
        (ToolChoice(), "auto"),
    ],
    ids=["auto", "required", "none", "omitted"],
)
def test_convert_tool_choice_to_openai(tool_choice: ToolChoice, expected: str):
    assert OpenAISamplingHandler._convert_tool_choice_to_openai(tool_choice) == expected


@pytest.mark.parametrize("mode", ["auto", "none", "required"])
@pytest.mark.parametrize(
    ("tools", "sent"),
    [(None, False), ([], False), ([Tool(name="add", input_schema={})], True)],
    ids=["omitted", "empty", "offered"],
)
async def test_handler_sends_tool_choice_only_with_tools(
    tools: list[Tool] | None, sent: bool, mode: Any
):
    """OpenAI rejects a request that specifies tool_choice without tools."""
    mock_client = MagicMock(spec=AsyncOpenAI)
    mock_client.chat.completions.create = AsyncMock(
        return_value=ChatCompletion(
            id="123",
            created=123,
            model="gpt-4o-mini",
            object="chat.completion",
            choices=[
                Choice(
                    message=ChatCompletionMessage(content="hi", role="assistant"),
                    finish_reason="stop",
                    index=0,
                )
            ],
        )
    )
    handler = OpenAISamplingHandler(default_model="gpt-4o-mini", client=mock_client)
    messages = [
        SamplingMessage(role="user", content=TextContent(type="text", text="hello"))
    ]
    params = CreateMessageRequestParams(
        messages=messages,
        max_tokens=300,
        tools=tools,
        tool_choice=ToolChoice(mode=mode),
    )
    await handler(messages, params, context=None)  # type: ignore[arg-type]  # ty:ignore[invalid-argument-type]

    call_kwargs = mock_client.chat.completions.create.call_args.kwargs
    assert ("tools" in call_kwargs) is sent
    assert call_kwargs.get("tool_choice") == (mode if sent else None)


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
    msg = SamplingMessage.model_construct(
        role="user",
        content=[TextContent(type="text", text="prefix"), embedded],
    )

    with pytest.raises(ValueError, match="Unsupported content type for OpenAI"):
        OpenAISamplingHandler._convert_to_openai_messages(None, [msg])


def test_convert_user_message_with_tool_result_and_text():
    """A user message mixing ToolResultContent with follow-up text must emit
    the tool message before the user text.

    https://github.com/PrefectHQ/fastmcp/issues/5182 — the tool result was
    silently dropped, leaving an assistant tool_calls message with no
    responding tool message (an OpenAI API error) and hiding the tool output
    from the model.
    """
    msgs = OpenAISamplingHandler._convert_to_openai_messages(
        system_prompt=None,
        messages=[
            SamplingMessage(
                role="assistant",
                content=[
                    ToolUseContent(
                        type="tool_use",
                        id="call_1",
                        name="get_weather",
                        input={"city": "Paris"},
                    )
                ],
            ),
            SamplingMessage(
                role="user",
                content=[
                    ToolResultContent(
                        type="tool_result",
                        tool_use_id="call_1",
                        content=[TextContent(type="text", text="18C sunny")],
                    ),
                    TextContent(type="text", text="Now write the forecast."),
                ],
            ),
        ],
    )

    assert [m["role"] for m in msgs] == ["assistant", "tool", "user"]
    assert msgs[1] == ChatCompletionToolMessageParam(
        role="tool", tool_call_id="call_1", content="18C sunny"
    )
    assert msgs[2] == ChatCompletionUserMessageParam(
        role="user",
        content=[
            ChatCompletionContentPartTextParam(
                type="text", text="Now write the forecast."
            )
        ],
    )


def test_convert_user_message_with_tool_result_and_image():
    """Mixed tool result + image content also emits the tool message first."""
    msgs = OpenAISamplingHandler._convert_to_openai_messages(
        system_prompt=None,
        messages=[
            SamplingMessage(
                role="assistant",
                content=[
                    ToolUseContent(
                        type="tool_use",
                        id="call_1",
                        name="capture",
                        input={},
                    )
                ],
            ),
            SamplingMessage(
                role="user",
                content=[
                    ToolResultContent(
                        type="tool_result",
                        tool_use_id="call_1",
                        content=[TextContent(type="text", text="done")],
                    ),
                    ImageContent(
                        type="image",
                        data="aGVsbG8=",
                        mime_type="image/png",
                    ),
                ],
            ),
        ],
    )

    assert [m["role"] for m in msgs] == ["assistant", "tool", "user"]
    assert msgs[1] == ChatCompletionToolMessageParam(
        role="tool", tool_call_id="call_1", content="done"
    )
    assert msgs[2] == ChatCompletionUserMessageParam(
        role="user",
        content=[
            ChatCompletionContentPartImageParam(
                type="image_url",
                image_url={"url": "data:image/png;base64,aGVsbG8="},
            )
        ],
    )


def test_convert_tool_result_only_user_message_unchanged():
    """A user message with only a tool result still emits just the tool
    message (assistant tool_calls message came in a previous message)."""
    msgs = OpenAISamplingHandler._convert_to_openai_messages(
        system_prompt=None,
        messages=[
            SamplingMessage(
                role="user",
                content=[
                    ToolResultContent(
                        type="tool_result",
                        tool_use_id="call_1",
                        content=[TextContent(type="text", text="18C sunny")],
                    )
                ],
            ),
        ],
    )

    assert msgs == [
        ChatCompletionToolMessageParam(
            role="tool", tool_call_id="call_1", content="18C sunny"
        )
    ]
