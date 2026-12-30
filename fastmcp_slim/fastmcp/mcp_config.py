"""Canonical MCP Configuration Format.

This module defines the standard configuration format for Model Context Protocol (MCP) servers.
It provides a client-agnostic, extensible format that can be used across all MCP implementations.

The configuration format supports both stdio and remote (HTTP/SSE) transports, with comprehensive
field definitions for server metadata, authentication, and execution parameters.

Example configuration:
```json
{
    "mcpServers": {
        "my-server": {
            "command": "npx",
            "args": ["-y", "@my/mcp-server"],
            "env": {"API_KEY": "secret"},
            "timeout": 30000,
            "description": "My MCP server"
        }
    }
}
```
"""

from __future__ import annotations

import datetime
import json
import re
from pathlib import Path
from typing import TYPE_CHECKING, Annotated, Any, Literal, Self, cast
from urllib.parse import urlparse

import httpx2
from pydantic import (
    AnyUrl,
    BaseModel,
    ConfigDict,
    Field,
    PrivateAttr,
    model_validator,
)
from typing_extensions import override

from fastmcp import _install_hints
from fastmcp.utilities.http import is_http_url

if TYPE_CHECKING:
    from fastmcp.client.transports import (
        ClientTransport,
        FastMCPTransport,
        SSETransport,
        StdioTransport,
        StreamableHttpTransport,
    )


def infer_transport_type_from_url(
    url: str | AnyUrl,
) -> Literal["http", "sse"]:
    """
    Infer the appropriate transport type from the given URL.
    """
    url = str(url)
    if not is_http_url(url):
        raise ValueError(f"Invalid URL: {url}")

    parsed_url = urlparse(url)
    path = parsed_url.path

    # Match /sse followed by /, ?, &, or end of string
    if re.search(r"/sse(/|\?|&|$)", path):
        return "sse"
    else:
        return "http"


def _coerce_tool_transform_configs(tools: dict[str, Any]) -> dict[str, Any]:
    from fastmcp.tools.tool_transform import ToolTransformConfig

    return {
        name: config
        if isinstance(config, ToolTransformConfig)
        else ToolTransformConfig.model_validate(config)
        for name, config in tools.items()
    }


class _TransformingMCPServerMixin(BaseModel):
    """A mixin that enables wrapping an MCP Server with tool transforms."""

    tools: dict[str, Any] = Field(default_factory=dict)
    """The multi-tool transform to apply to the tools."""

    include_tags: set[str] | None = Field(
        default=None,
        description="The tags to include in the proxy.",
    )

    exclude_tags: set[str] | None = Field(
        default=None,
        description="The tags to exclude in the proxy.",
    )

    @model_validator(mode="before")
    @classmethod
    def _require_at_least_one_transform_field(
        cls, values: dict[str, Any]
    ) -> dict[str, Any]:
        """Reject if none of the transforming fields are set.

        This ensures that plain server configs (without tools, include_tags,
        or exclude_tags) fall through to the base server types during union
        validation, avoiding unnecessary proxy wrapping.
        """
        if isinstance(values, dict):
            has_tools = bool(values.get("tools"))
            has_include = values.get("include_tags") is not None
            has_exclude = values.get("exclude_tags") is not None
            if not (has_tools or has_include or has_exclude):
                raise ValueError(
                    "At least one of 'tools', 'include_tags', or 'exclude_tags' is required"
                )
        return values

    def _to_server_and_underlying_transport(
        self,
        server_name: str | None = None,
        client_name: str | None = None,
    ) -> tuple[Any, ClientTransport]:
        """Turn the transforming server into a FastMCP proxy and return its transport."""
        try:
            from fastmcp import Client
            from fastmcp.server import create_proxy
            from fastmcp.server.transforms import ToolTransform
        except ImportError as exc:
            raise ImportError(
                _install_hints.full_package(
                    "MCP configs that use FastMCP-specific tool transforms or tag filters"
                )
            ) from exc

        transport = cast("ClientTransport", super().to_transport())  # ty: ignore[missing-attribute]
        # The proxy that wraps this client forwards the initialize handshake and
        # server-initiated features, which require the legacy era.
        config = cast("MCPServerTypes", self)
        timeout = config.timeout / 1000 if config.timeout is not None else None
        client = Client(
            transport=transport, name=client_name, mode="legacy", timeout=timeout
        )
        wrapped_mcp_server = create_proxy(client, name=server_name)

        # Add tool transforms FIRST - they may add/modify tags. Then add
        # enabled filters - they filter based on tags. This mirrors the order
        # used by the multi-server composite path.
        if self.tools:
            wrapped_mcp_server.add_transform(
                ToolTransform(_coerce_tool_transform_configs(self.tools))
            )
        if self.include_tags is not None:
            wrapped_mcp_server.enable(tags=self.include_tags, only=True)
        if self.exclude_tags is not None:
            wrapped_mcp_server.disable(tags=self.exclude_tags)

        return wrapped_mcp_server, transport

    def to_transport(self) -> FastMCPTransport:
        """Get the transport for the transforming MCP server."""
        try:
            from fastmcp.client.transports import FastMCPTransport
        except ImportError as exc:
            raise ImportError(
                _install_hints.full_package(
                    "MCP configs that use FastMCP-specific tool transforms or tag filters"
                )
            ) from exc

        transport = FastMCPTransport(mcp=self._to_server_and_underlying_transport()[0])
        # The wrapped proxy talks to its upstream over the legacy era (it pins
        # the backend client to `mode="legacy"` to forward the initialize
        # handshake and server-initiated features). Mark the wrapper legacy-only
        # so a default `Client(config)` on `mode="auto"` negotiates legacy with
        # it too, keeping both legs on the same era — otherwise a modern
        # frontend would receive a forwarded server-initiated request that the
        # modern era has no back-channel for.
        transport.legacy_only = True
        return transport


class StdioMCPServer(BaseModel):
    """MCP server configuration for stdio transport.

    This is the canonical configuration format for MCP servers using stdio transport.
    `timeout` sets the per-request timeout in milliseconds when used in an
    `MCPConfig`. It takes precedence over the client timeout; zero disables it.
    """

    # Required fields
    command: str

    # Common optional fields
    args: list[str] = Field(default_factory=list)
    env: dict[str, Any] = Field(default_factory=dict)

    # Transport specification
    transport: Literal["stdio"] = "stdio"
    type: Literal["stdio"] | None = None  # Alternative transport field name

    # Execution context
    cwd: str | None = None  # Working directory for command execution
    timeout: int | None = None  # Maximum response time in milliseconds
    keep_alive: bool | None = (
        None  # Whether to keep the subprocess alive between connections
    )

    # Metadata
    description: str | None = None  # Human-readable server description
    icon: str | None = None  # Icon path or URL for UI display

    # Authentication configuration
    authentication: dict[str, Any] | None = None  # Auth configuration object

    model_config = ConfigDict(extra="allow")  # Preserve unknown fields

    def to_transport(self) -> StdioTransport | FastMCPTransport:
        from fastmcp.client.transports import StdioTransport

        # Node-based clients accept JSON numbers and booleans here and stringify
        # them when they spawn the server, so shared configs can contain them.
        env = {}
        for key, value in self.env.items():
            if isinstance(value, float) and value.is_integer():
                value = int(value)  # JavaScript writes 8080.0 as "8080"
            if isinstance(value, bool | int | float):
                value = json.dumps(value)
            env[key] = value

        return StdioTransport(
            command=self.command,
            args=self.args,
            env=env,
            cwd=self.cwd,
            keep_alive=self.keep_alive,
        )


class TransformingStdioMCPServer(_TransformingMCPServerMixin, StdioMCPServer):
    """A Stdio server with tool transforms."""


class RemoteMCPServer(BaseModel):
    """MCP server configuration for HTTP/SSE transport.

    This is the canonical configuration format for MCP servers using remote transports.
    `timeout` sets the per-request timeout in milliseconds when used in an
    `MCPConfig`. It takes precedence over the client timeout; zero disables it.
    """

    # Required fields
    url: str

    # Transport configuration
    transport: Literal["http", "streamable-http", "sse"] | None = None
    # Alternative transport field name, as Claude Code and VS Code write it.
    # Any string is accepted so configs from other clients keep loading; a
    # value FastMCP has no transport for is inferred from the URL instead.
    type: str | None = None
    headers: dict[str, str] = Field(default_factory=dict)

    # Authentication
    auth: Annotated[
        str | Literal["oauth"] | httpx2.Auth | None,
        Field(
            description='Either a string representing a Bearer token, the literal "oauth" to use OAuth authentication, or an httpx2.Auth instance for custom authentication.',
        ),
    ] = None

    # Resolved `auth="oauth"` client, kept for the lifetime of this server
    # config. See `_resolve_auth`.
    _oauth_auth: Any = PrivateAttr(default=None)
    _oauth_auth_url: str | None = PrivateAttr(default=None)

    # Timeout configuration
    sse_read_timeout: datetime.timedelta | int | float | None = None
    timeout: int | None = None  # Maximum response time in milliseconds

    # Streamable HTTP configuration
    max_sse_event_size: int | None = 1024 * 1024
    """Maximum size in bytes of an incoming SSE event on the streamable HTTP
    transport. Defaults to 1 MiB. None disables the limit. Ignored for SSE
    transport."""
    keep_open_on_network_error: bool = False
    """If True, a network error on one request fails that request but keeps
    the streamable HTTP session open for the others. Defaults to False.
    Ignored for SSE transport."""

    # Metadata
    description: str | None = None  # Human-readable server description
    icon: str | None = None  # Icon path or URL for UI display

    # Authentication configuration
    authentication: dict[str, Any] | None = None  # Auth configuration object

    model_config = ConfigDict(
        extra="allow", arbitrary_types_allowed=True
    )  # Preserve unknown fields

    def _resolve_auth(self) -> Any:
        """The auth object to hand to a newly built transport.

        `auth="oauth"` makes the transport construct an `OAuth` client, and
        that client's token store defaults to per-instance memory. A multi-server
        `MCPConfig` proxy rebuilds its backend transports for every request, so
        each rebuild discarded the collected token and sent the user through the
        browser flow again. A single-server config builds its transport once,
        which is why it logged in once.

        Keeping the resolved client on the server config gives one token store
        per configured server however many transports are built. Every other
        form is returned unchanged: a bearer string still resolves per
        transport, and a caller-supplied `httpx2.Auth` is already an object
        whose lifetime the caller owns.
        """
        if self.auth != "oauth":
            return self.auth
        # The client is bound to the URL it was built for, so a config whose URL
        # was rewritten in place must not keep sending the user to the old one.
        if self._oauth_auth is None or self._oauth_auth_url != self.url:
            from fastmcp.client.auth.oauth import OAuth

            self._oauth_auth = OAuth(self.url)
            self._oauth_auth_url = self.url
        return self._oauth_auth

    def to_transport(
        self,
    ) -> StreamableHttpTransport | SSETransport | FastMCPTransport:
        from fastmcp.client.transports import (
            SSETransport,
            StreamableHttpTransport,
        )

        if self.transport is not None:
            transport = self.transport
        elif self.type in ("http", "streamable-http", "sse"):
            transport = self.type
        else:
            transport = infer_transport_type_from_url(self.url)

        if transport == "sse":
            return SSETransport(
                self.url,
                headers=self.headers,
                auth=self._resolve_auth(),
                sse_read_timeout=self.sse_read_timeout,
            )
        else:
            # Both "http" and "streamable-http" map to StreamableHttpTransport
            return StreamableHttpTransport(
                self.url,
                headers=self.headers,
                auth=self._resolve_auth(),
                max_sse_event_size=self.max_sse_event_size,
                keep_open_on_network_error=self.keep_open_on_network_error,
            )


class TransformingRemoteMCPServer(_TransformingMCPServerMixin, RemoteMCPServer):
    """A Remote server with tool transforms."""


TransformingMCPServerTypes = TransformingStdioMCPServer | TransformingRemoteMCPServer

CanonicalMCPServerTypes = StdioMCPServer | RemoteMCPServer

MCPServerTypes = TransformingMCPServerTypes | CanonicalMCPServerTypes


class MCPConfig(BaseModel):
    """A configuration object for MCP Servers that conforms to the canonical MCP configuration format
    while adding additional fields for enabling FastMCP-specific features like tool transformations
    and filtering by tags.

    For an MCPConfig that is strictly canonical, see the `CanonicalMCPConfig` class.
    """

    mcpServers: dict[str, MCPServerTypes] = Field(default_factory=dict)

    model_config = ConfigDict(extra="allow")  # Preserve unknown top-level fields

    @model_validator(mode="before")
    @classmethod
    def wrap_servers_at_root(cls, values: dict[str, Any]) -> dict[str, Any]:
        """If there's no mcpServers key but there are server configs at root, wrap them."""
        if "mcpServers" not in values:
            # Check if any values look like server configs
            has_servers = any(
                isinstance(v, dict) and ("command" in v or "url" in v)
                for v in values.values()
            )
            if has_servers:
                # Move all server-like configs under mcpServers
                return {"mcpServers": values}
        return values

    def add_server(self, name: str, server: MCPServerTypes) -> None:
        """Add or update a server in the configuration."""
        self.mcpServers[name] = server

    @classmethod
    def from_dict(cls, config: dict[str, Any]) -> Self:
        """Parse MCP configuration from dictionary format."""
        return cls.model_validate(config)

    def to_dict(self) -> dict[str, Any]:
        """Convert MCPConfig to dictionary format, preserving all fields."""
        return self.model_dump(exclude_none=True)

    def write_to_file(self, file_path: Path) -> None:
        """Write configuration to JSON file."""
        file_path.parent.mkdir(parents=True, exist_ok=True)
        file_path.write_text(self.model_dump_json(indent=2), encoding="utf-8")

    @classmethod
    def from_file(cls, file_path: Path) -> Self:
        """Load configuration from JSON file."""
        if file_path.exists() and (
            content := file_path.read_text(encoding="utf-8-sig").strip()
        ):
            return cls.model_validate_json(content)

        raise ValueError(f"No MCP servers defined in the config: {file_path}")


class CanonicalMCPConfig(MCPConfig):
    """Canonical MCP configuration format.

    This defines the standard configuration format for Model Context Protocol servers.
    The format is designed to be client-agnostic and extensible for future use cases.
    """

    mcpServers: dict[str, CanonicalMCPServerTypes] = Field(default_factory=dict)

    @override
    def add_server(self, name: str, server: CanonicalMCPServerTypes) -> None:
        """Add or update a server in the configuration."""
        self.mcpServers[name] = server


def update_config_file(
    file_path: Path,
    server_name: str,
    server_config: CanonicalMCPServerTypes,
) -> None:
    """Update an MCP configuration file from a server object, preserving existing fields.

    This is used for updating the mcpServer configurations of third-party tools so we do not
    worry about transforming server objects here. A missing or empty file is treated as a
    config with no servers, so it is created on write."""
    content = file_path.read_text(encoding="utf-8-sig") if file_path.exists() else ""
    raw = json.loads(content) if content.strip() else {}
    config = MCPConfig.from_dict(raw)
    if config.mcpServers and "mcpServers" not in raw:
        # Match the MCPConfig shorthand for servers defined at the root.
        raw = {"mcpServers": raw}

    # If updating an existing server, merge with existing configuration
    # to preserve any unknown fields
    if existing_server := config.mcpServers.get(server_name):
        # Get the raw dict representation of both servers
        existing_dict = existing_server.model_dump()

        new_dict = server_config.model_dump(exclude_none=True)

        # Environment variables merge key by key, so reinstalling with one new
        # --env keeps the variables already configured for that server.
        if isinstance(existing_dict.get("env"), dict) and "env" in new_dict:
            new_dict["env"] = {**existing_dict["env"], **new_dict["env"]}

        # Merge, with new values taking precedence
        server_config = server_config.model_validate({**existing_dict, **new_dict})

    # Only serialize the target so defaults never leak into unrelated entries.
    raw.setdefault("mcpServers", {})[server_name] = server_config.model_dump(
        mode="json"
    )
    file_path.parent.mkdir(parents=True, exist_ok=True)
    file_path.write_text(
        json.dumps(raw, indent=2, ensure_ascii=False), encoding="utf-8"
    )
