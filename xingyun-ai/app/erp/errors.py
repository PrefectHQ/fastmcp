"""ERP 调用错误。每个错误都有一个稳定的 code，工具把它原样放进返回结构的 error.code。"""

from __future__ import annotations

# 网关还没配置 ERP 账号
CODE_NOT_CONFIGURED = "erp_not_configured"
# ERP 打开了登录验证码，网关无法无人值守登录
CODE_CAPTCHA_REQUIRED = "erp_captcha_required"
# 登录失败（账号、密码、租户不对，或账号被停用、锁定）
CODE_LOGIN_FAILED = "erp_login_failed"
# 登录失败后的冷却期内，暂不尝试登录（防止连续失败把账号锁死）
CODE_LOGIN_COOLDOWN = "erp_login_cooldown"
# ERP 会话失效
CODE_AUTH_EXPIRED = "erp_auth_expired"
# 服务账号没有这个接口的权限
CODE_FORBIDDEN = "erp_forbidden"
# ERP 不可达、超时，或返回了无法理解的内容
CODE_UNAVAILABLE = "erp_unavailable"
# ERP 返回的其它业务错误
CODE_ERROR = "erp_error"


class ErpError(Exception):
    """调用 ERP 失败。message 给模型和人看，body_code 是 ERP 响应体里的业务码。"""

    def __init__(
        self,
        code: str,
        message: str,
        *,
        hint: str | None = None,
        trace_id: str | None = None,
        body_code: int | None = None,
        http_status: int | None = None,
    ) -> None:
        super().__init__(message)
        self.code = code
        self.message = message
        self.hint = hint
        self.trace_id = trace_id
        self.body_code = body_code
        self.http_status = http_status

    def to_dict(self) -> dict:
        """工具返回结构里的 error 对象。"""
        error: dict = {"code": self.code, "message": self.message}
        if self.hint:
            error["hint"] = self.hint
        if self.trace_id:
            error["trace_id"] = self.trace_id
        return error
