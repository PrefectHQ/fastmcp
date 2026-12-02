"""Identity-addressed app calls honor pins regardless of registration order."""

from collections.abc import Sequence

import pytest
from hypothesis import given
from hypothesis import strategies as st

from fastmcp import Client, FastMCP, FastMCPApp
from fastmcp.exceptions import ToolError
from fastmcp.server.providers.addressing import hashed_backend_name
from fastmcp.tools import Tool


@given(
    order=st.permutations(("1", "2", "3")),
    pin=st.sampled_from(
        [
            (None, "3"),
            ("1", "1"),
            ("v1.0", "1"),
            ("2", "2"),
            ("3", "3"),
            ("missing", None),
        ]
    ),
    namespace=st.sampled_from(["", "ns", "nested_name"]),
)
async def test_hashed_version_selection(
    order: Sequence[str], pin: tuple[str | None, str | None], namespace: str
) -> None:
    app = FastMCPApp("property")

    def add(version: str) -> None:
        def value() -> str:
            return version

        app.add_tool(Tool.from_function(value, version=version))

    for version in order:
        add(version)
    server = FastMCP("property")
    server.add_provider(app, namespace=namespace)
    requested, expected = pin
    async with Client(server) as client:
        if expected is None:
            with pytest.raises(ToolError, match="Unknown tool"):
                await client.call_tool(
                    hashed_backend_name("property", "value"), {}, version=requested
                )
        else:
            result = await client.call_tool(
                hashed_backend_name("property", "value"), {}, version=requested
            )
            assert result.data == expected
