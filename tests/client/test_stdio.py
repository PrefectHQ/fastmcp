import asyncio
import contextlib
import gc
import importlib
import inspect
import os
import time
import weakref
from pathlib import Path
from typing import Any
from unittest.mock import AsyncMock

import anyio
import psutil
import pytest
from mcp.shared.exceptions import MCPError

from fastmcp import Client
from fastmcp.client.transports import (
    FastMCPStdioTransport,
    PythonStdioTransport,
    StdioTransport,
)
from fastmcp.exceptions import FastMCPError

# A pure-stdlib MCP server used by the process-lifecycle tests below. It starts
# in ~0.03s instead of the ~0.7s a real FastMCP server needs, which matters
# because these tests spawn several subprocesses each. See its docstring for
# what it does and does not implement.
MINIMAL_STDIO_SERVER = Path(__file__).parent / "minimal_stdio_server.py"


async def _sampling_handler(*args: Any) -> str:
    return "response"


async def _elicitation_handler(*args: Any) -> dict[str, Any]:
    return {}


def running_under_debugger():
    return os.environ.get("DEBUGPY_RUNNING") == "true"


def gc_collect_harder():
    gc.collect()
    gc.collect()
    gc.collect()
    gc.collect()
    gc.collect()
    gc.collect()


async def wait_for_log_content(
    log_file_path, expected: str, timeout: float = 2.0
) -> str:
    """Poll a log file until it contains the expected text.

    The subprocess's stderr is redirected straight to the file at the OS
    level (no async pump on our side to synchronize on), so poll for the
    content instead of sleeping a fixed amount and hoping it landed.
    """

    async def _poll() -> str:
        while True:
            # The transports keep captured logs valid UTF-8 (GH-5641);
            # decode explicitly rather than trusting the locale default.
            content = log_file_path.read_text(encoding="utf-8")
            if expected in content:
                return content
            await asyncio.sleep(0.01)

    return await asyncio.wait_for(_poll(), timeout=timeout)


async def wait_for_process_exit(pid: int | None, timeout: float = 5.0) -> None:
    """Poll until the given pid is gone, failing clearly if it never exits.

    The subprocesses under test self-terminate within a fraction of a second,
    so a bounded poll costs nothing and turns a hung teardown into a named
    failure instead of an opaque suite-level timeout.
    """
    assert pid is not None
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        try:
            psutil.Process(pid)
        except psutil.NoSuchProcess:
            return
        await asyncio.sleep(0.01)
    pytest.fail(f"Subprocess {pid} was still alive after {timeout}s")


# Exceptions a call may raise while a crashed stdio session is being torn down
# and replaced. The direct-client path surfaces MCPError (session closed) or
# RuntimeError (reconnect failed); a proxy wraps the backend failure in a
# FastMCPError (e.g. ToolError).
CRASH_RECOVERY_EXCEPTIONS = (MCPError, RuntimeError, FastMCPError)


async def _recover_new_pid(call, old_pid: int, *, attempts: int = 10) -> int:
    """Call `call` until it succeeds on a subprocess other than `old_pid`.

    `psutil.Process(pid).kill()` is asynchronous and crash recovery is
    transparent, so a post-crash call may raise while the stale session is torn
    down, briefly still reach the dying old process, or land on a fresh
    subprocess — the outcome depends on scheduling. Retrying until a call
    succeeds on a *new* pid asserts eventual recovery instead of the exact
    number of failed calls, which was never an actual contract.
    """
    last_exc: BaseException | None = None
    for _ in range(attempts):
        try:
            pid = await call()
        except CRASH_RECOVERY_EXCEPTIONS as exc:
            last_exc = exc
        else:
            if pid != old_pid:
                return pid
        await asyncio.sleep(0.05)
    raise AssertionError(
        f"stdio backend never recovered onto a new subprocess after {attempts} attempts"
    ) from last_exc


async def recover_client_pid(client: Client, old_pid: int, **kwargs) -> int:
    """Reconnect `client` and return the pid of the freshly spawned subprocess."""

    async def call() -> int:
        async with client:
            result = await client.call_tool("pid")
        return int(result.data)

    return await _recover_new_pid(call, old_pid, **kwargs)


async def recover_proxy_pid(proxy, old_pid: int, **kwargs) -> int:
    """Call the proxy and return the pid of the freshly spawned backend subprocess."""

    async def call() -> int:
        result = await proxy.call_tool("pid")
        return int(result.content[0].text)

    return await _recover_new_pid(call, old_pid, **kwargs)


class TestPartialConstruction:
    """A transport whose construction raised must still be collectable.

    Subclasses validate the command before calling `super().__init__`, so an
    object whose construction raised never got a `_stop_event`. `__del__` used to
    dereference it anyway, and CPython reported an unraisable AttributeError that
    buried the error the caller was meant to see.
    """

    def test_del_tolerates_a_transport_that_never_finished_init(self):
        """The exact shape a failed subclass __init__ leaves behind."""
        transport = object.__new__(PythonStdioTransport)
        assert not hasattr(transport, "_stop_event")

        transport.__del__()  # must not raise

    @pytest.mark.filterwarnings("error::pytest.PytestUnraisableExceptionWarning")
    def test_failed_subclass_construction_is_collectable(self, tmp_path):
        not_python = tmp_path / "server.txt"
        not_python.write_text("not a python script", encoding="utf-8")

        with pytest.raises(ValueError, match="Not a Python script"):
            PythonStdioTransport(script_path=not_python)

        # One full pass runs the half-built transport's __del__; repeated passes
        # over a large xdist worker heap can exceed the test timeout.
        gc.collect()

    def test_failed_subclass_construction_does_not_fabricate_an_event(self, tmp_path):
        """The guard must skip the event, not invent one to set."""
        missing = tmp_path / "nope.py"
        with pytest.raises(FileNotFoundError, match="Script not found"):
            PythonStdioTransport(script_path=missing)

        transport = object.__new__(PythonStdioTransport)
        transport.__del__()
        assert not hasattr(transport, "_stop_event")


class TestDisconnect:
    async def test_cancelled_connection_task_is_cleaned_up(self):
        transport = StdioTransport(command="python", args=[])
        connect_task = asyncio.create_task(asyncio.sleep(0))
        connect_task.cancel()
        transport._connect_task = connect_task

        await transport.disconnect()

        assert transport._connect_task is None
        assert not transport._stop_event.is_set()

    async def test_caller_cancellation_is_not_suppressed(self):
        transport = StdioTransport(command="python", args=[])
        connection_finished = asyncio.Event()
        connect_task = asyncio.create_task(connection_finished.wait())
        transport._connect_task = connect_task

        disconnect_task = asyncio.create_task(transport.disconnect())
        await asyncio.sleep(0)
        disconnect_task.cancel()

        with pytest.raises(asyncio.CancelledError):
            await disconnect_task
        assert not connect_task.cancelled()

        connection_finished.set()
        await connect_task
        await transport.disconnect()

    async def test_caller_cancellation_wins_when_connection_is_also_cancelled(self):
        transport = StdioTransport(command="python", args=[])
        connect_task = asyncio.create_task(asyncio.Event().wait())
        transport._connect_task = connect_task

        disconnect_task = asyncio.create_task(transport.disconnect())
        await asyncio.sleep(0)
        connect_task.cancel()
        disconnect_task.cancel()

        with pytest.raises(asyncio.CancelledError):
            await disconnect_task


class TestParallelCalls:
    @pytest.fixture
    def stdio_script(self):
        return MINIMAL_STDIO_SERVER

    async def test_parallel_calls(self, stdio_script):
        from fastmcp.server import create_proxy

        backend_transport = PythonStdioTransport(script_path=stdio_script)
        backend_client = Client(transport=backend_transport)

        proxy = create_proxy(backend_client, name="PROXY")

        count = 10

        tasks = [proxy.list_tools() for _ in range(count)]

        results = await asyncio.gather(*tasks, return_exceptions=True)

        assert len(results) == count
        errors = [result for result in results if isinstance(result, Exception)]
        assert len(errors) == 0


@pytest.mark.timeout(15)
class TestAdvertisedCapabilities:
    async def test_stdio_advertises_list_changed_for_all_components(self, tmp_path):
        """stdio advertises the same list_changed capabilities as other transports."""
        script = tmp_path / "server.py"
        script.write_text(
            "from fastmcp import FastMCP\n"
            "mcp = FastMCP()\n"
            "mcp.run(show_banner=False)\n",
            encoding="utf-8",
        )

        client = Client(PythonStdioTransport(script_path=script), mode="legacy")
        async with client:
            assert client.initialize_result is not None
            capabilities = client.initialize_result.capabilities

        assert capabilities.tools is not None
        assert capabilities.tools.list_changed is True
        assert capabilities.resources is not None
        assert capabilities.resources.list_changed is True
        assert capabilities.prompts is not None
        assert capabilities.prompts.list_changed is True


@pytest.mark.timeout(15)
class TestKeepAlive:
    # https://github.com/PrefectHQ/fastmcp/issues/581

    @pytest.fixture
    def stdio_script(self):
        return MINIMAL_STDIO_SERVER

    @pytest.mark.parametrize(
        ("callback_name", "args"),
        [
            ("sampling_callback", (None, None)),
            ("elicitation_callback", (None, None)),
            ("list_roots_callback", (None,)),
        ],
    )
    async def test_callback_survives_its_original_client(self, callback_name, args):
        transport = StdioTransport(command="python", args=[])
        client = Client(transport)
        handler = AsyncMock(return_value=object())
        client._session_kwargs[callback_name] = handler
        callback = client._late_bound_session_kwargs()[callback_name]
        client_ref = weakref.ref(client)

        del client
        gc.collect()

        assert client_ref() is None
        assert await callback(*args) is handler.return_value
        handler.assert_awaited_once_with(*args)

    async def test_keep_alive_default_true(self):
        client = Client(transport=StdioTransport(command="python", args=[""]))

        assert client.transport.keep_alive is True

    async def test_cancelled_initial_connect_can_reuse_starting_session(
        self, stdio_script, monkeypatch
    ):
        stdio_module = importlib.import_module("fastmcp.client.transports.stdio")
        original_stdio_client = stdio_module.stdio_client
        stdio_entered = asyncio.Event()
        release_stdio = asyncio.Event()

        @contextlib.asynccontextmanager
        async def gated_stdio_client(*args, **kwargs):
            async with original_stdio_client(*args, **kwargs) as streams:
                stdio_entered.set()
                await release_stdio.wait()
                yield streams

        monkeypatch.setattr(stdio_module, "stdio_client", gated_stdio_client)
        transport = PythonStdioTransport(script_path=stdio_script)
        first_enter = asyncio.create_task(transport.connect_session().__aenter__())
        retry_context = None
        retry_enter = None

        try:
            await asyncio.wait_for(stdio_entered.wait(), timeout=5)
            first_enter.cancel()
            with pytest.raises(asyncio.CancelledError):
                await first_enter

            retry_context = transport.connect_session()
            retry_enter = asyncio.create_task(retry_context.__aenter__())
            await asyncio.sleep(0)
            retry_waited_for_startup = not retry_enter.done()

            release_stdio.set()
            session = await asyncio.wait_for(retry_enter, timeout=5)
            assert retry_waited_for_startup
            assert session is not None
            assert (await session.list_tools()).tools
        finally:
            release_stdio.set()
            if not first_enter.done():
                first_enter.cancel()
            await asyncio.gather(first_enter, return_exceptions=True)
            if retry_enter is not None:
                if not retry_enter.done():
                    await asyncio.gather(retry_enter, return_exceptions=True)
                if not retry_enter.cancelled() and retry_enter.exception() is None:
                    assert retry_context is not None
                    await retry_context.__aexit__(None, None, None)
            await transport.disconnect()

    async def test_keep_alive_set_false(self):
        client = Client(
            transport=StdioTransport(command="python", args=[""], keep_alive=False)
        )
        assert client.transport.keep_alive is False

    async def test_keep_alive_maintains_session_across_multiple_calls(
        self, stdio_script
    ):
        client = Client(transport=PythonStdioTransport(script_path=stdio_script))
        assert client.transport.keep_alive is True

        async with client:
            result1 = await client.call_tool("pid")
            pid1: int = result1.data

        async with client:
            result2 = await client.call_tool("pid")
            pid2: int = result2.data

        assert pid1 == pid2

    @pytest.mark.skipif(
        running_under_debugger(), reason="Debugger holds a reference to the transport"
    )
    async def test_keep_alive_true_exit_scope_kills_transport(self, stdio_script):
        transport_weak_ref: weakref.ref[PythonStdioTransport] | None = None

        async def test_server():
            transport = PythonStdioTransport(script_path=stdio_script, keep_alive=True)
            nonlocal transport_weak_ref
            transport_weak_ref = weakref.ref(transport)
            async with transport.connect_session():
                pass

        await test_server()

        gc_collect_harder()

        # This test will fail while debugging because the debugger holds a reference to the underlying transport
        assert transport_weak_ref
        transport = transport_weak_ref()
        assert transport is None

    @pytest.mark.skipif(
        running_under_debugger(), reason="Debugger holds a reference to the transport"
    )
    async def test_keep_alive_true_exit_scope_kills_client(self, stdio_script):
        pid: int | None = None

        async def test_server():
            transport = PythonStdioTransport(script_path=stdio_script, keep_alive=True)
            client = Client(transport=transport)

            assert client.transport.keep_alive is True

            async with client:
                result1 = await client.call_tool("pid")
                nonlocal pid
                pid = result1.data

        await test_server()

        gc_collect_harder()

        # This test may fail/hang while debugging because the debugger holds a reference to the underlying transport

        await wait_for_process_exit(pid)

    @pytest.mark.parametrize(
        "client_kwargs",
        [
            pytest.param(
                {"sampling_handler": _sampling_handler}, id="sampling-handler"
            ),
            pytest.param(
                {"elicitation_handler": _elicitation_handler},
                id="elicitation-handler",
            ),
            pytest.param({"roots": ["file:///tmp"]}, id="roots"),
        ],
    )
    async def test_keep_alive_true_exit_scope_kills_client_with_callback(
        self, stdio_script, client_kwargs
    ):
        """Configured request callbacks must not keep a dropped client alive."""
        pid: int | None = None

        async def test_server():
            transport = PythonStdioTransport(script_path=stdio_script, keep_alive=True)
            client = Client(transport=transport, **client_kwargs)

            async with client:
                result = await client.call_tool("pid")
                nonlocal pid
                pid = result.data

        await test_server()

        gc_collect_harder()
        await wait_for_process_exit(pid)

    async def test_keep_alive_false_exit_scope_kills_server(self, stdio_script):
        pid: int | None = None

        async def test_server():
            transport = PythonStdioTransport(script_path=stdio_script, keep_alive=False)
            client = Client(transport=transport)
            assert client.transport.keep_alive is False
            async with client:
                result1 = await client.call_tool("pid")
                nonlocal pid
                pid = result1.data

            del client

        await test_server()

        await wait_for_process_exit(pid)

    async def test_client_abandoned_by_cancellation_does_not_wedge_transport(
        self, stdio_script
    ):
        """A Client exited by a cancelled scope, once garbage-collected, must not
        leave the transport unusable for the next Client, and must stop its
        subprocess rather than leak its session."""
        transport = PythonStdioTransport(stdio_script, keep_alive=False)
        abandoned = Client(transport)
        pid = None

        with anyio.move_on_after(0.5):
            async with abandoned:
                pid = (await abandoned.call_tool("pid")).data
                await anyio.sleep(10)
        assert pid is not None
        with anyio.fail_after(3):
            while abandoned.is_connected():
                await anyio.sleep(0.01)
        del abandoned
        gc_collect_harder()
        await wait_for_process_exit(pid)

        with anyio.fail_after(3):
            async with Client(transport) as client:
                assert (await client.call_tool("pid")).data

    async def test_keep_alive_false_subprocess_outlives_all_but_last_client(
        self, stdio_script
    ):
        transport = PythonStdioTransport(stdio_script, keep_alive=False)

        async with Client(transport) as first:
            async with Client(transport) as second:
                pid = (await second.call_tool("pid")).data
            assert (await first.call_tool("pid")).data == pid

        await wait_for_process_exit(pid)

    async def test_cancelled_scope_stops_shared_subprocess(self, stdio_script):
        transport = PythonStdioTransport(stdio_script, keep_alive=False)
        pid: int | None = None

        with anyio.CancelScope() as scope:
            async with Client(transport) as first, Client(transport) as second:
                pid = (await first.call_tool("pid")).data
                assert (await second.call_tool("pid")).data == pid
                scope.cancel()
                await anyio.sleep(10)

        await wait_for_process_exit(pid)

    async def test_cancelled_scope_still_stops_unshared_subprocess(self, stdio_script):
        transport = PythonStdioTransport(stdio_script, keep_alive=False)
        pid: int | None = None

        with anyio.CancelScope() as scope:
            async with transport.connect_session() as session:
                result = await session.call_tool("pid", {})
                pid = int(result.content[0].text)  # ty: ignore[missing-union-attribute]
                scope.cancel()

        await wait_for_process_exit(pid)

    async def test_keep_alive_false_starts_new_session_across_multiple_calls(
        self, stdio_script
    ):
        client = Client(
            transport=PythonStdioTransport(script_path=stdio_script, keep_alive=False)
        )
        assert client.transport.keep_alive is False

        async with client:
            result1 = await client.call_tool("pid")
            pid1: int = result1.data

        async with client:
            result2 = await client.call_tool("pid")
            pid2: int = result2.data

        assert pid1 != pid2

    async def test_client_keep_alive_false_applies_to_inferred_transport(
        self, stdio_script
    ):
        client = Client(stdio_script, keep_alive=False)
        assert isinstance(client.transport, PythonStdioTransport)

        async with client:
            result1 = await client.call_tool("pid")
            pid1: int = result1.data

        await wait_for_process_exit(pid1)

        async with client:
            result2 = await client.call_tool("pid")
            pid2: int = result2.data

        assert pid1 != pid2

    # https://github.com/PrefectHQ/fastmcp/issues/4471
    @pytest.mark.timeout(30)
    async def test_keep_alive_reconnects_on_a_different_event_loop(self, stdio_script):
        """A kept-alive connection belongs to the loop that created it.

        Reusing the transport from a second, concurrently-alive loop has to
        spawn a fresh subprocess: the first loop's session never sees its
        responses on the second loop, so reusing it would hang the initialize
        handshake instead of connecting.
        """
        client = Client(transport=PythonStdioTransport(script_path=stdio_script))

        async with client:
            result1 = await client.call_tool("pid")
            pid1: int = result1.data

        async def reuse() -> int:
            async with client:
                result = await client.call_tool("pid")
            return int(result.data)

        def reuse_on_new_loop() -> int:
            # Bounded so a reused foreign-loop session fails as a timeout here
            # rather than hanging the suite.
            return asyncio.run(asyncio.wait_for(reuse(), timeout=10))

        # Off-thread, so this test's loop stays running while the second one
        # connects: only the owning loop can tear the old connection down.
        pid2 = await asyncio.to_thread(reuse_on_new_loop)

        assert pid2 != pid1
        await wait_for_process_exit(pid1)

        # The second loop is closed by now; closing from this one must still
        # succeed rather than fail on a task it cannot await.
        await client.close()

    @pytest.mark.timeout(30)
    def test_stopped_owning_loop_keeps_the_connection(self, stdio_script):
        """A stopped loop can't run the teardown, so the connection stays its.

        Moving to another loop would otherwise forget a subprocess that nothing
        could stop anymore. The move is refused instead, and the owning loop
        can still close it.
        """
        client = Client(transport=PythonStdioTransport(script_path=stdio_script))

        async def use() -> int:
            async with client:
                result = await client.call_tool("pid")
            return int(result.data)

        def use_on_new_loop() -> int:
            return asyncio.run(asyncio.wait_for(use(), timeout=10))

        loop_a = asyncio.new_event_loop()
        try:
            pid1 = loop_a.run_until_complete(use())

            with pytest.raises(RuntimeError, match="stopped but not closed"):
                use_on_new_loop()
            assert psutil.pid_exists(pid1)

            # The transport owns the subprocess; the client keeps the refused
            # connect's error and would re-raise it on close().
            loop_a.run_until_complete(client.transport.close())
            loop_a.run_until_complete(wait_for_process_exit(pid1))
        finally:
            loop_a.close()

    @pytest.mark.timeout(30)
    @pytest.mark.parametrize("keep_alive", [True, False])
    async def test_refuses_a_different_event_loop_while_in_use(
        self, stdio_script, keep_alive
    ):
        transport = PythonStdioTransport(
            script_path=stdio_script, keep_alive=keep_alive
        )

        def connect_on_new_loop() -> None:
            async def connect() -> None:
                async with transport.connect_session():
                    pass

            asyncio.run(asyncio.wait_for(connect(), timeout=10))

        async with transport.connect_session() as session:
            with pytest.raises(RuntimeError, match="different event loop"):
                await asyncio.to_thread(connect_on_new_loop)
            assert (await session.list_tools()).tools

        await transport.close()

    async def test_keep_alive_starts_new_session_if_manually_closed(self, stdio_script):
        client = Client(transport=PythonStdioTransport(script_path=stdio_script))
        assert client.transport.keep_alive is True

        async with client:
            result1 = await client.call_tool("pid")
            pid1: int = result1.data

        await client.close()

        async with client:
            result2 = await client.call_tool("pid")
            pid2: int = result2.data

        assert pid1 != pid2

    async def test_keep_alive_maintains_session_if_reentered(self, stdio_script):
        client = Client(transport=PythonStdioTransport(script_path=stdio_script))
        assert client.transport.keep_alive is True

        async with client:
            result1 = await client.call_tool("pid")
            pid1: int = result1.data

            async with client:
                result2 = await client.call_tool("pid")
                pid2: int = result2.data

            result3 = await client.call_tool("pid")
            pid3: int = result3.data

        assert pid1 == pid2 == pid3

    async def test_close_session_and_try_to_use_client_raises_error(self, stdio_script):
        client = Client(transport=PythonStdioTransport(script_path=stdio_script))
        assert client.transport.keep_alive is True

        async with client:
            await client.close()
            with pytest.raises(RuntimeError, match="Client is not connected"):
                await client.call_tool("pid")

    async def test_session_task_failure_raises_immediately_on_enter(self):
        # Use a command that will fail to start
        client = Client(
            transport=StdioTransport(command="nonexistent_command", args=[])
        )

        # Should raise RuntimeError immediately, not defer until first use
        with pytest.raises(RuntimeError, match="Client failed to connect"):
            async with client:
                pass


@pytest.mark.timeout(15)
class TestSubprocessCrashRecovery:
    """Test that StdioTransport recovers after the subprocess crashes."""

    # Use a short init_timeout so tests fail fast instead of hanging if
    # stream-based dead-session detection is slow (e.g. on Windows where
    # pipe cleanup can lag after process termination).
    INIT_TIMEOUT = 3

    @pytest.fixture
    def stdio_script(self):
        return MINIMAL_STDIO_SERVER

    async def test_keep_alive_recovers_after_subprocess_crash(self, stdio_script):
        """When keep_alive=True and the subprocess dies, the next connection should start a fresh subprocess."""
        transport = PythonStdioTransport(script_path=stdio_script)
        client = Client(transport=transport, init_timeout=self.INIT_TIMEOUT)
        assert transport.keep_alive is True

        # First connection: get the PID of the subprocess
        async with client:
            result1 = await client.call_tool("pid")
            pid1: int = result1.data

        # Kill the subprocess to simulate a crash
        psutil.Process(pid1).kill()

        # Recovery is transparent: reconnecting eventually lands on a fresh
        # subprocess with a new pid, regardless of how many attempts the
        # stale-session teardown costs.
        pid2 = await recover_client_pid(client, pid1)

        assert pid1 != pid2

    async def test_keep_alive_false_recovers_after_subprocess_crash(self, stdio_script):
        """When keep_alive=False, crash recovery works because disconnect() is always called."""
        client = Client(
            transport=PythonStdioTransport(script_path=stdio_script, keep_alive=False),
            init_timeout=self.INIT_TIMEOUT,
        )

        async with client:
            result1 = await client.call_tool("pid")
            pid1: int = result1.data

        # Process should already be dead (keep_alive=False), but kill to be sure
        with pytest.raises(psutil.NoSuchProcess):
            psutil.Process(pid1).kill()

        # Next connection should work fine
        async with client:
            result2 = await client.call_tool("pid")
            pid2: int = result2.data

        assert pid1 != pid2

    async def test_multiple_consecutive_crashes(self, stdio_script):
        """Recovery works across multiple crash/reconnect cycles."""
        client = Client(
            transport=PythonStdioTransport(script_path=stdio_script),
            init_timeout=self.INIT_TIMEOUT,
        )
        pids: list[int] = []

        for _ in range(3):
            if pids:
                # After a crash, recovery is transparent — the next working
                # call lands on a fresh subprocess with a new pid.
                pid = await recover_client_pid(client, pids[-1])
            else:
                async with client:
                    result = await client.call_tool("pid")
                    pid = result.data
            pids.append(pid)

            # Kill the subprocess to force the next cycle to recover
            psutil.Process(pid).kill()

        # Each cycle should have started a new subprocess
        assert len(set(pids)) == 3

    async def test_crash_during_active_context(self, stdio_script):
        """When subprocess dies while the client context is open, recovery works on the next attempt."""
        client = Client(
            transport=PythonStdioTransport(script_path=stdio_script),
            init_timeout=self.INIT_TIMEOUT,
        )
        pid1: int = 0

        try:
            async with client:
                result = await client.call_tool("pid")
                pid1 = result.data
                # Kill while the context is still open
                psutil.Process(pid1).kill()
                # This call races the asynchronous kill: it may hit the dead
                # session and raise, or briefly still be served. Either outcome
                # is fine — what matters is that recovery works afterward.
                await client.call_tool("pid")
        except CRASH_RECOVERY_EXCEPTIONS:
            pass

        assert pid1 != 0, "First call should have succeeded before the crash"

        # Recovery: next connection starts a fresh subprocess
        pid2 = await recover_client_pid(client, pid1)

        assert pid1 != pid2

    async def test_proxy_recovers_after_stdio_crash(self, stdio_script):
        """A proxy server wrapping a stdio backend recovers after the backend crashes."""
        from fastmcp.server import create_proxy

        backend_client = Client(
            transport=PythonStdioTransport(script_path=stdio_script),
            init_timeout=self.INIT_TIMEOUT,
        )
        proxy = create_proxy(target=backend_client, name="test-proxy")

        # First call works
        result1 = await proxy.call_tool("pid")
        pid1 = int(result1.content[0].text)  # type: ignore[union-attr]  # ty:ignore[missing-union-attribute]

        # Kill the backend subprocess
        psutil.Process(pid1).kill()

        # Recovery is transparent: a call after the crash eventually succeeds on
        # a fresh backend subprocess with a new pid.
        pid2 = await recover_proxy_pid(proxy, pid1)

        assert pid1 != pid2

    async def test_concurrent_requests_during_crash(self, stdio_script):
        """Multiple concurrent callers fail cleanly when subprocess dies, then recovery works."""
        from fastmcp.server import create_proxy

        backend_client = Client(
            transport=PythonStdioTransport(script_path=stdio_script),
            init_timeout=self.INIT_TIMEOUT,
        )
        proxy = create_proxy(target=backend_client, name="test-proxy")

        # First call to get the PID
        result = await proxy.call_tool("pid")
        pid1 = int(result.content[0].text)  # type: ignore[union-attr]  # ty:ignore[missing-union-attribute]

        # Kill the subprocess
        psutil.Process(pid1).kill()

        # Fire several concurrent requests. Depending on how quickly the dead
        # session is detected and a replacement spawned, each caller either
        # fails cleanly or lands on the fresh subprocess — with a fast-starting
        # server, recovery can beat all five requests and the crash is fully
        # transparent. What must never happen: a hang (gather returning is the
        # proof), or a "success" served by the killed process.
        tasks = [proxy.call_tool("pid") for _ in range(5)]
        results = await asyncio.gather(*tasks, return_exceptions=True)

        for r in results:
            if not isinstance(r, Exception):
                served_by = int(r.content[0].text)  # type: ignore[union-attr]  # ty:ignore[missing-union-attribute]
                assert served_by != pid1, (
                    "call reported success from the killed subprocess"
                )

        # Recovery: a subsequent request must succeed on a fresh subprocess
        result = await proxy.call_tool("pid")
        pid2 = int(result.content[0].text)  # type: ignore[union-attr]  # ty:ignore[missing-union-attribute]
        assert pid1 != pid2

    async def test_clean_exit_recovers(self):
        """Recovery works when the subprocess exits cleanly (exit code 0), not just crashes."""
        client = Client(
            transport=PythonStdioTransport(
                script_path=MINIMAL_STDIO_SERVER,
                args=["--exit-after-calls", "2"],
            ),
            init_timeout=self.INIT_TIMEOUT,
        )

        async with client:
            result1 = await client.call_tool("pid")
            pid1: int = result1.data
            # Second call triggers delayed clean exit
            await client.call_tool("pid")

            # Wait for the subprocess to actually exit (it self-terminates
            # via a background timer ~0.1s after the second call) instead
            # of blindly sleeping past the worst case.
            await wait_for_process_exit(pid1)

        # Recovery after clean exit.
        #
        # The transport only notices a dead session once the SDK dispatcher's
        # read loop has observed EOF on the subprocess's stdout and set its
        # `_closed` flag (see `StdioTransport._is_session_dead`). The process
        # being gone does not imply that detection has happened yet: EOF has to
        # travel from the OS pipe through anyio's stream plumbing and then be
        # picked up by a separate read-loop task. On a loaded machine — notably
        # Windows CI running xdist workers on two cores — that can land after
        # `connect()` samples the flag, so the first attempt is routed to the
        # stale session and fails with CONNECTION_CLOSED, which in turn tears
        # the session down so the next attempt reconnects.
        #
        # Like the crash tests above, this asserts eventual recovery rather than
        # a fixed number of failed attempts: the failure is timing-dependent, so
        # retry instead. The invariant under test is that a cleanly-exited server
        # is replaced by a fresh subprocess, not how many attempts EOF detection
        # costs.
        pid2: int | None = None
        for _ in range(2):
            try:
                async with client:
                    result2 = await client.call_tool("pid")
                    pid2 = result2.data
                break
            except (MCPError, RuntimeError):
                continue

        assert pid2 is not None, "Client did not recover after a clean subprocess exit"
        assert pid1 != pid2

    async def test_crash_during_initialization(self, tmp_path):
        """Recovery works when subprocess crashes during the first connection attempt."""
        # Script that exits immediately — crashes before init completes
        crash_script = tmp_path / "crash_init.py"
        crash_script.write_text(
            inspect.cleandoc("""
            import sys
            sys.exit(1)
        """)
        )

        client = Client(
            transport=PythonStdioTransport(script_path=crash_script),
            init_timeout=self.INIT_TIMEOUT,
        )

        with pytest.raises(Exception):
            async with client:
                pass

        # Replace the same path with a working server. It delegates to the
        # minimal stdio server so the retry doesn't pay for a fastmcp import.
        crash_script.write_text(
            inspect.cleandoc(f"""
            import runpy

            runpy.run_path({str(MINIMAL_STDIO_SERVER)!r}, run_name="__main__")
        """)
        )

        # Recovery with the now-working script
        async with client:
            result = await client.call_tool("pid")
            assert isinstance(result.data, int)


@pytest.mark.subprocess_heavy
class TestLogFile:
    """Stderr capture, proven against a real FastMCP server.

    Unlike the rest of this module these spawn a full `import fastmcp`
    interpreter rather than the minimal stdlib server, because the point is
    that the log file captures a real server's stderr. That costs ~0.7s per
    spawn, so they run in the serial CI step.
    """

    @pytest.fixture
    def stdio_script_with_stderr(self, tmp_path):
        script = inspect.cleandoc('''
            import sys
            from fastmcp import FastMCP

            mcp = FastMCP()

            @mcp.tool
            def write_error(message: str) -> str:
                """Writes a message to stderr and returns it"""
                print(message, file=sys.stderr, flush=True)
                return message

            if __name__ == "__main__":
                mcp.run()
            ''')
        script_file = tmp_path / "stderr_script.py"
        script_file.write_text(script)
        return script_file

    async def test_log_file_parameter_accepted_by_stdio_transport(self, tmp_path):
        """Test that log_file parameter can be set on StdioTransport"""
        log_file_path = tmp_path / "errors.log"
        transport = StdioTransport(
            command="python", args=["script.py"], log_file=log_file_path
        )
        assert transport.log_file == log_file_path

    async def test_log_file_parameter_accepted_by_python_stdio_transport(
        self, tmp_path, stdio_script_with_stderr
    ):
        """Test that log_file parameter can be set on PythonStdioTransport"""
        log_file_path = tmp_path / "errors.log"
        transport = PythonStdioTransport(
            script_path=stdio_script_with_stderr, log_file=log_file_path
        )
        assert transport.log_file == log_file_path

    async def test_log_file_parameter_accepts_textio(self, tmp_path):
        """Test that log_file parameter can accept a TextIO object"""
        log_file_path = tmp_path / "errors.log"
        with open(log_file_path, "w") as log_file:
            transport = StdioTransport(
                command="python", args=["script.py"], log_file=log_file
            )
            assert transport.log_file == log_file

    async def test_log_file_captures_stderr_output_with_path(
        self, tmp_path, stdio_script_with_stderr
    ):
        """Test that stderr output is written to the log_file when using Path"""
        log_file_path = tmp_path / "errors.log"

        transport = PythonStdioTransport(
            script_path=stdio_script_with_stderr, log_file=log_file_path
        )
        client = Client(transport=transport)

        async with client:
            await client.call_tool("write_error", {"message": "Test error message"})

        content = await wait_for_log_content(log_file_path, "Test error message")
        assert "Test error message" in content

    async def test_log_file_captures_stderr_output_with_textio(
        self, tmp_path, stdio_script_with_stderr
    ):
        """Test that stderr output is written to the log_file when using TextIO"""
        log_file_path = tmp_path / "errors.log"

        with open(log_file_path, "w") as log_file:
            transport = PythonStdioTransport(
                script_path=stdio_script_with_stderr, log_file=log_file
            )
            client = Client(transport=transport)

            async with client:
                await client.call_tool(
                    "write_error", {"message": "Test error with TextIO"}
                )

            content = await wait_for_log_content(
                log_file_path, "Test error with TextIO"
            )

        assert "Test error with TextIO" in content

    async def test_log_file_none_uses_default_behavior(
        self, tmp_path, stdio_script_with_stderr
    ):
        """Test that log_file=None uses default stderr handling"""
        transport = PythonStdioTransport(
            script_path=stdio_script_with_stderr, log_file=None
        )
        client = Client(transport=transport)

        async with client:
            # Should work without error even without explicit log_file
            result = await client.call_tool(
                "write_error", {"message": "Default stderr"}
            )
            assert result.data == "Default stderr"

    async def test_log_file_from_a_python_server_is_valid_utf8(self, tmp_path):
        """Regression test for GH-5641: the captured stderr log decodes as
        UTF-8 even where the platform code page is not UTF-8."""
        script = tmp_path / "utf8_script.py"
        script.write_text(
            inspect.cleandoc("""
                import sys
                from fastmcp import FastMCP

                mcp = FastMCP()

                @mcp.tool
                def write_encoding() -> str:
                    print(f"utf8_mode={sys.flags.utf8_mode}", file=sys.stderr, flush=True)
                    return "ok"

                if __name__ == "__main__":
                    mcp.run()
            """),
            encoding="utf-8",
        )
        log_file_path = tmp_path / "errors.log"

        transport = PythonStdioTransport(script_path=script, log_file=log_file_path)
        client = Client(transport=transport)

        async with client:
            await client.call_tool("write_encoding", {})

        await wait_for_log_content(log_file_path, "utf8_mode=")
        content = log_file_path.read_text(encoding="utf-8")
        assert "utf8_mode=1" in content


class TestPythonTransportEnvironment:
    """The Python transports default the child to UTF-8 mode (GH-5641)."""

    def test_python_transports_default_the_child_to_utf8(self, tmp_path):
        script = tmp_path / "server.py"
        script.write_text("", encoding="utf-8")

        for transport in (
            PythonStdioTransport(script_path=script),
            FastMCPStdioTransport(script_path=script),
        ):
            assert transport.env == {"PYTHONUTF8": "1"}

        custom = PythonStdioTransport(
            script_path=script, env={"PYTHONUTF8": "0", "EXTRA": "kept"}
        )
        assert custom.env == {"PYTHONUTF8": "0", "EXTRA": "kept"}


class TestFastMCPTransportArguments:
    @pytest.mark.parametrize(
        ("args", "expected_tail"),
        [(None, []), ([], []), (["hello"], ["--", "hello"]), ([""], ["--", ""])],
    )
    def test_builds_script_arguments(
        self, tmp_path: Path, args: list[str] | None, expected_tail: list[str]
    ) -> None:
        script = tmp_path / "server.py"
        script.write_text("", encoding="utf-8")
        original_args = args.copy() if args is not None else None

        transport = FastMCPStdioTransport(script, args=args)

        assert transport.command == "fastmcp"
        assert transport.args == ["run", str(script), *expected_tail]
        assert args == original_args

    def test_omitted_arguments_keep_existing_command(self, tmp_path: Path) -> None:
        script = tmp_path / "server.py"
        script.write_text("", encoding="utf-8")

        transport = FastMCPStdioTransport(str(script))

        assert transport.args == ["run", str(script)]

    @pytest.mark.client_process
    @pytest.mark.parametrize(
        "args",
        [
            ["hello"],
            [""],
            ["--transport", "http", "two words", "", "雪", "--", "--literal"],
        ],
    )
    async def test_script_receives_arguments(
        self, tmp_path: Path, args: list[str]
    ) -> None:
        script = tmp_path / "server with spaces.py"
        script.write_text(
            inspect.cleandoc("""
                import sys
                from fastmcp import FastMCP

                arguments = sys.argv[1:]
                mcp = FastMCP()

                @mcp.tool
                def get_arguments() -> list[str]:
                    return arguments
            """),
            encoding="utf-8",
        )
        transport = FastMCPStdioTransport(
            script,
            args=args,
            env={
                "FASTMCP_SHOW_SERVER_BANNER": "false",
                "FASTMCP_CHECK_FOR_UPDATES": "off",
            },
            keep_alive=False,
        )

        async with Client(transport) as client:
            result = await client.call_tool("get_arguments")

        assert result.data == args
