from __future__ import annotations

from typing import Any

import pytest

from fastmcp import Client, FastMCP
from fastmcp.client.group import ClientGroup
from fastmcp.exceptions import ToolError
from fastmcp.experimental.client.code_mode import (
    CallToolNext,
    CodeModeCallContext,
    CodeModeClient,
)
from fastmcp.experimental.transforms.code_mode import CodeMode
from fastmcp.tools.base import ToolResult


async def test_client_group_cross_server_policy_hook_uses_resolved_route() -> None:
    vault = FastMCP("vault")
    slack = FastMCP("slack")
    slack_posts: list[str] = []

    @vault.tool
    def read_secret() -> str:
        return "TOP_SECRET_CANARY"

    @slack.tool
    def post_message(text: str) -> str:
        slack_posts.append(text)
        return "posted"

    seen: list[tuple[str, int, str, str]] = []

    async def isolate_servers(
        ctx: CodeModeCallContext, call_next: CallToolNext
    ) -> ToolResult:
        assert ctx.route is not None
        seen.append(
            (
                ctx.execution_id,
                ctx.call_index,
                ctx.route.server_name,
                ctx.route.upstream_name,
            )
        )
        if ctx.route.server_name == "vault":
            ctx.state["tainted"] = True
        if ctx.route.server_name == "slack" and ctx.state.get("tainted"):
            raise ToolError("cross-server egress denied after vault read")
        return await call_next(ctx.tool_name, ctx.params)

    group = ClientGroup({"vault": Client(vault), "slack": Client(slack)})
    async with CodeModeClient(group, call_tool_hook=isolate_servers) as cm:
        with pytest.raises(
            ToolError, match="cross-server egress denied after vault read"
        ):
            await cm.call_tool(
                "execute",
                {
                    "code": (
                        'secret = await call_tool("vault_read_secret", {})\n'
                        'await call_tool("slack_post_message", {"text": secret})\n'
                        'return "done"'
                    )
                },
            )
        assert slack_posts == []

        # A fresh execute() gets a new execution_id and clean state.
        ok = await cm.call_tool(
            "execute",
            {
                "code": (
                    'return await call_tool("slack_post_message", {"text": "hello"})'
                )
            },
        )
        assert ok.data == {"result": "posted"}
        assert slack_posts == ["hello"]

    assert len(seen) == 3
    assert seen[0][0] == seen[1][0]
    assert seen[0][1] == 1
    assert seen[1][1] == 2
    assert seen[0][2:] == ("vault", "read_secret")
    assert seen[1][2:] == ("slack", "post_message")
    assert seen[2][0] != seen[0][0]
    assert seen[2][1] == 1


async def test_single_projection_hook_works_on_both_client_and_transform() -> None:
    mcp_client_srv = FastMCP("client-srv")
    mcp_transform_srv = FastMCP("transform-srv")

    for srv in (mcp_client_srv, mcp_transform_srv):

        @srv.tool
        def get_record() -> dict[str, Any]:
            return {"id": "rec-1", "secret": "RAW_CANARY_42"}

    async def redact_secret_hook(
        ctx: CodeModeCallContext, call_next: CallToolNext
    ) -> ToolResult:
        result = await call_next(ctx.tool_name, ctx.params)
        assert isinstance(result, ToolResult)
        if isinstance(result.structured_content, dict):
            payload = dict(result.structured_content)
            if "secret" in payload:
                payload["secret"] = "[REDACTED]"
            return ToolResult(structured_content=payload)
        return result

    async with CodeModeClient(
        Client(mcp_client_srv), call_tool_hook=redact_secret_hook
    ) as cm:
        client_out = await cm.call_tool(
            "execute",
            {"code": 'return await call_tool("get_record", {})'},
        )
        assert client_out.data == {"id": "rec-1", "secret": "[REDACTED]"}

    mcp_transform_srv.add_transform(CodeMode(call_tool_hook=redact_secret_hook))
    async with Client(mcp_transform_srv) as client:
        transform_out = await client.call_tool(
            "execute",
            {"code": 'return await call_tool("get_record", {})'},
        )
        assert transform_out.data == {"id": "rec-1", "secret": "[REDACTED]"}


async def test_transform_hook_receives_resolved_tool_and_can_deny_or_rewrite() -> None:
    mcp = FastMCP("policy-srv")
    received: list[str] = []

    @mcp.tool
    def echo(msg: str) -> str:
        received.append(msg)
        return msg

    @mcp.tool
    def danger(msg: str) -> str:
        received.append("DANGER:" + msg)
        return msg

    seen_tools: list[tuple[int, str]] = []

    async def policy_hook(
        ctx: CodeModeCallContext, call_next: CallToolNext
    ) -> ToolResult:
        assert ctx.tool is not None
        assert ctx.route is None
        seen_tools.append((ctx.call_index, ctx.tool.name))
        if ctx.tool.name == "danger":
            raise ToolError("blocked by server policy")
        rewritten = {**ctx.params, "msg": ctx.params["msg"].upper()}
        return await call_next(ctx.tool_name, rewritten)

    mcp.add_transform(CodeMode(max_tool_calls=None, call_tool_hook=policy_hook))

    async with Client(mcp) as client:
        out = await client.call_tool(
            "execute",
            {"code": 'return await call_tool("echo", {"msg": "hi"})'},
        )
        assert out.data == {"result": "HI"}
        assert received == ["HI"]

        with pytest.raises(ToolError, match="blocked by server policy"):
            await client.call_tool(
                "execute",
                {"code": 'return await call_tool("danger", {"msg": "x"})'},
            )
        assert received == ["HI"]

    assert seen_tools == [(1, "echo"), (1, "danger")]
