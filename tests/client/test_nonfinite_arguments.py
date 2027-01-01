"""JSON has no NaN or Infinity, and the MCP SDK sends them as null.

The client refuses them, so a tool never runs with a value the caller didn't pass.
"""

import datetime
import math
import re
from collections.abc import Callable
from typing import Any

import pytest
from pydantic import BaseModel, ConfigDict

from fastmcp import Client, FastMCP
from fastmcp.client.group import ClientGroup
from fastmcp.exceptions import ToolError
from fastmcp.server import create_proxy
from fastmcp.utilities.tests import run_server_async

NAN = math.nan
INF = math.inf


class Reading(BaseModel):
    low: float
    note: str | None = None


class ConstantsReading(Reading):
    model_config = ConfigDict(ser_json_inf_nan="constants")


@pytest.fixture
def received() -> list[Any]:
    return []


@pytest.fixture
def server(received: list[Any]) -> FastMCP:
    mcp = FastMCP("sensors")

    @mcp.tool
    def record(reading: Any) -> None:
        received.append(reading)

    return mcp


@pytest.mark.parametrize(
    ("reading", "path", "value"),
    [
        (NAN, "reading", "nan"),
        (INF, "reading", "inf"),
        (-INF, "reading", "-inf"),
        ([1.0, NAN], "reading[1]", "nan"),
        ({"values": [{"low": NAN}]}, "reading.values[0].low", "nan"),
        ((1.0, INF), "reading[1]", "inf"),
        (Reading(low=NAN), "reading.low", "nan"),
        (ConstantsReading(low=NAN), "reading.low", "nan"),
    ],
)
@pytest.mark.parametrize("mode", ["auto", "legacy"])
async def test_nonfinite_argument_is_refused_before_the_tool_runs(
    server: FastMCP,
    received: list[Any],
    reading: Any,
    path: str,
    value: str,
    mode: str,
):
    message = f"Argument '{path}' of tool 'record' is {value}; JSON cannot represent"

    async with Client(server, mode=mode) as client:
        with pytest.raises(ValueError, match=re.escape(message)):
            await client.call_tool("record", {"reading": reading})

    assert received == []


@pytest.mark.parametrize(
    ("make_reading", "expected"),
    [
        (lambda: None, None),
        (lambda: "NaN", "NaN"),
        (lambda: {"low": 0.5, "note": None}, {"low": 0.5, "note": None}),
        (lambda: Reading(low=0.5), {"low": 0.5}),
        (lambda: datetime.date(2026, 1, 2), "2026-01-02"),
        (lambda: {"a"}, ["a"]),
        (lambda: b"abc", "abc"),
        (lambda: (n / 2 for n in range(3)), [0.0, 0.5, 1.0]),
    ],
)
async def test_other_arguments_are_sent_as_before(
    server: FastMCP,
    received: list[Any],
    make_reading: Callable[[], Any],
    expected: Any,
):
    async with run_server_async(server) as url:
        async with Client(url) as client:
            await client.call_tool("record", {"reading": make_reading()})

    assert received == [expected]


async def test_client_group_refuses_nonfinite_argument(
    server: FastMCP, received: list[Any]
):
    async with ClientGroup({"lab": Client(server)}) as group:
        with pytest.raises(ValueError, match="'reading' of tool 'record' is nan"):
            await group.call_tool("lab_record", {"reading": NAN})

    assert received == []


@pytest.mark.parametrize("mode", ["auto", "legacy"])
async def test_proxy_refuses_nonfinite_argument(
    server: FastMCP, received: list[Any], mode: str
):
    proxy = create_proxy(Client(server, mode=mode))

    with pytest.raises(ToolError, match="'reading' of tool 'record' is nan"):
        await proxy.call_tool("record", {"reading": NAN})

    assert received == []
