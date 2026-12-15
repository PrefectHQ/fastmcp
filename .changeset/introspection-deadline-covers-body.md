---
"@prefecthq/fastmcp-ts": patch
---

`introspectionVerifier`'s `timeoutMs` now bounds the response body read as well as the request, even when the body stream ignores the abort signal.
