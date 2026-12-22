"""Core client functionality: tools, resources, prompts."""

import asyncio
import contextlib
import datetime
import gc
import weakref
from collections.abc import AsyncGenerator
from typing import Any, cast

import anyio
import pytest
from mcp import ClientSession, MCPError
from mcp_types import TextContent
from pydantic import AnyUrl, BaseModel

import fastmcp
from fastmcp.client import Client
from fastmcp.client.transports import (
    ClientTransport,
    FastMCPTransport,
)
from fastmcp.server.server import FastMCP
from fastmcp.tools import ToolResult
from fastmcp.tools.base import Tool
from tests.conftest import user_meta


async def test_list_tools(fastmcp_server):
    """Test listing tools with InMemoryClient."""
    client = Client(transport=FastMCPTransport(fastmcp_server))

    async with client:
        result = await client.list_tools()

        # Check that our tools are available
        assert len(result) == 3
        assert set(tool.name for tool in result) == {"greet", "add", "sleep"}


async def test_list_tools_mcp(fastmcp_server):
    """Test the list_tools_mcp method that returns raw MCP protocol objects."""
    client = Client(transport=FastMCPTransport(fastmcp_server))

    async with client:
        result = await client.list_tools_mcp()

        # Check that we got the raw MCP ListToolsResult object
        assert hasattr(result, "tools")
        assert len(result.tools) == 3
        assert set(tool.name for tool in result.tools) == {"greet", "add", "sleep"}


async def test_call_tool(fastmcp_server):
    """Test calling a tool with InMemoryClient."""
    client = Client(transport=FastMCPTransport(fastmcp_server))

    async with client:
        result = await client.call_tool("greet", {"name": "World"})

        assert isinstance(result.content[0], TextContent)
        assert result.content[0].text == "Hello, World!"
        assert result.structured_content == {"result": "Hello, World!"}
        assert result.data == "Hello, World!"
        assert result.is_error is False


async def test_call_tool_mcp(fastmcp_server):
    """Test the call_tool_mcp method that returns raw MCP protocol objects."""
    client = Client(transport=FastMCPTransport(fastmcp_server))

    async with client:
        result = await client.call_tool_mcp("greet", {"name": "World"})

        # Check that we got the raw MCP CallToolResult object
        assert hasattr(result, "content")
        assert hasattr(result, "isError")
        assert result.is_error is False
        # The content is a list, so we'll check the first element
        # by properly accessing it
        content = result.content
        assert len(content) > 0
        first_content = content[0]
        content_str = str(first_content)
        assert "Hello, World!" in content_str


async def test_call_tool_with_meta():
    """Test that meta parameter is properly passed from client to server."""
    server = FastMCP("MetaTestServer")

    # Create a tool that accesses the meta from the request context
    @server.tool
    def check_meta() -> dict[str, Any]:
        """A tool that returns the meta from the request context."""
        from fastmcp.server.dependencies import get_context

        context = get_context()
        assert context.request_context is not None
        meta = context.request_context.meta

        # Return the metadata as a dict. Under SDK v2 the lifted request meta
        # is a plain dict, so custom fields are read by key.
        if meta is not None:
            return {
                "has_meta": True,
                "user_id": meta.get("user_id"),
                "trace_id": meta.get("trace_id"),
            }
        return {"has_meta": False}

    client = Client(transport=FastMCPTransport(server))

    async with client:
        # Test with meta parameter - verify the server receives it
        test_meta = {"user_id": "test-123", "trace_id": "abc-def"}
        result = await client.call_tool("check_meta", {}, meta=test_meta)

        assert result.data["has_meta"] is True
        assert result.data["user_id"] == "test-123"
        assert result.data["trace_id"] == "abc-def"

        # Test without meta parameter - verify fields are not present
        result_no_meta = await client.call_tool("check_meta", {})
        # When meta is not provided, custom fields should not be present
        assert result_no_meta.data.get("user_id") is None
        assert result_no_meta.data.get("trace_id") is None


async def test_list_resources(fastmcp_server):
    """Test listing resources with InMemoryClient."""
    client = Client(transport=FastMCPTransport(fastmcp_server))

    async with client:
        result = await client.list_resources()

        # Check that our resource is available
        assert len(result) == 1
        assert str(result[0].uri) == "data://users"


async def test_list_resources_mcp(fastmcp_server):
    """Test the list_resources_mcp method that returns raw MCP protocol objects."""
    client = Client(transport=FastMCPTransport(fastmcp_server))

    async with client:
        result = await client.list_resources_mcp()

        # Check that we got the raw MCP ListResourcesResult object
        assert hasattr(result, "resources")
        assert len(result.resources) == 1
        assert str(result.resources[0].uri) == "data://users"


async def test_list_prompts(fastmcp_server):
    """Test listing prompts with InMemoryClient."""
    client = Client(transport=FastMCPTransport(fastmcp_server))

    async with client:
        result = await client.list_prompts()

        # Check that our prompt is available
        assert len(result) == 1
        assert result[0].name == "welcome"


async def test_list_prompts_mcp(fastmcp_server):
    """Test the list_prompts_mcp method that returns raw MCP protocol objects."""
    client = Client(transport=FastMCPTransport(fastmcp_server))

    async with client:
        result = await client.list_prompts_mcp()

        # Check that we got the raw MCP ListPromptsResult object
        assert hasattr(result, "prompts")
        assert len(result.prompts) == 1
        assert result.prompts[0].name == "welcome"


async def test_get_prompt(fastmcp_server):
    """Test getting a prompt with InMemoryClient."""
    client = Client(transport=FastMCPTransport(fastmcp_server))

    async with client:
        result = await client.get_prompt("welcome", {"name": "Developer"})

        # The result should contain our welcome message
        assert isinstance(result.messages[0].content, TextContent)
        assert result.messages[0].content.text == "Welcome to FastMCP, Developer!"
        assert result.description == "Example greeting prompt."


async def test_get_prompt_mcp(fastmcp_server):
    """Test the get_prompt_mcp method that returns raw MCP protocol objects."""
    client = Client(transport=FastMCPTransport(fastmcp_server))

    async with client:
        result = await client.get_prompt_mcp("welcome", {"name": "Developer"})

        # The result should contain our welcome message
        assert isinstance(result.messages[0].content, TextContent)
        assert result.messages[0].content.text == "Welcome to FastMCP, Developer!"
        assert result.description == "Example greeting prompt."


async def test_client_serializes_all_non_string_arguments():
    """Test that client always serializes non-string arguments to JSON, regardless of server types."""
    server = FastMCP("TestServer")

    @server.prompt
    def echo_args(arg1: str, arg2: str, arg3: str) -> str:
        """Server accepts all string args but client sends mixed types."""
        return f"arg1: {arg1}, arg2: {arg2}, arg3: {arg3}"

    client = Client(transport=FastMCPTransport(server))

    async with client:
        result = await client.get_prompt(
            "echo_args",
            {
                "arg1": "hello",  # string - should pass through
                "arg2": [1, 2, 3],  # list - should be JSON serialized
                "arg3": {"key": "value"},  # dict - should be JSON serialized
            },
        )

        assert isinstance(result.messages[0].content, TextContent)
        content = result.messages[0].content.text
        assert "arg1: hello" in content
        assert "arg2: [1,2,3]" in content  # JSON serialized list
        assert 'arg3: {"key":"value"}' in content  # JSON serialized dict


async def test_client_server_type_conversion_integration():
    """Test that client serialization works with server-side type conversion."""
    server = FastMCP("TestServer")

    @server.prompt
    def typed_prompt(numbers: list[int], config: dict[str, str]) -> str:
        """Server expects typed args - will convert from JSON strings."""
        return f"Got {len(numbers)} numbers and {len(config)} config items"

    client = Client(transport=FastMCPTransport(server))

    async with client:
        result = await client.get_prompt(
            "typed_prompt",
            {"numbers": [1, 2, 3, 4], "config": {"theme": "dark", "lang": "en"}},
        )

        assert isinstance(result.messages[0].content, TextContent)
        content = result.messages[0].content.text
        assert "Got 4 numbers and 2 config items" in content


async def test_client_serialization_error():
    """Test client error when object cannot be serialized."""
    import pydantic_core

    server = FastMCP("TestServer")

    @server.prompt
    def any_prompt(data: str) -> str:
        return f"Got: {data}"

    # Create an unserializable object
    class UnserializableClass:
        def __init__(self):
            self.func = lambda x: x  # functions can't be JSON serialized

    client = Client(transport=FastMCPTransport(server))

    async with client:
        with pytest.raises(
            pydantic_core.PydanticSerializationError, match="Unable to serialize"
        ):
            await client.get_prompt("any_prompt", {"data": UnserializableClass()})


async def test_server_deserialization_error():
    """Test server error when JSON string cannot be converted to expected type.

    `_on_get_prompt` in fastmcp_slim/fastmcp/server/mixins/mcp_operations.py
    catches `FastMCPError` broadly and translates it into an `MCPError` via
    `to_mcp_error`, the same way `_on_call_tool` surfaces tool errors. The
    `ValidationError` raised during argument conversion reaches the client with
    its message intact on both protocol eras.
    """

    server = FastMCP("TestServer")

    @server.prompt
    def strict_typed_prompt(numbers: list[int]) -> str:
        """Expects list of integers but will receive invalid JSON."""
        return f"Got {len(numbers)} numbers"

    client = Client(transport=FastMCPTransport(server))

    async with client:
        with pytest.raises(MCPError, match="Could not convert argument"):
            await client.get_prompt(
                "strict_typed_prompt",
                {
                    "numbers": "not valid json"  # This will fail server-side conversion
                },
            )


async def test_read_resource_invalid_uri(fastmcp_server):
    """Test reading a resource with an invalid URI."""
    client = Client(transport=FastMCPTransport(fastmcp_server))
    with pytest.raises(ValueError, match="Provided resource URI is invalid"):
        await client.read_resource("invalid_uri")


async def test_read_resource(fastmcp_server):
    """Test reading a resource with InMemoryClient."""
    client = Client(transport=FastMCPTransport(fastmcp_server))

    async with client:
        # Use the URI from the resource we know exists in our server
        uri = cast(
            AnyUrl, "data://users"
        )  # Use cast for type hint only, the URI is valid
        result = await client.read_resource(uri)

        # The contents should include our user list
        contents_str = str(result[0])
        assert "Alice" in contents_str
        assert "Bob" in contents_str
        assert "Charlie" in contents_str


async def test_read_resource_mcp(fastmcp_server):
    """Test the read_resource_mcp method that returns raw MCP protocol objects."""
    client = Client(transport=FastMCPTransport(fastmcp_server))

    async with client:
        # Use the URI from the resource we know exists in our server
        uri = cast(
            AnyUrl, "data://users"
        )  # Use cast for type hint only, the URI is valid
        result = await client.read_resource_mcp(uri)

        # Check that we got the raw MCP ReadResourceResult object
        assert hasattr(result, "contents")
        assert len(result.contents) > 0
        contents_str = str(result.contents[0])
        assert "Alice" in contents_str
        assert "Bob" in contents_str
        assert "Charlie" in contents_str


async def test_client_connection(fastmcp_server):
    """Test that connect is idempotent."""
    client = Client(transport=FastMCPTransport(fastmcp_server), mode="legacy")

    # Connect idempotently
    async with client:
        assert client.is_connected()
        # Make a request to ensure connection is working
        await client.ping()
    assert not client.is_connected()


async def test_initialize_called_once(fastmcp_server):
    """Test that initialization is called once and sets initialize_result."""
    client = Client(transport=FastMCPTransport(fastmcp_server), mode="legacy")
    async with client:
        # Verify that initialization succeeded by checking initialize_result
        assert client.initialize_result is not None
        assert client.initialize_result.server_info is not None


async def test_initialize_result_connected(fastmcp_server):
    """Test that initialize_result returns the correct result when connected."""
    client = Client(transport=FastMCPTransport(fastmcp_server), mode="legacy")

    # Initialize result should be None before connection
    assert client.initialize_result is None

    async with client:
        # Once connected, initialize_result should be available
        result = client.initialize_result

        # Verify the initialize result has expected properties
        assert hasattr(result, "serverInfo")
        assert result.server_info.name == "TestServer"
        assert result.server_info.version is not None


async def test_initialize_result_disconnected(fastmcp_server):
    """Test that initialize_result is None when not connected."""
    client = Client(transport=FastMCPTransport(fastmcp_server))

    # Initialize result should be None before connection
    assert client.initialize_result is None

    # Connect and then disconnect
    async with client:
        assert client.is_connected()

    # After disconnection, initialize_result should be None again
    assert not client.is_connected()
    assert client.initialize_result is None


async def test_server_info_custom_version():
    """Test that custom version is properly set in serverInfo."""
    # Test with custom version
    server_with_version = FastMCP("CustomVersionServer", version="1.2.3")
    client = Client(transport=FastMCPTransport(server_with_version), mode="legacy")

    async with client:
        result = client.initialize_result
        assert result is not None
        assert result.server_info.name == "CustomVersionServer"
        assert result.server_info.version == "1.2.3"

    # Test without version (backward compatibility)
    server_without_version = FastMCP("DefaultVersionServer")
    client = Client(transport=FastMCPTransport(server_without_version), mode="legacy")

    async with client:
        result = client.initialize_result
        assert result is not None
        assert result.server_info.name == "DefaultVersionServer"
        # Should fall back to FastMCP version
        assert result.server_info.version == fastmcp.__version__


class _DelayedConnectTransport(ClientTransport):
    def __init__(
        self,
        inner: ClientTransport,
        connect_started: anyio.Event,
        allow_connect: anyio.Event,
    ) -> None:
        self._inner = inner
        self._connect_started = connect_started
        self._allow_connect = allow_connect

    @contextlib.asynccontextmanager
    async def connect_session(
        self, **session_kwargs: Any
    ) -> AsyncGenerator[ClientSession, None]:
        self._connect_started.set()
        await self._allow_connect.wait()
        async with self._inner.connect_session(**session_kwargs) as session:
            yield session

    async def close(self) -> None:
        await self._inner.close()


class _DelayedDisconnectTransport(ClientTransport):
    def __init__(
        self,
        inner: ClientTransport,
        disconnect_started: anyio.Event,
        allow_disconnect: anyio.Event,
    ) -> None:
        self._inner = inner
        self._disconnect_started = disconnect_started
        self._allow_disconnect = allow_disconnect

    @contextlib.asynccontextmanager
    async def connect_session(
        self, **session_kwargs: Any
    ) -> AsyncGenerator[ClientSession, None]:
        async with self._inner.connect_session(**session_kwargs) as session:
            try:
                yield session
            finally:
                self._disconnect_started.set()
                await self._allow_disconnect.wait()

    async def close(self) -> None:
        await self._inner.close()


async def test_client_nested_context_manager(fastmcp_server):
    """Test that the client connects and disconnects once in nested context manager."""

    client = Client(fastmcp_server)

    # Before connection
    assert not client.is_connected()
    assert client._session_state.session is None

    # During connection
    async with client:
        assert client.is_connected()
        assert client._session_state.session is not None
        session = client._session_state.session

        # Reuse the same session
        async with client:
            assert client.is_connected()
            assert client._session_state.session is session

        # Reuse the same session
        async with client:
            assert client.is_connected()
            assert client._session_state.session is session

    # After connection
    assert not client.is_connected()
    assert client._session_state.session is None


async def test_client_context_does_not_keep_entering_task_alive(fastmcp_server):
    """A context entered in a task and released with close() leaves nothing behind."""
    client = Client(fastmcp_server)
    refs = []
    for _ in range(3):
        task = asyncio.create_task(client.__aenter__())
        await task
        refs.append(weakref.ref(task))
        del task
        await client.close()

    async with client:
        result = await client.call_tool("greet", {"name": "World"})
    assert result.data == "Hello, World!"

    gc.collect()
    assert [ref() for ref in refs] == [None, None, None]


@pytest.mark.parametrize("mode", ["auto", "legacy"])
async def test_stale_client_context_does_not_disconnect_reconnected_session(
    fastmcp_server, mode
):
    client = Client(fastmcp_server, mode=mode)
    entered = asyncio.Event()
    release = asyncio.Event()
    exited = asyncio.Event()

    async def old_context() -> None:
        async with client:
            entered.set()
            await release.wait()
        exited.set()

    old_task = asyncio.create_task(old_context())
    await entered.wait()
    await client.close()

    try:
        async with client:
            first = await client.call_tool("greet", {"name": "World"})
            assert first.data == "Hello, World!"

            release.set()
            await exited.wait()

            second = await client.call_tool("greet", {"name": "World"})
            assert second.data == "Hello, World!"
    finally:
        release.set()
        await old_task


async def test_long_lived_tasks_can_exit_contexts_entered_by_each_other(
    fastmcp_server,
):
    """A context exited by another task leaves no hold that blocks a later exit."""
    client = Client(fastmcp_server)

    async def work(calls: asyncio.Queue) -> None:
        while True:
            call, done = await calls.get()
            await call()
            done.set()

    async def run_in(calls: asyncio.Queue, call: Any) -> None:
        done = asyncio.Event()
        calls.put_nowait((call, done))
        await done.wait()

    async def exit_client() -> None:
        await client.__aexit__(None, None, None)

    a: asyncio.Queue = asyncio.Queue()
    b: asyncio.Queue = asyncio.Queue()
    workers = [asyncio.create_task(work(calls)) for calls in (a, b)]
    try:
        for entering, exiting in [(a, b), (b, a), (a, b)]:
            await run_in(entering, client.__aenter__)
            assert client.is_connected()
            await run_in(exiting, exit_client)
            assert not client.is_connected()
    finally:
        for worker in workers:
            worker.cancel()
        await asyncio.gather(*workers, return_exceptions=True)
        await client.close()


async def test_exit_during_close_keeps_other_stale_holds(fastmcp_server):
    """An exit that lands while close() is stopping the session must not let
    another old context release a session opened afterward."""
    client = Client(fastmcp_server)
    entered: asyncio.Queue = asyncio.Queue()
    leave = [asyncio.Event(), asyncio.Event()]

    async def hold(index: int) -> None:
        async with client:
            entered.put_nowait(index)
            await leave[index].wait()

    holders = [asyncio.create_task(hold(index)) for index in range(2)]
    for _ in holders:
        await entered.get()

    closing = asyncio.create_task(client.close())
    while client._session_state.nesting_counter:
        await asyncio.sleep(0)
    assert client._session_state.session_task is not None
    leave[0].set()
    await holders[0]
    await closing

    async with client:
        leave[1].set()
        await holders[1]
        assert client.is_connected()
        assert await client.list_tools()
    assert not client.is_connected()


async def test_client_context_entry_cancelled_starter_cleans_up(fastmcp_server):
    connect_started = anyio.Event()
    allow_connect = anyio.Event()

    client = Client(
        transport=_DelayedConnectTransport(
            FastMCPTransport(fastmcp_server),
            connect_started=connect_started,
            allow_connect=allow_connect,
        )
    )

    async def enter_and_never_reach_body() -> None:
        async with client:
            pytest.fail(
                "Context body should not be reached when __aenter__ is cancelled"
            )

    task = asyncio.create_task(enter_and_never_reach_body())
    await connect_started.wait()

    task.cancel()
    with pytest.raises(asyncio.CancelledError):
        await task

    # Connection startup was cancelled; session state should be fully reset.
    assert client._session_state.session_task is None
    assert client._session_state.session is None
    assert client._session_state.nesting_counter == 0

    # A future connection attempt should work normally.
    allow_connect.set()
    async with client:
        tools = await client.list_tools()
        assert len(tools) == 3


async def test_cancelled_context_entry_waiter_does_not_close_active_session(
    fastmcp_server,
):
    connect_started = anyio.Event()
    allow_connect = anyio.Event()

    client = Client(
        transport=_DelayedConnectTransport(
            FastMCPTransport(fastmcp_server),
            connect_started=connect_started,
            allow_connect=allow_connect,
        )
    )

    b_done = asyncio.Event()
    b_started = asyncio.Event()

    async def task_a() -> int:
        async with client:
            await b_done.wait()
            tools = await client.list_tools()
            return len(tools)

    async def task_b() -> None:
        b_started.set()
        async with client:
            pytest.fail("This context should never be entered due to cancellation")

    a = asyncio.create_task(task_a())
    await connect_started.wait()

    b = asyncio.create_task(task_b())
    await b_started.wait()
    await asyncio.sleep(0)  # let task_b attempt to acquire the client lock

    b.cancel()
    allow_connect.set()

    with pytest.raises(asyncio.CancelledError):
        await b

    # task_b is fully cancelled; allow task_a to exercise the connected session.
    b_done.set()
    assert await a == 3


async def test_force_close_cancelled_wait_starts_fresh_session(fastmcp_server):
    disconnect_started = anyio.Event()
    allow_disconnect = anyio.Event()
    client = Client(
        transport=_DelayedDisconnectTransport(
            FastMCPTransport(fastmcp_server),
            disconnect_started=disconnect_started,
            allow_disconnect=allow_disconnect,
        )
    )

    await client._connect()
    original_session_task = client._session_state.session_task
    assert original_session_task is not None

    close_task = asyncio.create_task(client.close())
    await disconnect_started.wait()

    close_task.cancel()

    async def reconnect_and_count_tools() -> int:
        async with client:
            assert client._session_state.session_task is not original_session_task
            tools = await client.list_tools()
            return len(tools)

    reconnect_task = asyncio.create_task(reconnect_and_count_tools())
    await asyncio.sleep(0)
    assert not reconnect_task.done()

    allow_disconnect.set()

    with contextlib.suppress(asyncio.CancelledError):
        await close_task

    assert await reconnect_task == 3
    assert original_session_task.done()


async def test_disconnect_with_hanging_transport_does_not_leak_session_task(
    fastmcp_server, monkeypatch
):
    """A hung transport teardown must not leak the background session task.

    Simulates the failure mode reported in
    https://github.com/PrefectHQ/fastmcp/issues/3947: the remote HTTP server
    has dropped the keep-alive connection, so the termination POST inside
    the transport never returns. ``__aexit__`` must bound the wait and
    cancel the runner so a subsequent Client can reuse the same transport
    resources.
    """
    monkeypatch.setattr(fastmcp.settings, "client_disconnect_timeout", 0.2)

    disconnect_started = anyio.Event()
    never_allow_disconnect = anyio.Event()

    client = Client(
        transport=_DelayedDisconnectTransport(
            FastMCPTransport(fastmcp_server),
            disconnect_started=disconnect_started,
            allow_disconnect=never_allow_disconnect,
        )
    )

    async with client:
        tools = await client.list_tools()
        assert len(tools) == 3
        session_task = client._session_state.session_task
        assert session_task is not None

    # Transport hung during teardown; the client should have bounded the
    # wait, cancelled the runner, and cleared its own reference.
    assert disconnect_started.is_set()
    assert client._session_state.session_task is None
    assert session_task.done()

    # And the Client is reusable for a fresh session.
    async with client:
        tools = await client.list_tools()
        assert len(tools) == 3


async def test_concurrent_client_context_managers():
    """
    Test that concurrent client usage doesn't cause cross-task cancel scope issues.
    https://github.com/PrefectHQ/fastmcp/pull/643
    """
    # Create a simple server
    server = FastMCP("Test Server")

    @server.tool
    def echo(text: str) -> str:
        """Echo tool"""
        return text

    # Create client
    client = Client(server)

    # Track results
    results = {}
    errors = []

    async def use_client(task_id: str, delay: float = 0):
        """Use the client with a small delay to ensure overlap"""
        try:
            async with client:
                # Add a small delay to ensure contexts overlap
                await asyncio.sleep(delay)
                # Make an actual call to exercise the session
                tools = await client.list_tools()
                results[task_id] = len(tools)
        except Exception as e:
            errors.append((task_id, str(e)))

    # Run multiple tasks concurrently
    # The key is having them enter and exit the context at different times
    await asyncio.gather(
        use_client("task1", 0.0),
        use_client("task2", 0.01),  # Slight delay to ensure overlap
        use_client("task3", 0.02),
        return_exceptions=False,
    )

    assert len(errors) == 0, f"Errors occurred: {errors}"
    assert len(results) == 3
    assert all(count == 1 for count in results.values())  # All should see 1 tool


async def test_resource_template(fastmcp_server):
    """Test using a resource template with InMemoryClient."""
    client = Client(transport=FastMCPTransport(fastmcp_server))

    async with client:
        # First, list templates
        result = await client.list_resource_templates()

        # Check that our template is available
        assert len(result) == 1
        assert "data://user/{user_id}" in result[0].uri_template

        # Now use the template with a specific user_id
        uri = cast(AnyUrl, "data://user/123")
        result = await client.read_resource(uri)

        # Check the content matches what we expect for the provided user_id
        content_str = str(result[0])
        assert '"id":"123"' in content_str
        assert '"name":"User 123"' in content_str
        assert '"active":true' in content_str


async def test_list_resource_templates_mcp(fastmcp_server):
    """Test the list_resource_templates_mcp method that returns raw MCP protocol objects."""
    client = Client(transport=FastMCPTransport(fastmcp_server))

    async with client:
        result = await client.list_resource_templates_mcp()

        # Check that we got the raw MCP ListResourceTemplatesResult object
        assert hasattr(result, "resourceTemplates")
        assert len(result.resource_templates) == 1
        assert "data://user/{user_id}" in result.resource_templates[0].uri_template


async def test_mcp_resource_generation(fastmcp_server):
    """Test that resources are properly generated in MCP format."""
    client = Client(transport=FastMCPTransport(fastmcp_server))

    async with client:
        resources = await client.list_resources()
        assert len(resources) == 1
        resource = resources[0]

        # Verify resource has correct MCP format
        assert hasattr(resource, "uri")
        assert hasattr(resource, "name")
        assert hasattr(resource, "description")
        assert str(resource.uri) == "data://users"


async def test_mcp_template_generation(fastmcp_server):
    """Test that templates are properly generated in MCP format."""
    client = Client(transport=FastMCPTransport(fastmcp_server))

    async with client:
        templates = await client.list_resource_templates()
        assert len(templates) == 1
        template = templates[0]

        # Verify template has correct MCP format
        assert hasattr(template, "uriTemplate")
        assert hasattr(template, "name")
        assert hasattr(template, "description")
        assert "data://user/{user_id}" in template.uri_template


async def test_template_access_via_client(fastmcp_server):
    """Test that templates can be accessed through a client."""
    client = Client(transport=FastMCPTransport(fastmcp_server))

    async with client:
        # Verify template works correctly when accessed
        uri = cast(AnyUrl, "data://user/456")
        result = await client.read_resource(uri)
        content_str = str(result[0])
        assert '"id":"456"' in content_str


async def test_tagged_resource_metadata(tagged_resources_server):
    """Test that resource metadata is preserved in MCP format."""
    client = Client(transport=FastMCPTransport(tagged_resources_server))

    async with client:
        resources = await client.list_resources()
        assert len(resources) == 1
        resource = resources[0]

        # Verify resource metadata is preserved
        assert str(resource.uri) == "data://tagged"
        assert resource.description == "A tagged resource"


async def test_tagged_template_metadata(tagged_resources_server):
    """Test that template metadata is preserved in MCP format."""
    client = Client(transport=FastMCPTransport(tagged_resources_server))

    async with client:
        templates = await client.list_resource_templates()
        assert len(templates) == 1
        template = templates[0]

        # Verify template metadata is preserved
        assert "template://{id}" in template.uri_template
        assert template.description == "A tagged template"


async def test_tagged_template_functionality(tagged_resources_server):
    """Test that tagged templates function correctly when accessed."""
    client = Client(transport=FastMCPTransport(tagged_resources_server))

    async with client:
        # Verify template functionality
        uri = cast(AnyUrl, "template://123")
        result = await client.read_resource(uri)
        content_str = str(result[0])
        assert '"id":"123"' in content_str
        assert '"type":"template_data"' in content_str


async def test_client_unwraps_result_using_meta():
    """Client should unwrap wrapped results using _meta flag."""
    server = FastMCP()

    @server.tool
    def list_tool() -> list[int]:
        return [1, 2, 3]

    client = Client(transport=FastMCPTransport(server))
    async with client:
        result = await client.call_tool("list_tool", {})
        assert result.structured_content == {"result": [1, 2, 3]}
        assert result.data == [1, 2, 3]
        assert user_meta(result.meta) == {"fastmcp": {"wrap_result": True}}


async def test_client_does_not_unwrap_dict_result():
    """Client should not unwrap dict results that are not wrapped."""
    server = FastMCP()

    @server.tool
    def dict_tool() -> dict[str, int]:
        return {"a": 1}

    client = Client(transport=FastMCPTransport(server))
    async with client:
        result = await client.call_tool("dict_tool", {})
        assert result.structured_content == {"a": 1}
        assert result.data == {"a": 1}
        assert user_meta(result.meta) is None


async def test_client_decodes_empty_structured_content():
    """An empty object is a valid structured result, not a missing one (issue #5287)."""
    server = FastMCP()

    class Empty(BaseModel):
        pass

    @server.tool
    def empty_dict() -> dict[str, str]:
        return {}

    @server.tool
    def empty_model() -> Empty:
        return Empty()

    client = Client(transport=FastMCPTransport(server))
    async with client:
        dict_result = await client.call_tool("empty_dict", {})
        assert dict_result.structured_content == {}
        assert dict_result.data == {}
        assert type(dict_result.data) is dict

        model_result = await client.call_tool("empty_model", {})
        assert model_result.structured_content == {}
        assert model_result.data == {}
        assert type(model_result.data) is dict


@pytest.mark.parametrize("structured_content", [{}, {"value": "present"}, None])
async def test_client_structured_content_without_output_schema(structured_content):
    server = FastMCP()

    @server.tool(output_schema=None)
    def raw_result() -> ToolResult:
        return ToolResult(content=[], structured_content=structured_content)

    async with Client(server) as client:
        result = await client.call_tool("raw_result")

    assert result.structured_content == structured_content
    assert result.data == structured_content
    assert type(result.data) is type(structured_content)


@pytest.mark.parametrize("list_first", [False, True])
async def test_client_hydrates_data_for_tool_beyond_first_list_page(list_first: bool):
    """A tool's output schema is found even when it is not on the first page."""
    server = FastMCP(list_page_size=1)

    @server.tool
    def first() -> int:
        return 1

    @server.tool
    def when() -> datetime.datetime:
        return datetime.datetime(2026, 1, 1, 12, 0)

    async with Client(server) as client:
        if list_first:
            await client.list_tools()
        result = await client.call_tool("when")

    assert result.structured_content == {"result": "2026-01-01T12:00:00"}
    assert result.data == datetime.datetime(2026, 1, 1, 12, 0)
    assert type(result.data) is datetime.datetime


async def test_client_list_dict_return_type():
    """list[dict] return type should produce list of dicts, not Root() objects (issue #3867)."""
    server = FastMCP()

    @server.tool
    def get_temperatures() -> list[dict]:
        """Get current temperatures for all cities"""
        return [
            {"city": "NYC", "temp": 72},
            {"city": "LA", "temp": 85},
        ]

    client = Client(transport=FastMCPTransport(server))
    async with client:
        result = await client.call_tool("get_temperatures", {})
        assert result.data == [{"city": "NYC", "temp": 72}, {"city": "LA", "temp": 85}]


async def test_client_decodes_unique_object_array():
    """Object arrays with uniqueItems should populate CallToolResult.data."""
    server = FastMCP()

    async def list_users() -> dict:
        return {"users": [{"id": 1, "admin": True}, {"id": 2, "admin": False}]}

    server.add_tool(
        Tool.from_function(
            list_users,
            output_schema={
                "type": "object",
                "properties": {
                    "users": {
                        "type": "array",
                        "uniqueItems": True,
                        "items": {"type": "object"},
                    }
                },
                "required": ["users"],
            },
        )
    )

    async with Client(server) as client:
        result = await client.call_tool("list_users", {})

    assert result.data is not None
    assert result.data.users == [
        {"id": 1, "admin": True},
        {"id": 2, "admin": False},
    ]


def test_client_new_preserves_internal_task_extension(fastmcp_server):
    """Client.new() rebuilds the clone with the auto-registered tasks claim.

    The tasks client extension (from fastmcp-tasks, imported above) is folded into
    every Client automatically; a clone must carry it too so tasked calls still
    resolve transparently on the clone.
    """
    from fastmcp_tasks.client_models import ClientCreateTaskResult

    client = Client(transport=FastMCPTransport(fastmcp_server))
    assert ClientCreateTaskResult in client._claim_by_model

    clone = client.new()
    assert clone is not client
    assert ClientCreateTaskResult in clone._claim_by_model
    assert clone._claim_by_model is not client._claim_by_model


class _ReconnectGateTransport(ClientTransport):
    """Connects at once the first time; every later connect waits for `gate`."""

    def __init__(self, inner: ClientTransport) -> None:
        self._inner = inner
        self.gate = anyio.Event()
        self.connects = 0
        self.reconnect_started = anyio.Event()

    @contextlib.asynccontextmanager
    async def connect_session(
        self, **session_kwargs: Any
    ) -> AsyncGenerator[ClientSession, None]:
        self.connects += 1
        if self.connects > 1:
            self.reconnect_started.set()
            await self.gate.wait()
        async with self._inner.connect_session(**session_kwargs) as session:
            yield session

    async def close(self) -> None:
        await self._inner.close()


class TestExitUnderCancelledScope:
    """An `async with client` exited by a cancelled anyio scope must release its
    hold on the session. It used to skip the release, leaving the client connected
    for good: every later exit saw a stale nesting count and never disconnected."""

    @pytest.fixture
    def server(self) -> FastMCP:
        mcp = FastMCP("slow")

        @mcp.tool
        async def slow() -> str:
            await anyio.sleep(10)
            return "done"

        @mcp.tool
        def fast() -> str:
            return "fast"

        return mcp

    @staticmethod
    def assert_disconnected(client: Client) -> None:
        assert client._session_state.nesting_counter == 0
        assert client._session_state.session_task is None
        assert not client.is_connected()

    @classmethod
    async def assert_eventually_disconnected(cls, client: Client) -> None:
        """A cancelled exit returns at once and stops the session in its own task."""
        with anyio.fail_after(3):
            while client._session_state.session_task is not None:
                await anyio.sleep(0.01)
        cls.assert_disconnected(client)

    async def test_move_on_after_stops_the_session(self, server: FastMCP):
        client = Client(server)
        with anyio.move_on_after(0.2) as scope:
            async with client:
                await client.call_tool("slow", {})
        assert scope.cancelled_caught
        await self.assert_eventually_disconnected(client)

    async def test_fail_after_still_raises(self, server: FastMCP):
        client = Client(server)
        with pytest.raises(TimeoutError):
            with anyio.fail_after(0.2):
                async with client:
                    await client.call_tool("slow", {})
        await self.assert_eventually_disconnected(client)

    async def test_inner_exit_keeps_the_outer_context(self, server: FastMCP):
        client = Client(server)
        async with client:
            with anyio.move_on_after(0.2):
                async with client:
                    await client.call_tool("slow", {})
            assert client._session_state.nesting_counter == 1
            assert (await client.call_tool("fast", {})).data == "fast"
        self.assert_disconnected(client)

    async def test_later_contexts_disconnect_normally(self, server: FastMCP):
        client = Client(server)
        with anyio.move_on_after(0.2):
            async with client:
                await client.call_tool("slow", {})
        async with client:
            assert (await client.call_tool("fast", {})).data == "fast"
        self.assert_disconnected(client)

    async def test_nested_exit_in_a_task_cancelled_by_its_awaiter(
        self, server: FastMCP
    ):
        """LangChain runs each tool call in its own task and awaits it, so a deadline
        on the caller reaches the call as a native cancellation, which can repeat
        while the call's `async with client` is unwinding."""
        client = Client(server)

        async def tool_call() -> None:
            async with client:
                await client.call_tool("slow", {})

        async with client:
            with anyio.move_on_after(0.2):
                await asyncio.create_task(tool_call())
            assert client._session_state.nesting_counter == 1
            assert (await client.call_tool("fast", {})).data == "fast"
        self.assert_disconnected(client)

    async def test_timed_out_exit_is_not_held_by_another_tasks_connect(
        self, server: FastMCP
    ):
        """The exiting context must not wait on the session lock: another task can
        hold it through a reconnect that is slow or never finishes."""
        transport = _ReconnectGateTransport(FastMCPTransport(server))
        client = Client(transport)
        a_inside = anyio.Event()
        a_returned = anyio.Event()
        b_release = anyio.Event()

        async def a() -> None:
            with anyio.move_on_after(0.3):
                async with client:
                    a_inside.set()
                    await anyio.sleep(10)
            a_returned.set()

        async def b() -> None:
            await a_inside.wait()
            await client.close()
            async with client:
                await b_release.wait()

        async with anyio.create_task_group() as tg:
            tg.start_soon(a)
            tg.start_soon(b)
            await transport.reconnect_started.wait()
            with anyio.fail_after(2):
                await a_returned.wait()
            transport.gate.set()
            b_release.set()
        self.assert_disconnected(client)

    async def test_natively_cancelled_only_context_stops_the_session(
        self, server: FastMCP
    ):
        """A native cancellation, repeated by the awaiter's scope, must not stop the
        last exit from stopping the session."""
        client = Client(server)

        async def tool_call() -> None:
            async with client:
                await client.call_tool("slow", {})

        with anyio.move_on_after(0.2):
            await asyncio.create_task(tool_call())
        await self.assert_eventually_disconnected(client)

    async def test_close_racing_a_new_context_leaves_that_context_connected(
        self, server: FastMCP
    ):
        """close() stops the session it finds before a context entered after it
        can reuse that session, as on 4.0.5."""
        client = Client(server)
        await client._connect()
        close = asyncio.create_task(client.close())

        async def enter_and_call() -> str:
            async with client:
                await anyio.sleep(0.05)
                return (await client.call_tool("fast", {})).data

        assert await asyncio.create_task(enter_and_call()) == "fast"
        await close
        self.assert_disconnected(client)
