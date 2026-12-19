"""身份自检：让模型（和人）知道现在是以哪个账号在查数据。"""

from __future__ import annotations

from fastmcp import FastMCP

from app import __version__
from app.context import client
from app.tools._common import READ_ONLY, erp_tool, ok


def register(mcp: FastMCP) -> None:
    @mcp.tool(annotations=READ_ONLY)
    @erp_tool
    async def erp_whoami() -> dict:
        """确认网关能连上 ERP，并返回它查询数据时使用的账号。

        什么时候用：会话开始时想确认能否查数据；或者怀疑查不到数据是因为账号权限不够。
        返回：服务账号的用户名、在 ERP 里的权限码数量、网关版本。
        注意：所有工具都以这一个账号的身份查询，这个账号在 ERP 里没有的权限，工具也查不到。
        """
        data = await client().get("/auth/info")
        info = data if isinstance(data, dict) else {}
        user = info.get("user") if isinstance(info.get("user"), dict) else {}
        permissions = info.get("roles") if isinstance(info.get("roles"), list) else []
        return ok(
            {
                "account": client().username,
                "display_name": user.get("name"),
                "permission_count": len(permissions),
                "gateway_version": __version__,
            }
        )
