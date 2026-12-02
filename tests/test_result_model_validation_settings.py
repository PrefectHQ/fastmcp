import copy
import inspect
import json
from typing import Annotated, Any

import pytest
from mcp_types import TextContent
from pydantic import (
    BeforeValidator,
    ConfigDict,
    TypeAdapter,
    ValidationError,
    ValidationInfo,
    create_model,
)

from fastmcp.prompts import Message, PromptResult
from fastmcp.resources import ResourceContent, ResourceResult
from fastmcp.tools import ToolResult

HAS_EXTRA_OVERRIDE = "extra" in inspect.signature(Message.model_validate).parameters


@pytest.fixture(params=["tool", "message", "prompt", "resource"])
def result_case(request: pytest.FixtureRequest):
    block = {"type": "text", "text": "hello", "annotations": {"priority": 0.7}}
    if request.param == "tool":
        return ToolResult, {"content": [block]}, ("content", 0)
    if request.param == "message":
        return Message, {"role": "user", "content": block}, ("content",)
    if request.param == "prompt":
        return (
            PromptResult,
            {"messages": [{"role": "user", "content": block}]},
            ("messages", 0, "content"),
        )
    return (
        ResourceResult,
        {"contents": [{"content": "hello"}], "ttl_ms": 50},
        ("contents", 0),
    )


@pytest.fixture(
    params=[
        "python",
        "json",
        "adapter_python",
        "adapter_json",
        "nested_python",
        "nested_json",
    ]
)
def validation_mode(request: pytest.FixtureRequest) -> str:
    return request.param


def validate(model: Any, data: dict[str, Any], mode: str, **settings: Any) -> Any:
    if mode == "python":
        return model.model_validate(data, **settings)
    if mode == "json":
        return model.model_validate_json(json.dumps(data), **settings)
    if mode == "adapter_python":
        return TypeAdapter(model).validate_python(data, **settings)
    if mode == "adapter_json":
        return TypeAdapter(model).validate_json(json.dumps(data), **settings)
    envelope = create_model("ResultEnvelope", result=(model, ...))
    if mode == "nested_python":
        return getattr(envelope.model_validate({"result": data}, **settings), "result")
    return getattr(
        envelope.model_validate_json(json.dumps({"result": data}), **settings), "result"
    )


def nested(data: Any, path: tuple) -> Any:
    for key in path:
        data = data[key]
    return data


def test_strict_setting_reaches_result_content(result_case, validation_mode: str):
    model, payload, path = result_case
    if model is ResourceResult:
        payload["ttl_ms"] = "50"
        error_type = "int_type"
    else:
        nested(payload, path)["annotations"]["priority"] = "0.7"
        error_type = "float_type"
    original = copy.deepcopy(payload)
    with pytest.raises(ValidationError) as exc_info:
        validate(model, payload, validation_mode, strict=True)
    assert any(error["type"] == error_type for error in exc_info.value.errors())
    assert payload == original


@pytest.mark.skipif(not HAS_EXTRA_OVERRIDE, reason="per-call extra needs Pydantic 2.12")
def test_extra_forbid_reaches_nested_content(result_case, validation_mode: str):
    model, payload, path = result_case
    nested(payload, path)["unexpected"] = 1
    with pytest.raises(ValidationError) as exc_info:
        validate(model, payload, validation_mode, extra="forbid")
    assert any(error["type"] == "extra_forbidden" for error in exc_info.value.errors())


@pytest.mark.skipif(not HAS_EXTRA_OVERRIDE, reason="per-call extra needs Pydantic 2.12")
def test_extra_allow_reaches_nested_content(result_case, validation_mode: str):
    model, payload, path = result_case
    nested(payload, path)["unexpected"] = 1
    result = validate(model, payload, validation_mode, extra="allow")
    content = result
    for key in path:
        content = content[key] if isinstance(key, int) else getattr(content, key)
    assert content.model_extra == {"unexpected": 1}


@pytest.mark.parametrize("resource", [False, True], ids=["message", "resource-content"])
def test_context_reaches_content_validators(validation_mode: str, resource: bool):
    seen = []

    def observe(value: Any, info: ValidationInfo) -> Any:
        seen.append(info.context)
        return value

    if resource:
        content = create_model(
            "ContextResourceContent",
            __base__=ResourceContent,
            content=(Annotated[str, BeforeValidator(observe)], ...),
        )
        model = create_model(
            "ContextResult",
            __base__=ResourceResult,
            contents=(list[content], ...),  # ty: ignore[invalid-type-form]
        )
        payload = {"contents": [{"content": "hello"}]}
    else:
        model = create_model(
            "ContextMessage",
            __base__=Message,
            content=(Annotated[TextContent, BeforeValidator(observe)], ...),
        )
        payload = {"role": "user", "content": {"type": "text", "text": "hello"}}
    context = {"request": "preserve-me"}
    validate(model, payload, validation_mode, context=context)
    assert seen == [context]


def test_model_config_strict_and_per_call_override():
    class StrictResult(ResourceResult):
        model_config = ConfigDict(strict=True)

    payload = {"contents": [{"content": "hello"}], "ttl_ms": "50"}
    with pytest.raises(ValidationError):
        StrictResult.model_validate(payload)
    assert StrictResult.model_validate(payload, strict=False).ttl_ms == 50


def test_model_config_forbid_still_applies():
    class ForbidMessage(Message):
        model_config = ConfigDict(extra="forbid")

    with pytest.raises(ValidationError) as exc_info:
        ForbidMessage.model_validate({"content": "hello", "unexpected": 1})
    assert exc_info.value.errors()[0]["type"] == "extra_forbidden"


def test_subclass_constructor_and_schema_validation_remain_separate():
    called = []

    class CustomMessage(Message):
        def __init__(self, content: Any):
            called.append(content)
            super().__init__(f"custom:{content}")

    constructed = CustomMessage("hello")
    assert constructed.content == TextContent(type="text", text="custom:hello")
    restored = CustomMessage.model_validate(
        {"role": "assistant", "content": {"type": "text", "text": "stored"}}
    )
    assert restored.content == TextContent(type="text", text="stored")
    assert restored.role == "assistant"
    assert called == ["hello"]
