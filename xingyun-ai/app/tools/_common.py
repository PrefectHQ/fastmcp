"""工具共用的小件：分页、字段裁剪、统一的返回结构和错误转换。"""

from __future__ import annotations

import functools
import logging
import re
from collections.abc import Awaitable, Callable
from typing import Any

from mcp.types import ToolAnnotations

from app.context import settings
from app.erp.envelope import Page
from app.erp.errors import ErpError

logger = logging.getLogger(__name__)

# 所有工具都只读，不改动任何系统
READ_ONLY = ToolAnnotations(
    read_only_hint=True, destructive_hint=False, open_world_hint=False
)

# 不交给模型的字段：创建人、修改人这类审计字段，以及前端用的内部标记
DROP_FIELDS = frozenset(
    {
        "createBy",
        "createById",
        "updateBy",
        "updateById",
        "createBySc",
        "updateBySc",
        "available",
        "editable",
    }
)

# 键名像电话号码的字段，值里的号码要打码
_PHONE_KEY = re.compile(r"phone|mobile|telephone", re.IGNORECASE)
# 连续 8 位以上的数字串（手机号、带区号的座机号），保留前 3 位和后 4 位
_PHONE_DIGITS = re.compile(r"(?<!\d)(\d{3})\d{1,}(\d{4})(?!\d)")


def mask_phone(text: str) -> str:
    return _PHONE_DIGITS.sub(lambda m: f"{m.group(1)}****{m.group(2)}", text)


def clean(value: Any) -> Any:
    """递归裁剪：去掉不交给模型的字段和空值，给电话号码打码。"""
    if isinstance(value, dict):
        out: dict = {}
        for key, item in value.items():
            if key in DROP_FIELDS or item is None or item == "" or item == []:
                continue
            if isinstance(item, str) and _PHONE_KEY.search(key):
                item = mask_phone(item)
            out[key] = clean(item)
        return out
    if isinstance(value, list):
        return [clean(item) for item in value]
    return value


def paging(page_index: int, page_size: int | None) -> dict:
    """把工具的分页参数换成 ERP 的参数，并夹在合法范围内。"""
    size = settings().page_size_default if page_size is None else page_size
    return {
        "pageIndex": max(1, page_index),
        "pageSize": min(max(1, size), settings().page_size_max),
    }


def compact(params: dict) -> dict:
    """去掉空参数，不给 ERP 发无意义的空串。"""
    return {
        key: value for key, value in params.items() if value is not None and value != ""
    }


def ok(data: Any = None, *, page: Page | None = None) -> dict:
    """成功返回。分页结果统一成 data.items + page，没数据时 items 是空数组。"""
    if page is not None:
        return {
            "ok": True,
            "data": {"items": clean(page.items), "total_count": page.total_count},
            "page": page.to_dict(),
        }
    return {"ok": True, "data": clean(data)}


def failed(exc: ErpError) -> dict:
    return {"ok": False, "error": exc.to_dict()}


def erp_tool(fn: Callable[..., Awaitable[dict]]) -> Callable[..., Awaitable[dict]]:
    """把 ErpError 转成结构化的失败返回；其它异常记日志后返回通用错误，不透出细节。"""

    @functools.wraps(fn)
    async def wrapper(*args: Any, **kwargs: Any) -> dict:
        try:
            return await fn(*args, **kwargs)
        except ErpError as exc:
            return failed(exc)
        except Exception:
            logger.exception("工具 %s 执行出错", fn.__name__)
            return {
                "ok": False,
                "error": {
                    "code": "internal_error",
                    "message": "网关内部错误",
                    "hint": "把 trace_id 告诉管理员查网关日志",
                },
            }

    return wrapper


def summarize(result: Any) -> dict:
    """给调用流水用的摘要：行数、字节数、是否成功、错误码。"""
    data = getattr(result, "structured_content", None)
    summary: dict = {}
    if isinstance(data, dict):
        inner = data.get("data")
        items = inner.get("items") if isinstance(inner, dict) else None
        if isinstance(items, list):
            summary["rows"] = len(items)
        summary["ok"] = bool(data.get("ok"))
        error = data.get("error")
        if isinstance(error, dict) and error.get("code"):
            summary["error_code"] = error["code"]
    return summary
