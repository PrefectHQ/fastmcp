"""SKU 与系列：ERP 的产品主数据。"""

from __future__ import annotations

from app.context import client
from app.erp.envelope import Page
from app.tools._common import READ_ONLY, compact, erp_tool, ok, paging
from fastmcp import FastMCP


def register(mcp: FastMCP) -> None:
    @mcp.tool(annotations=READ_ONLY)
    @erp_tool
    async def search_sku(
        keyword: str = "",
        sku_code: str = "",
        series_code: str = "",
        page_index: int = 1,
        page_size: int | None = None,
    ) -> dict:
        """分页搜索 ERP 的 SKU（产品主数据）。

        参数：
        - keyword：同时匹配 SKU 编码和 SKU 名称的模糊词，一般先用它。
        - sku_code：只按 SKU 编码匹配。
        - series_code：按所属系列的编码过滤。
        - page_index 从 1 开始；page_size 默认 20，最大 100。

        返回：分页的 SKU 列表，每条含编码、名称、类型（1 单品，2 组合品）、所属系列、适配记录数、状态等。
        数据口径：ERP 主数据，实时。查不到时 items 是空数组而 ok 仍是 true。
        要看一个 SKU 的完整信息，用 get_sku_detail。
        """
        params = paging(page_index, page_size)
        params.update(
            compact(
                {"keyword": keyword, "skuCode": sku_code, "seriesCode": series_code}
            )
        )
        data = await client().get("/custom/sku/query", params=params)
        return ok(page=Page.from_data(data))

    @mcp.tool(annotations=READ_ONLY)
    @erp_tool
    async def get_sku_detail(sku_id: str) -> dict:
        """按 SKU ID 取一个 SKU 在 ERP 里的完整信息。

        sku_id 用 search_sku 结果里的 skuId。
        数据口径：ERP 主数据，实时。字段很多时只挑和问题有关的看。
        """
        data = await client().get("/custom/sku", params={"skuId": sku_id})
        return ok(data)

    @mcp.tool(annotations=READ_ONLY)
    @erp_tool
    async def search_series(
        series_code: str = "",
        series_name: str = "",
        page_index: int = 1,
        page_size: int | None = None,
    ) -> dict:
        """分页搜索 ERP 的 SKU 系列（产品系列，一个系列下有多个 SKU）。

        参数：series_code 按系列编码匹配，series_name 按系列名称匹配；至少给一个。
        page_index 从 1 开始；page_size 默认 20，最大 100。

        返回：分页的系列列表，每条含编码、名称、上级系列、状态、负责人等。
        数据口径：ERP 主数据，实时。
        """
        params = paging(page_index, page_size)
        params.update(compact({"seriesCode": series_code, "seriesName": series_name}))
        data = await client().get("/custom/skuseries/query", params=params)
        return ok(page=Page.from_data(data))
