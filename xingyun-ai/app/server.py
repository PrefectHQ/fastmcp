"""组装 MCP 服务：认证、中间件、工具、健康检查、启动。"""

from __future__ import annotations

import asyncio
import contextlib
import json
import logging
import os
import time
from collections.abc import Awaitable, Callable
from contextlib import asynccontextmanager

import httpx2 as httpx
from starlette.requests import Request
from starlette.responses import JSONResponse

from app import __version__
from app.auth import SharedTokenVerifier
from app.config import Settings
from app.context import set_context
from app.erp.client import ErpClient
from app.logging import audit_log, setup_logging
from app.tools import msku, purchase, sku, supplier, system
from app.tools._common import summarize
from fastmcp import FastMCP
from fastmcp.server.middleware import Middleware, MiddlewareContext
from fastmcp.server.middleware.rate_limiting import RateLimitingMiddleware
from fastmcp.server.middleware.response_limiting import ResponseLimitingMiddleware
from fastmcp.tools import ToolResult

logger = logging.getLogger(__name__)

RATE_PER_SECOND = 5.0
RATE_BURST = 20
# 工具自己已经限了分页，这里是最后一道兜底
MAX_RESPONSE_BYTES = 1_000_000
ARG_PREVIEW_LENGTH = 80

TOOL_MODULES = (system, sku, msku, supplier, purchase)

INSTRUCTIONS = """这是星云 ERP 的只读查询网关，所有工具都不会修改任何数据。

- 每个工具都返回一个对象：成功是 {ok: true, data, page?}，失败是 {ok: false, error: {code, message, hint?}}。
- 查不到数据时 ok 仍是 true，data.items 是空数组，total_count 是 0；这和查询失败不同，失败时看 error。
- 分页参数 page_index 从 1 开始，page_size 最大 100。先取第一页，不够再翻页。
- error.code 是 erp_forbidden 表示网关使用的账号没有这个接口的权限，需要管理员在 ERP 里授权，重试没有用。
- 工具描述里写了数据口径和时点，引用数据时请照实说明。
"""


def _brief(arguments: dict) -> dict:
    out = {}
    for key, value in arguments.items():
        text = (
            value
            if isinstance(value, str)
            else json.dumps(value, ensure_ascii=False, default=str)
        )
        out[key] = (
            text if len(text) <= ARG_PREVIEW_LENGTH else text[:ARG_PREVIEW_LENGTH] + "…"
        )
    return out


def _result_bytes(result: ToolResult) -> int:
    payload = (
        result.structured_content
        if result.structured_content is not None
        else result.content
    )
    try:
        return len(json.dumps(payload, ensure_ascii=False, default=str).encode())
    except (TypeError, ValueError):
        return 0


class AuditMiddleware(Middleware):
    """每次工具调用写一行 JSON 流水：谁在什么时候调了什么、结果多大、耗时多少。"""

    async def on_call_tool(
        self,
        context: MiddlewareContext,
        call_next: Callable[[MiddlewareContext], Awaitable[ToolResult]],
    ) -> ToolResult:
        started = time.perf_counter()
        message = context.message
        name = getattr(message, "name", "")
        arguments = getattr(message, "arguments", None) or {}
        try:
            result = await call_next(context)
        except Exception as exc:
            audit_log.info(
                "tool_call",
                extra={
                    "data": {
                        "tool": name,
                        "args": _brief(arguments),
                        "ok": False,
                        "error_code": "tool_error",
                        "error": type(exc).__name__,
                        "duration_ms": round((time.perf_counter() - started) * 1000, 1),
                    }
                },
            )
            raise
        audit_log.info(
            "tool_call",
            extra={
                "data": {
                    "tool": name,
                    "args": _brief(arguments),
                    "duration_ms": round((time.perf_counter() - started) * 1000, 1),
                    "bytes": _result_bytes(result),
                    **summarize(result),
                }
            },
        )
        return result


def build_server(
    settings: Settings, *, transport: httpx.AsyncBaseTransport | None = None
) -> FastMCP:
    setup_logging(settings.log_level)
    erp = ErpClient(settings, transport=transport)
    set_context(settings, erp)

    @asynccontextmanager
    async def lifespan(_: FastMCP):
        keepalive = asyncio.create_task(erp.keepalive_loop(), name="erp-keepalive")
        logger.info(
            "xingyun-ai %s 启动，ERP=%s，账号=%s",
            __version__,
            settings.erp_base_url,
            settings.erp_username or "(未配置)",
        )
        try:
            yield {}
        finally:
            keepalive.cancel()
            with contextlib.suppress(asyncio.CancelledError):
                await keepalive
            await erp.aclose()

    mcp = FastMCP(
        name="xingyun-erp",
        instructions=INSTRUCTIONS,
        version=__version__,
        auth=SharedTokenVerifier(settings.mcp_auth_token),
        lifespan=lifespan,
        mask_error_details=True,
    )
    mcp.add_middleware(
        RateLimitingMiddleware(
            max_requests_per_second=RATE_PER_SECOND,
            burst_capacity=RATE_BURST,
            global_limit=True,
        )
    )
    mcp.add_middleware(ResponseLimitingMiddleware(max_size=MAX_RESPONSE_BYTES))
    mcp.add_middleware(AuditMiddleware())
    for module in TOOL_MODULES:
        module.register(mcp)

    @mcp.custom_route("/health", methods=["GET"], include_in_schema=False)
    async def health(_: Request) -> JSONResponse:
        """健康检查，不需要令牌。只暴露状态，不暴露地址和账号。"""
        return JSONResponse(
            {
                "status": "ok",
                "version": __version__,
                # 镜像构建时写入的提交号，用来确认服务器上跑的是哪一次发布
                "commit": os.environ.get("XINGYUN_AI_COMMIT", "unknown"),
                "erp_configured": settings.erp_configured,
                "erp_logged_in": erp.logged_in,
                "erp_last_ok_at": erp.last_ok_at.isoformat(timespec="seconds")
                if erp.last_ok_at
                else None,
                "erp_last_error": erp.last_error,
            }
        )

    return mcp


def run(settings: Settings) -> None:
    build_server(settings).run(
        transport="http",
        host=settings.mcp_host,
        port=settings.mcp_port,
        path="/mcp",
        stateless_http=True,
        show_banner=False,
        log_level=settings.log_level.lower(),
    )
