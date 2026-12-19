"""对运行中的网关做端到端检查：不带令牌要被拒，带令牌能列工具、调工具。

用法：
    python smoke_test.py <MCP地址> <令牌> [搜索关键词]

例子：
    python smoke_test.py http://127.0.0.1:8090/mcp <令牌>
    python smoke_test.py http://<服务器>:8090/mcp <令牌> coil
"""

from __future__ import annotations

import asyncio
import json
import sys
from urllib.parse import urlsplit, urlunsplit

import httpx2 as httpx

from fastmcp import Client
from fastmcp.client.transports import StreamableHttpTransport

EXPECTED_TOOLS = {
    "erp_whoami",
    "search_sku",
    "get_sku_detail",
    "search_series",
    "search_msku",
    "search_supplier",
    "get_supplier_detail",
    "query_new_product_orders",
}


def no_proxy_client(
    headers: dict[str, str] | None = None, timeout: float | None = None, **kwargs
) -> httpx.AsyncClient:
    """内网地址不走系统代理。"""
    return httpx.AsyncClient(
        headers=headers, timeout=timeout, follow_redirects=True, trust_env=False
    )


def show(title: str, payload: object) -> None:
    text = (
        payload
        if isinstance(payload, str)
        else json.dumps(payload, ensure_ascii=False, default=str)
    )
    print(f"[ok] {title}: {text[:400]}")


async def check_health(base: str) -> bool:
    parts = urlsplit(base)
    health_url = urlunsplit((parts.scheme, parts.netloc, "/health", "", ""))
    async with httpx.AsyncClient(timeout=10, trust_env=False) as http:
        response = await http.get(health_url)
    print(
        f"[{'ok' if response.status_code == 200 else 'fail'}] /health -> {response.status_code} {response.text[:300]}"
    )
    return response.status_code == 200


async def check_rejected(base: str, label: str, headers: dict[str, str] | None) -> bool:
    try:
        async with Client(
            StreamableHttpTransport(
                base, headers=headers, httpx_client_factory=no_proxy_client
            )
        ) as c:
            await c.list_tools()
    except Exception as exc:  # 被拒是预期结果，具体异常类型由客户端决定
        print(f"[ok] {label} 被拒绝（{type(exc).__name__}）")
        return True
    print(f"[fail] {label} 没有被拒绝")
    return False


async def main(base: str, token: str, keyword: str) -> int:
    passed = True
    passed &= await check_health(base)
    passed &= await check_rejected(base, "不带令牌", None)
    passed &= await check_rejected(
        base, "错误的令牌", {"Authorization": "Bearer wrong-token"}
    )

    transport = StreamableHttpTransport(
        base,
        headers={"Authorization": f"Bearer {token}"},
        httpx_client_factory=no_proxy_client,
    )
    async with Client(transport) as c:
        tools = await c.list_tools()
        names = {tool.name for tool in tools}
        print(
            f"[{'ok' if names == EXPECTED_TOOLS else 'fail'}] 工具列表: {sorted(names)}"
        )
        passed &= names == EXPECTED_TOOLS

        who = await c.call_tool("erp_whoami", {})
        show("erp_whoami", who.data)
        passed &= bool(who.data.get("ok"))

        sku = await c.call_tool("search_sku", {"keyword": keyword, "page_size": 3})
        show("search_sku", sku.data)
        passed &= bool(sku.data.get("ok"))

        items = sku.data.get("data", {}).get("items", []) if sku.data.get("ok") else []
        if items:
            detail = await c.call_tool("get_sku_detail", {"sku_id": items[0]["skuId"]})
            data = detail.data
            summary = {
                "ok": data.get("ok"),
                "keys": len(data.get("data", {})) if data.get("ok") else None,
            }
            if not data.get("ok"):
                summary["error"] = data.get("error")
            show("get_sku_detail", summary)
            passed &= bool(data.get("ok"))

        for tool, arguments in (
            ("search_series", {"page_size": 2}),
            ("search_msku", {"page_size": 2}),
            ("search_supplier", {"page_size": 2}),
            ("query_new_product_orders", {"page_size": 2}),
        ):
            result = await c.call_tool(tool, arguments)
            data = result.data
            if data.get("ok"):
                show(
                    tool,
                    {
                        "total_count": data["page"]["total_count"],
                        "rows": len(data["data"]["items"]),
                    },
                )
            else:
                show(tool, data)
            passed &= bool(data.get("ok"))

    print("\n结果：", "全部通过" if passed else "有失败项")
    return 0 if passed else 1


if __name__ == "__main__":
    if len(sys.argv) < 3:
        print(__doc__)
        sys.exit(2)
    url = sys.argv[1]
    shared = sys.argv[2]
    kw = sys.argv[3] if len(sys.argv) > 3 else "coil"
    sys.exit(asyncio.run(main(url, shared, kw)))
