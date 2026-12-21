import json
import typing
from collections.abc import Sequence
from dataclasses import dataclass
from typing import Annotated, Any

import mcp_types
import pytest
from inline_snapshot import snapshot
from mcp_types import (
    AudioContent,
    CallToolResult,
    EmbeddedResource,
    ImageContent,
    TextContent,
)
from pydantic import (
    AfterValidator,
    AnyUrl,
    BaseModel,
    Field,
    PlainSerializer,
    TypeAdapter,
    WithJsonSchema,
    conlist,
)
from typing_extensions import TypedDict

from fastmcp import Client, FastMCP
from fastmcp.tools.base import Tool, ToolResult
from fastmcp.utilities.json_schema import compress_schema
from fastmcp.utilities.types import Audio, File, Image
from tests.tools.tool._pep563_none_fixture import (
    do_nothing,
    do_nothing_async,
    give_int,
)


class TestToolFromFunctionOutputSchema:
    async def test_no_return_annotation(self):
        def func():
            pass

        tool = Tool.from_function(func)
        assert tool.output_schema is None

    @pytest.mark.parametrize(
        "annotation",
        [
            int,
            float,
            bool,
            str,
            int | float,
            int | None,
            list[int],
            list[int | float],
            dict,
            dict[str, Any],
            dict[str, int | None],
            tuple[int, str],
            set[int],
            list[tuple[int, str]],
        ],
    )
    async def test_simple_return_annotation(self, annotation):
        def func() -> annotation:
            return 1

        tool = Tool.from_function(func)

        base_schema = TypeAdapter(annotation).json_schema()

        # Non-object types get wrapped
        schema_type = base_schema.get("type")
        is_object_type = schema_type == "object"

        if not is_object_type:
            # Non-object types get wrapped
            expected_schema = {
                "type": "object",
                "properties": {"result": base_schema},
                "required": ["result"],
                "x-fastmcp-wrap-result": True,
            }
            assert tool.output_schema == expected_schema
            # # Note: Parameterized test - keeping original assertion for multiple parameter values
        else:
            # Object types remain unwrapped
            assert tool.output_schema == base_schema

    @pytest.mark.parametrize(
        "annotation",
        [
            AnyUrl,
            Annotated[int, Field(ge=1)],
            Annotated[int, Field(ge=1)],
        ],
    )
    async def test_complex_return_annotation(self, annotation):
        def func() -> annotation:
            return 1

        tool = Tool.from_function(func)

        base_schema = TypeAdapter(annotation).json_schema()
        expected_schema = {
            "type": "object",
            "properties": {"result": base_schema},
            "required": ["result"],
            "x-fastmcp-wrap-result": True,
        }
        assert tool.output_schema == expected_schema

    async def test_none_return_annotation(self):
        def func() -> None:
            pass

        tool = Tool.from_function(func)
        assert tool.output_schema is None

    @pytest.mark.parametrize("func", [do_nothing, do_nothing_async])
    async def test_none_return_annotation_under_pep563(self, func):
        tool = Tool.from_function(func)
        assert tool.output_schema is None

        result = await tool.run({})
        assert result.structured_content is None
        assert result.content == []

    async def test_none_return_annotation_under_pep563_via_client(self):
        mcp = FastMCP("pep563-none")
        mcp.add_tool(do_nothing)
        mcp.add_tool(give_int)

        async with Client(mcp) as c:
            tools = await c.list_tools()
            by_name = {t.name: t for t in tools}
            assert by_name["do_nothing"].output_schema is None

            result = await c.call_tool("do_nothing", {})
            assert result.structured_content is None
            assert result.content == []
            assert by_name["give_int"].output_schema is not None
            typed_result = await c.call_tool("give_int", {})
            assert typed_result.structured_content == {"result": 42}

    async def test_any_return_annotation(self):
        from typing import Any

        def func() -> Any:
            return 1

        tool = Tool.from_function(func)
        assert tool.output_schema is None

    @pytest.mark.parametrize(
        "annotation, expected",
        [
            (Image, ImageContent),
            (Audio, AudioContent),
            (File, EmbeddedResource),
            (Image | int, ImageContent | int),
            (Image | Audio, ImageContent | AudioContent),
            (list[Image | Audio], list[ImageContent | AudioContent]),
        ],
    )
    async def test_converted_return_annotation(self, annotation, expected):
        def func() -> annotation:
            return 1

        tool = Tool.from_function(func)
        # Image, Audio, File types don't generate output schemas since they're converted to content directly
        assert tool.output_schema is None

    async def test_tool_result_return_annotation_no_output_schema(self):
        def func() -> ToolResult:
            return ToolResult(content="hello")

        tool = Tool.from_function(func)
        assert tool.output_schema is None

    async def test_call_tool_result_return_annotation_no_output_schema(self):
        def func() -> CallToolResult:
            return CallToolResult(content=[])

        tool = Tool.from_function(func)
        assert tool.output_schema is None

    async def test_tool_result_subclass_return_annotation_no_output_schema(self):
        class MyToolResult(ToolResult):
            def __init__(self, data: str):
                super().__init__(structured_content={"content": data})

        def func() -> MyToolResult:
            return MyToolResult("hello")

        tool = Tool.from_function(func)
        assert tool.output_schema is None

    async def test_optional_tool_result_subclass_no_output_schema(self):
        class MyToolResult(ToolResult):
            pass

        def func() -> MyToolResult | None:
            return None

        tool = Tool.from_function(func)
        assert tool.output_schema is None

    async def test_dataclass_return_annotation(self):
        @dataclass
        class Person:
            name: str
            age: int

        def func() -> Person:
            return Person(name="John", age=30)

        tool = Tool.from_function(func)
        expected_schema = compress_schema(
            TypeAdapter(Person).json_schema(), prune_titles=True
        )
        assert tool.output_schema == expected_schema

    async def test_base_model_return_annotation(self):
        class Person(BaseModel):
            name: str
            age: int

        def func() -> Person:
            return Person(name="John", age=30)

        tool = Tool.from_function(func)

        assert tool.output_schema == snapshot(
            {
                "properties": {
                    "name": {"type": "string"},
                    "age": {"type": "integer"},
                },
                "required": ["name", "age"],
                "type": "object",
            }
        )

    async def test_typeddict_return_annotation(self):
        class Person(TypedDict):
            name: str
            age: int

        def func() -> Person:
            return Person(name="John", age=30)

        tool = Tool.from_function(func)
        assert tool.output_schema == snapshot(
            {
                "properties": {
                    "name": {"type": "string"},
                    "age": {"type": "integer"},
                },
                "required": ["name", "age"],
                "type": "object",
            }
        )

    async def test_unserializable_return_annotation(self):
        class Unserializable:
            def __init__(self, data: Any):
                self.data = data

        def func() -> Unserializable:
            return Unserializable(data="test")

        tool = Tool.from_function(func)
        assert tool.output_schema is None

        result = await tool.run({})
        assert result.structured_content is None
        assert len(result.content) == 1

    async def test_mixed_unserializable_return_annotation(self):
        class Unserializable:
            def __init__(self, data: Any):
                self.data = data

        def func() -> Unserializable | int:
            return Unserializable(data="test")

        tool = Tool.from_function(func)
        assert tool.output_schema is None

    async def test_provided_output_schema_takes_precedence_over_json_compatible_annotation(
        self,
    ):
        """Test that provided output_schema takes precedence over inferred schema from JSON-compatible annotation."""

        def func() -> dict[str, int]:
            return {"a": 1, "b": 2}

        # Provide a custom output schema that differs from the inferred one
        custom_schema = {"type": "object", "description": "Custom schema"}

        tool = Tool.from_function(func, output_schema=custom_schema)
        assert tool.output_schema == custom_schema

    async def test_provided_output_schema_takes_precedence_over_complex_annotation(
        self,
    ):
        """Test that provided output_schema takes precedence over inferred schema from complex annotation."""

        def func() -> list[dict[str, int | float]]:
            return [{"a": 1, "b": 2.5}]

        # Provide a custom output schema that differs from the inferred one
        custom_schema = {"type": "object", "properties": {"custom": {"type": "string"}}}

        tool = Tool.from_function(func, output_schema=custom_schema)
        assert tool.output_schema == custom_schema

    async def test_provided_output_schema_takes_precedence_over_unserializable_annotation(
        self,
    ):
        """Test that provided output_schema takes precedence over None schema from unserializable annotation."""

        class Unserializable:
            def __init__(self, data: Any):
                self.data = data

        def func() -> Unserializable:
            return Unserializable(data="test")

        # Provide a custom output schema even though the annotation is unserializable
        custom_schema = {
            "type": "object",
            "properties": {"items": {"type": "array", "items": {"type": "string"}}},
        }

        tool = Tool.from_function(func, output_schema=custom_schema)
        assert tool.output_schema == custom_schema

    async def test_provided_output_schema_takes_precedence_over_no_annotation(self):
        """Test that provided output_schema takes precedence over None schema from no annotation."""

        def func():
            return "hello"

        # Provide a custom output schema even though there's no return annotation
        custom_schema = {
            "type": "object",
            "properties": {"value": {"type": "number", "minimum": 0}},
        }

        tool = Tool.from_function(func, output_schema=custom_schema)
        assert tool.output_schema == custom_schema

    async def test_provided_output_schema_takes_precedence_over_converted_annotation(
        self,
    ):
        """Test that provided output_schema takes precedence over converted schema from Image/Audio/File annotations."""

        def func() -> Image:
            return Image(data=b"test")

        # Provide a custom output schema that differs from the converted ImageContent schema
        custom_schema = {
            "type": "object",
            "properties": {"custom_image": {"type": "string"}},
        }

        tool = Tool.from_function(func, output_schema=custom_schema)
        assert tool.output_schema == custom_schema

    async def test_provided_output_schema_takes_precedence_over_union_annotation(self):
        """Test that provided output_schema takes precedence over inferred schema from union annotation."""

        def func() -> str | int | None:
            return "hello"

        # Provide a custom output schema that differs from the inferred union schema
        custom_schema = {"type": "object", "properties": {"flag": {"type": "boolean"}}}

        tool = Tool.from_function(func, output_schema=custom_schema)
        assert tool.output_schema == custom_schema

    async def test_provided_output_schema_takes_precedence_over_pydantic_annotation(
        self,
    ):
        """Test that provided output_schema takes precedence over inferred schema from Pydantic model annotation."""

        class Person(BaseModel):
            name: str
            age: int

        def func() -> Person:
            return Person(name="John", age=30)

        # Provide a custom output schema that differs from the inferred Person schema
        custom_schema = {
            "type": "object",
            "properties": {"numbers": {"type": "array", "items": {"type": "number"}}},
        }

        tool = Tool.from_function(func, output_schema=custom_schema)
        assert tool.output_schema == custom_schema

    async def test_output_schema_false_allows_automatic_structured_content(self):
        """Test that output_schema=False still allows automatic structured content for dict-like objects."""

        def func() -> dict[str, str]:
            return {"message": "Hello, world!"}

        tool = Tool.from_function(func, output_schema=None)
        assert tool.output_schema is None

        result = await tool.run({})
        # Dict objects automatically become structured content even without schema
        assert result.structured_content == {"message": "Hello, world!"}
        assert len(result.content) == 1
        assert isinstance(result.content[0], TextContent)
        assert result.content[0].text == '{"message":"Hello, world!"}'

    async def test_output_schema_none_disables_structured_content(self):
        """Test that output_schema=None explicitly disables structured content."""

        def func() -> int:
            return 42

        tool = Tool.from_function(func, output_schema=None)
        assert tool.output_schema is None

        result = await tool.run({})
        assert result.structured_content is None
        assert len(result.content) == 1
        assert isinstance(result.content[0], TextContent)
        assert result.content[0].text == "42"

    async def test_output_schema_inferred_when_not_specified(self):
        """Test that output schema is inferred when not explicitly specified."""

        def func() -> int:
            return 42

        # Don't specify output_schema - should infer and wrap
        tool = Tool.from_function(func)
        assert tool.output_schema == snapshot(
            {
                "properties": {"result": {"type": "integer"}},
                "required": ["result"],
                "type": "object",
                "x-fastmcp-wrap-result": True,
            }
        )

        result = await tool.run({})
        assert result.structured_content == {"result": 42}

    async def test_explicit_object_schema_with_dict_return(self):
        """Test that explicit object schemas work when function returns a dict."""

        def func() -> dict[str, int]:
            return {"value": 42}

        # Provide explicit object schema
        explicit_schema = {
            "type": "object",
            "properties": {"value": {"type": "integer", "minimum": 0}},
        }
        tool = Tool.from_function(func, output_schema=explicit_schema)
        assert tool.output_schema == explicit_schema  # Schema not wrapped
        assert tool.output_schema and "x-fastmcp-wrap-result" not in tool.output_schema

        result = await tool.run({})
        # Dict result with object schema is used directly
        assert result.structured_content == {"value": 42}
        assert isinstance(result.content[0], TextContent)
        assert result.content[0].text == '{"value":42}'

    async def test_explicit_object_schema_with_non_dict_return_fails(self):
        """Test that explicit object schemas fail when function returns non-dict."""

        def func() -> int:
            return 42

        # Provide explicit object schema but return non-dict
        explicit_schema = {
            "type": "object",
            "properties": {"value": {"type": "integer"}},
        }
        tool = Tool.from_function(func, output_schema=explicit_schema)

        # Should fail because int is not dict-compatible with object schema
        with pytest.raises(ValueError, match="structured_content must be a dict"):
            await tool.run({})

    async def test_object_output_schema_not_wrapped(self):
        """Test that object-type output schemas are never wrapped."""

        def func() -> dict[str, int]:
            return {"value": 42}

        # Object schemas should never be wrapped, even when inferred
        tool = Tool.from_function(func)
        expected_schema = TypeAdapter(dict[str, int]).json_schema()
        assert tool.output_schema == expected_schema  # Not wrapped
        assert tool.output_schema and "x-fastmcp-wrap-result" not in tool.output_schema

        result = await tool.run({})
        assert result.structured_content == {"value": 42}  # Direct value

    async def test_structured_content_interaction_with_wrapping(self):
        """Test that structured content works correctly with schema wrapping."""

        def func() -> str:
            return "hello"

        # Inferred schema should wrap string type
        tool = Tool.from_function(func)
        assert tool.output_schema == snapshot(
            {
                "properties": {"result": {"type": "string"}},
                "required": ["result"],
                "type": "object",
                "x-fastmcp-wrap-result": True,
            }
        )

        result = await tool.run({})
        # Unstructured content
        assert len(result.content) == 1
        assert isinstance(result.content[0], TextContent)
        assert result.content[0].text == "hello"
        # Structured content should be wrapped
        assert result.structured_content == {"result": "hello"}

    async def test_structured_content_with_explicit_object_schema(self):
        """Test structured content with explicit object schema."""

        def func() -> dict[str, str]:
            return {"greeting": "hello"}

        # Provide explicit object schema
        explicit_schema = {
            "type": "object",
            "properties": {"greeting": {"type": "string"}},
            "required": ["greeting"],
        }
        tool = Tool.from_function(func, output_schema=explicit_schema)
        assert tool.output_schema == explicit_schema

        result = await tool.run({})
        # Should use direct value since explicit schema doesn't have wrap marker
        assert result.structured_content == {"greeting": "hello"}

    async def test_structured_content_with_custom_wrapper_schema(self):
        """Test structured content with custom schema that includes wrap marker."""

        def func() -> str:
            return "world"

        # Custom schema with wrap marker
        custom_schema = {
            "type": "object",
            "properties": {"message": {"type": "string"}},
            "x-fastmcp-wrap-result": True,
        }
        tool = Tool.from_function(func, output_schema=custom_schema)
        assert tool.output_schema == custom_schema

        result = await tool.run({})
        # Should wrap with "result" key due to wrap marker
        assert result.structured_content == {"result": "world"}

    async def test_none_vs_false_output_schema_behavior(self):
        """Test the difference between None and False for output_schema."""

        def func() -> int:
            return 123

        # None should disable
        tool_none = Tool.from_function(func, output_schema=None)
        assert tool_none.output_schema is None

        # Default (NotSet) should infer from return type
        tool_default = Tool.from_function(func)
        assert (
            tool_default.output_schema is not None
        )  # Should infer schema from dict return type

        # Different behavior: None vs inferred
        result_none = await tool_none.run({})
        result_default = await tool_default.run({})

        # None should still try fallback generation but fail for non-dict
        assert result_none.structured_content is None  # Fallback fails for int
        # Default should use proper schema and wrap the result
        assert result_default.structured_content == {
            "result": 123
        }  # Schema-based generation with wrapping
        assert isinstance(result_none.content[0], TextContent)
        assert isinstance(result_default.content[0], TextContent)
        assert result_none.content[0].text == result_default.content[0].text == "123"

    async def test_non_object_output_schema_raises_error(self):
        """Test that providing a non-object output schema raises a ValueError."""

        def func() -> int:
            return 42

        # Test various non-object schemas that should raise errors
        non_object_schemas = [
            {"type": "string"},
            {"type": "integer", "minimum": 0},
            {"type": "number"},
            {"type": "boolean"},
            {"type": "array", "items": {"type": "string"}},
        ]

        for schema in non_object_schemas:
            with pytest.raises(
                ValueError, match="Output schemas must represent object types"
            ):
                Tool.from_function(func, output_schema=schema)


class TestWrapResultMeta:
    async def test_list_return_includes_wrap_result_meta(self):
        """A tool returning list[dict] should set wrap_result in meta."""

        def func() -> list[dict]:
            return [{"a": 1}, {"b": 2}]

        tool = Tool.from_function(func)
        result = await tool.run({})
        assert result.structured_content == {"result": [{"a": 1}, {"b": 2}]}
        assert result.meta == {"fastmcp": {"wrap_result": True}}

    async def test_int_return_includes_wrap_result_meta(self):
        """A tool returning int should set wrap_result in meta."""

        def func() -> int:
            return 42

        tool = Tool.from_function(func)
        result = await tool.run({})
        assert result.structured_content == {"result": 42}
        assert result.meta == {"fastmcp": {"wrap_result": True}}

    async def test_dict_return_does_not_include_wrap_result_meta(self):
        """A tool returning dict should NOT set wrap_result in meta."""

        def func() -> dict[str, int]:
            return {"value": 42}

        tool = Tool.from_function(func)
        result = await tool.run({})
        assert result.structured_content == {"value": 42}
        assert result.meta is None

    async def test_no_schema_dict_return_no_meta(self):
        """A tool without output schema returning dict should not set meta."""

        def func():
            return {"key": "val"}

        tool = Tool.from_function(func)
        result = await tool.run({})
        assert result.structured_content == {"key": "val"}
        assert result.meta is None


class TestUnconstrainedSequenceReturns:
    """A `list`/`tuple` with no item type infers no output schema.

    `Any` is already excluded from inference because the schema it yields
    constrains nothing. A bare `list` is the sequence-shaped equivalent: its
    schema is ``{"result": {"items": {}, "type": "array"}}``, which permits
    every value that no schema at all permits.

    Inferring it is not free. An output schema forces structured content, and
    `replace_type` cannot suppress the MCP content types inside a `list` that
    has no item type to match. So a tool annotated `-> list` that returns
    `[ImageContent(...), {...}]` -- the shape the docs recommend for pairing a
    picture with its metadata -- put the base64 image on the wire twice: once
    as an image block, once serialised into `structuredContent`. Clients break
    on that in both directions, some rendering the JSON blob instead of the
    picture and others injecting the base64 into model context.
    """

    @pytest.mark.parametrize(
        "annotation",
        [
            list,
            tuple,
            Sequence,
            list,
            tuple,
            typing.Sequence,
            list[Any],
            Sequence[Any],
            tuple[Any, ...],
            Annotated[list, "meta"],
            Annotated[list, Field(description="meta")],
            Annotated[list, Field(description="meta")] | None,
            list | None,
            list[Any] | None,
            Sequence | None,
            tuple[Any, ...] | None,
            Annotated[list | None, "meta"],
            Annotated[list, "meta"] | None,
            Annotated[list, Field(title="meta")] | None,
            Annotated[list | None, Field(description="meta")],
            Annotated[list, AfterValidator(lambda v: v)] | None,
            list | tuple,
            "bare",
        ],
    )
    def test_no_schema_is_inferred(self, annotation):
        if annotation == "bare":

            def func():
                return []
        else:

            def func() -> annotation:  # type: ignore[valid-type]
                return []

        assert Tool.from_function(func).output_schema is None

    @pytest.mark.parametrize(
        "annotation",
        [
            list[int],
            dict,
            str,
            tuple[int, str],
            tuple[Any],
            tuple[Any, Any],
            Sequence[str],
            list[int] | None,
            list | str,
            Annotated[list[Any], Field(min_length=1)],
            Annotated[list[Any], Field(min_length=1)] | None,
            conlist(Any, min_length=1) | None,
            Annotated[list[Any], Field(max_length=3)] | None,
            Annotated[list[Any], Field(json_schema_extra={"minItems": 1})],
            Annotated[list | None, Field(json_schema_extra={"minItems": 1})],
            Annotated[list, PlainSerializer(str, return_type=str)] | None,
        ],
    )
    def test_a_constrained_sequence_still_infers(self, annotation):
        """The guard must not swallow annotations that do say something."""

        def func() -> annotation:  # type: ignore[valid-type]
            return []

        assert Tool.from_function(func).output_schema is not None

    @pytest.mark.parametrize(
        "annotation",
        [
            Annotated[list[Any], Field(min_length=1)] | None,
            Annotated[list[Any], Field(json_schema_extra={"minItems": 1})] | None,
            Annotated[
                list[Any],
                WithJsonSchema({"type": "array", "items": {}, "minItems": 1}),
            ]
            | None,
        ],
    )
    async def test_an_optional_sequence_keeps_its_advertised_constraint(
        self, annotation
    ):
        mcp = FastMCP("test")

        @mcp.tool
        def numbers() -> annotation:  # type: ignore[valid-type]
            return [1]

        async with Client(mcp) as client:
            tools = await client.list_tools()
            result = await client.call_tool("numbers")

        assert tools[0].output_schema is not None
        array_schema = tools[0].output_schema["properties"]["result"]["anyOf"][0]
        assert array_schema["minItems"] == 1
        assert result.structured_content == {"result": [1]}

    def test_metadata_without_a_schema_does_not_break_registration(self):
        class Opaque:
            pass

        def func() -> (
            Annotated[list, PlainSerializer(lambda v: Opaque(), return_type=Opaque)]
            | None
        ):
            return []

        assert Tool.from_function(func).output_schema is None

    @pytest.mark.parametrize("annotation", [list, list | None])
    async def test_an_image_is_not_duplicated_into_structured_content(self, annotation):
        """The regression this exists to prevent."""
        png = (
            "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8"
            "z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="
        )
        mcp = FastMCP("test")

        @mcp.tool
        def render() -> annotation:  # type: ignore[valid-type]
            return [
                mcp_types.ImageContent(type="image", data=png, mime_type="image/png"),
                {"note": "metadata"},
            ]

        async with Client(mcp) as client:
            result = await client.call_tool("render")

        assert [b.type for b in result.content] == ["image", "text"]
        assert png not in json.dumps(result.structured_content or {})

    async def test_an_image_helper_with_a_caption_is_sent_as_content(self):
        mcp = FastMCP("test")

        @mcp.tool
        def render() -> list | None:
            return [Image(data=b"\x89PNG\r\n\x1a\n", format="png"), "caption"]

        async with Client(mcp) as client:
            result = await client.call_tool("render")

        assert [b.type for b in result.content] == ["image", "text"]
        assert result.structured_content is None
