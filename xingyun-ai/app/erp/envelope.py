"""ERP 的响应约定。

所有接口（登录、查询）都包在 InvokeResult 里：{code, msg, data, traceId}。
出错时 HTTP 状态一律是 500，真正的错误在响应体的 code 里。
分页接口的 data 是 PageResult：{hasPrev, hasNext, totalCount, pageSize, pageIndex, totalPage, datas, extra}。
"""

from __future__ import annotations

from dataclasses import dataclass

from app.erp.errors import (
    CODE_AUTH_EXPIRED,
    CODE_ERROR,
    CODE_FORBIDDEN,
    CODE_UNAVAILABLE,
    ErpError,
)

SUCCESS_CODE = 200
AUTH_EXPIRED_CODE = 401
ACCESS_DENIED_CODE = 403


def interpret(body: dict, *, http_status: int) -> object:
    """解读 InvokeResult：成功返回 data，失败抛 ErpError。"""
    code = body.get("code")
    if code == SUCCESS_CODE:
        return body.get("data")

    message = body.get("msg") or "ERP 返回了错误"
    trace_id = body.get("traceId")

    if code == AUTH_EXPIRED_CODE:
        raise ErpError(
            CODE_AUTH_EXPIRED,
            "ERP 会话已失效",
            trace_id=trace_id,
            body_code=code,
            http_status=http_status,
        )
    if code == ACCESS_DENIED_CODE:
        raise ErpError(
            CODE_FORBIDDEN,
            f"ERP 拒绝了这次查询：{message}",
            hint="网关使用的服务账号缺少该接口的权限码，需要在 ERP 里给这个账号补授权",
            trace_id=trace_id,
            body_code=code,
            http_status=http_status,
        )
    raise ErpError(
        CODE_ERROR, message, trace_id=trace_id, body_code=code, http_status=http_status
    )


def unavailable(
    message: str, *, http_status: int | None = None, hint: str | None = None
) -> ErpError:
    return ErpError(CODE_UNAVAILABLE, message, hint=hint, http_status=http_status)


@dataclass(frozen=True)
class Page:
    """分页结果。items 是清理前的原始行，由工具层负责裁剪字段。"""

    items: list
    total_count: int
    page_index: int
    page_size: int
    total_page: int
    has_next: bool

    @classmethod
    def from_data(cls, data: object) -> Page:
        if not isinstance(data, dict):
            raise ErpError(CODE_ERROR, "ERP 返回的分页数据格式不符合预期")
        datas = data.get("datas")
        if not isinstance(datas, list):
            raise ErpError(CODE_ERROR, "ERP 返回的分页数据里没有 datas 列表")
        return cls(
            items=datas,
            total_count=int(data.get("totalCount") or 0),
            page_index=int(data.get("pageIndex") or 1),
            page_size=int(data.get("pageSize") or len(datas)),
            total_page=int(data.get("totalPage") or 0),
            has_next=bool(data.get("hasNext")),
        )

    def to_dict(self) -> dict:
        return {
            "page_index": self.page_index,
            "page_size": self.page_size,
            "total_count": self.total_count,
            "total_page": self.total_page,
            "has_next": self.has_next,
        }
