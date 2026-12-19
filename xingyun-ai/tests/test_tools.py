"""工具层：注册、参数映射、结果裁剪、统一返回结构。"""

from __future__ import annotations

import pytest
from app.context import client
from app.tools._common import clean, mask_phone

from fastmcp import Client
from tests.conftest import fail, ok, page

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

SKU_ROW = {
    "skuId": "s1",
    "skuCode": "A-1",
    "skuName": "测试 SKU",
    "skuType": 1,
    "createBy": "zhangsan",
    "createById": "u-9",
    "updateBy": "lisi",
    "updateById": "u-8",
    "createTime": "2026-01-02 03:04:05",
    "telephone": "0755-13812345678",
    "mobile": "13812345678",
    "remark": "",
    "ownerIds": [],
    "nested": {"createBy": "wangwu", "contactPhone": "13900001111", "note": "ok"},
}


async def test_all_tools_registered_and_read_only(server) -> None:
    async with Client(server) as c:
        tools = await c.list_tools()

    assert {tool.name for tool in tools} == EXPECTED_TOOLS
    for tool in tools:
        assert tool.annotations.read_only_hint is True, tool.name
        assert tool.description, tool.name


async def test_search_sku_maps_params_clamps_page_and_cleans_rows(
    server, fake_erp
) -> None:
    fake_erp.routes["/custom/sku/query"] = lambda request: ok(
        page([SKU_ROW], total=1, page_size=100)
    )

    async with Client(server) as c:
        result = await c.call_tool(
            "search_sku",
            {"keyword": "测试", "sku_code": "", "page_index": 0, "page_size": 500},
        )

    query = fake_erp.requests[-1]
    params = dict(query.url.params)
    assert params["keyword"] == "测试"
    assert "skuCode" not in params  # 空参数不发给 ERP
    assert params["pageIndex"] == "1"  # 0 被夹到 1
    assert params["pageSize"] == "100"  # 500 被夹到上限

    data = result.data
    assert data["ok"] is True
    assert data["page"] == {
        "page_index": 1,
        "page_size": 100,
        "total_count": 1,
        "total_page": 1,
        "has_next": False,
    }
    row = data["data"]["items"][0]
    assert row["skuCode"] == "A-1"
    assert row["createTime"] == "2026-01-02 03:04:05"
    for dropped in (
        "createBy",
        "createById",
        "updateBy",
        "updateById",
        "remark",
        "ownerIds",
    ):
        assert dropped not in row
    assert row["telephone"] == "0755-138****5678"
    assert row["mobile"] == "138****5678"
    assert row["nested"] == {"contactPhone": "139****1111", "note": "ok"}


async def test_empty_result_is_ok_not_error(server, fake_erp) -> None:
    fake_erp.routes["/custom/sku/query"] = lambda request: ok(page([]))

    async with Client(server) as c:
        result = await c.call_tool("search_sku", {"keyword": "不存在的"})

    assert result.data == {
        "ok": True,
        "data": {"items": [], "total_count": 0},
        "page": {
            "page_index": 1,
            "page_size": 20,
            "total_count": 0,
            "total_page": 1,
            "has_next": False,
        },
    }


async def test_get_sku_detail_passes_id(server, fake_erp) -> None:
    fake_erp.routes["/custom/sku"] = lambda request: ok(
        {"skuId": "s1", "skuCode": "A-1", "createBy": "x"}
    )

    async with Client(server) as c:
        result = await c.call_tool("get_sku_detail", {"sku_id": "s1"})

    assert dict(fake_erp.requests[-1].url.params) == {"skuId": "s1"}
    assert result.data == {"ok": True, "data": {"skuId": "s1", "skuCode": "A-1"}}


@pytest.mark.parametrize(
    ("tool", "arguments", "path", "expected_params"),
    [
        (
            "search_series",
            {"series_name": " brake ", "page_size": 5},
            "/custom/skuseries/query",
            {"seriesName": " brake ", "pageIndex": "1", "pageSize": "5"},
        ),
        (
            "search_msku",
            {"asin": "B0X", "platform": "amazon"},
            "/custom/msku/query",
            {"asin": "B0X", "platform": "amazon", "pageIndex": "1", "pageSize": "20"},
        ),
        (
            "search_supplier",
            {"supplier_code": "S01", "status": 1},
            "/basedata/supplier/query",
            {
                "supplierCode": "S01",
                "supplierStatus": "1",
                "pageIndex": "1",
                "pageSize": "20",
            },
        ),
        (
            "get_supplier_detail",
            {"supplier_id": "sup-1"},
            "/basedata/supplier",
            {"id": "sup-1"},
        ),
        (
            "query_new_product_orders",
            {"q": "coil", "filter_state": "miss", "page_index": 2},
            "/custom/new-product-order/page",
            {"q": "coil", "filterState": "miss", "pageIndex": "2", "pageSize": "20"},
        ),
    ],
)
async def test_tools_map_to_erp_endpoints(
    server, fake_erp, tool, arguments, path, expected_params
) -> None:
    fake_erp.routes[path] = lambda request: ok(page([{"id": "1"}]))

    async with Client(server) as c:
        result = await c.call_tool(tool, arguments)

    assert fake_erp.requests[-1].url.path == path
    assert dict(fake_erp.requests[-1].url.params) == expected_params
    assert result.data["ok"] is True


async def test_erp_error_becomes_structured_failure(server, fake_erp) -> None:
    fake_erp.routes["/basedata/supplier/query"] = lambda request: fail(
        403, "无系统权限！", "trace-403"
    )

    async with Client(server) as c:
        result = await c.call_tool("search_supplier", {"name": "x"})

    assert result.data["ok"] is False
    error = result.data["error"]
    assert error["code"] == "erp_forbidden"
    assert error["message"] == "ERP 拒绝了这次查询：无系统权限！"
    assert error["trace_id"] == "trace-403"
    assert "hint" in error


async def test_unexpected_exception_hides_details(server, monkeypatch) -> None:
    async def boom(*args, **kwargs):
        raise RuntimeError("secret internal detail")

    monkeypatch.setattr(client(), "get", boom)

    async with Client(server) as c:
        result = await c.call_tool("erp_whoami", {})

    assert result.data["ok"] is False
    assert result.data["error"]["code"] == "internal_error"
    assert "secret" not in str(result.data)


async def test_whoami_shape(server, fake_erp) -> None:
    fake_erp.routes["/auth/info"] = lambda request: ok(
        {
            "token": None,
            "user": {"name": "服务账号"},
            "roles": ["a", "b"],
            "defaultPwd": False,
        }
    )

    async with Client(server) as c:
        result = await c.call_tool("erp_whoami", {})

    assert result.data["data"] == {
        "account": "svc",
        "display_name": "服务账号",
        "permission_count": 2,
        "gateway_version": result.data["data"]["gateway_version"],
    }
    assert "token" not in str(result.data)


def test_mask_phone_keeps_short_numbers() -> None:
    assert mask_phone("13812345678") == "138****5678"
    assert mask_phone("0755-12345678") == "0755-123****5678"
    assert mask_phone("400-800") == "400-800"
    assert mask_phone("无") == "无"


def test_clean_handles_scalars_and_lists() -> None:
    assert clean("x") == "x"
    assert clean(None) is None
    assert clean([{"createBy": "a", "v": 0}, {"updateById": "b", "v": False}]) == [
        {"v": 0},
        {"v": False},
    ]
