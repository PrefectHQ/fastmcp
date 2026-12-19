"""MSKU：SKU 在各电商平台上的listing 编码（平台维度的主数据）。"""

from __future__ import annotations

from app.context import client
from app.erp.envelope import Page
from app.tools._common import READ_ONLY, compact, erp_tool, ok, paging
from fastmcp import FastMCP


def register(mcp: FastMCP) -> None:
    @mcp.tool(annotations=READ_ONLY)
    @erp_tool
    async def search_msku(
        msku_code: str = "",
        asin: str = "",
        fnsku: str = "",
        platform: str = "",
        page_index: int = 1,
        page_size: int | None = None,
    ) -> dict:
        """分页搜索 ERP 的 MSKU（SKU 在电商平台上的编码）。

        参数：
        - msku_code：平台 SKU 编码。
        - asin：亚马逊 ASIN。
        - fnsku：亚马逊 FNSKU。
        - platform：所属平台，如 amazon、ebay。
        至少给一个条件。page_index 从 1 开始；page_size 默认 20，最大 100。

        返回：分页的 MSKU 列表，每条含编码、名称、所属 SKU、平台、店铺、ASIN、FNSKU、状态等。
        数据口径：ERP 主数据，实时。
        """
        params = paging(page_index, page_size)
        params.update(
            compact(
                {
                    "mskuCode": msku_code,
                    "asin": asin,
                    "fnsku": fnsku,
                    "platform": platform,
                }
            )
        )
        data = await client().get("/custom/msku/query", params=params)
        return ok(page=Page.from_data(data))
