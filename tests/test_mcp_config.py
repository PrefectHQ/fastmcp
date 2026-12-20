import asyncio
import gc
import inspect
import json
import logging
import os
import sys
import tempfile
import time
from collections.abc import AsyncGenerator
from contextlib import AsyncExitStack, asynccontextmanager
from pathlib import Path
from typing import Any
from unittest.mock import AsyncMock, patch

import anyio
import psutil
import pytest
from mcp_types import TextContent
from mcp_types.version import MODERN_PROTOCOL_VERSIONS
from pydantic import ConfigDict

from fastmcp import Context, FastMCP
from fastmcp.client.auth.bearer import BearerAuth
from fastmcp.client.auth.oauth import OAuthClientProvider
from fastmcp.client.client import Client
from fastmcp.client.logging import LogMessage
from fastmcp.client.transports import (
    FastMCPTransport,
    MCPConfigTransport,
    SSETransport,
    StdioTransport,
    StreamableHttpTransport,
)
from fastmcp.mcp_config import (
    CanonicalMCPConfig,
    CanonicalMCPServerTypes,
    MCPConfig,
    MCPServerTypes,
    RemoteMCPServer,
    StdioMCPServer,
    TransformingStdioMCPServer,
)
from fastmcp.server.elicitation import AcceptedElicitation
from fastmcp.server.middleware import Middleware
from fastmcp.server.providers.proxy import ProxyClient
from fastmcp.tools.base import Tool as FastMCPTool
from fastmcp.utilities.tests import temporary_settings

# Some tests in this module spawn subprocess servers via stdio, each paying a
# full interpreter startup plus `import fastmcp` (~0.7s). They take 3-6s idle,
# but on a loaded CI runner with four xdist workers competing they have blown a
# 15s ceiling. The timeout is here to catch a genuine hang, not to police speed,
# so give the module room rather than tuning each test individually.
pytestmark = [
    pytest.mark.timeout(60),
]

# Most tests below run entirely in-memory (via InMemoryStdioMCPServer) or
# only parse/serialize config objects, so they're safe on Windows. Apply this
# marker only to tests that spawn a real subprocess (or attempt to, e.g. via
# a nonexistent command) — those still hit Windows process lifecycle issues.
requires_subprocess = pytest.mark.skipif(
    sys.platform.startswith("win32"),
    reason="Windows has process lifecycle issues with stdio subprocesses",
)


def running_under_debugger():
    return os.environ.get("DEBUGPY_RUNNING") == "true"


def gc_collect_harder():
    gc.collect()
    gc.collect()
    gc.collect()
    gc.collect()
    gc.collect()
    gc.collect()


class InMemoryStdioMCPServer(StdioMCPServer):
    """Test double for a plain (non-transforming) `StdioMCPServer` that skips
    subprocess spawning in favor of an in-memory transport.

    `MCPConfigTransport`'s composite path calls `server_config.to_transport()`
    polymorphically for any *non-transforming* server entry (see
    `_create_proxy` in `fastmcp.client.transports.config`), so overriding
    `to_transport()` on a subclass is enough to swap in an in-memory backend
    while still exercising the real MCPConfig/MCPConfigTransport composition
    code: proxy creation, namespace-prefixed mounting, log/elicitation
    forwarding, and session handling.

    This does NOT work for `TransformingStdioMCPServer` configs (tool
    transforms / tag filters): `_create_proxy` calls the *unbound*
    `StdioMCPServer.to_transport` for those, bypassing any subclass override,
    so transform/tag-filter tests still need a real subprocess.
    """

    model_config = ConfigDict(extra="allow", arbitrary_types_allowed=True)

    mcp: FastMCP
    command: str = "in-memory"

    def to_transport(self) -> FastMCPTransport:
        return FastMCPTransport(mcp=self.mcp)


class LegacyFastMCPTransport(FastMCPTransport):
    """In-memory transport that requires the handshake protocol era."""

    legacy_only = True


class LegacyInMemoryStdioMCPServer(InMemoryStdioMCPServer):
    """In-memory config entry that behaves like a legacy-only backend."""

    def to_transport(self) -> FastMCPTransport:
        return LegacyFastMCPTransport(mcp=self.mcp)


class TestConfigTransportEraNegotiation:
    """`MCPConfigTransport` negotiates one era across every connection leg.

    A single-server config delegates directly to the underlying transport with no
    proxy. A multi-server config discovers its backends before the composite client
    negotiates, allowing an all-modern configuration to stay modern and a mixed
    configuration to fall back consistently to the handshake era.
    """

    def test_single_modern_capable_server_is_not_forced_legacy(self):
        """A single Streamable HTTP backend stays modern-capable under mode='auto'."""
        config = {
            "mcpServers": {"only": {"url": "https://example.com/mcp"}},
        }
        transport = MCPConfigTransport(config)
        assert isinstance(transport.transport, StreamableHttpTransport)
        assert transport.legacy_only is False

    def test_single_sse_server_mirrors_legacy_only(self):
        """A single SSE backend is legacy-only because SSE cannot serve modern."""
        config = {
            "mcpServers": {
                "only": {"url": "https://example.com/sse", "transport": "sse"}
            },
        }
        transport = MCPConfigTransport(config)
        assert isinstance(transport.transport, SSETransport)
        assert transport.legacy_only is True

    def test_multi_server_config_is_not_assumed_legacy_before_connect(self):
        config = {
            "mcpServers": {
                "a": {"url": "https://a.example.com/mcp"},
                "b": {"url": "https://b.example.com/mcp"},
            },
        }
        transport = MCPConfigTransport(config)
        assert transport.legacy_only is False

    def test_transforming_single_server_wrapper_is_legacy_only(self):
        """A single-server config that uses tool transforms or tag filters wraps
        a legacy-pinned proxy; the wrapper transport must advertise legacy-only
        so a default `mode="auto"` frontend negotiates the same era as the
        backend rather than negotiating modern against a legacy upstream."""
        config = {
            "mcpServers": {
                "a": {
                    "url": "https://a.example.com/mcp",
                    "include_tags": ["public"],
                },
            },
        }
        mcp_config = MCPConfig.from_dict(config)
        transport = mcp_config.mcpServers["a"].to_transport()
        assert transport.legacy_only is True


def _make_protocol_era_server(name: str, starts: list[str] | None = None) -> FastMCP:
    if starts is None:
        server = FastMCP(name)
    else:

        @asynccontextmanager
        async def lifespan(_server: FastMCP) -> AsyncGenerator[dict[str, Any], None]:
            starts.append(name)
            yield {}

        server = FastMCP(name, lifespan=lifespan)

    @server.tool
    async def protocol_era(ctx: Context) -> str:
        assert ctx.request_context is not None
        return ctx.request_context.protocol_version

    @server.tool
    def add(a: int, b: int) -> int:
        return a + b

    return server


async def test_multi_server_auto_negotiates_modern_end_to_end():
    """Modern backends keep the default multi-server client modern end to end."""
    starts: list[str] = []
    config = MCPConfig(
        mcpServers={
            "alpha": InMemoryStdioMCPServer(
                mcp=_make_protocol_era_server("alpha", starts)
            ),
            "beta": InMemoryStdioMCPServer(
                mcp=_make_protocol_era_server("beta", starts)
            ),
        }
    )

    async with Client(config) as client:
        assert client.protocol_version == "2026-07-28"

        tools = await client.list_tools()
        assert {tool.name for tool in tools} == {
            "alpha_add",
            "alpha_protocol_era",
            "beta_add",
            "beta_protocol_era",
        }

        alpha_era = await client.call_tool("alpha_protocol_era", {})
        beta_era = await client.call_tool("beta_protocol_era", {})
        result = await client.call_tool("alpha_add", {"a": 2, "b": 3})

    assert alpha_era.data == "2026-07-28"
    assert beta_era.data == "2026-07-28"
    assert result.data == 5

    assert starts == ["alpha", "beta"]


async def test_multi_server_auto_falls_back_all_legs_when_one_backend_is_legacy():
    """A mixed config never leaves the composite and its backends on different eras."""
    starts: list[str] = []
    config = MCPConfig(
        mcpServers={
            "modern": InMemoryStdioMCPServer(
                mcp=_make_protocol_era_server("modern", starts)
            ),
            "legacy": LegacyInMemoryStdioMCPServer(
                mcp=_make_protocol_era_server("legacy", starts)
            ),
        }
    )

    async with Client(config) as client:
        assert client.protocol_version not in MODERN_PROTOCOL_VERSIONS
        modern_era = await client.call_tool("modern_protocol_era", {})
        legacy_era = await client.call_tool("legacy_protocol_era", {})

    assert modern_era.data not in MODERN_PROTOCOL_VERSIONS
    assert legacy_era.data not in MODERN_PROTOCOL_VERSIONS
    assert starts.count("modern") == 1
    assert starts.count("legacy") == 1


async def test_legacy_first_connection_preserves_declared_mount_precedence():
    starts: list[str] = []
    modern = _make_protocol_era_server("modern", starts)
    legacy = _make_protocol_era_server("legacy", starts)

    @modern.tool(name="identify")
    def identify_modern() -> str:
        return "modern"

    @legacy.tool(name="identify")
    def identify_legacy() -> str:
        return "legacy"

    config = MCPConfig(
        mcpServers={
            "modern": InMemoryStdioMCPServer(mcp=modern),
            "legacy": LegacyInMemoryStdioMCPServer(mcp=legacy),
        }
    )
    async with Client(MCPConfigTransport(config, name_as_prefix=False)) as client:
        result = await client.call_tool("identify")
        assert result.data == "modern"

    assert starts == ["legacy", "modern"]


async def test_failed_known_legacy_backend_does_not_downgrade_healthy_backends():
    @asynccontextmanager
    async def unavailable_lifespan(
        server: FastMCP,
    ) -> AsyncGenerator[dict[str, Any], None]:
        if server.name == "unavailable":
            raise RuntimeError("backend unavailable")
        yield {}

    unavailable = FastMCP("unavailable", lifespan=unavailable_lifespan)
    config = MCPConfig(
        mcpServers={
            "modern": InMemoryStdioMCPServer(mcp=_make_protocol_era_server("modern")),
            "legacy": LegacyInMemoryStdioMCPServer(mcp=unavailable),
        }
    )

    async with Client(config) as client:
        assert client.protocol_version in MODERN_PROTOCOL_VERSIONS
        modern_era = await client.call_tool("modern_protocol_era", {})

    assert modern_era.data in MODERN_PROTOCOL_VERSIONS


@pytest.mark.parametrize(
    ("mode", "is_modern"),
    [("legacy", False), ("2026-07-28", True)],
)
async def test_multi_server_explicit_mode_reaches_every_backend(mode, is_modern):
    config = MCPConfig(
        mcpServers={
            "alpha": InMemoryStdioMCPServer(mcp=_make_protocol_era_server("alpha")),
            "beta": InMemoryStdioMCPServer(mcp=_make_protocol_era_server("beta")),
        }
    )

    async with Client(config, mode=mode) as client:
        alpha_era = await client.call_tool("alpha_protocol_era", {})
        beta_era = await client.call_tool("beta_protocol_era", {})

        assert (client.protocol_version in MODERN_PROTOCOL_VERSIONS) is is_modern

    assert (alpha_era.data in MODERN_PROTOCOL_VERSIONS) is is_modern
    assert (beta_era.data in MODERN_PROTOCOL_VERSIONS) is is_modern


async def test_multi_server_proxy_client_auto_negotiates_modern_end_to_end():
    """ProxyClient keeps its proxy options without losing the aggregate era."""
    config = MCPConfig(
        mcpServers={
            "alpha": InMemoryStdioMCPServer(mcp=_make_protocol_era_server("alpha")),
            "beta": InMemoryStdioMCPServer(mcp=_make_protocol_era_server("beta")),
        }
    )

    async with ProxyClient(config, mode="auto") as client:
        assert client.protocol_version == "2026-07-28"
        alpha_era = await client.call_tool("alpha_protocol_era", {})
        beta_era = await client.call_tool("beta_protocol_era", {})

    assert alpha_era.data == "2026-07-28"
    assert beta_era.data == "2026-07-28"


async def test_multi_server_mode_is_resolved_when_proxy_client_connects():
    config = MCPConfig(
        mcpServers={
            "alpha": InMemoryStdioMCPServer(mcp=_make_protocol_era_server("alpha")),
            "beta": InMemoryStdioMCPServer(mcp=_make_protocol_era_server("beta")),
        }
    )
    client = ProxyClient(config, mode="legacy")
    client.mode = "auto"

    async with client:
        alpha_era = await client.call_tool("alpha_protocol_era", {})
        beta_era = await client.call_tool("beta_protocol_era", {})

    assert alpha_era.data == "2026-07-28"
    assert beta_era.data == "2026-07-28"


async def test_multi_server_shape_is_resolved_when_client_connects():
    config = MCPConfig(
        mcpServers={
            "alpha": InMemoryStdioMCPServer(mcp=_make_protocol_era_server("alpha"))
        }
    )
    client = Client(config)
    config.add_server(
        "beta", InMemoryStdioMCPServer(mcp=_make_protocol_era_server("beta"))
    )

    async with client:
        assert client.protocol_version == "2026-07-28"
        tools = await client.list_tools()

    assert {tool.name for tool in tools} == {
        "alpha_add",
        "alpha_protocol_era",
        "beta_add",
        "beta_protocol_era",
    }


def test_parse_single_stdio_config():
    config = {
        "mcpServers": {
            "test_server": {
                "command": "echo",
                "args": ["hello"],
            }
        }
    }
    mcp_config = MCPConfig.from_dict(config)
    transport = mcp_config.mcpServers["test_server"].to_transport()
    assert isinstance(transport, StdioTransport)
    assert transport.command == "echo"
    assert transport.args == ["hello"]


def test_stdio_config_keep_alive_passthrough():
    """Test that keep_alive parameter is passed through from StdioMCPServer to StdioTransport."""
    # Test with keep_alive=False
    server = StdioMCPServer(command="test", keep_alive=False)
    assert server.keep_alive is False
    transport = server.to_transport()
    assert isinstance(transport, StdioTransport)
    assert transport.keep_alive is False

    # Test with keep_alive=True
    server = StdioMCPServer(command="test", keep_alive=True)
    assert server.keep_alive is True
    transport = server.to_transport()
    assert isinstance(transport, StdioTransport)
    assert transport.keep_alive is True

    # Test with keep_alive=None (should default to True in StdioTransport)
    server = StdioMCPServer(command="test", keep_alive=None)
    assert server.keep_alive is None
    transport = server.to_transport()
    assert isinstance(transport, StdioTransport)
    assert transport.keep_alive is True  # StdioTransport defaults to True

    # Test with keep_alive not specified (should default to None, then True in StdioTransport)
    server = StdioMCPServer(command="test")
    assert server.keep_alive is None
    transport = server.to_transport()
    assert isinstance(transport, StdioTransport)
    assert transport.keep_alive is True  # StdioTransport defaults to True


def test_parse_extra_keys():
    config = {
        "mcpServers": {
            "test_server": {
                "command": "echo",
                "args": ["hello"],
                "leaf_extra": "leaf_extra",
            }
        },
        "root_extra": "root_extra",
    }
    mcp_config = MCPConfig.from_dict(config)

    serialized_mcp_config = mcp_config.to_dict()
    assert serialized_mcp_config["root_extra"] == "root_extra"
    assert (
        serialized_mcp_config["mcpServers"]["test_server"]["leaf_extra"] == "leaf_extra"
    )


def test_mcp_config_file_io_uses_utf8(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    """MCP config files must be read and written as UTF-8.

    On Windows, Path.read_text()/write_text() default to a locale encoding such
    as cp1252. This simulates that failure mode so Unicode config values keep
    working on every platform.
    """
    config_path = tmp_path / "mcp.json"
    raw_config = {
        "mcpServers": {
            "emoji_server": {
                "command": "python",
                "args": ["serve_✅.py"],
                "description": "Handles café data ✅",
            }
        }
    }
    config_path.write_text(json.dumps(raw_config, ensure_ascii=False), encoding="utf-8")

    original_read_text = Path.read_text
    original_write_text = Path.write_text

    def strict_read_text(self: Path, *args: Any, **kwargs: Any) -> str:
        if kwargs.get("encoding") != "utf-8-sig":
            raise UnicodeDecodeError(
                "charmap", b"\x9d", 0, 1, "simulated cp1252 default"
            )
        return original_read_text(self, *args, **kwargs)

    def strict_write_text(self: Path, data: str, *args: Any, **kwargs: Any) -> int:
        if kwargs.get("encoding") != "utf-8":
            raise UnicodeEncodeError("charmap", "✅", 0, 1, "simulated cp1252 default")
        return original_write_text(self, data, *args, **kwargs)

    monkeypatch.setattr(Path, "read_text", strict_read_text)
    monkeypatch.setattr(Path, "write_text", strict_write_text)

    config = MCPConfig.from_file(config_path)
    server = config.mcpServers["emoji_server"]
    assert isinstance(server, StdioMCPServer)
    assert server.args == ["serve_✅.py"]
    assert server.description == "Handles café data ✅"

    output_path = tmp_path / "written" / "mcp.json"
    config.write_to_file(output_path)
    output = original_read_text(output_path, encoding="utf-8")
    assert "serve_✅.py" in output
    assert "Handles café data ✅" in output


def test_parse_mcpservers_at_root():
    config = {
        "test_server": {
            "command": "echo",
            "args": ["hello"],
        }
    }

    mcp_config = MCPConfig.from_dict(config)

    serialized_mcp_config = mcp_config.model_dump()
    assert serialized_mcp_config["mcpServers"]["test_server"]["command"] == "echo"
    assert serialized_mcp_config["mcpServers"]["test_server"]["args"] == ["hello"]


def test_parse_mcpservers_discriminator():
    """Test that the MCPConfig discriminator produces StdioMCPServer for a non-transforming server
    and TransformingStdioMCPServer for a transforming server."""

    config = {
        "test_server": {
            "command": "echo",
            "args": ["hello"],
        },
        "test_server_two": {"command": "echo", "args": ["hello"], "tools": {}},
        "test_server_three": {
            "command": "echo",
            "args": ["hello"],
            "include_tags": ["my_tag"],
        },
    }

    mcp_config = MCPConfig.from_dict(config)

    test_server: MCPServerTypes = mcp_config.mcpServers["test_server"]
    assert isinstance(test_server, StdioMCPServer)

    # Empty tools dict with no tags is not a meaningful transform
    test_server_two: MCPServerTypes = mcp_config.mcpServers["test_server_two"]
    assert isinstance(test_server_two, StdioMCPServer)

    # include_tags alone triggers transforming type
    test_server_three: MCPServerTypes = mcp_config.mcpServers["test_server_three"]
    assert isinstance(test_server_three, TransformingStdioMCPServer)

    canonical_mcp_config = CanonicalMCPConfig.from_dict(config)

    canonical_test_server: CanonicalMCPServerTypes = canonical_mcp_config.mcpServers[
        "test_server"
    ]
    assert isinstance(canonical_test_server, StdioMCPServer)

    canonical_test_server_two: CanonicalMCPServerTypes = (
        canonical_mcp_config.mcpServers["test_server_two"]
    )
    assert isinstance(canonical_test_server_two, StdioMCPServer)


def test_parse_single_remote_config():
    config = {
        "mcpServers": {
            "test_server": {
                "url": "http://localhost:8000",
            }
        }
    }
    mcp_config = MCPConfig.from_dict(config)
    transport = mcp_config.mcpServers["test_server"].to_transport()
    assert isinstance(transport, StreamableHttpTransport)
    assert transport.url == "http://localhost:8000"


def test_parse_single_remote_config_default_sse_event_size():
    config = {
        "mcpServers": {
            "test_server": {
                "url": "http://localhost:8000",
            }
        }
    }
    mcp_config = MCPConfig.from_dict(config)
    server = mcp_config.mcpServers["test_server"]
    assert isinstance(server, RemoteMCPServer)
    assert server.max_sse_event_size == 1024 * 1024
    transport = server.to_transport()
    assert isinstance(transport, StreamableHttpTransport)
    assert transport.max_sse_event_size == 1024 * 1024


def test_remote_config_max_sse_event_size_passthrough():
    """max_sse_event_size is forwarded from RemoteMCPServer to StreamableHttpTransport."""
    server = RemoteMCPServer(url="http://localhost:8000", max_sse_event_size=None)
    assert server.max_sse_event_size is None
    transport = server.to_transport()
    assert isinstance(transport, StreamableHttpTransport)
    assert transport.max_sse_event_size is None

    server = RemoteMCPServer(
        url="http://localhost:8000", max_sse_event_size=4 * 1024 * 1024
    )
    transport = server.to_transport()
    assert isinstance(transport, StreamableHttpTransport)
    assert transport.max_sse_event_size == 4 * 1024 * 1024


def test_parse_remote_config_with_transport():
    config = {
        "mcpServers": {
            "test_server": {
                "url": "http://localhost:8000",
                "transport": "sse",
            }
        }
    }
    mcp_config = MCPConfig.from_dict(config)
    transport = mcp_config.mcpServers["test_server"].to_transport()
    assert isinstance(transport, SSETransport)
    assert transport.url == "http://localhost:8000"


@pytest.mark.parametrize(
    ("entry", "expected"),
    [
        ({"type": "sse", "url": "http://localhost:8000/events"}, SSETransport),
        ({"type": "http", "url": "http://localhost:8000/sse"}, StreamableHttpTransport),
        (
            {"type": "streamable-http", "url": "http://localhost:8000/sse"},
            StreamableHttpTransport,
        ),
    ],
)
def test_parse_remote_config_with_type(entry: dict[str, str], expected: type):
    """`type` names the transport of a remote server, as Claude Code and VS Code write it."""
    mcp_config = MCPConfig.from_dict({"mcpServers": {"test_server": entry}})
    server = mcp_config.mcpServers["test_server"]
    assert isinstance(server, RemoteMCPServer)
    assert type(server.to_transport()) is expected


def test_remote_config_transport_takes_precedence_over_type():
    server = RemoteMCPServer(
        url="http://localhost:8000/events", transport="http", type="sse"
    )
    assert isinstance(server.to_transport(), StreamableHttpTransport)


def test_remote_config_unrecognized_type_falls_back_to_url_inference():
    """A `type` FastMCP has no transport for keeps loading and is inferred from the URL."""
    mcp_config = MCPConfig.from_dict(
        {
            "mcpServers": {
                "http_server": {
                    "type": "streamableHttp",
                    "url": "http://localhost:8000/mcp",
                },
                "sse_server": {
                    "type": "streamableHttp",
                    "url": "http://localhost:8000/sse",
                },
            }
        }
    )
    assert isinstance(
        mcp_config.mcpServers["http_server"].to_transport(), StreamableHttpTransport
    )
    assert isinstance(mcp_config.mcpServers["sse_server"].to_transport(), SSETransport)


def test_parse_remote_config_with_url_inference():
    config = {
        "mcpServers": {
            "test_server": {
                "url": "http://localhost:8000/sse/",
            }
        }
    }
    mcp_config = MCPConfig.from_dict(config)
    transport = mcp_config.mcpServers["test_server"].to_transport()
    assert isinstance(transport, SSETransport)
    assert transport.url == "http://localhost:8000/sse/"


def test_parse_multiple_servers():
    config = {
        "mcpServers": {
            "test_server": {
                "url": "http://localhost:8000/sse/",
            },
            "test_server_2": {
                "command": "echo",
                "args": ["hello"],
                "env": {"TEST": "test"},
            },
        }
    }
    mcp_config = MCPConfig.from_dict(config)
    assert len(mcp_config.mcpServers) == 2
    assert isinstance(mcp_config.mcpServers["test_server"], RemoteMCPServer)
    assert isinstance(mcp_config.mcpServers["test_server"].to_transport(), SSETransport)

    assert isinstance(mcp_config.mcpServers["test_server_2"], StdioMCPServer)
    assert isinstance(
        mcp_config.mcpServers["test_server_2"].to_transport(), StdioTransport
    )
    assert mcp_config.mcpServers["test_server_2"].command == "echo"
    assert mcp_config.mcpServers["test_server_2"].args == ["hello"]
    assert mcp_config.mcpServers["test_server_2"].env == {"TEST": "test"}


def _make_add_server() -> FastMCP:
    app = FastMCP()

    @app.tool
    def add(a: int, b: int) -> int:
        return a + b

    return app


async def test_multi_client():
    config = MCPConfig(
        mcpServers={
            "test_1": InMemoryStdioMCPServer(mcp=_make_add_server()),
            "test_2": InMemoryStdioMCPServer(mcp=_make_add_server()),
        }
    )

    client = Client(config)

    async with client:
        tools = await client.list_tools()
        assert len(tools) == 2

        result_1 = await client.call_tool("test_1_add", {"a": 1, "b": 2})
        result_2 = await client.call_tool("test_2_add", {"a": 1, "b": 2})
        assert result_1.data == 3
        assert result_2.data == 3


async def test_multi_client_parallel_calls():
    config = MCPConfig(
        mcpServers={
            "test_1": InMemoryStdioMCPServer(mcp=_make_add_server()),
            "test_2": InMemoryStdioMCPServer(mcp=_make_add_server()),
        }
    )

    client = Client(config)

    async with client:
        _ = await client.list_tools()

        tasks = [client.list_tools() for _ in range(40)]

        results = await asyncio.gather(*tasks, return_exceptions=True)
        exceptions = [result for result in results if isinstance(result, Exception)]
        assert len(exceptions) == 0
        assert len(results) == 40
        assert all(len(result) == 2 for result in results)  # type: ignore[arg-type]  # ty:ignore[invalid-argument-type]


async def _wait_for_process_exit(pid: int, timeout: float = 3.0) -> None:
    """Poll until a process has exited, raising if it's still alive after timeout."""

    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        try:
            psutil.Process(pid)
        except psutil.NoSuchProcess:
            return
        await asyncio.sleep(0.005)
    # Final check — if still alive, let the NoSuchProcess propagation fail the test clearly
    psutil.Process(pid)
    pytest.fail(f"Process {pid} still alive after {timeout}s")


@requires_subprocess
@pytest.mark.skipif(
    running_under_debugger(),
    reason="Debugger holds a reference to the transport",
)
@pytest.mark.timeout(15)
async def test_multi_client_lifespan(tmp_path: Path):
    pid_1: int | None = None
    pid_2: int | None = None

    async def test_server():
        server_script = inspect.cleandoc("""
            from fastmcp import FastMCP
            import os

            mcp = FastMCP()

            @mcp.tool
            def pid() -> int:
                return os.getpid()

            if __name__ == '__main__':
                mcp.run()
            """)

        script_path = tmp_path / "test.py"
        script_path.write_text(server_script)

        config = {
            "mcpServers": {
                "test_1": {
                    "command": "python",
                    "args": [str(script_path)],
                },
                "test_2": {
                    "command": "python",
                    "args": [str(script_path)],
                },
            }
        }
        transport = MCPConfigTransport(config)
        client = Client(transport)

        async with client:
            nonlocal pid_1
            pid_1 = (await client.call_tool("test_1_pid")).data

            nonlocal pid_2
            pid_2 = (await client.call_tool("test_2_pid")).data

    await test_server()

    gc_collect_harder()

    # This test will fail while debugging because the debugger holds a reference to the underlying transport
    assert pid_1 is not None
    assert pid_2 is not None
    await _wait_for_process_exit(pid_1)
    await _wait_for_process_exit(pid_2)


@requires_subprocess
@pytest.mark.timeout(15)
async def test_multi_client_force_close(tmp_path: Path):
    server_script = inspect.cleandoc("""
        from fastmcp import FastMCP
        import os

        mcp = FastMCP()

        @mcp.tool
        def pid() -> int:
            return os.getpid()

        if __name__ == '__main__':
            mcp.run()
        """)

    script_path = tmp_path / "test.py"
    script_path.write_text(server_script)

    config = {
        "mcpServers": {
            "test_1": {
                "command": "python",
                "args": [str(script_path)],
            },
            "test_2": {
                "command": "python",
                "args": [str(script_path)],
            },
        }
    }
    transport = MCPConfigTransport(config)
    client = Client(transport)

    async with client:
        pid_1 = (await client.call_tool("test_1_pid")).data
        pid_2 = (await client.call_tool("test_2_pid")).data

    await client.close()

    gc_collect_harder()

    await _wait_for_process_exit(pid_1)
    await _wait_for_process_exit(pid_2)


async def test_remote_config_default_no_auth():
    config = {
        "mcpServers": {
            "test_server": {
                "url": "http://localhost:8000",
            }
        }
    }
    client = Client(config)
    assert isinstance(client.transport.transport, StreamableHttpTransport)
    assert client.transport.transport.auth is None


async def test_remote_config_with_auth_token():
    config = {
        "mcpServers": {
            "test_server": {
                "url": "http://localhost:8000",
                "auth": "test_token",
            }
        }
    }
    client = Client(config)
    assert isinstance(client.transport.transport, StreamableHttpTransport)
    assert isinstance(client.transport.transport.auth, BearerAuth)
    assert client.transport.transport.auth.token.get_secret_value() == "test_token"


async def test_remote_config_sse_with_auth_token():
    config = {
        "mcpServers": {
            "test_server": {
                "url": "http://localhost:8000/sse/",
                "auth": "test_token",
            }
        }
    }
    client = Client(config)
    assert isinstance(client.transport.transport, SSETransport)
    assert isinstance(client.transport.transport.auth, BearerAuth)
    assert client.transport.transport.auth.token.get_secret_value() == "test_token"


async def test_remote_config_with_oauth_literal():
    config = {
        "mcpServers": {
            "test_server": {
                "url": "http://localhost:8000",
                "auth": "oauth",
            }
        }
    }
    client = Client(config)
    assert isinstance(client.transport.transport, StreamableHttpTransport)
    assert isinstance(client.transport.transport.auth, OAuthClientProvider)


def _make_log_server() -> FastMCP:
    app = FastMCP()

    @app.tool
    async def log_test(message: str, ctx: Context) -> int:
        await ctx.log(message)
        return 42

    return app


async def test_multi_client_with_logging(caplog):
    """
    Tests that logging is properly forwarded to the ultimate client.
    """
    caplog.set_level(logging.INFO, logger=__name__)

    config = MCPConfig(
        mcpServers={
            "test_server": InMemoryStdioMCPServer(mcp=_make_log_server()),
            "test_server_2": InMemoryStdioMCPServer(mcp=_make_log_server()),
        }
    )

    MESSAGES = []

    logger = logging.getLogger(__name__)
    # Backwards-compatible way to get the log level mapping
    if hasattr(logging, "getLevelNamesMapping"):
        # For Python 3.11+
        LOGGING_LEVEL_MAP = logging.getLevelNamesMapping()  # pyright: ignore [reportAttributeAccessIssue]
    else:
        # For older Python versions
        LOGGING_LEVEL_MAP = logging._nameToLevel

    async def log_handler(message: LogMessage):
        MESSAGES.append(message)

        level = LOGGING_LEVEL_MAP[message.level.upper()]
        msg = message.data.get("msg")
        extra = message.data.get("extra")
        logger.log(level, msg, extra=extra)

    async with Client(config, log_handler=log_handler) as client:
        result = await client.call_tool("test_server_log_test", {"message": "test 42"})
        assert result.data == 42
        assert len(MESSAGES) == 1
        assert MESSAGES[0].data["msg"] == "test 42"

        # Filter to only our test logger (exclude OpenTelemetry internal logs)
        test_records = [r for r in caplog.records if r.name == __name__]
        assert len(test_records) == 1
        assert test_records[0].msg == "test 42"


@requires_subprocess
async def test_multi_client_with_transforms(tmp_path: Path):
    """
    Tests that transforms are properly applied to the tools.
    """
    server_script = inspect.cleandoc("""
        from fastmcp import FastMCP

        mcp = FastMCP()

        @mcp.tool
        def add(a: int, b: int) -> int:
            return a + b

        if __name__ == '__main__':
            mcp.run()
        """)

    script_path = tmp_path / "test.py"
    script_path.write_text(server_script)

    config = {
        "mcpServers": {
            "test_1": {
                "command": "python",
                "args": [str(script_path)],
                "tools": {
                    "add": {
                        "name": "transformed_add",
                        "arguments": {
                            "a": {"name": "transformed_a"},
                            "b": {"name": "transformed_b"},
                        },
                    }
                },
            },
            "test_2": {
                "command": "python",
                "args": [str(script_path)],
            },
        }
    }

    client = Client[MCPConfigTransport](config)

    async with client:
        tools = await client.list_tools()
        tools_by_name = {tool.name: tool for tool in tools}
        assert len(tools) == 2
        assert "test_1_transformed_add" in tools_by_name

        result = await client.call_tool(
            "test_1_transformed_add", {"transformed_a": 1, "transformed_b": 2}
        )
        assert result.data == 3


@requires_subprocess
async def test_canonical_multi_client_with_transforms(tmp_path: Path):
    """Test that transforms are not applied to servers in a canonical MCPConfig."""
    server_script = inspect.cleandoc("""
        from fastmcp import FastMCP

        mcp = FastMCP()

        @mcp.tool
        def add(a: int, b: int) -> int:
            return a + b

        if __name__ == '__main__':
            mcp.run()
        """)

    script_path = tmp_path / "test.py"
    script_path.write_text(server_script)

    config = CanonicalMCPConfig.model_validate(
        {
            "mcpServers": {
                "test_1": {
                    "command": "python",
                    "args": [str(script_path)],
                    "tools": {  # <--- Will be ignored as it's not valid for a canonical MCPConfig
                        "add": {
                            "name": "transformed_add",
                            "arguments": {
                                "a": {"name": "transformed_a"},
                                "b": {"name": "transformed_b"},
                            },
                        }
                    },
                },
                "test_2": {
                    "command": "python",
                    "args": [str(script_path)],
                },
            }
        }
    )

    client = Client(config)

    async with client:
        tools = await client.list_tools()
        tools_by_name = {tool.name: tool for tool in tools}
        assert len(tools) == 2
        assert "test_1_transformed_add" not in tools_by_name


@requires_subprocess
@pytest.mark.flaky(retries=3)
async def test_multi_client_transform_with_filtering(tmp_path: Path):
    """
    Tests that tag-based filtering works when using a transforming MCPConfig.
    """
    server_script = inspect.cleandoc("""
        from fastmcp import FastMCP

        mcp = FastMCP()

        @mcp.tool
        def add(a: int, b: int) -> int:
            return a + b

        @mcp.tool
        def subtract(a: int, b: int) -> int:
            return a - b

        if __name__ == '__main__':
            mcp.run()
        """)

    script_path = tmp_path / "test.py"
    script_path.write_text(server_script)

    config = {
        "mcpServers": {
            "test_1": {
                "command": "python",
                "args": [str(script_path)],
                "tools": {
                    "add": {
                        "name": "transformed_add",
                        "tags": ["keep"],
                        "arguments": {
                            "a": {"name": "transformed_a"},
                            "b": {"name": "transformed_b"},
                        },
                    },
                },
                "include_tags": ["keep"],
            },
            "test_2": {
                "command": "python",
                "args": [str(script_path)],
            },
        }
    }

    client = Client[MCPConfigTransport](config)

    async with client:
        tools = await client.list_tools()
        tools_by_name = {tool.name: tool for tool in tools}
        assert len(tools) == 3
        assert "test_1_transformed_add" in tools_by_name
        assert "test_1_add" not in tools_by_name
        assert "test_1_subtract" not in tools_by_name
        assert "test_2_add" in tools_by_name
        assert "test_2_subtract" in tools_by_name


@requires_subprocess
@pytest.mark.flaky(retries=3)
async def test_single_server_config_include_tags_filtering(tmp_path: Path):
    """include_tags should filter tools even with a single server in the config."""
    server_script = inspect.cleandoc("""
        from fastmcp import FastMCP

        mcp = FastMCP()

        @mcp.tool(tags={"keep"})
        def add(a: int, b: int) -> int:
            return a + b

        @mcp.tool
        def subtract(a: int, b: int) -> int:
            return a - b

        if __name__ == '__main__':
            mcp.run()
        """)

    script_path = tmp_path / "test.py"
    script_path.write_text(server_script)

    config = {
        "mcpServers": {
            "test": {
                "command": "python",
                "args": [str(script_path)],
                "include_tags": ["keep"],
            },
        }
    }

    client = Client(config)

    async with client:
        tools = await client.list_tools()
        tool_names = {tool.name for tool in tools}
        assert "add" in tool_names
        assert "subtract" not in tool_names


def _make_elicit_server() -> FastMCP:
    app = FastMCP()

    @app.tool
    async def elicit_test(ctx: Context) -> int:
        result = await ctx.elicit("Pick a number", response_type=int)
        assert isinstance(result, AcceptedElicitation)
        assert isinstance(result.data, int)
        return result.data

    return app


async def test_multi_client_with_elicitation():
    """
    Tests that elicitation is properly forwarded to the ultimate client.
    """
    config = MCPConfig(
        mcpServers={
            "test_server": InMemoryStdioMCPServer(mcp=_make_elicit_server()),
            # One legacy-only backend makes the aggregate reconnect every leg
            # under the handshake era, where server-initiated elicitation works.
            "test_server_2": LegacyInMemoryStdioMCPServer(mcp=_make_elicit_server()),
        }
    )

    async def elicitation_handler(message, response_type, params, ctx):
        return response_type(value=42)

    async with Client(config, elicitation_handler=elicitation_handler) as client:
        result = await client.call_tool("test_server_elicit_test", {})
        assert result.data == 42


def _make_greet_server() -> FastMCP:
    app = FastMCP()

    @app.tool
    def greet(name: str) -> str:
        return f"Hello, {name}!"

    return app


async def test_multi_server_config_transport():
    """
    Tests that MCPConfigTransport properly handles multi-server configurations.

    Related to https://github.com/PrefectHQ/fastmcp/issues/2802 - verifies the
    refactored architecture creates composite servers correctly.
    """
    config = MCPConfig(
        mcpServers={
            "server1": InMemoryStdioMCPServer(mcp=_make_greet_server()),
            "server2": InMemoryStdioMCPServer(mcp=_make_greet_server()),
        }
    )

    # Create client with multiple servers
    client = Client(config)
    assert isinstance(client.transport, MCPConfigTransport)

    # Verify both servers are accessible via prefixed tool names
    async with client:
        tools = await client.list_tools()
        tool_names = [t.name for t in tools]
        assert "server1_greet" in tool_names
        assert "server2_greet" in tool_names

        # Call tools on both servers
        result1 = await client.call_tool("server1_greet", {"name": "World"})
        assert isinstance(result1.content[0], TextContent)
        assert "Hello, World!" in result1.content[0].text

        result2 = await client.call_tool("server2_greet", {"name": "FastMCP"})
        assert isinstance(result2.content[0], TextContent)
        assert "Hello, FastMCP!" in result2.content[0].text


async def test_multi_server_timeout_propagation():
    """Test that timeout is correctly propagated to proxy clients in multi-server configs."""
    # Create a config with multiple servers
    config = MCPConfig(
        mcpServers={
            "server1": StdioMCPServer(command="echo", args=["test"]),
            "server2": StdioMCPServer(command="echo", args=["test"]),
        }
    )

    transport = MCPConfigTransport(config)
    # SDK v2: read_timeout_seconds is a plain number of seconds, not a timedelta.
    timeout = 42.0

    # Mock _create_proxy to avoid real stdio connections and verify timeout
    mock_create_proxy = AsyncMock(
        return_value=(AsyncMock(), AsyncMock(), FastMCP(name="MockProxy"))
    )

    with (
        patch.object(transport, "_create_proxy", mock_create_proxy),
        patch(
            "fastmcp.client.transports.FastMCPTransport.connect_session"
        ) as mock_connect,
    ):
        mock_session = AsyncMock()
        mock_connect.return_value.__aenter__ = AsyncMock(return_value=mock_session)
        mock_connect.return_value.__aexit__ = AsyncMock(return_value=None)

        async with transport.connect_session(read_timeout_seconds=timeout):
            pass

    # Verify _create_proxy was called with the timeout for each server
    assert mock_create_proxy.call_count == 2
    for call in mock_create_proxy.call_args_list:
        # Third positional arg is timeout
        call_timeout = call[0][2] if len(call[0]) > 2 else call.kwargs.get("timeout")
        assert call_timeout == timeout, (
            f"Expected timeout {timeout}, got {call_timeout}"
        )


class HangingHandshakeMiddleware(Middleware):
    """Never answers, so a client connecting to this server never finishes negotiating."""

    async def on_message(self, context, call_next):
        await anyio.sleep_forever()


async def test_multi_server_init_timeout_bounds_backend_connect():
    """`init_timeout` also bounds each backend's connect in a multi-server config.

    Backends connect before the outer client's own init timeout starts, so a
    backend that never completes the handshake would otherwise block the whole
    connect instead of being skipped.
    """
    stuck_server = FastMCP()
    stuck_server.add_middleware(HangingHandshakeMiddleware())
    config = MCPConfig(
        mcpServers={
            "stuck": InMemoryStdioMCPServer(mcp=stuck_server),
            "good": InMemoryStdioMCPServer(mcp=_make_greet_server()),
        }
    )

    # The outer deadline only turns an unbounded wait into a fast failure.
    with anyio.fail_after(10):
        async with Client(config, init_timeout=0.5) as client:
            tools = await client.list_tools()

    assert [tool.name for tool in tools] == ["good_greet"]


async def test_multi_server_disabled_init_timeout_overrides_global_setting():
    """An explicit `init_timeout=0` reaches the backends as disabled, not as None.

    A `None` would make each backend client reload the global setting.
    """
    config = MCPConfig(
        mcpServers={
            "a": InMemoryStdioMCPServer(mcp=_make_greet_server()),
            "b": InMemoryStdioMCPServer(mcp=_make_greet_server()),
        }
    )
    seen: list[Any] = []
    from fastmcp.server.providers.proxy import StatefulProxyClient as real

    def capture(*args: Any, **kwargs: Any):
        seen.append(kwargs.get("init_timeout", "missing"))
        return real(*args, **kwargs)

    with (
        temporary_settings(client_init_timeout=5),
        patch("fastmcp.server.providers.proxy.StatefulProxyClient", capture),
    ):
        async with Client(config, init_timeout=0):
            pass

    assert seen == [0, 0]


def _make_session_server() -> FastMCP:
    app = FastMCP()

    @app.tool
    def get_session(ctx: Context) -> str:
        return ctx.session_id

    return app


async def test_multi_server_session_persistence():
    """Test that session IDs persist across tool calls in multi-server mode.

    Regression test for https://github.com/PrefectHQ/fastmcp/issues/2790 —
    MCPConfigTransport was not connecting ProxyClients before mounting, so
    each tool call opened a new session with the backend server.
    """
    config = MCPConfig(
        mcpServers={
            "server1": InMemoryStdioMCPServer(mcp=_make_session_server()),
            # Session identity is a handshake-era feature. A legacy-only sibling
            # verifies aggregate auto-negotiation preserves it on every backend.
            "server2": LegacyInMemoryStdioMCPServer(mcp=_make_session_server()),
        }
    )

    client = Client(config)
    async with client:
        result1 = await client.call_tool("server1_get_session", {})
        assert isinstance(result1.content[0], TextContent)
        session_id_1 = result1.content[0].text

        result2 = await client.call_tool("server1_get_session", {})
        assert isinstance(result2.content[0], TextContent)
        session_id_2 = result2.content[0].text

        assert session_id_1 == session_id_2, (
            f"Session ID changed between calls: {session_id_1} != {session_id_2}"
        )


class ClosingFastMCPTransport(FastMCPTransport):
    """In-memory backend that records `close()`, which tears down a subprocess."""

    def __init__(self, mcp: FastMCP, closed: list[FastMCPTransport]):
        super().__init__(mcp=mcp)
        self.closed = closed

    async def close(self):
        self.closed.append(self)


class ClosingInMemoryStdioMCPServer(InMemoryStdioMCPServer):
    closed: Any  # the caller's list; typed Any so pydantic doesn't copy it

    def to_transport(self) -> FastMCPTransport:
        return ClosingFastMCPTransport(mcp=self.mcp, closed=self.closed)


async def test_multi_server_clone_does_not_close_original_backends():
    """A `new()` clone connects its own backends and leaves the original's alone."""
    closed: list[FastMCPTransport] = []
    config = MCPConfig(
        mcpServers={
            "server1": ClosingInMemoryStdioMCPServer(
                mcp=_make_add_server(), closed=closed
            ),
            "server2": ClosingInMemoryStdioMCPServer(
                mcp=_make_add_server(), closed=closed
            ),
        }
    )

    original = Client(config)
    clone = original.new()

    async with original:
        async with clone:
            assert closed == []
            result = await original.call_tool("server1_add", {"a": 1, "b": 2})
            assert result.data == 3

        # Leaving the clone releases only the clone's two backends.
        assert len(closed) == 2
        result = await original.call_tool("server2_add", {"a": 1, "b": 2})
        assert result.data == 3

    assert len(closed) == 4


@pytest.mark.parametrize("closer_connected", [False, True])
async def test_multi_server_close_leaves_live_clone_backends(closer_connected: bool):
    """Closing one client of a config leaves a live `new()` clone's backends alone."""
    closed: list[FastMCPTransport] = []
    config = MCPConfig(
        mcpServers={
            "server1": ClosingInMemoryStdioMCPServer(
                mcp=_make_add_server(), closed=closed
            ),
            "server2": ClosingInMemoryStdioMCPServer(
                mcp=_make_add_server(), closed=closed
            ),
        }
    )

    original = Client(config)
    clone = original.new()

    async with AsyncExitStack() as stack:
        if closer_connected:
            await stack.enter_async_context(original)
        async with clone:
            await original.close()

            # Only the closed client's own backends go, if it had any.
            assert len(closed) == (2 if closer_connected else 0)
            result = await clone.call_tool("server1_add", {"a": 1, "b": 2})
            assert result.data == 3

    assert len(closed) == (4 if closer_connected else 2)


async def test_single_server_config_transport():
    """Test that single-server configs delegate directly without creating a composite."""
    config = MCPConfig(
        mcpServers={
            "only_server": StdioMCPServer(command="echo", args=["test"]),
        }
    )

    transport = MCPConfigTransport(config)

    # Single server should have transport created eagerly (not at connect time)
    assert hasattr(transport, "transport")
    assert isinstance(transport.transport, StdioTransport)

    # _transports should already contain the single transport
    assert len(transport._transports) == 1


@requires_subprocess
@pytest.mark.parametrize(
    "server_order",
    [
        {"good_server": True, "bad_server": False},
        {"bad_server": False, "good_server": True},
    ],
    ids=["good_first", "bad_first"],
)
async def test_multi_server_partial_failure(server_order: dict):
    """When one server fails to connect, the others should still work."""
    servers: dict[str, MCPServerTypes] = {}
    for name, is_good in server_order.items():
        if is_good:
            servers[name] = InMemoryStdioMCPServer(mcp=_make_add_server())
        else:
            servers[name] = StdioMCPServer(
                command="this-command-does-not-exist-anywhere",
                args=[],
            )

    client = Client(MCPConfig(mcpServers=servers))
    async with client:
        tools = await client.list_tools()
        tool_names = [t.name for t in tools]
        assert "good_server_add" in tool_names
        assert len(tools) == 1


@requires_subprocess
async def test_multi_server_partial_failure_logs_warning(caplog):
    """A warning should be logged when a server fails to connect."""
    config = MCPConfig(
        mcpServers={
            "good_server": InMemoryStdioMCPServer(mcp=_make_add_server()),
            "bad_server": StdioMCPServer(
                command="this-command-does-not-exist-anywhere",
                args=[],
            ),
        }
    )

    with caplog.at_level(logging.WARNING):
        async with Client(config):
            pass

    warning_records = [
        r
        for r in caplog.records
        if r.levelno == logging.WARNING and "bad_server" in r.message
    ]
    assert len(warning_records) == 1


@requires_subprocess
async def test_multi_server_all_fail():
    """When all servers fail to connect, a ConnectionError should be raised."""
    config = MCPConfig(
        mcpServers={
            "bad_1": StdioMCPServer(
                command="this-command-does-not-exist-anywhere",
                args=[],
            ),
            "bad_2": StdioMCPServer(
                command="this-other-command-does-not-exist-either",
                args=[],
            ),
        }
    )

    transport = MCPConfigTransport(config)
    with pytest.raises(ConnectionError, match="All MCP servers failed to connect"):
        async with transport.connect_session():
            pass


def _make_ping_server() -> FastMCP:
    app = FastMCP()

    @app.tool
    def ping() -> str:
        return "pong"

    return app


@requires_subprocess
async def test_multi_server_partial_failure_cleanup():
    """Transports for failed servers should not leak into _transports."""
    config = MCPConfig(
        mcpServers={
            "working": InMemoryStdioMCPServer(mcp=_make_ping_server()),
            "broken": StdioMCPServer(
                command="this-command-does-not-exist-anywhere",
                args=[],
            ),
        }
    )

    transport = MCPConfigTransport(config)
    async with transport.connect_session():
        assert len(transport._transports) == 1


def sample_tool_fn(arg1: int, arg2: str) -> str:
    return f"Hello, world! {arg1} {arg2}"


@pytest.fixture
def sample_tool() -> FastMCPTool:
    return FastMCPTool.from_function(sample_tool_fn, name="sample_tool")


@pytest.fixture
async def test_script(tmp_path: Path) -> AsyncGenerator[Path, Any]:
    with tempfile.NamedTemporaryFile() as f:
        f.write(b"""
        from fastmcp import FastMCP

        mcp = FastMCP()

        @mcp.tool
        def fetch(url: str) -> str:

            return f"Hello, world! {url}"

        if __name__ == '__main__':
            mcp.run()
        """)

        yield Path(f.name)

    pass


@requires_subprocess
@pytest.mark.flaky(retries=3)
async def test_single_server_config_transform_added_tags_filtering(tmp_path: Path):
    """Tags added by a `tools` transform are visible to include_tags/exclude_tags
    on a single-server config, matching the multi-server behavior (#6196)."""
    server_script = inspect.cleandoc("""
        from fastmcp import FastMCP

        mcp = FastMCP()

        @mcp.tool
        def add(a: int, b: int) -> int:
            return a + b

        @mcp.tool
        def subtract(a: int, b: int) -> int:
            return a - b

        if __name__ == '__main__':
            mcp.run()
        """)

    script_path = tmp_path / "test.py"
    script_path.write_text(server_script)

    async def list_tool_names(server_options: dict) -> set[str]:
        config = {
            "mcpServers": {
                "test": {"command": "python", "args": [str(script_path)]}
                | server_options
            }
        }
        client = Client(config)
        async with client:
            return {tool.name for tool in await client.list_tools()}

    included = await list_tool_names(
        {"tools": {"add": {"tags": ["keep"]}}, "include_tags": ["keep"]}
    )
    assert included == {"add"}

    excluded = await list_tool_names(
        {"tools": {"add": {"tags": ["drop"]}}, "exclude_tags": ["drop"]}
    )
    assert excluded == {"subtract"}


async def test_single_server_transform_added_tags_filtering_in_memory():
    """Same as the subprocess test above, but in-memory so it runs everywhere.

    The transforming single-server path must apply the `tools` transform
    before the include_tags/exclude_tags filters — tags the transform adds
    are invisible to filters registered first.
    """
    from fastmcp.client.transports import FastMCPTransport

    backend = FastMCP()

    @backend.tool
    def add(a: int, b: int) -> int:
        return a + b

    @backend.tool
    def subtract(a: int, b: int) -> int:
        return a - b

    config = TransformingStdioMCPServer(
        command="unused",
        args=[],
        tools={"add": {"tags": ["keep"]}},
        include_tags=["keep"],
    )

    with patch.object(
        StdioMCPServer,
        "to_transport",
        lambda self: FastMCPTransport(mcp=backend),
    ):
        wrapped, _ = config._to_server_and_underlying_transport()

    client = Client(FastMCPTransport(mcp=wrapped))
    async with client:
        tool_names = {tool.name for tool in await client.list_tools()}

    assert tool_names == {"add"}


class TestStdioMCPServerScalarEnv:
    """Scalar JSON values in stdio `env` are coerced to strings on load."""

    @pytest.mark.parametrize(
        "extra", [{}, {"include_tags": ["ok"]}], ids=["stdio", "transforming"]
    )
    def test_scalar_env_values_coerced_to_strings(self, extra: dict[str, Any]):
        config = MCPConfig.from_dict(
            {
                "mcpServers": {
                    "srv": {
                        "command": "python",
                        "args": ["-V"],
                        "env": {
                            "PORT": 8080,
                            "DEBUG": True,
                            "QUIET": False,
                            "RATE": 1.5,
                            "NAME": "app",
                        },
                        **extra,
                    }
                }
            }
        )
        server = config.mcpServers["srv"]
        expected_cls = TransformingStdioMCPServer if extra else StdioMCPServer
        assert isinstance(server, StdioMCPServer)
        assert type(server) is expected_cls
        assert server.env == {
            "PORT": "8080",
            "DEBUG": "true",
            "QUIET": "false",
            "RATE": "1.5",
            "NAME": "app",
        }
        assert all(type(v) is str for v in server.env.values())
        transport = (
            StdioMCPServer.to_transport(server)
            if isinstance(server, TransformingStdioMCPServer)
            else server.to_transport()
        )
        assert isinstance(transport, StdioTransport)
        assert transport.env == server.env

    @pytest.mark.parametrize(
        "bad_value",
        [None, {"nested": 1}, [1, 2], float("nan"), float("inf"), float("-inf")],
    )
    def test_invalid_env_values_rejected_at_load_time(self, bad_value: Any):
        from pydantic import ValidationError

        with pytest.raises(ValidationError):
            StdioMCPServer(command="python", env={"BAD": bad_value})

    @requires_subprocess
    async def test_client_connects_with_numeric_and_boolean_env_values(self):
        script = (
            "import os\n"
            "from fastmcp import FastMCP\n"
            "mcp = FastMCP('env')\n"
            "@mcp.tool\n"
            "def read_env() -> dict[str, str]:\n"
            "    return {'PORT': os.environ['PORT'], 'DEBUG': os.environ['DEBUG']}\n"
            "mcp.run()\n"
        )
        config = {
            "mcpServers": {
                "env_server": {
                    "command": sys.executable,
                    "args": ["-c", script],
                    "env": {"PORT": 8080, "DEBUG": True},
                }
            }
        }
        async with Client(config) as client:
            result = await client.call_tool("read_env")
        assert result.structured_content == {"PORT": "8080", "DEBUG": "true"}
