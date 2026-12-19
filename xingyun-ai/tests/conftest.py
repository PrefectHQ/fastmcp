"""测试共用件：一套合法的配置，和一个可编程的 ERP 替身。"""

from __future__ import annotations

from collections.abc import Callable

import httpx2 as httpx
import pytest
from app.config import Settings
from app.server import build_server

TOKEN = "t" * 32


def make_settings(**overrides: str) -> Settings:
    env = {
        "ERP_BASE_URL": "http://erp.test",
        "ERP_TENANT_ID": "1",
        "ERP_USERNAME": "svc",
        "ERP_PASSWORD": "pw",
        "MCP_AUTH_TOKEN": TOKEN,
        "LOG_LEVEL": "WARNING",
    }
    env.update(overrides)
    return Settings.from_env(env)


def ok(data: object) -> httpx.Response:
    return httpx.Response(200, json={"code": 200, "msg": "success", "data": data})


def fail(code: int, msg: str, trace_id: str = "trace-1") -> httpx.Response:
    return httpx.Response(500, json={"code": code, "msg": msg, "traceId": trace_id})


def page(items: list, *, total: int | None = None, page_size: int = 20) -> dict:
    return {
        "totalCount": len(items) if total is None else total,
        "pageIndex": 1,
        "pageSize": page_size,
        "totalPage": 1,
        "hasNext": False,
        "datas": items,
    }


class FakeErp:
    """记录收到的请求，按路径返回预设的响应。登录失败等场景通过 login_responses 逐次指定。"""

    def __init__(self) -> None:
        self.requests: list[httpx.Request] = []
        self.login_responses: list[httpx.Response | Exception] = []
        self.captcha_required = False
        self.routes: dict[
            str, Callable[[httpx.Request], httpx.Response | Exception]
        ] = {}

    def handler(self, request: httpx.Request) -> httpx.Response:
        self.requests.append(request)
        path = request.url.path
        outcome: httpx.Response | Exception
        if path == "/auth/captcha/require":
            outcome = ok(self.captcha_required)
        elif path == "/auth/login":
            outcome = (
                self.login_responses.pop(0)
                if self.login_responses
                else ok({"token": "tok-1", "user": {"name": "svc"}})
            )
        elif path in self.routes:
            outcome = self.routes[path](request)
        else:
            outcome = fail(500, f"no mock for {path}")
        if isinstance(outcome, Exception):
            raise outcome
        return outcome

    @property
    def paths(self) -> list[str]:
        return [request.url.path for request in self.requests]

    def count(self, path: str) -> int:
        return self.paths.count(path)


class FakeClock:
    def __init__(self) -> None:
        self.now = 1_000.0

    def __call__(self) -> float:
        return self.now

    def advance(self, seconds: float) -> None:
        self.now += seconds


@pytest.fixture
def clock() -> FakeClock:
    return FakeClock()


@pytest.fixture
def fake_erp() -> FakeErp:
    return FakeErp()


@pytest.fixture
def server(fake_erp: FakeErp):
    """组装好的 FastMCP 实例，ERP 用替身。"""
    return build_server(
        make_settings(), transport=httpx.MockTransport(fake_erp.handler)
    )
