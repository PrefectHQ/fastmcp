"""ErpClient：登录、令牌、重登、锁号保护、错误映射。"""

from __future__ import annotations

import asyncio

import httpx2 as httpx
import pytest
from app.erp.client import (
    FAILURE_COOLDOWN_SECONDS,
    HARD_COOLDOWN_SECONDS,
    USER_AGENT,
    ErpClient,
)
from app.erp.errors import (
    CODE_AUTH_EXPIRED,
    CODE_CAPTCHA_REQUIRED,
    CODE_FORBIDDEN,
    CODE_LOGIN_COOLDOWN,
    CODE_LOGIN_FAILED,
    CODE_NOT_CONFIGURED,
    CODE_UNAVAILABLE,
    ErpError,
)

from tests.conftest import FakeClock, FakeErp, fail, make_settings, ok


def make_client(
    fake_erp: FakeErp, clock: FakeClock | None = None, **overrides: str
) -> ErpClient:
    return ErpClient(
        make_settings(**overrides),
        transport=httpx.MockTransport(fake_erp.handler),
        clock=clock,
    )


async def test_first_call_logs_in_then_sends_token(fake_erp: FakeErp) -> None:
    fake_erp.routes["/custom/sku/query"] = lambda request: ok(
        {"datas": [], "totalCount": 0}
    )

    client = make_client(fake_erp)
    data = await client.get("/custom/sku/query", params={"keyword": "x"})

    assert data == {"datas": [], "totalCount": 0}
    assert fake_erp.paths == [
        "/auth/captcha/require",
        "/auth/login",
        "/custom/sku/query",
    ]

    login = fake_erp.requests[1]
    assert login.method == "POST"
    form = dict(pair.split("=", 1) for pair in login.content.decode().split("&"))
    assert form == {"tenantId": "1", "username": "svc", "password": "pw"}

    query = fake_erp.requests[2]
    assert query.headers["X-Auth-Token"] == "tok-1"
    assert query.headers["User-Agent"] == USER_AGENT
    assert query.url.params["keyword"] == "x"


async def test_second_call_reuses_token(fake_erp: FakeErp) -> None:
    fake_erp.routes["/custom/sku/query"] = lambda request: ok(
        {"datas": [], "totalCount": 0}
    )
    client = make_client(fake_erp)

    await client.get("/custom/sku/query")
    await client.get("/custom/sku/query")

    assert fake_erp.count("/auth/login") == 1


async def test_relogin_once_when_session_expired(fake_erp: FakeErp) -> None:
    answers = [fail(401, "请重新登录！"), ok({"datas": [], "totalCount": 0})]
    fake_erp.routes["/custom/sku/query"] = lambda request: answers.pop(0)
    client = make_client(fake_erp)

    data = await client.get("/custom/sku/query")

    assert data == {"datas": [], "totalCount": 0}
    assert fake_erp.count("/auth/login") == 2
    assert fake_erp.paths == [
        "/auth/captcha/require",
        "/auth/login",
        "/custom/sku/query",
        "/auth/login",
        "/custom/sku/query",
    ]


async def test_gives_up_when_still_expired_after_relogin(fake_erp: FakeErp) -> None:
    fake_erp.routes["/custom/sku/query"] = lambda request: fail(401, "请重新登录！")
    client = make_client(fake_erp)

    with pytest.raises(ErpError) as caught:
        await client.get("/custom/sku/query")

    assert caught.value.code == CODE_AUTH_EXPIRED
    assert "仍未恢复" in caught.value.message
    assert fake_erp.count("/auth/login") == 2


async def test_not_configured_sends_nothing(fake_erp: FakeErp) -> None:
    client = make_client(fake_erp, ERP_USERNAME="", ERP_PASSWORD="")

    with pytest.raises(ErpError) as caught:
        await client.get("/custom/sku/query")

    assert caught.value.code == CODE_NOT_CONFIGURED
    assert fake_erp.requests == []


async def test_forbidden_is_mapped_with_trace_id(fake_erp: FakeErp) -> None:
    fake_erp.routes["/basedata/supplier/query"] = lambda request: fail(
        403, "无系统权限！", "trace-403"
    )
    client = make_client(fake_erp)

    with pytest.raises(ErpError) as caught:
        await client.get("/basedata/supplier/query")

    assert caught.value.code == CODE_FORBIDDEN
    assert caught.value.trace_id == "trace-403"
    assert "权限码" in (caught.value.hint or "")


async def test_other_business_error_is_mapped(fake_erp: FakeErp) -> None:
    fake_erp.routes["/custom/sku"] = lambda request: fail(
        500, "参数不合法", "trace-500"
    )
    client = make_client(fake_erp)

    with pytest.raises(ErpError) as caught:
        await client.get("/custom/sku", params={"skuId": "x"})

    assert caught.value.code == "erp_error"
    assert caught.value.message == "参数不合法"
    assert caught.value.trace_id == "trace-500"


@pytest.mark.parametrize(
    "outcome",
    [
        httpx.ReadTimeout("slow"),
        httpx.ConnectError("refused"),
        httpx.Response(404, text="not found"),
        httpx.Response(200, text="<html>login</html>"),
        httpx.Response(200, json={"foo": "bar"}),
    ],
)
async def test_unavailable_situations(fake_erp: FakeErp, outcome) -> None:
    fake_erp.routes["/custom/sku/query"] = lambda request: outcome
    client = make_client(fake_erp)

    with pytest.raises(ErpError) as caught:
        await client.get("/custom/sku/query")

    assert caught.value.code == CODE_UNAVAILABLE


async def test_login_failure_starts_short_cooldown(
    fake_erp: FakeErp, clock: FakeClock
) -> None:
    fake_erp.login_responses = [fail(419, "用户名或密码错误！")]
    client = make_client(fake_erp, clock)

    with pytest.raises(ErpError) as caught:
        await client.get("/custom/sku/query")
    assert caught.value.code == CODE_LOGIN_FAILED
    assert caught.value.body_code == 419
    assert "用户名或密码错误" in caught.value.message

    requests_so_far = len(fake_erp.requests)

    # 冷却期内不再发任何登录请求
    clock.advance(FAILURE_COOLDOWN_SECONDS - 1)
    with pytest.raises(ErpError) as cooldown:
        await client.get("/custom/sku/query")
    assert cooldown.value.code == CODE_LOGIN_COOLDOWN
    assert len(fake_erp.requests) == requests_so_far

    # 冷却期过后会再试一次；这次 ERP 正常，于是成功
    clock.advance(2)
    fake_erp.routes["/custom/sku/query"] = lambda request: ok(
        {"datas": [], "totalCount": 0}
    )
    assert await client.get("/custom/sku/query") == {"datas": [], "totalCount": 0}


async def test_three_failures_trigger_long_cooldown(
    fake_erp: FakeErp, clock: FakeClock
) -> None:
    fake_erp.login_responses = [fail(419, "用户名或密码错误！")] * 3
    client = make_client(fake_erp, clock)

    for attempt in range(3):
        with pytest.raises(ErpError) as caught:
            await client.get("/custom/sku/query")
        assert caught.value.code == CODE_LOGIN_FAILED
        clock.advance(FAILURE_COOLDOWN_SECONDS + 1)

    assert fake_erp.count("/auth/login") == 3
    requests_so_far = len(fake_erp.requests)

    clock.advance(300)
    with pytest.raises(ErpError) as cooldown:
        await client.get("/custom/sku/query")
    assert cooldown.value.code == CODE_LOGIN_COOLDOWN
    assert len(fake_erp.requests) == requests_so_far

    # 长冷却期过后才允许第 4 次尝试（ERP 第 5 次才锁号，留了一次余量）
    clock.advance(HARD_COOLDOWN_SECONDS)
    fake_erp.routes["/custom/sku/query"] = lambda request: ok(
        {"datas": [], "totalCount": 0}
    )
    await client.get("/custom/sku/query")
    assert fake_erp.count("/auth/login") == 4


async def test_locked_account_waits_long_immediately(
    fake_erp: FakeErp, clock: FakeClock
) -> None:
    fake_erp.login_responses = [fail(419, "用户已锁定，无法登录！")]
    client = make_client(fake_erp, clock)

    with pytest.raises(ErpError) as caught:
        await client.get("/custom/sku/query")
    assert caught.value.code == CODE_LOGIN_FAILED

    clock.advance(FAILURE_COOLDOWN_SECONDS + 1)
    with pytest.raises(ErpError) as cooldown:
        await client.get("/custom/sku/query")
    assert cooldown.value.code == CODE_LOGIN_COOLDOWN
    assert fake_erp.count("/auth/login") == 1


async def test_network_error_during_login_is_not_counted(
    fake_erp: FakeErp, clock: FakeClock
) -> None:
    fake_erp.login_responses = [httpx.ConnectError("refused")]
    client = make_client(fake_erp, clock)

    with pytest.raises(ErpError) as caught:
        await client.get("/custom/sku/query")
    assert caught.value.code == CODE_UNAVAILABLE

    fake_erp.routes["/custom/sku/query"] = lambda request: ok(
        {"datas": [], "totalCount": 0}
    )
    await client.get("/custom/sku/query")
    assert fake_erp.count("/auth/login") == 2


async def test_captcha_required_blocks_login(fake_erp: FakeErp) -> None:
    fake_erp.captcha_required = True
    client = make_client(fake_erp)

    with pytest.raises(ErpError) as caught:
        await client.get("/custom/sku/query")

    assert caught.value.code == CODE_CAPTCHA_REQUIRED
    assert fake_erp.paths == ["/auth/captcha/require"]


async def test_concurrent_calls_log_in_once(fake_erp: FakeErp) -> None:
    fake_erp.routes["/custom/sku/query"] = lambda request: ok(
        {"datas": [], "totalCount": 0}
    )
    client = make_client(fake_erp)

    await asyncio.gather(*(client.get("/custom/sku/query") for _ in range(5)))

    assert fake_erp.count("/auth/login") == 1
    assert fake_erp.count("/custom/sku/query") == 5
