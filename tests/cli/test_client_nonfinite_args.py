"""`fastmcp call` refuses NaN and Infinity instead of sending null. See #6674."""

from typing import Any

import pytest

from fastmcp import Client, FastMCP
from fastmcp.cli import client as client_module
from fastmcp.cli.client import call_command, parse_tool_arguments


@pytest.fixture
def received(monkeypatch: pytest.MonkeyPatch) -> list[dict[str, Any]]:
    """Point the CLI at an in-memory server and return the calls it receives."""
    calls: list[dict[str, Any]] = []
    server = FastMCP("sensors")

    @server.tool
    def record(x: float = 0.0, items: list[float] | None = None) -> None:
        calls.append({"x": x, "items": items})

    monkeypatch.setattr(
        client_module, "resolve_server_spec", lambda *args, **kwargs: server
    )
    monkeypatch.setattr(
        client_module, "_build_client", lambda *args, **kwargs: Client(server)
    )
    return calls


@pytest.mark.parametrize(
    ("arguments", "input_json", "message"),
    [
        (("x=nan",), None, "'x' of tool 'record' is nan"),
        (("x=inf",), None, "'x' of tool 'record' is inf"),
        (("items=[1, NaN]",), None, "'items[1]' of tool 'record' is nan"),
        ((), '{"x": NaN}', "'x' of tool 'record' is nan"),
        ((), '{"x": 1e400}', "'x' of tool 'record' is inf"),
    ],
)
async def test_nonfinite_argument_is_rejected(
    received: list[dict[str, Any]],
    capsys: pytest.CaptureFixture[str],
    arguments: tuple[str, ...],
    input_json: str | None,
    message: str,
):
    with pytest.raises(SystemExit) as exc:
        await call_command("server.py", "record", *arguments, input_json=input_json)

    assert exc.value.code == 1
    output = " ".join(capsys.readouterr().out.split())
    assert message in output
    assert received == []


def test_finite_values_pass_through() -> None:
    schema = {
        "type": "object",
        "properties": {
            "x": {"type": "number"},
            "y": {"type": "array", "items": {"type": "number"}},
        },
    }
    result = parse_tool_arguments(("x=3.14",), '{"y": [1, 2]}', schema)
    assert result == {"x": 3.14, "y": [1, 2]}
