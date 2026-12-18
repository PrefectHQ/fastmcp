from typing import Annotated, Any, Literal

import pytest
from mcp import MCPError
from mcp_types import INTERNAL_ERROR, INVALID_PARAMS, TextResourceContents
from pydantic import Field, TypeAdapter

from fastmcp import Client, FastMCP
from fastmcp.exceptions import ValidationError
from fastmcp.resources import ResourceTemplate


class TestQueryParameterExtraction:
    """Test basic query parameter extraction from URIs."""

    async def test_single_query_param(self):
        """Test resource template with single query parameter."""

        def get_data(id: str, format: str = "json") -> str:
            return f"Data {id} in {format}"

        template = ResourceTemplate.from_function(
            fn=get_data,
            uri_template="data://{id}{?format}",
            name="test",
        )

        # Match without query param (uses default)
        params = template.matches("data://123")
        assert params == {"id": "123"}

        # Match with query param
        params = template.matches("data://123?format=xml")
        assert params == {"id": "123", "format": "xml"}

    async def test_multiple_query_params(self):
        """Test resource template with multiple query parameters."""

        def get_items(category: str, page: int = 1, limit: int = 10) -> str:
            return f"Category {category}, page {page}, limit {limit}"

        template = ResourceTemplate.from_function(
            fn=get_items,
            uri_template="items://{category}{?page,limit}",
            name="test",
        )

        # No query params
        params = template.matches("items://books")
        assert params == {"category": "books"}

        # One query param
        params = template.matches("items://books?page=2")
        assert params == {"category": "books", "page": "2"}

        # Both query params
        params = template.matches("items://books?page=2&limit=20")
        assert params == {"category": "books", "page": "2", "limit": "20"}


class TestQueryParameterTypeCoercion:
    """Test type coercion for query parameters."""

    async def test_int_coercion(self):
        """Test integer type coercion for query parameters."""

        def get_page(resource: str, page: int = 1) -> dict:
            return {"resource": resource, "page": page, "type": type(page).__name__}

        template = ResourceTemplate.from_function(
            fn=get_page,
            uri_template="resource://{resource}{?page}",
            name="test",
        )

        # Create resource with string query param
        resource = await template.create_resource(
            "resource://docs?page=5",
            {"resource": "docs", "page": "5"},
        )

        # read() returns raw dict
        result = await resource.read()
        assert isinstance(result, dict)
        assert result["page"] == 5
        assert result["type"] == "int"

    async def test_bool_coercion(self):
        """Test boolean type coercion for query parameters."""

        def get_config(name: str, enabled: bool = False) -> dict:
            return {"name": name, "enabled": enabled, "type": type(enabled).__name__}

        template = ResourceTemplate.from_function(
            fn=get_config,
            uri_template="config://{name}{?enabled}",
            name="test",
        )

        # Test true value
        resource = await template.create_resource(
            "config://feature?enabled=true",
            {"name": "feature", "enabled": "true"},
        )
        # read() returns raw dict
        result = await resource.read()
        assert isinstance(result, dict)
        assert result["enabled"] is True

        # Test false value
        resource = await template.create_resource(
            "config://feature?enabled=false",
            {"name": "feature", "enabled": "false"},
        )
        result = await resource.read()
        assert isinstance(result, dict)
        assert result["enabled"] is False

    async def test_float_coercion(self):
        """Test float type coercion for query parameters."""

        def get_metrics(service: str, threshold: float = 0.5) -> dict:
            return {
                "service": service,
                "threshold": threshold,
                "type": type(threshold).__name__,
            }

        template = ResourceTemplate.from_function(
            fn=get_metrics,
            uri_template="metrics://{service}{?threshold}",
            name="test",
        )

        resource = await template.create_resource(
            "metrics://api?threshold=0.95",
            {"service": "api", "threshold": "0.95"},
        )

        # read() returns raw dict
        result = await resource.read()
        assert isinstance(result, dict)
        assert result["threshold"] == 0.95
        assert result["type"] == "float"


class TestQueryParameterValidation:
    """Test validation rules for query parameters."""

    def test_query_params_must_be_optional(self):
        """Test that query parameters must have default values."""

        def invalid_func(id: str, format: str) -> str:
            return f"Data {id} in {format}"

        with pytest.raises(
            ValueError,
            match="Query parameters .* must be optional function parameters with default values",
        ):
            ResourceTemplate.from_function(
                fn=invalid_func,
                uri_template="data://{id}{?format}",
                name="test",
            )

    def test_required_params_in_path(self):
        """Test that required parameters must be in path."""

        def valid_func(id: str, format: str = "json") -> str:
            return f"Data {id} in {format}"

        # This should work - required param in path, optional in query
        template = ResourceTemplate.from_function(
            fn=valid_func,
            uri_template="data://{id}{?format}",
            name="test",
        )
        assert template.uri_template == "data://{id}{?format}"


class TestQueryParameterWithDefaults:
    """Test that missing query parameters use default values."""

    async def test_missing_query_param_uses_default(self):
        """Test that missing query parameters fall back to defaults."""

        def get_data(id: str, format: str = "json", verbose: bool = False) -> dict:
            return {"id": id, "format": format, "verbose": verbose}

        template = ResourceTemplate.from_function(
            fn=get_data,
            uri_template="data://{id}{?format,verbose}",
            name="test",
        )

        # No query params - should use defaults
        resource = await template.create_resource(
            "data://123",
            {"id": "123"},
        )

        # read() returns raw dict
        result = await resource.read()
        assert isinstance(result, dict)
        assert result["format"] == "json"
        assert result["verbose"] is False

    async def test_partial_query_params(self):
        """Test providing only some query parameters."""

        def get_data(
            id: str, format: str = "json", limit: int = 10, offset: int = 0
        ) -> dict:
            return {"id": id, "format": format, "limit": limit, "offset": offset}

        template = ResourceTemplate.from_function(
            fn=get_data,
            uri_template="data://{id}{?format,limit,offset}",
            name="test",
        )

        # Provide only some query params
        resource = await template.create_resource(
            "data://123?limit=20",
            {"id": "123", "limit": "20"},
        )

        # read() returns raw dict
        result = await resource.read()
        assert isinstance(result, dict)
        assert result["format"] == "json"  # default
        assert result["limit"] == 20  # provided
        assert result["offset"] == 0  # default


class TestQueryParameterWithWildcards:
    """Test query parameters combined with wildcard path parameters."""

    async def test_wildcard_with_query_params(self):
        """Test combining wildcard path params with query params."""

        def get_file(path: str, encoding: str = "utf-8", lines: int = 100) -> dict:
            return {"path": path, "encoding": encoding, "lines": lines}

        template = ResourceTemplate.from_function(
            fn=get_file,
            uri_template="files://{path*}{?encoding,lines}",
            name="test",
        )

        # Match path with query params
        params = template.matches("files://src/test/data.txt?encoding=ascii&lines=50")
        assert params == {
            "path": "src/test/data.txt",
            "encoding": "ascii",
            "lines": "50",
        }

        # Create resource
        resource = await template.create_resource(
            "files://src/test/data.txt?lines=50",
            {"path": "src/test/data.txt", "lines": "50"},
        )

        # read() returns raw dict
        result = await resource.read()
        assert isinstance(result, dict)
        assert result["path"] == "src/test/data.txt"
        assert result["encoding"] == "utf-8"  # default
        assert result["lines"] == 50  # provided


class TestBooleanQueryParameterValidation:
    """Test that invalid boolean query parameter values raise errors."""

    async def _make_template(self):
        def get_config(name: str, enabled: bool = False) -> dict:
            return {"name": name, "enabled": enabled}

        return ResourceTemplate.from_function(
            fn=get_config,
            uri_template="config://{name}{?enabled}",
            name="test",
        )

    async def test_invalid_boolean_value_raises_error(self):
        """Test that nonsense boolean values like 'banana' raise ValidationError."""
        template = await self._make_template()

        with pytest.raises(ValidationError, match="Invalid boolean value for enabled"):
            resource = await template.create_resource(
                "config://feature?enabled=banana",
                {"name": "feature", "enabled": "banana"},
            )
            await resource.read()

    @pytest.mark.parametrize(
        "value", ["true", "True", "TRUE", "1", "yes", "Yes", "YES"]
    )
    async def test_valid_true_values(self, value: str):
        """Test that all accepted truthy string values coerce to True."""
        template = await self._make_template()

        resource = await template.create_resource(
            f"config://feature?enabled={value}",
            {"name": "feature", "enabled": value},
        )
        result = await resource.read()
        assert isinstance(result, dict)
        assert result["enabled"] is True

    @pytest.mark.parametrize(
        "value", ["false", "False", "FALSE", "0", "no", "No", "NO"]
    )
    async def test_valid_false_values(self, value: str):
        """Test that all accepted falsy string values coerce to False."""
        template = await self._make_template()

        resource = await template.create_resource(
            f"config://feature?enabled={value}",
            {"name": "feature", "enabled": value},
        )
        result = await resource.read()
        assert isinstance(result, dict)
        assert result["enabled"] is False

    @pytest.mark.parametrize("value", ["banana", "nope", "2", "truee", ""])
    async def test_various_invalid_boolean_values(self, value: str):
        """Test that various invalid boolean strings raise ValidationError."""
        template = await self._make_template()

        with pytest.raises(ValidationError, match="Invalid boolean value for enabled"):
            resource = await template.create_resource(
                f"config://feature?enabled={value}",
                {"name": "feature", "enabled": value},
            )
            await resource.read()


class TestPostponedAnnotationCoercion:
    """Under `from __future__ import annotations` the raw annotations are
    strings, so coercion must use the resolved hints to apply the same rules."""

    @pytest.fixture
    def postponed_get_config(self):
        # Defined by exec so the future import applies only to this function.
        namespace: dict[str, object] = {}
        exec(
            "from __future__ import annotations\n"
            "def get_config(id: int, enabled: bool = False) -> dict:\n"
            "    return {'id': id, 'enabled': enabled}\n",
            namespace,
        )
        return namespace["get_config"]

    @pytest.mark.parametrize("value", ["on", "off", "t", "y"])
    async def test_invalid_boolean_value_raises_error(
        self, postponed_get_config, value: str
    ):
        template = ResourceTemplate.from_function(
            fn=postponed_get_config, uri_template="config://{id}{?enabled}"
        )

        with pytest.raises(ValidationError, match="Invalid boolean value for enabled"):
            await template.read({"id": "1", "enabled": value})

    async def test_values_coerce_like_real_annotations(self, postponed_get_config):
        template = ResourceTemplate.from_function(
            fn=postponed_get_config, uri_template="config://{id}{?enabled}"
        )

        assert await template.read({"id": "7", "enabled": "yes"}) == {
            "id": 7,
            "enabled": True,
        }
        with pytest.raises(ValidationError, match="Invalid int value for"):
            await template.read({"id": "1.0", "enabled": "no"})


class TestCallableInstanceAnnotationParity:
    """A callable instance is invoked through its `__call__`, so its hints must
    be resolved there too, whether or not annotations are postponed."""

    @pytest.fixture(params=["eager", "postponed"])
    def config_reader(self, request):
        # Defined by exec so the future import applies only to this class.
        future = (
            "from __future__ import annotations\n"
            if request.param == "postponed"
            else ""
        )
        namespace: dict[str, Any] = {}
        exec(
            future + "class ConfigReader:\n"
            "    def __call__(self, id: int, enabled: bool = False) -> dict:\n"
            "        return {'id': id, 'enabled': enabled}\n",
            namespace,
        )
        return namespace["ConfigReader"]()

    @pytest.mark.parametrize("value", ["on", "off", "t", "y"])
    async def test_invalid_boolean_value_raises_error(self, config_reader, value: str):
        template = ResourceTemplate.from_function(
            fn=config_reader,
            uri_template="config://{id}{?enabled}",
            name="config",
        )

        with pytest.raises(ValidationError, match="Invalid boolean value for enabled"):
            await template.read({"id": "1", "enabled": value})

    async def test_values_coerce_and_defaults_apply(self, config_reader):
        template = ResourceTemplate.from_function(
            fn=config_reader,
            uri_template="config://{id}{?enabled}",
            name="config",
        )

        assert await template.read({"id": "7", "enabled": "yes"}) == {
            "id": 7,
            "enabled": True,
        }
        assert await template.read({"id": "7"}) == {"id": 7, "enabled": False}
        with pytest.raises(ValidationError, match="Invalid int value for"):
            await template.read({"id": "1.0"})


class TestResourceTemplateFieldDefaults:
    """Test resource templates with Field() defaults."""

    async def test_field_with_default(self):
        """Test that Field(default=...) correctly provides default values in resource templates."""
        from pydantic import Field

        def get_data(
            id: str = Field(description="Resource ID"),
            format: str = Field(default="json", description="Output format"),
        ) -> str:
            return f"id={id}, format={format}"

        template = ResourceTemplate.from_function(
            fn=get_data,
            uri_template="data://{id}{?format}",
            name="test",
        )

        # Test with only required parameter
        resource = await template.create_resource("data://123", {"id": "123"})
        result = await resource.read()
        assert result == "id=123, format=json"

        # Test with override
        resource = await template.create_resource(
            "data://123?format=xml", {"id": "123", "format": "xml"}
        )
        result = await resource.read()
        assert result == "id=123, format=xml"

    async def test_multiple_field_defaults(self):
        """Test multiple query parameters with Field() defaults."""
        from typing import Any

        from pydantic import Field

        def fetch_data(
            resource_id: str = Field(description="Resource ID"),
            limit: int = Field(default=10, description="Result limit"),
            offset: int = Field(default=0, description="Result offset"),
            format: str = Field(default="json", description="Output format"),
        ) -> dict[str, Any]:
            return {
                "resource_id": resource_id,
                "limit": limit,
                "offset": offset,
                "format": format,
            }

        template = ResourceTemplate.from_function(
            fn=fetch_data,
            uri_template="api://{resource_id}{?limit,offset,format}",
            name="test",
        )

        # Test with only required parameter - all defaults should apply
        resource1 = await template.create_resource(
            "api://user123", {"resource_id": "user123"}
        )
        result1 = await resource1.read()
        assert isinstance(result1, dict)
        assert result1["resource_id"] == "user123"
        assert result1["limit"] == 10
        assert result1["offset"] == 0
        assert result1["format"] == "json"

        # Test with some overrides
        resource2 = await template.create_resource(
            "api://user123?limit=50&format=xml",
            {"resource_id": "user123", "limit": "50", "format": "xml"},
        )
        result2 = await resource2.read()
        assert isinstance(result2, dict)
        assert result2["resource_id"] == "user123"
        assert result2["limit"] == 50  # overridden
        assert result2["offset"] == 0  # default
        assert result2["format"] == "xml"  # overridden


class TestUnconvertibleParameters:
    """A parameter that can't be converted to its type is a client error."""

    @pytest.mark.parametrize("mask_error_details", [False, True])
    @pytest.mark.parametrize(
        ("uri", "message"),
        [
            ("data://x/notint", "Invalid int value for count: 'notint'"),
            ("data://x/1?ratio=abc", "Invalid float value for ratio: 'abc'"),
            (
                "data://x/1?enabled=banana",
                "Invalid boolean value for enabled: 'banana'",
            ),
        ],
    )
    async def test_read_resource_unconvertible_parameter_is_invalid_params(
        self, mask_error_details: bool, uri: str, message: str
    ):
        mcp = FastMCP(mask_error_details=mask_error_details)

        @mcp.resource("data://{name}/{count}{?ratio,enabled}")
        def get_data(
            name: str, count: int, ratio: float = 1.0, enabled: bool = False
        ) -> str:
            return f"{name} {count} {ratio} {enabled}"

        async with Client(mcp) as client:
            with pytest.raises(MCPError) as exc_info:
                await client.read_resource(uri)

        assert exc_info.value.error.code == INVALID_PARAMS
        assert exc_info.value.error.message == message

    @pytest.fixture
    def typed_template_server(self) -> FastMCP:
        mcp = FastMCP()

        @mcp.resource("items://{category}{?limit,mode,offset,ids*}")
        def get_items(
            category: str,
            limit: int | None = None,
            mode: Literal["fast", "slow"] = "fast",
            offset: Annotated[int, Field(ge=0, alias="start")] = 0,
            ids: list[int] | None = None,
        ) -> str:
            return f"{category}: {limit!r}, {mode!r}, {offset!r}, {ids!r}"

        return mcp

    @pytest.mark.parametrize(
        ("query", "parameter"),
        [
            ("limit=abc", "limit"),
            ("mode=invalid", "mode"),
            ("offset=-1", "offset"),
            ("ids=1&ids=abc", "ids"),
        ],
    )
    async def test_pydantic_rejects_invalid_template_arguments(
        self, typed_template_server: FastMCP, query: str, parameter: str
    ) -> None:
        async with Client(typed_template_server) as client:
            with pytest.raises(MCPError) as exc_info:
                await client.read_resource(f"items://books?{query}")

        assert exc_info.value.error.code == INVALID_PARAMS
        assert parameter in exc_info.value.error.message

    @pytest.mark.parametrize(
        ("query", "expected"),
        [
            ("", "books: None, 'fast', 0, None"),
            ("?limit=3&mode=slow&offset=2&ids=1&ids=4", "books: 3, 'slow', 2, [1, 4]"),
        ],
    )
    async def test_typed_template_values_and_defaults(
        self, typed_template_server: FastMCP, query: str, expected: str
    ) -> None:
        async with Client(typed_template_server) as client:
            (content,) = await client.read_resource(f"items://books{query}")

        assert isinstance(content, TextResourceContents)
        assert content.text == expected

    @pytest.mark.parametrize("async_body", [False, True])
    async def test_pydantic_error_from_template_body_is_internal(
        self, async_body: bool
    ) -> None:
        mcp = FastMCP(mask_error_details=True)

        def read_item(item: int) -> str:
            count = TypeAdapter(int).validate_python("invalid upstream data")
            return f"{item}: {count}"

        async def read_item_async(item: int) -> str:
            return read_item(item)

        mcp.resource("item://{item}")(read_item_async if async_body else read_item)
        async with Client(mcp) as client:
            with pytest.raises(MCPError) as exc_info:
                await client.read_resource("item://1")

        assert exc_info.value.error.code == INTERNAL_ERROR
        assert "invalid upstream data" not in exc_info.value.error.message

    async def test_invalid_template_default_is_internal(self) -> None:
        mcp = FastMCP(mask_error_details=True)

        @mcp.resource("items://{category}{?offset}")
        def get_items(
            category: str,
            offset: int = Field(default=-1, ge=0, validate_default=True),
        ) -> str:
            return f"{category}: {offset}"

        async with Client(mcp) as client:
            with pytest.raises(MCPError) as exc_info:
                await client.read_resource("items://books")

        assert exc_info.value.error.code == INTERNAL_ERROR
        assert exc_info.value.error.message == "Error reading resource 'items://books'"


class TestMultipleQueryExpressions:
    """Templates with more than one query expression (`{?a}{?b}`, `{?a}{&b}`).

    RFC 6570 allows several query expressions in one template. Every block's
    parameters must be extracted on a match, and expansion must join the
    blocks into a single query string.
    """

    async def test_second_query_block_params_are_matched(self):
        def get_data(id: str, x: str = "dx", y: str = "dy") -> str:
            return f"{id}/{x}/{y}"

        template = ResourceTemplate.from_function(
            fn=get_data,
            uri_template="data://{id}{?x}{?y}",
            name="test",
        )

        params = template.matches("data://7?x=1&y=2")
        assert params == {"id": "7", "x": "1", "y": "2"}

    async def test_query_continuation_block_matches(self):
        def get_data(id: str, x: str = "dx", y: str = "dy") -> str:
            return f"{id}/{x}/{y}"

        template = ResourceTemplate.from_function(
            fn=get_data,
            uri_template="data://{id}{?x}{&y}",
            name="test",
        )

        params = template.matches("data://7?x=1&y=2")
        assert params == {"id": "7", "x": "1", "y": "2"}

        resource = await template.create_resource("data://7?x=1&y=2", params)
        assert await resource.read() == "7/1/2"

    async def test_exploded_param_in_second_block(self):
        def get_data(id: str, x: str = "dx", tags: list[str] | None = None) -> str:
            return ",".join(tags or [])

        template = ResourceTemplate.from_function(
            fn=get_data,
            uri_template="data://{id}{?x}{&tags*}",
            name="test",
        )

        params = template.matches("data://7?x=1&tags=a&tags=b")
        assert params == {"id": "7", "x": "1", "tags": ["a", "b"]}

    def test_expand_joins_blocks_into_one_query_string(self):
        from fastmcp.resources.template import expand_uri_template

        assert (
            expand_uri_template("data://{id}{?x}{?y}", {"id": 1, "x": "1", "y": "2"})
            == "data://1?x=1&y=2"
        )
        assert (
            expand_uri_template("data://{id}{?x}{&y}", {"id": 1, "x": "1", "y": "2"})
            == "data://1?x=1&y=2"
        )

    def test_expand_match_round_trip_across_blocks(self):
        from fastmcp.resources.template import (
            expand_uri_template,
            match_uri_template,
        )

        uri = expand_uri_template(
            "data://{id}{?x}{?y}", {"id": 1, "x": "a b", "y": "2"}
        )
        assert match_uri_template(uri, "data://{id}{?x}{?y}") == {
            "id": "1",
            "x": "a b",
            "y": "2",
        }
