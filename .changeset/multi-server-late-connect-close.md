---
"@prefecthq/fastmcp-ts": patch
---

`MultiServerClient.connect()` now closes a server whose connection completes after another server's connection has already failed, instead of leaving it open after `close()`.
