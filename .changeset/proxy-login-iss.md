---
"@prefecthq/fastmcp-ts": patch
---

Fix sign-in through `oauthProxy`. The server promised clients an `iss` parameter that the upstream provider never sends, so clients that check it, including FastMCP's own, refused the login.
