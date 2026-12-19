"""采购：新品下单总表。需要服务账号具备 custom:npo:query 权限。"""

from __future__ import annotations

from app.context import client
from app.erp.envelope import Page
from app.tools._common import READ_ONLY, compact, erp_tool, ok, paging
from fastmcp import FastMCP


def register(mcp: FastMCP) -> None:
    @mcp.tool(annotations=READ_ONLY)
    @erp_tool
    async def query_new_product_orders(
        q: str = "",
        filter_type: str = "",
        filter_platform: str = "",
        filter_state: str = "",
        page_index: int = 1,
        page_size: int | None = None,
    ) -> dict:
        """分页查询 ERP 的新品下单总表（给工厂下单的记录）。

        参数：
        - q：模糊词，匹配Item No.、供应商、规格、VB No.、Built 编码、BOM 编码、销售订单号。
        - filter_type：行类型，US 或 ON；不传表示全部。
        - filter_platform：平台编码；none 表示没有平台；不传表示全部。
        - filter_state：建档状态。man 人工已建档，judge 待判断，hit 自动匹配成功，miss 未匹配；不传表示全部。
        page_index 从 1 开始；page_size 默认 20，最大 100。

        返回：分页的记录列表，含 Item No.、供应商、平台、数量、下单与发货状态、销售订单状态、预计到货等。
        数据口径：ERP 新品下单总表，实时。其中销售订单状态来自金蝶同步，可能不是最新。
        """
        params = paging(page_index, page_size)
        params.update(
            compact(
                {
                    "q": q,
                    "filterType": filter_type,
                    "filterPlatform": filter_platform,
                    "filterState": filter_state,
                }
            )
        )
        data = await client().get("/custom/new-product-order/page", params=params)
        return ok(page=Page.from_data(data))
