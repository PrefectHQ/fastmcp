---
"@prefecthq/fastmcp-ts": patch
---

On Windows, `OAuth` opens the authorization URL through the system URL handler instead of `cmd /c start`, so a URL with `&` or `%` reaches the browser unchanged.
