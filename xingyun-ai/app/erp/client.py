"""ErpClient：像浏览器一样登录 ERP，缓存令牌，会话失效后自动重登一次。

几条必须守住的规则：

- 登录前先确认 ERP 不要求验证码；要求的话就不登录（网关没法填验证码）。
- ERP 连续 5 次密码错误会锁号。登录失败后进入冷却期，失败次数多就长时间不再尝试。
- 所有错误都映射成带稳定 code 的 ErpError，由工具层转成结构化返回。
"""

from __future__ import annotations

import asyncio
import logging
import time
from collections import deque
from collections.abc import Callable
from datetime import UTC, datetime

import httpx2 as httpx

from app import __version__
from app.config import Settings
from app.erp import envelope
from app.erp.errors import (
    CODE_AUTH_EXPIRED,
    CODE_CAPTCHA_REQUIRED,
    CODE_LOGIN_COOLDOWN,
    CODE_LOGIN_FAILED,
    CODE_NOT_CONFIGURED,
    CODE_UNAVAILABLE,
    ErpError,
)

logger = logging.getLogger(__name__)

# ERP 的操作日志会记录这个 UA，据此可以区分出网关发起的调用
USER_AGENT = f"xingyun-ai/{__version__}"

FAILURE_WINDOW_SECONDS = 600
FAILURE_COOLDOWN_SECONDS = 60
# 窗口内失败达到这个次数就长时间停手（ERP 是 5 次锁号）
HARD_COOLDOWN_FAILURES = 3
HARD_COOLDOWN_SECONDS = 1800
LOCKED_MARKERS = ("锁定",)
# 没能确认是否需要验证码时，隔多久再查一次
CAPTCHA_RECHECK_SECONDS = 60


class ErpClient:
    """一个服务账号对应一个实例。"""

    def __init__(
        self,
        settings: Settings,
        *,
        transport: httpx.AsyncBaseTransport | None = None,
        clock: Callable[[], float] | None = None,
    ) -> None:
        self._settings = settings
        # 可注入时钟，测试冷却期时不用真等
        self._now = clock or time.monotonic
        self._http = httpx.AsyncClient(
            base_url=settings.erp_base_url,
            timeout=settings.erp_timeout_seconds,
            transport=transport,
            headers={"User-Agent": USER_AGENT, "Accept": "application/json"},
            # 不读系统代理：ERP 在内网，走代理会连不上（开发机上配了系统代理时尤为明显）
            trust_env=False,
        )
        self._token: str | None = None
        self._login_lock = asyncio.Lock()
        self._captcha_required: bool | None = None
        self._captcha_checked_at = float("-inf")
        self._failures: deque[float] = deque()
        self._cooldown_until = 0.0
        self._last_request_at = self._now()
        self.last_ok_at: datetime | None = None
        self.last_error: str | None = None

    @property
    def username(self) -> str:
        return self._settings.erp_username

    @property
    def logged_in(self) -> bool:
        return self._token is not None

    async def aclose(self) -> None:
        await self._http.aclose()

    # ---------- 对外接口 ----------

    async def get(self, path: str, params: dict | None = None) -> object:
        """调一个需要登录的 GET 接口，成功返回 InvokeResult.data。"""
        if not self._settings.erp_configured:
            raise ErpError(
                CODE_NOT_CONFIGURED,
                "网关还没有配置 ERP 账号",
                hint="在 xingyun-ai.env 里填写 ERP_USERNAME 和 ERP_PASSWORD，然后重启容器",
            )
        token = self._token or await self._login(force=False)
        try:
            return await self._send(method="GET", path=path, token=token, params=params)
        except ErpError as exc:
            if exc.code != CODE_AUTH_EXPIRED:
                raise
        logger.info("ERP 会话已失效，重新登录后重试一次")
        token = await self._login(force=True)
        try:
            return await self._send(method="GET", path=path, token=token, params=params)
        except ErpError as exc:
            if exc.code == CODE_AUTH_EXPIRED:
                raise ErpError(
                    CODE_AUTH_EXPIRED,
                    "ERP 会话失效，重新登录后仍未恢复",
                    hint="查看网关日志确认登录是否成功",
                    trace_id=exc.trace_id,
                ) from exc
            raise

    async def keepalive_loop(self) -> None:
        """后台保活：长时间没有请求时调一次轻量接口，避免令牌因 2 小时无操作被冻结。"""
        interval = self._settings.erp_keepalive_minutes * 60
        check_every = max(1.0, min(60.0, interval / 4))
        while True:
            await asyncio.sleep(check_every)
            if not self._token:
                continue
            if self._now() - self._last_request_at < interval * 0.6:
                continue
            try:
                await self._send(method="GET", path="/auth/info", token=self._token)
                logger.debug("ERP 保活成功")
            except ErpError as exc:
                if exc.code == CODE_AUTH_EXPIRED:
                    self._token = None
                    logger.warning(
                        "保活发现 ERP 会话已失效，已清除缓存的令牌，下次调用时重新登录"
                    )
                else:
                    logger.warning("ERP 保活失败：%s", exc.message)

    # ---------- 请求 ----------

    async def _send(
        self,
        *,
        method: str,
        path: str,
        token: str | None,
        params: dict | None = None,
        data: dict | None = None,
    ) -> object:
        headers = {"X-Auth-Token": token} if token else {}
        try:
            response = await self._http.request(
                method, path, params=params, data=data, headers=headers
            )
        except httpx.TimeoutException as exc:
            self.last_error = f"timeout {method} {path}"
            raise ErpError(
                CODE_UNAVAILABLE,
                f"ERP 响应超时（{self._settings.erp_timeout_seconds:g} 秒）",
                hint="可以稍后重试；持续超时请检查 ERP 负载",
            ) from exc
        except httpx.HTTPError as exc:
            self.last_error = f"transport {method} {path}"
            raise ErpError(
                CODE_UNAVAILABLE,
                f"连接 ERP 失败（{exc.__class__.__name__}）",
                hint="检查 ERP_BASE_URL 是否正确、ERP 是否在运行",
            ) from exc
        return self._interpret(response, method=method, path=path)

    def _interpret(self, response: httpx.Response, *, method: str, path: str) -> object:
        status = response.status_code
        # ERP 的约定：正常是 200，出错一律是 500，真正的错误码在响应体里
        if status not in (200, 500):
            self.last_error = f"http {status} {method} {path}"
            raise ErpError(
                CODE_UNAVAILABLE,
                f"ERP 返回了意外的 HTTP 状态 {status}",
                http_status=status,
                hint="检查接口路径和 ERP_BASE_URL",
            )
        try:
            body = response.json()
        except ValueError as exc:
            self.last_error = f"non-json {method} {path}"
            raise ErpError(
                CODE_UNAVAILABLE,
                "ERP 返回了无法解析的内容（不是 JSON）",
                http_status=status,
                hint="检查接口路径是否正确",
            ) from exc
        if not isinstance(body, dict) or "code" not in body:
            self.last_error = f"unexpected body {method} {path}"
            raise ErpError(
                CODE_UNAVAILABLE, "ERP 返回的内容不是预期的结构", http_status=status
            )

        self._last_request_at = self._now()
        try:
            result = envelope.interpret(body, http_status=status)
        except ErpError as exc:
            self.last_error = f"{exc.code} {method} {path}"
            raise
        self.last_ok_at = datetime.now(UTC)
        self.last_error = None
        return result

    # ---------- 登录 ----------

    async def _login(self, *, force: bool) -> str:
        async with self._login_lock:
            if self._token and not force:
                return self._token

            now = self._now()
            if now < self._cooldown_until:
                remaining = int(self._cooldown_until - now) + 1
                raise ErpError(
                    CODE_LOGIN_COOLDOWN,
                    f"ERP 登录失败后处于冷却期，约 {remaining} 秒后才会再试",
                    hint="这是为了防止连续失败把账号锁死。请检查 ERP 账号、密码、租户 ID 是否正确",
                )

            form = {
                "tenantId": self._settings.erp_tenant_id,
                "username": self._settings.erp_username,
                "password": self._settings.erp_password,
            }
            try:
                if await self._captcha_required_check(form):
                    self.last_error = "captcha required"
                    raise ErpError(
                        CODE_CAPTCHA_REQUIRED,
                        "ERP 打开了登录验证码，网关无法自动登录",
                        hint="在 ERP 的系统参数里把 login-captcha.enabled 设为 false",
                    )
                data = await self._send(
                    method="POST", path="/auth/login", data=form, token=None
                )
            except ErpError as exc:
                if exc.code == CODE_CAPTCHA_REQUIRED:
                    raise
                if exc.body_code is None:
                    # 网络层面的问题，不是密码错，不计入失败次数
                    raise
                # ERP 明确拒绝了这次登录，计入失败次数
                self._record_login_failure(exc)
                raise ErpError(
                    CODE_LOGIN_FAILED,
                    f"ERP 登录失败：{exc.message}",
                    hint="检查 ERP 账号、密码、租户 ID 是否正确，账号是否被停用或锁定",
                    trace_id=exc.trace_id,
                    body_code=exc.body_code,
                ) from exc

            token = data.get("token") if isinstance(data, dict) else None
            if not isinstance(token, str) or not token:
                self.last_error = "login without token"
                raise ErpError(
                    CODE_LOGIN_FAILED,
                    "ERP 登录接口没有返回令牌",
                    hint="ERP 版本可能和网关预期的不一致",
                )

            self._token = token
            self._failures.clear()
            self._cooldown_until = 0.0
            logger.info("已登录 ERP，账号 %s", self._settings.erp_username)
            return token

    async def _captcha_required_check(self, form: dict) -> bool:
        """ERP 是否要求登录验证码。结果只查一次；查不到就按不要求处理，登录会给出真实结果。"""
        if self._captcha_required is not None:
            return self._captcha_required
        if self._now() - self._captcha_checked_at < CAPTCHA_RECHECK_SECONDS:
            # 刚才没查到（ERP 没应答），先按不要求处理，登录会给出真实结果
            return False
        self._captcha_checked_at = self._now()
        try:
            data = await self._send(
                method="POST",
                path="/auth/captcha/require",
                data={"tenantId": form["tenantId"], "username": form["username"]},
                token=None,
            )
        except ErpError as exc:
            if exc.body_code is not None:
                # 租户不存在、已停用等，ERP 在这一步就会拒绝
                raise
            logger.warning("无法确认 ERP 是否需要验证码：%s", exc.message)
            return False
        self._captcha_required = bool(data)
        return self._captcha_required

    def _record_login_failure(self, exc: ErpError) -> None:
        now = self._now()
        self._failures.append(now)
        while self._failures and now - self._failures[0] > FAILURE_WINDOW_SECONDS:
            self._failures.popleft()

        if any(marker in exc.message for marker in LOCKED_MARKERS):
            self._cooldown_until = now + HARD_COOLDOWN_SECONDS
            logger.error(
                "ERP 账号 %s 已被锁定，%d 分钟内不再尝试登录",
                self._settings.erp_username,
                HARD_COOLDOWN_SECONDS // 60,
            )
            return

        count = len(self._failures)
        if count >= HARD_COOLDOWN_FAILURES:
            self._cooldown_until = now + HARD_COOLDOWN_SECONDS
            logger.error(
                "ERP 登录失败（%d 秒内第 %d 次），%d 分钟内不再尝试登录：%s",
                FAILURE_WINDOW_SECONDS,
                count,
                HARD_COOLDOWN_SECONDS // 60,
                exc.message,
            )
        else:
            self._cooldown_until = now + FAILURE_COOLDOWN_SECONDS
            logger.error(
                "ERP 登录失败（%d 秒内第 %d 次），%d 秒后再试：%s",
                FAILURE_WINDOW_SECONDS,
                count,
                FAILURE_COOLDOWN_SECONDS,
                exc.message,
            )
