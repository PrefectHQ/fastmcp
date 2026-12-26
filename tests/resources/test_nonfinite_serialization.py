"""Non-finite floats in resources and prompts must be rejected, not sent as invalid JSON."""

import json

import pytest

from fastmcp import Client, FastMCP
from fastmcp.exceptions import McpError, PromptError, ResourceError
from fastmcp.prompts import Message
from fastmcp.resources import ResourceContent, ResourceResult


class TestNonFiniteResourcesRejected:
    @pytest.mark.parametrize(
        ("value", "expected_pattern"),
        [
            (float("nan"), r"non-finite float \(nan\).*\$\.mean"),
            (float("inf"), r"non-finite float \(inf\).*\$\.mean"),
            (float("-inf"), r"non-finite float \(-inf\).*\$\.mean"),
        ],
    )
    async def test_resource_dict_with_nonfinite_float_raises(
        self, value: float, expected_pattern: str
    ):
        mcp = FastMCP()

        @mcp.resource("data://stats", mime_type="application/json")
        def stats() -> dict[str, float | int]:
            return {"mean": value, "count": 0}

        async with Client(mcp) as client:
            with pytest.raises(McpError, match=expected_pattern):
                await client.read_resource("data://stats")

    async def test_resource_template_with_nonfinite_float_raises(self):
        mcp = FastMCP()

        @mcp.resource("data://stats/{metric}", mime_type="application/json")
        def stats(metric: str) -> dict[str, float | str]:
            return {"metric": metric, "value": float("nan")}

        async with Client(mcp) as client:
            with pytest.raises(McpError, match=r"non-finite float \(nan\).*\$\.value"):
                await client.read_resource("data://stats/latency")

    async def test_resource_scalar_and_nested_list_raises(self):
        mcp = FastMCP()

        @mcp.resource("data://scalar")
        def scalar() -> float:
            return float("inf")

        @mcp.resource("data://nested")
        def nested() -> dict[str, list[dict[str, float]]]:
            return {"rows": [{"v": 1.0}, {"v": float("-inf")}]}

        async with Client(mcp) as client:
            with pytest.raises(McpError, match=r"non-finite float \(inf\) at \$"):
                await client.read_resource("data://scalar")
            with pytest.raises(
                McpError, match=r"non-finite float \(-inf\) at \$\.rows\[1\]\.v"
            ):
                await client.read_resource("data://nested")

    def test_resource_content_and_result_direct_raises(self):
        with pytest.raises(ResourceError, match=r"non-finite float \(nan\).*\$\.mean"):
            ResourceContent({"mean": float("nan")})

        with pytest.raises(ResourceError, match=r"non-finite float \(inf\) at \$"):
            ResourceResult(float("inf"))  # type: ignore[arg-type]  # ty: ignore[invalid-argument-type]

        with pytest.raises(ResourceError, match=r"non-finite float \(nan\).*\$\.x"):
            ResourceResult({"x": float("nan")})  # type: ignore[arg-type]  # ty: ignore[invalid-argument-type]


class TestNonFinitePromptsRejected:
    @pytest.mark.parametrize(
        ("value", "expected_pattern"),
        [
            (float("nan"), r"non-finite float \(nan\).*\$\.mean"),
            (float("inf"), r"non-finite float \(inf\).*\$\.mean"),
            (float("-inf"), r"non-finite float \(-inf\).*\$\.mean"),
        ],
    )
    async def test_prompt_message_with_nonfinite_float_raises(
        self, value: float, expected_pattern: str
    ):
        mcp = FastMCP()

        @mcp.prompt
        def report() -> list[Message]:
            return [Message({"mean": value, "count": 0})]

        async with Client(mcp) as client:
            with pytest.raises(McpError, match=expected_pattern):
                await client.get_prompt("report")

    def test_message_direct_raises(self):
        with pytest.raises(PromptError, match=r"non-finite float \(nan\).*\$\.mean"):
            Message({"mean": float("nan")})


class TestFiniteAndStringValuesUnaffected:
    async def test_string_containing_nan_or_infinity_is_allowed(self):
        mcp = FastMCP()

        @mcp.resource("data://labels", mime_type="application/json")
        def labels() -> dict[str, str | float]:
            return {"label": "NaN", "range": "Infinity", "score": 1.5}

        @mcp.prompt
        def label_prompt() -> list[Message]:
            return [Message({"label": "NaN", "range": "-Infinity", "score": 2.0})]

        async with Client(mcp) as client:
            [content] = await client.read_resource("data://labels")
            assert json.loads(content.text) == {
                "label": "NaN",
                "range": "Infinity",
                "score": 1.5,
            }

            result = await client.get_prompt("label_prompt")
            assert json.loads(result.messages[0].content.text) == {
                "label": "NaN",
                "range": "-Infinity",
                "score": 2.0,
            }
