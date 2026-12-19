"""供应商：需要服务账号具备 base-data:supplier:query 权限。"""

from __future__ import annotations

from app.context import client
from app.erp.envelope import Page
from app.tools._common import READ_ONLY, compact, erp_tool, ok, paging
from fastmcp import FastMCP


def register(mcp: FastMCP) -> None:
    @mcp.tool(annotations=READ_ONLY)
    @erp_tool
    async def search_supplier(
        name: str = "",
        supplier_code: str = "",
        status: int | None = None,
        page_index: int = 1,
        page_size: int | None = None,
    ) -> dict:
        """分页搜索 ERP 的供应商档案。

        参数：
        - name：按供应商名称匹配。
        - supplier_code：按供应商编码匹配。
        - status：按供应商状态码过滤，不传表示不过滤。
        page_index 从 1 开始；page_size 默认 20，最大 100。

        返回：分页的供应商列表，每条含编码、名称、简称、地区、状态等。联系方式已打码。
        数据口径：ERP 供应商档案，实时。要看一个供应商的完整档案用 get_supplier_detail。
        """
        params = paging(page_index, page_size)
        params.update(
            compact(
                {"name": name, "supplierCode": supplier_code, "supplierStatus": status}
            )
        )
        data = await client().get("/basedata/supplier/query", params=params)
        return ok(page=Page.from_data(data))

    @mcp.tool(annotations=READ_ONLY)
    @erp_tool
    async def get_supplier_detail(supplier_id: str) -> dict:
        """按供应商 ID 取一个供应商在 ERP 里的完整档案。

        supplier_id 用 search_supplier 结果里的 id。
        数据口径：ERP 供应商档案，实时。联系方式已打码。
        """
        data = await client().get("/basedata/supplier", params={"id": supplier_id})
        return ok(data)
