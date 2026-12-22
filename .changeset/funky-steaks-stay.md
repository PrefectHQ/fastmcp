---
"@prefecthq/fastmcp-ts": patch
---

Reclaim expired `CachingMiddleware` responses on the next cache lookup, even when the request uses a different key.
