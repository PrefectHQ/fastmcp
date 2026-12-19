"""进程级的配置和 ERP 客户端。工具函数从这里取，不需要层层传参。"""

from __future__ import annotations

from app.config import Settings
from app.erp.client import ErpClient

_state: tuple[Settings, ErpClient] | None = None


def set_context(settings: Settings, client: ErpClient) -> None:
    global _state
    _state = (settings, client)


def settings() -> Settings:
    if _state is None:
        raise RuntimeError("上下文尚未初始化：请先调用 set_context()")
    return _state[0]


def client() -> ErpClient:
    if _state is None:
        raise RuntimeError("上下文尚未初始化：请先调用 set_context()")
    return _state[1]
