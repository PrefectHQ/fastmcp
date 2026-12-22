---
"@prefecthq/fastmcp-ts": patch
---

`CachingMiddleware` now leaves `_meta.progressToken` out of its default cache key, so identical calls from a client with a progress handler (including the FastMCP `Client`) are served from the cache instead of always missing.
