---
"@prefecthq/fastmcp-ts": patch
---

`CachingMiddleware` now drops expired responses from memory when it stores a new one, instead of keeping every response for the life of the server.
