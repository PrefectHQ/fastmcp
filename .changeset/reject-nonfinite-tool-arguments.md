---
"@prefecthq/fastmcp-ts": patch
---

`callTool()` now throws a `TypeError` when an argument contains `NaN` or `Infinity`. Before, the server received `null` in its place.
