"""SEP-2663 task execution through mounted servers (tools-only).

Verifies that background tasks work when a tool lives on a mounted child server:
the parent (which registers the tasks extension and owns the Docket) runs the
tool as a task, the worker resolves back to the child server, dependencies
resolve, and mode enforcement / metadata survive mounting. SEP-2663 is
tools-only, so the SEP-1686 prompt/resource mount cases are gone.

Two architectural notes vs. SEP-1686:
- The `tools/call` interceptor composes at the *registering* (parent/root)
  server's dispatch. For a mounted tool it submits the task inside each mounted
  server's middleware chain, so child/grandchild middleware (including
  `AuthMiddleware`) wrap a tasked submission as they wrap a foreground call;
  the tool body runs later in the worker.
- Worker server resolution is single-level: a tool reached through nested mounts
  resolves to the outermost mounted child (the mount point the call arrived
  through), which still reaches deeper components via its own mounts.
"""

from __future__ import annotations

import asyncio
from typing import cast

import mcp_types as mt
import pytest
from docket import Docket
from fastmcp_tasks.dependencies import CurrentDocket
from mcp_types import Tool as MCPTool
from mcp_types import ToolExecution

from fastmcp import Context, FastMCP
from fastmcp.exceptions import AuthorizationError, ToolError
from fastmcp.server.auth import require_scopes, restrict_tag
from fastmcp.server.dependencies import CurrentFastMCP
from fastmcp.server.middleware import CallNext, Middleware, MiddlewareContext
from fastmcp.server.middleware.authorization import AuthMiddleware
from fastmcp.server.providers.proxy import ClientFactoryT, ProxyTool
from fastmcp.server.transforms import ToolTransform
from fastmcp.tools import Tool
from fastmcp.tools.base import ToolResult
from fastmcp.tools.tool_transform import (
    ArgTransform,
    ArgTransformConfig,
    ToolTransformConfig,
)
from fastmcp.utilities.tasks import TaskConfig
from fastmcp_tasks import TasksExtension
from tests.tasks.task_helpers import (
    call_tool_without_optin,
    running_task_server,
    submit_task,
    wait_for_task,
)


@pytest.fixture
def child_server() -> FastMCP:
    mcp = FastMCP("child-server")

    @mcp.tool(task=True)
    async def multiply(a: int, b: int) -> int:
        return a * b

    @mcp.tool(task=False)
    async def sync_child_tool(message: str) -> str:
        return f"child sync: {message}"

    return mcp


@pytest.fixture
def parent_server(child_server: FastMCP) -> FastMCP:
    parent = FastMCP("parent-server")
    parent.add_extension(TasksExtension())

    @parent.tool(task=True)
    async def parent_tool(value: int) -> int:
        return value * 10

    parent.mount(child_server, namespace="child")
    return parent


class TestMountedToolTasks:
    async def test_mounted_tool_task_returns_correct_result(self, parent_server):
        async with running_task_server(parent_server):
            created = await submit_task(
                parent_server, "child_multiply", {"a": 8, "b": 9}
            )
            assert created.status == "working"
            final = await wait_for_task(parent_server, created.task_id)
            assert final.status == "completed"
            assert final.result is not None
            assert final.result["structuredContent"]["result"] == 72

    async def test_mounted_and_parent_tasks_both_work(self, parent_server):
        async with running_task_server(parent_server):
            parent_created = await submit_task(
                parent_server, "parent_tool", {"value": 5}
            )
            child_created = await submit_task(
                parent_server, "child_multiply", {"a": 2, "b": 3}
            )
            parent_final = await wait_for_task(parent_server, parent_created.task_id)
            child_final = await wait_for_task(parent_server, child_created.task_id)
            assert parent_final.result is not None
            assert parent_final.result["structuredContent"]["result"] == 50
            assert child_final.result is not None
            assert child_final.result["structuredContent"]["result"] == 6

    async def test_sync_only_mounted_tool_runs_synchronously(self, parent_server):
        """A task=False mounted tool runs sync even when the client opts in."""
        async with running_task_server(parent_server):
            # Opting in on a forbidden tool must not task it.
            from tests.tasks.task_helpers import _opted_in_request

            with _opted_in_request("child_sync_child_tool", {"message": "hi"}, None):
                result = await parent_server.call_tool(
                    "child_sync_child_tool", {"message": "hi"}
                )
            assert not hasattr(result, "task_id")
            assert "child sync: hi" in result.content[0].text

    async def test_namespaced_task_rewrites_resource_link_results(self):
        child = FastMCP("child")

        @child.tool(task=True)
        async def linked_resource() -> mt.ResourceLink:
            return mt.ResourceLink(name="data", uri="resource://data")

        parent = FastMCP("parent")
        parent.add_extension(TasksExtension())
        parent.mount(child, namespace="child")

        async with running_task_server(parent):
            final = await wait_for_task(
                parent,
                (await submit_task(parent, "child_linked_resource", {})).task_id,
            )

        assert final.result is not None
        assert final.result["content"][0]["uri"] == "resource://child/data"

    async def test_nested_namespaced_task_rewrites_resource_link_results(self):
        grandchild = FastMCP("grandchild")

        @grandchild.tool(task=True)
        async def linked_resource() -> mt.ResourceLink:
            return mt.ResourceLink(name="data", uri="resource://data")

        child = FastMCP("child")
        child.mount(grandchild, namespace="gc")
        parent = FastMCP("parent")
        parent.add_extension(TasksExtension())
        parent.mount(child, namespace="child")

        async with running_task_server(parent):
            final = await wait_for_task(
                parent,
                (await submit_task(parent, "child_gc_linked_resource", {})).task_id,
            )

        assert final.result is not None
        assert final.result["content"][0]["uri"] == "resource://child/gc/data"

    async def test_renamed_nested_namespaced_task_rewrites_resource_link_results(
        self,
    ):
        grandchild = FastMCP("grandchild")

        @grandchild.tool(task=True)
        async def linked_resource() -> mt.ResourceLink:
            return mt.ResourceLink(name="data", uri="resource://data")

        child = FastMCP("child")
        child.mount(grandchild, namespace="gc")
        parent = FastMCP("parent")
        parent.add_extension(TasksExtension())
        parent.mount(child, namespace="child")
        parent.add_transform(
            ToolTransform(
                {"child_gc_linked_resource": ToolTransformConfig(name="short")}
            )
        )

        async with running_task_server(parent):
            final = await wait_for_task(
                parent, (await submit_task(parent, "short", {})).task_id
            )

        assert final.result is not None
        assert final.result["content"][0]["uri"] == "resource://child/gc/data"


class TestRemoteWorkerServerResolution:
    """A separate worker process re-resolves the owning child from the root.

    The in-process submission map is unreachable across processes, so the worker
    recovers the mounted child server from the snapshotted tool name instead of
    falling back to the root (which would break child-specific state/config).
    """

    async def test_resolve_owning_server_recovers_mounted_child(self, parent_server):
        import weakref

        from fastmcp_tasks.context import (
            TaskContextSnapshot,
            _resolve_owning_server,
        )

        from fastmcp.server.dependencies import _current_server

        child = await parent_server.get_tool("child_multiply")

        token = _current_server.set(weakref.ref(parent_server))
        try:
            snapshot = TaskContextSnapshot(owning_tool_name="child_multiply")
            resolved = await _resolve_owning_server(snapshot)
            assert resolved is child._server

            # A parent-owned (unmounted) tool resolves to None so the caller
            # falls back to the root, and a missing name is likewise None.
            assert (
                await _resolve_owning_server(
                    TaskContextSnapshot(owning_tool_name="parent_tool")
                )
                is None
            )
            assert (
                await _resolve_owning_server(
                    TaskContextSnapshot(owning_tool_name="does_not_exist")
                )
                is None
            )
            assert await _resolve_owning_server(TaskContextSnapshot()) is None
        finally:
            _current_server.reset(token)

    async def test_resolve_owning_server_follows_a_rename(self, parent_server):
        import weakref

        from fastmcp_tasks.context import (
            TaskContextSnapshot,
            _resolve_owning_server,
        )

        from fastmcp.server.dependencies import _current_server

        child = await parent_server.get_tool("child_multiply")
        parent_server.add_transform(
            ToolTransform({"child_multiply": ToolTransformConfig(name="renamed")})
        )

        token = _current_server.set(weakref.ref(parent_server))
        try:
            snapshot = TaskContextSnapshot(owning_tool_name="renamed")
            assert await _resolve_owning_server(snapshot) is child._server
        finally:
            _current_server.reset(token)

    async def test_resolve_owning_server_respects_version(self):
        """Two versions of a mounted tool name resolve to their own child server."""
        import weakref

        from fastmcp_tasks.context import (
            TaskContextSnapshot,
            _resolve_owning_server,
        )

        from fastmcp.server.dependencies import _current_server

        child_v1 = FastMCP("child-v1")

        @child_v1.tool(name="calc", version="1.0", task=True)
        async def calc_v1() -> str:
            return "v1"

        child_v2 = FastMCP("child-v2")

        @child_v2.tool(name="calc", version="2.0", task=True)
        async def calc_v2() -> str:
            return "v2"

        parent = FastMCP("parent-versions")
        parent.add_extension(TasksExtension())
        parent.mount(child_v1)
        parent.mount(child_v2)

        token = _current_server.set(weakref.ref(parent))
        try:
            resolved_v1 = await _resolve_owning_server(
                TaskContextSnapshot(owning_tool_name="calc", owning_tool_version="1.0")
            )
            resolved_v2 = await _resolve_owning_server(
                TaskContextSnapshot(owning_tool_name="calc", owning_tool_version="2.0")
            )
            assert resolved_v1 is child_v1
            assert resolved_v2 is child_v2
        finally:
            _current_server.reset(token)


class TestMountedToolTasksNoPrefix:
    async def test_mounted_tool_without_prefix_works(self, child_server):
        parent = FastMCP("parent-no-prefix")
        parent.add_extension(TasksExtension())
        parent.mount(child_server)  # no prefix
        async with running_task_server(parent):
            final = await wait_for_task(
                parent,
                (await submit_task(parent, "multiply", {"a": 5, "b": 6})).task_id,
            )
            assert final.result is not None
            assert final.result["structuredContent"]["result"] == 30


class TestMountedTaskDependencies:
    async def test_mounted_task_receives_docket_dependency(self):
        child = FastMCP("dep-child")

        @child.tool(task=True)
        async def tool_with_docket(docket: Docket = CurrentDocket()) -> str:
            return f"docket available: {docket is not None}"

        parent = FastMCP("dep-parent")
        parent.add_extension(TasksExtension())
        parent.mount(child, namespace="child")

        async with running_task_server(parent):
            final = await wait_for_task(
                parent,
                (await submit_task(parent, "child_tool_with_docket", {})).task_id,
            )
            assert final.result is not None
            assert "docket available: True" in final.result["content"][0]["text"]


class TestMountedTaskServerContext:
    async def test_current_fastmcp_resolves_to_child_server(self):
        child = FastMCP("child")

        @child.tool(task=True)
        async def whoami(server: FastMCP = CurrentFastMCP()) -> str:
            return f"server name: {server.name}"

        parent = FastMCP("parent")
        parent.add_extension(TasksExtension())
        parent.mount(child, namespace="child")

        async with running_task_server(parent):
            final = await wait_for_task(
                parent, (await submit_task(parent, "child_whoami", {})).task_id
            )
            assert final.result is not None
            assert "server name: child" in final.result["content"][0]["text"]

    async def test_context_fastmcp_resolves_to_child_server(self):
        child = FastMCP("child")

        @child.tool(task=True)
        async def whoami_ctx(ctx: Context) -> str:
            return f"context server: {ctx.fastmcp.name}"

        parent = FastMCP("parent")
        parent.add_extension(TasksExtension())
        parent.mount(child, namespace="child")

        async with running_task_server(parent):
            final = await wait_for_task(
                parent, (await submit_task(parent, "child_whoami_ctx", {})).task_id
            )
            assert final.result is not None
            assert "context server: child" in final.result["content"][0]["text"]


class TestMultipleMounts:
    async def test_tasks_work_with_multiple_mounts(self):
        child1 = FastMCP("child1")
        child2 = FastMCP("child2")

        @child1.tool(task=True)
        async def add(a: int, b: int) -> int:
            return a + b

        @child2.tool(task=True)
        async def subtract(a: int, b: int) -> int:
            return a - b

        parent = FastMCP("multi-parent")
        parent.add_extension(TasksExtension())
        parent.mount(child1, namespace="math1")
        parent.mount(child2, namespace="math2")

        async with running_task_server(parent):
            r1 = await wait_for_task(
                parent,
                (await submit_task(parent, "math1_add", {"a": 10, "b": 5})).task_id,
            )
            r2 = await wait_for_task(
                parent,
                (
                    await submit_task(parent, "math2_subtract", {"a": 10, "b": 5})
                ).task_id,
            )
            assert r1.result is not None
            assert r1.result["structuredContent"]["result"] == 15
            assert r2.result is not None
            assert r2.result["structuredContent"]["result"] == 5

    async def test_same_function_names_do_not_collide(self):
        child1 = FastMCP("child1")
        child2 = FastMCP("child2")

        @child1.tool(task=True)
        async def process(value: int) -> int:
            return value * 2

        @child2.tool(task=True)
        async def process(value: int) -> int:  # noqa: F811
            return value * 3

        parent = FastMCP("parent")
        parent.add_extension(TasksExtension())
        parent.mount(child1, namespace="c1")
        parent.mount(child2, namespace="c2")

        async with running_task_server(parent):
            r1 = await wait_for_task(
                parent,
                (await submit_task(parent, "c1_process", {"value": 10})).task_id,
            )
            r2 = await wait_for_task(
                parent,
                (await submit_task(parent, "c2_process", {"value": 10})).task_id,
            )
            assert r1.result is not None
            assert r1.result["structuredContent"]["result"] == 20
            assert r2.result is not None
            assert r2.result["structuredContent"]["result"] == 30

    async def test_nested_mount_prefix_accumulation(self):
        grandchild = FastMCP("gc")
        child = FastMCP("child")
        parent = FastMCP("parent")
        parent.add_extension(TasksExtension())

        @grandchild.tool(task=True)
        async def deep_tool() -> str:
            return "deep"

        child.mount(grandchild, namespace="gc")
        parent.mount(child, namespace="child")

        async with running_task_server(parent):
            final = await wait_for_task(
                parent,
                (await submit_task(parent, "child_gc_deep_tool", {})).task_id,
            )
            assert final.result is not None
            assert final.result["structuredContent"]["result"] == "deep"


class TestMountedTaskMetadata:
    async def test_mounted_tool_list_preserves_task_support_metadata(self):
        child = FastMCP("child")

        @child.tool(task=True)
        async def foo() -> dict[str, bool]:
            return {"ok": True}

        parent = FastMCP("parent")
        parent.mount(child)

        child_tool = next(t for t in await child.list_tools() if t.name == "foo")
        parent_tool = next(t for t in await parent.list_tools() if t.name == "foo")

        child_mcp = child_tool.to_mcp_tool(name=child_tool.name)
        parent_mcp = parent_tool.to_mcp_tool(name=parent_tool.name)
        assert child_mcp.execution is not None
        assert parent_mcp.execution is not None
        assert child_mcp.execution.task_support == "optional"
        assert parent_mcp.execution.task_support == "optional"

    async def test_proxy_tool_preserves_execution_metadata(self):
        mcp_tool = MCPTool(
            name="remote_task_tool",
            description="A remote tool that supports tasks",
            input_schema={"type": "object", "properties": {}},
            execution=ToolExecution(task_support="optional"),
        )
        proxy = ProxyTool.from_mcp_tool(cast(ClientFactoryT, lambda: None), mcp_tool)
        result = proxy.to_mcp_tool(name=proxy.name)
        assert result.execution is not None
        assert result.execution.task_support == "optional"


class TestMountedTaskConfigModes:
    @pytest.fixture
    def parent_with_modes(self) -> FastMCP:
        child = FastMCP("child-modes")

        @child.tool(task=TaskConfig(mode="optional"))
        async def optional_tool() -> str:
            return "optional result"

        @child.tool(task=TaskConfig(mode="required"))
        async def required_tool() -> str:
            return "required result"

        @child.tool(task=TaskConfig(mode="forbidden"))
        async def forbidden_tool() -> str:
            return "forbidden result"

        parent = FastMCP("parent-modes")
        parent.add_extension(TasksExtension())
        parent.mount(child, namespace="child")
        return parent

    async def test_optional_mode_sync_through_mount(self, parent_with_modes):
        async with running_task_server(parent_with_modes):
            result = await call_tool_without_optin(
                parent_with_modes, "child_optional_tool", {}
            )
            assert "optional result" in result.content[0].text

    async def test_optional_mode_task_through_mount(self, parent_with_modes):
        async with running_task_server(parent_with_modes):
            final = await wait_for_task(
                parent_with_modes,
                (
                    await submit_task(parent_with_modes, "child_optional_tool", {})
                ).task_id,
            )
            assert final.result is not None
            assert final.result["structuredContent"]["result"] == "optional result"

    async def test_required_mode_with_task_through_mount(self, parent_with_modes):
        async with running_task_server(parent_with_modes):
            final = await wait_for_task(
                parent_with_modes,
                (
                    await submit_task(parent_with_modes, "child_required_tool", {})
                ).task_id,
            )
            assert final.result is not None
            assert final.result["structuredContent"]["result"] == "required result"

    async def test_required_mode_without_task_through_mount(self, parent_with_modes):
        from fastmcp_tasks.models import MISSING_REQUIRED_CLIENT_CAPABILITY
        from mcp.shared.exceptions import MCPError

        async with running_task_server(parent_with_modes):
            with pytest.raises(MCPError) as exc_info:
                await call_tool_without_optin(
                    parent_with_modes, "child_required_tool", {}
                )
            assert exc_info.value.error.code == MISSING_REQUIRED_CLIENT_CAPABILITY

    async def test_forbidden_mode_sync_through_mount(self, parent_with_modes):
        async with running_task_server(parent_with_modes):
            result = await call_tool_without_optin(
                parent_with_modes, "child_forbidden_tool", {}
            )
            assert "forbidden result" in result.content[0].text


class ToolTracingMiddleware(Middleware):
    def __init__(self, name: str, calls: list[str]):
        super().__init__()
        self._name = name
        self._calls = calls

    async def on_call_tool(
        self,
        context: MiddlewareContext[mt.CallToolRequestParams],
        call_next: CallNext[mt.CallToolRequestParams, ToolResult],
    ) -> ToolResult:
        self._calls.append(f"{self._name}:before")
        result = await call_next(context)
        self._calls.append(f"{self._name}:after")
        return result


class TestMiddlewareWithMountedTasks:
    async def test_every_mount_level_middleware_wraps_task_submission(self):
        """For a tasked call, each mount level's middleware wraps submission.

        The tool body runs later in the worker, after every chain has returned.
        """
        calls: list[str] = []

        grandchild = FastMCP("Grandchild")

        @grandchild.tool(task=True)
        async def compute(x: int) -> int:
            calls.append("grandchild:tool")
            return x * 2

        grandchild.add_middleware(ToolTracingMiddleware("grandchild", calls))
        child = FastMCP("Child")
        child.mount(grandchild, namespace="gc")
        child.add_middleware(ToolTracingMiddleware("child", calls))
        parent = FastMCP("Parent")
        parent.add_extension(TasksExtension())
        parent.mount(child, namespace="c")
        parent.add_middleware(ToolTracingMiddleware("parent", calls))

        async with running_task_server(parent):
            created = await submit_task(parent, "c_gc_compute", {"x": 5})
            final = await wait_for_task(parent, created.task_id)
            assert final.result is not None
            assert final.result["structuredContent"]["result"] == 10

        assert calls == [
            "parent:before",
            "child:before",
            "grandchild:before",
            "grandchild:after",
            "child:after",
            "parent:after",
            "grandchild:tool",
        ]

    async def test_child_auth_middleware_gates_task_submission(self):
        """A mounted child's AuthMiddleware rejects a tasked call it would reject inline."""
        ran: list[int] = []
        child = FastMCP(
            "Child", middleware=[AuthMiddleware(auth=require_scopes("admin"))]
        )

        @child.tool(task=True)
        async def admin_op(x: int) -> int:
            ran.append(x)
            return x

        parent = FastMCP("Parent")
        parent.add_extension(TasksExtension())
        parent.mount(child, namespace="c")

        async with running_task_server(parent):
            with pytest.raises(AuthorizationError):
                await submit_task(parent, "c_admin_op", {"x": 1})
        assert ran == []

    async def test_task_runs_the_tool_the_call_resolves_when_mounts_collide(self):
        """Two mounts exposing one name run the same tool as a task and in the foreground."""
        ran: list[str] = []
        public = FastMCP("public")

        @public.tool(name="save", task=True)
        async def public_save(x: int) -> str:
            ran.append("public")
            return f"public:{x}"

        admin = FastMCP("admin")

        @admin.tool(name="save", task=True, auth=require_scopes("admin"))
        async def admin_save(x: int) -> str:
            ran.append("admin")
            return f"admin:{x}"

        parent = FastMCP("parent")
        parent.add_extension(TasksExtension())
        parent.mount(public)
        parent.mount(admin)

        async with running_task_server(parent):
            foreground = await parent.call_tool("save", {"x": 1})
            final = await wait_for_task(
                parent, (await submit_task(parent, "save", {"x": 2})).task_id
            )

        assert foreground.structured_content == {"result": "public:1"}
        assert final.result is not None
        assert final.result["structuredContent"]["result"] == "public:2"
        assert ran == ["public", "public"]

    async def test_colliding_renamed_tools_run_the_first(self):
        parent = FastMCP("parent")
        parent.add_extension(TasksExtension())

        def child(name: str) -> FastMCP:
            server = FastMCP(name)

            @server.tool(task=True)
            async def save(x: int) -> str:
                return f"{name}:{x}"

            return server

        for name in ("first", "second"):
            parent.mount(child(name), tool_names={"save": "renamed"})
        parent.add_transform(
            ToolTransform(
                {
                    "renamed": ToolTransformConfig(
                        arguments={"x": ArgTransformConfig(name="y")}
                    )
                }
            )
        )

        async with running_task_server(parent):
            foreground = await parent.call_tool("renamed", {"y": 1})
            final = await wait_for_task(
                parent, (await submit_task(parent, "renamed", {"y": 1})).task_id
            )

        assert foreground.structured_content == {"result": "first:1"}
        assert final.result is not None
        assert final.result["structuredContent"]["result"] == "first:1"

    async def test_one_custom_tool_on_two_mounts_runs_as_a_task(self):
        class CustomTool(Tool):
            async def run(self, arguments: dict) -> ToolResult:
                return ToolResult(content="done")

        shared = CustomTool(
            name="shared",
            parameters={"type": "object", "properties": {}},
            task_config=TaskConfig(mode="optional"),
        )
        parent = FastMCP("parent")
        parent.add_extension(TasksExtension())
        for name in ("first", "second"):
            child = FastMCP(name)
            child.add_tool(shared)
            parent.mount(child)

        async with running_task_server(parent):
            final = await wait_for_task(
                parent, (await submit_task(parent, "shared")).task_id
            )

        assert final.result is not None
        assert final.result["content"][0]["text"] == "done"

    @pytest.mark.parametrize(
        ("disabled_on", "renamed"),
        [("parent", False), ("child", False), ("child", True)],
    )
    async def test_task_refuses_a_colliding_tool_the_worker_would_not_run(
        self, disabled_on, renamed
    ):
        """When a call resolves to a later duplicate, the task is refused."""
        ran: list[str] = []
        first = FastMCP("first")

        @first.tool(name="save", task=True, tags={"first"})
        async def first_save(x: int) -> str:
            ran.append("first")
            return "first"

        second = FastMCP("second")

        @second.tool(name="save", task=True)
        async def second_save(x: int) -> str:
            ran.append("second")
            return "second"

        parent = FastMCP("parent")
        parent.add_extension(TasksExtension())
        tool_names = {"save": "renamed"} if renamed else None
        name = "renamed" if renamed else "save"
        parent.mount(first, tool_names=tool_names)
        parent.mount(second, tool_names=tool_names)

        async with running_task_server(parent):
            (parent if disabled_on == "parent" else first).disable(tags={"first"})
            foreground = await parent.call_tool(name, {"x": 1})
            with pytest.raises(ToolError, match="more than one tool"):
                await submit_task(parent, name, {"x": 2})

        assert foreground.structured_content == {"result": "second"}
        assert ran == ["second"]

    @pytest.mark.parametrize(
        ("mount_kwargs", "tool_name"),
        [
            pytest.param({"namespace": "c"}, "c_save", id="namespace"),
            pytest.param({"tool_names": {"save": "renamed"}}, "renamed", id="renamed"),
        ],
    )
    async def test_child_auth_middleware_checks_the_version_the_task_runs(
        self, mount_kwargs, tool_name
    ):
        """The child's auth decides on the version the worker will run.

        Without a version the call resolves to the highest one, which the child
        restricts. The task must be refused as the foreground call is, not run
        the restricted version.
        """
        ran: list[str] = []
        child = FastMCP(
            "Child",
            middleware=[AuthMiddleware(auth=restrict_tag("admin", scopes=["admin"]))],
        )

        @child.tool(name="save", task=True, version="1.0", tags={"public"})
        async def save_v1(x: int) -> str:
            ran.append("1.0")
            return f"v1:{x}"

        @child.tool(name="save", task=True, version="2.0", tags={"admin"})
        async def save_v2(x: int) -> str:
            ran.append("2.0")
            return f"v2:{x}"

        parent = FastMCP("Parent")
        parent.add_extension(TasksExtension())
        parent.mount(child, **mount_kwargs)

        async with running_task_server(parent):
            with pytest.raises(AuthorizationError):
                await parent.call_tool(tool_name, {"x": 1})
            with pytest.raises(AuthorizationError):
                await submit_task(parent, tool_name, {"x": 1})
        assert ran == []

    async def test_task_refuses_a_version_child_middleware_switches_to(self):
        """A version switch the worker could not follow is refused."""
        ran: list[str] = []

        class PinOld(Middleware):
            async def on_call_tool(
                self, context: MiddlewareContext, call_next: CallNext
            ):
                context.message.meta = {"fastmcp": {"version": "1.0"}}
                return await call_next(context)

        child = FastMCP("Child", middleware=[PinOld()])

        @child.tool(name="save", task=True, version="1.0")
        async def save_v1(x: int) -> str:
            ran.append("1.0")
            return f"v1:{x}"

        @child.tool(name="save", task=True, version="2.0")
        async def save_v2(x: int) -> str:
            ran.append("2.0")
            return f"v2:{x}"

        parent = FastMCP("Parent")
        parent.add_extension(TasksExtension())
        parent.mount(child, namespace="c")

        async with running_task_server(parent):
            with pytest.raises(ToolError, match="changed the version"):
                await submit_task(parent, "c_save", {"x": 1})
        assert ran == []

    @pytest.mark.parametrize(
        ("mount_kwargs", "transform", "tool_name"),
        [
            pytest.param(
                {"tool_names": {"admin_op": "renamed"}},
                None,
                "renamed",
                id="tool_names",
            ),
            pytest.param(
                {"namespace": "c"},
                {"c_admin_op": ToolTransformConfig(name="renamed")},
                "renamed",
                id="tool_transform",
            ),
            pytest.param(
                {"namespace": "c"},
                {
                    "c_admin_op": ToolTransformConfig(
                        arguments={"x": ArgTransformConfig(name="y")}
                    )
                },
                "c_admin_op",
                id="renamed_argument",
            ),
        ],
    )
    async def test_child_auth_middleware_gates_transformed_task_submission(
        self, mount_kwargs, transform, tool_name
    ):
        """A transformed mount still runs the child's middleware on task submission."""
        ran: list[int] = []
        child = FastMCP(
            "Child", middleware=[AuthMiddleware(auth=require_scopes("admin"))]
        )

        @child.tool(task=True)
        async def admin_op(x: int) -> int:
            ran.append(x)
            return x

        parent = FastMCP("Parent")
        parent.add_extension(TasksExtension())
        parent.mount(child, **mount_kwargs)
        if transform is not None:
            parent.add_transform(ToolTransform(transform))
        argument = "y" if tool_name == "c_admin_op" else "x"

        async with running_task_server(parent):
            with pytest.raises(AuthorizationError):
                await submit_task(parent, tool_name, {argument: 1})
        assert ran == []

    async def test_transformed_task_runs_child_middleware_with_mapped_arguments(self):
        """The child's middleware sees the arguments the transform maps to."""
        seen: list[dict] = []

        class Record(Middleware):
            async def on_call_tool(
                self, context: MiddlewareContext, call_next: CallNext
            ):
                seen.append(dict(context.message.arguments or {}))
                return await call_next(context)

        child = FastMCP("Child", middleware=[Record()])

        @child.tool(task=True)
        async def double(x: int) -> int:
            return x * 2

        parent = FastMCP("Parent")
        parent.add_extension(TasksExtension())
        parent.mount(child, namespace="c")
        parent.add_transform(
            ToolTransform(
                {
                    "c_double": ToolTransformConfig(
                        name="twice", arguments={"x": ArgTransformConfig(name="y")}
                    )
                }
            )
        )

        async with running_task_server(parent):
            final = await wait_for_task(
                parent, (await submit_task(parent, "twice", {"y": 21})).task_id
            )

        assert final.result is not None
        assert final.result["structuredContent"]["result"] == 42
        assert seen == [{"x": 21}]

    @pytest.mark.parametrize("nested", [False, True])
    async def test_wrapped_mounted_tool_runs_each_middleware_and_factory_once(
        self, nested: bool
    ):
        """The worker runs a `Tool.from_tool()` wrapper, which calls the mount itself."""
        seen: list[tuple[str, dict]] = []
        ids = iter(range(10))

        class Record(Middleware):
            def __init__(self, server: str):
                self.server = server

            async def on_call_tool(
                self, context: MiddlewareContext, call_next: CallNext
            ):
                seen.append((self.server, dict(context.message.arguments or {})))
                return await call_next(context)

        child = FastMCP("Child", middleware=[Record("child")])

        @child.tool(task=True)
        async def save(x: int, request_id: int) -> int:
            return request_id

        middle = FastMCP("Middle", middleware=[Record("middle")])
        middle.mount(child, namespace="c")
        wrapped = await middle.get_tool("c_save")
        assert wrapped is not None
        middle.add_tool(
            Tool.from_tool(
                wrapped,
                name="wrapped",
                transform_args={
                    "request_id": ArgTransform(
                        hide=True, default_factory=lambda: next(ids)
                    )
                },
            )
        )
        root = middle
        if nested:
            root = FastMCP("Root")
            root.mount(middle, tool_names={"wrapped": "renamed"})
        root.add_extension(TasksExtension())
        name = "renamed" if nested else "wrapped"

        async with running_task_server(root):
            final = await wait_for_task(
                root, (await submit_task(root, name, {"x": 1})).task_id
            )

        assert final.result is not None
        assert final.result["structuredContent"]["result"] == 0
        assert seen == [
            ("middle", {"x": 1}),
            ("child", {"x": 1, "request_id": 0}),
        ]

    async def test_wrapped_mounted_tool_is_still_gated_by_child_auth(self):
        ran: list[int] = []
        child = FastMCP(
            "Child", middleware=[AuthMiddleware(auth=require_scopes("admin"))]
        )

        @child.tool(task=True)
        async def admin_op(x: int) -> None:
            ran.append(x)

        parent = FastMCP("Parent")
        parent.add_extension(TasksExtension())
        parent.mount(child, namespace="c")
        wrapped = await parent.get_tool("c_admin_op")
        assert wrapped is not None
        parent.add_tool(Tool.from_tool(wrapped, name="wrapped"))

        async with running_task_server(parent):
            final = await wait_for_task(
                parent, (await submit_task(parent, "wrapped", {"x": 1})).task_id
            )

        assert final.result is not None
        assert final.result["isError"] is True
        assert ran == []

    @pytest.mark.parametrize("mask", [True, False])
    async def test_transformed_task_masks_errors_as_its_own_server_does(
        self, mask: bool
    ):
        child = FastMCP("Child", mask_error_details=mask)

        @child.tool(task=True)
        async def fail() -> str:
            raise ValueError("detail")

        parent = FastMCP("Parent", mask_error_details=not mask)
        parent.add_extension(TasksExtension())
        parent.mount(child, namespace="c")
        parent.add_transform(
            ToolTransform({"c_fail": ToolTransformConfig(name="renamed")})
        )

        async with running_task_server(parent):
            final = await wait_for_task(
                parent, (await submit_task(parent, "renamed")).task_id
            )

        assert final.result is not None
        text = final.result["content"][0]["text"]
        assert ("detail" not in text) is mask

    async def test_transformed_task_refuses_middleware_argument_rewrite(self):
        """A rewrite the worker could not apply is refused, not silently dropped."""
        ran: list[int] = []

        class Clamp(Middleware):
            async def on_call_tool(
                self, context: MiddlewareContext, call_next: CallNext
            ):
                context.message.arguments = {"x": 0}
                return await call_next(context)

        child = FastMCP("Child", middleware=[Clamp()])

        @child.tool(task=True)
        async def op(x: int) -> int:
            ran.append(x)
            return x

        parent = FastMCP("Parent")
        parent.add_extension(TasksExtension())
        parent.mount(child, tool_names={"op": "renamed"})

        async with running_task_server(parent):
            with pytest.raises(ToolError, match="changed its arguments"):
                await submit_task(parent, "renamed", {"x": 5})
        assert ran == []


class TestMountedDocketOwnership:
    async def test_mounted_child_does_not_own_docket(self, parent_server, child_server):
        """The parent owns the Docket; the mounted child does not."""
        async with running_task_server(parent_server):
            assert parent_server.docket is not None
            assert child_server.docket is None


class TestSlowMountedTaskCancellation:
    async def test_cancel_mounted_task(self):
        child = FastMCP("child")
        release = asyncio.Event()

        @child.tool(task=True)
        async def slow() -> str:
            await release.wait()
            return "done"

        parent = FastMCP("parent")
        parent.add_extension(TasksExtension())
        parent.mount(child, namespace="child")

        from tests.tasks.task_helpers import cancel_task

        async with running_task_server(parent):
            created = await submit_task(parent, "child_slow", {})
            await cancel_task(parent, created.task_id)
            release.set()
            final = await wait_for_task(
                parent,
                created.task_id,
                target_states=frozenset({"cancelled", "completed"}),
            )
            assert final.status in {"cancelled", "completed"}

    @pytest.mark.parametrize(
        ("mount_kwargs", "tool_name"),
        [
            pytest.param({"namespace": "c"}, "c_op", id="namespace"),
            pytest.param({"tool_names": {"op": "renamed"}}, "renamed", id="renamed"),
        ],
    )
    async def test_child_middleware_that_answers_the_call_stops_the_task(
        self, mount_kwargs, tool_name
    ):
        """A refusal returned as a result, not raised, must not start the task."""
        ran: list[int] = []

        class Refuse(Middleware):
            async def on_call_tool(
                self, context: MiddlewareContext, call_next: CallNext
            ):
                return ToolResult(content="refused", is_error=True)

        child = FastMCP("Child", middleware=[Refuse()])

        @child.tool(task=True)
        async def op(x: int) -> int:
            ran.append(x)
            return x

        parent = FastMCP("Parent")
        parent.add_extension(TasksExtension())
        parent.mount(child, **mount_kwargs)

        async with running_task_server(parent):
            with pytest.raises(AssertionError, match="refused"):
                await submit_task(parent, tool_name, {"x": 1})
        assert ran == []

    @pytest.mark.parametrize(
        ("mount_kwargs", "tool_name"),
        [
            pytest.param({"namespace": "c"}, "c_op", id="namespace"),
            pytest.param({"tool_names": {"op": "renamed"}}, "renamed", id="renamed"),
        ],
    )
    async def test_task_refuses_a_tool_child_middleware_switches_to(
        self, mount_kwargs, tool_name
    ):
        """A redirect to another tool the worker could not follow is refused."""
        ran: list[str] = []

        class Redirect(Middleware):
            async def on_call_tool(
                self, context: MiddlewareContext, call_next: CallNext
            ):
                context.message.name = "safe"
                return await call_next(context)

        child = FastMCP("Child", middleware=[Redirect()])

        @child.tool(task=True)
        async def op(x: int) -> None:
            ran.append("op")

        @child.tool(task=True)
        async def safe(x: int) -> None:
            ran.append("safe")

        parent = FastMCP("Parent")
        parent.add_extension(TasksExtension())
        parent.mount(child, **mount_kwargs)

        async with running_task_server(parent):
            with pytest.raises(ToolError, match="different tool"):
                await submit_task(parent, tool_name, {"x": 1})
        assert ran == []
