"""配置读取与校验。"""

from __future__ import annotations

import pytest
from app.config import ConfigError, Settings

from tests.conftest import TOKEN


def test_defaults_are_valid() -> None:
    settings = Settings.from_env(
        {
            "ERP_BASE_URL": "http://erp:8080/",
            "ERP_TENANT_ID": "1001",
            "MCP_AUTH_TOKEN": TOKEN,
        }
    )
    assert settings.erp_base_url == "http://erp:8080"  # 末尾斜杠去掉
    assert settings.mcp_host == "0.0.0.0"
    assert settings.mcp_port == 8090
    assert settings.erp_keepalive_minutes == 60
    assert settings.page_size_default == 20
    assert settings.page_size_max == 100
    assert settings.erp_configured is False


@pytest.mark.parametrize(
    "env",
    [
        {"ERP_TENANT_ID": "1", "MCP_AUTH_TOKEN": TOKEN},
        {"ERP_BASE_URL": "http://erp", "MCP_AUTH_TOKEN": "short", "ERP_TENANT_ID": "1"},
        {
            "ERP_BASE_URL": "http://erp",
            "ERP_TENANT_ID": "sanle",
            "MCP_AUTH_TOKEN": TOKEN,
        },
        {
            "ERP_BASE_URL": "http://erp",
            "ERP_TENANT_ID": "1",
            "MCP_AUTH_TOKEN": TOKEN,
            "ERP_KEEPALIVE_MINUTES": "120",
        },
        {
            "ERP_BASE_URL": "http://erp",
            "ERP_TENANT_ID": "1",
            "MCP_AUTH_TOKEN": TOKEN,
            "MCP_PORT": "abc",
        },
        {
            "ERP_BASE_URL": "http://erp",
            "ERP_TENANT_ID": "1",
            "MCP_AUTH_TOKEN": TOKEN,
            "TOOL_PAGE_SIZE_MAX": "10",
        },
    ],
)
def test_invalid_config_is_rejected(env: dict) -> None:
    with pytest.raises(ConfigError):
        Settings.from_env(env)


def test_env_file_is_loaded_but_real_env_wins(tmp_path, monkeypatch) -> None:
    monkeypatch.delenv("ERP_USERNAME", raising=False)
    (tmp_path / ".env").write_text(
        f"ERP_BASE_URL=http://erp:8080\nERP_TENANT_ID=1001\nERP_USERNAME=from-file\nMCP_AUTH_TOKEN={TOKEN}\n",
        encoding="utf-8",
    )
    monkeypatch.setenv("ERP_USERNAME", "from-env")

    settings = Settings.load(env_dir=tmp_path)

    assert settings.erp_username == "from-env"
    assert settings.erp_configured is False  # .env 里没有密码
