"""MCP 入口的共享令牌校验。

所有客户端共用一个令牌。它只解决“入口不裸奔”，不区分是谁在调用；按人控权是后续阶段的事。
"""

from __future__ import annotations

import secrets

from fastmcp.server.auth import AccessToken, TokenVerifier

CLIENT_ID = "xingyun-ai-shared"


class SharedTokenVerifier(TokenVerifier):
    """用常量时间比较校验 Bearer 令牌，通过则返回一个固定的匿名身份。"""

    def __init__(self, token: str) -> None:
        super().__init__()
        self._expected = token.encode()

    async def verify_token(self, token: str) -> AccessToken | None:
        if not secrets.compare_digest(token.encode(), self._expected):
            return None
        return AccessToken(
            token=token,
            client_id=CLIENT_ID,
            scopes=[],
            claims={"client": CLIENT_ID},
        )
