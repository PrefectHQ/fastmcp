"""配置：全部来自环境变量（本地开发可放在项目目录的 .env 里，真实环境变量优先）。"""

from __future__ import annotations

import os
from collections.abc import Mapping
from dataclasses import dataclass
from pathlib import Path

# ERP 登录令牌 2 小时无操作会冻结，保活间隔必须小于它
ERP_ACTIVE_TIMEOUT_MINUTES = 120

# 共享令牌的最短长度
MIN_TOKEN_LENGTH = 16


class ConfigError(ValueError):
    """配置缺失或不合法。启动时抛出，拒绝带着错误配置运行。"""


def _str(env: Mapping[str, str], key: str, default: str = "") -> str:
    value = env.get(key)
    if value is None:
        return default
    return value.strip()


def _int(env: Mapping[str, str], key: str, default: int) -> int:
    raw = _str(env, key)
    if not raw:
        return default
    try:
        return int(raw)
    except ValueError as exc:
        raise ConfigError(f"{key} 必须是整数，当前值：{raw!r}") from exc


def _float(env: Mapping[str, str], key: str, default: float) -> float:
    raw = _str(env, key)
    if not raw:
        return default
    try:
        return float(raw)
    except ValueError as exc:
        raise ConfigError(f"{key} 必须是数字，当前值：{raw!r}") from exc


@dataclass(frozen=True)
class Settings:
    erp_base_url: str
    erp_tenant_id: str
    erp_username: str
    erp_password: str
    mcp_auth_token: str
    mcp_host: str
    mcp_port: int
    erp_timeout_seconds: float
    erp_keepalive_minutes: int
    page_size_default: int
    page_size_max: int
    log_level: str

    @property
    def erp_configured(self) -> bool:
        """是否已配置 ERP 账号。没配置时服务照常启动，工具返回明确的错误。"""
        return bool(self.erp_username and self.erp_password)

    @classmethod
    def load(cls, env_dir: str | os.PathLike | None = None) -> Settings:
        """读取配置。给了 env_dir 时先加载该目录下的 .env（不覆盖已有环境变量）。"""
        if env_dir is not None:
            try:
                from dotenv import load_dotenv
            except ImportError:  # 没装 python-dotenv 就只认环境变量
                pass
            else:
                load_dotenv(Path(env_dir) / ".env", override=False)
        return cls.from_env(os.environ)

    @classmethod
    def from_env(cls, env: Mapping[str, str]) -> Settings:
        erp_base_url = _str(env, "ERP_BASE_URL").rstrip("/")
        if not erp_base_url:
            raise ConfigError("缺少 ERP_BASE_URL（ERP 地址，例如 http://erp:8080）")

        erp_tenant_id = _str(env, "ERP_TENANT_ID")
        if not erp_tenant_id.isdigit():
            raise ConfigError("缺少或非法的 ERP_TENANT_ID（必须是租户的数字 ID）")

        mcp_auth_token = _str(env, "MCP_AUTH_TOKEN")
        if len(mcp_auth_token) < MIN_TOKEN_LENGTH:
            raise ConfigError(
                f"MCP_AUTH_TOKEN 缺失或太短（至少 {MIN_TOKEN_LENGTH} 个字符）。"
                "这是客户端连接网关时用的共享令牌，不允许留空。"
            )

        keepalive = _int(env, "ERP_KEEPALIVE_MINUTES", 60)
        if not 1 <= keepalive < ERP_ACTIVE_TIMEOUT_MINUTES:
            raise ConfigError(
                f"ERP_KEEPALIVE_MINUTES 必须在 1 到 {ERP_ACTIVE_TIMEOUT_MINUTES - 1} 之间，当前值：{keepalive}"
            )

        page_size_default = _int(env, "TOOL_PAGE_SIZE_DEFAULT", 20)
        page_size_max = _int(env, "TOOL_PAGE_SIZE_MAX", 100)
        if (
            page_size_default < 1
            or page_size_max < 1
            or page_size_default > page_size_max
        ):
            raise ConfigError(
                "分页配置不合法：需要 1 <= TOOL_PAGE_SIZE_DEFAULT <= TOOL_PAGE_SIZE_MAX"
            )

        port = _int(env, "MCP_PORT", 8090)
        if not 1 <= port <= 65535:
            raise ConfigError(f"MCP_PORT 超出范围：{port}")

        return cls(
            erp_base_url=erp_base_url,
            erp_tenant_id=erp_tenant_id,
            erp_username=_str(env, "ERP_USERNAME"),
            erp_password=_str(env, "ERP_PASSWORD"),
            mcp_auth_token=mcp_auth_token,
            mcp_host=_str(env, "MCP_HOST", "0.0.0.0"),
            mcp_port=port,
            erp_timeout_seconds=_float(env, "ERP_TIMEOUT_SECONDS", 20.0),
            erp_keepalive_minutes=keepalive,
            page_size_default=page_size_default,
            page_size_max=page_size_max,
            log_level=_str(env, "LOG_LEVEL", "INFO").upper(),
        )
