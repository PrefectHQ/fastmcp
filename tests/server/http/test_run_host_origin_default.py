from typing import Any
from unittest.mock import AsyncMock, patch

import httpx
import pytest

from fastmcp import FastMCP

INITIALIZE = {
    "jsonrpc": "2.0",
    "id": 1,
    "method": "initialize",
    "params": {
        "protocolVersion": "2025-06-18",
        "capabilities": {},
        "clientInfo": {"name": "test", "version": "1"},
    },
}


async def _status_for_rebound_request(host: str, **run_kwargs: Any) -> int:
    server = FastMCP("Test")
    with (
        patch("fastmcp.server.mixins.transport.uvicorn.Config") as config,
        patch("fastmcp.server.mixins.transport.uvicorn.Server") as uvicorn_server,
    ):
        uvicorn_server.return_value.serve = AsyncMock()
        await server.run_http_async(
            show_banner=False, host=host, port=8000, **run_kwargs
        )
        app = config.call_args.args[0]

    headers = {
        "accept": "application/json, text/event-stream",
        "content-type": "application/json",
        "host": "attacker.example:8000",
        "origin": "http://attacker.example:8000",
    }
    async with app.router.lifespan_context(app):
        async with httpx.AsyncClient(
            transport=httpx.ASGITransport(app=app, client=("127.0.0.1", 5555)),
            base_url="http://127.0.0.1:8000",
        ) as client:
            response = await client.post("/mcp", json=INITIALIZE, headers=headers)
    return response.status_code


@pytest.mark.parametrize("host", ["127.0.0.1", "localhost", "::1"])
async def test_loopback_run_rejects_foreign_host_by_default(host: str):
    assert await _status_for_rebound_request(host) == 421


async def test_non_loopback_run_keeps_guard_off_by_default():
    assert await _status_for_rebound_request("0.0.0.0") == 200


async def test_explicit_false_still_disables_guard_on_loopback():
    assert (
        await _status_for_rebound_request("127.0.0.1", host_origin_protection=False)
        == 200
    )


async def test_rejected_host_logs_how_to_allow_it(caplog):
    with caplog.at_level("DEBUG", logger="fastmcp.server.http"):
        assert await _status_for_rebound_request("127.0.0.1") == 421
    warnings = [r for r in caplog.records if r.levelname == "WARNING"]
    assert len(warnings) == 1
    assert "attacker.example:8000" in warnings[0].getMessage()
    assert "FASTMCP_HTTP_ALLOWED_HOSTS" in warnings[0].getMessage()
