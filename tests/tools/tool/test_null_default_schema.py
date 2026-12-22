"""A `None` default is only advertised when the parameter accepts `None`.

`Annotated[int, Field(default=None)]` may be omitted but not sent as null, so
its schema must not carry `"default": null` next to `"type": "integer"`
(https://github.com/PrefectHQ/fastmcp/issues/3680).
"""

from typing import Annotated, Any

import pytest
from pydantic import BaseModel, BeforeValidator, Field, model_validator

from fastmcp import Client, FastMCP
from fastmcp.exceptions import ToolError
from fastmcp.prompts.base import Prompt
from fastmcp.resources.template import ResourceTemplate
from fastmcp.tools.base import Tool


class Point(BaseModel):
    x: int


class TestToolNullDefaults:
    def test_non_nullable_parameter_omits_null_default(self):
        def search(limit: Annotated[int, Field(default=None)]) -> int | None:
            return limit

        tool = Tool.from_function(search)

        assert tool.parameters["properties"]["limit"] == {"type": "integer"}
        assert "limit" not in tool.parameters.get("required", [])

    def test_non_nullable_model_parameter_omits_null_default(self):
        def move(point: Annotated[Point, Field(default=None)]) -> None: ...

        tool = Tool.from_function(move)

        assert "default" not in tool.parameters["properties"]["point"]
        assert "point" not in tool.parameters.get("required", [])

    @pytest.mark.parametrize("annotation", [int | None, Any])
    def test_nullable_parameter_keeps_null_default(self, annotation: Any):
        def search(limit=None) -> None: ...

        search.__annotations__["limit"] = annotation
        tool = Tool.from_function(search)

        assert tool.parameters["properties"]["limit"]["default"] is None

    def test_non_null_default_is_kept(self):
        def search(limit: int = 10) -> int:
            return limit

        tool = Tool.from_function(search)

        assert tool.parameters["properties"]["limit"] == {
            "default": 10,
            "type": "integer",
        }

    async def test_parameter_can_be_omitted_but_not_null(self):
        mcp = FastMCP()

        @mcp.tool
        def search(limit: Annotated[int, Field(default=None)]) -> str:
            return repr(limit)

        async with Client(mcp) as client:
            omitted = await client.call_tool("search", {})
            assert omitted.data == "None"

            given = await client.call_tool("search", {"limit": 3})
            assert given.data == "3"

            with pytest.raises(ToolError):
                await client.call_tool("search", {"limit": None})


class StrictPoint(BaseModel):
    x: int

    @model_validator(mode="before")
    @classmethod
    def needs_x(cls, data: Any) -> Any:
        return {"x": data["x"]}


class TestValidatorsAreNotRun:
    """Schema generation reads structure; it never runs user validators on None."""

    def test_before_validator_is_not_called_at_registration(self):
        calls: list[Any] = []

        def rounded(v: Any) -> float:
            calls.append(v)
            return round(v, 2)

        def price(
            amount: Annotated[float, BeforeValidator(rounded), Field(default=None)],
        ) -> float | None:
            return amount

        mcp = FastMCP()
        mcp.tool(price)
        prompt = Prompt.from_function(price)

        assert calls == []
        assert prompt.arguments is not None

    def test_model_validator_is_not_called_at_registration(self):
        def move(point: Annotated[StrictPoint, Field(default=None)]) -> None: ...

        tool = Tool.from_function(move)

        assert "point" not in tool.parameters.get("required", [])

    async def test_validated_parameter_still_works(self):
        mcp = FastMCP()

        @mcp.tool
        def price(
            amount: Annotated[
                float, BeforeValidator(lambda v: round(v, 2)), Field(default=None)
            ],
        ) -> str:
            return repr(amount)

        async with Client(mcp) as client:
            assert (await client.call_tool("price", {})).data == "None"
            assert (await client.call_tool("price", {"amount": 1.234})).data == "1.23"


class TestPromptAndTemplateNullDefaults:
    def test_prompt_argument_stays_optional(self):
        def greet(name: Annotated[str, Field(default=None)]) -> str:
            return f"Hello {name}"

        prompt = Prompt.from_function(greet)

        assert prompt.arguments is not None
        assert prompt.arguments[0].required is False

    def test_template_parameter_omits_null_default(self):
        def lookup(
            id: str,
            # Query parameters need a Python default, so this test can't use
            # the Annotated spelling.
            limit: int = Field(default=None),  # ty: ignore[invalid-parameter-default]
            offset: int | None = None,
        ) -> str:
            return id

        template = ResourceTemplate.from_function(
            lookup, uri_template="data://{id}{?limit,offset}"
        )

        assert template.parameters["properties"]["limit"] == {"type": "integer"}
        assert template.parameters["properties"]["offset"]["default"] is None
