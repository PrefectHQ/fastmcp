---
"@prefecthq/fastmcp-ts": patch
---

Preserve the request signal with `CancellationMiddleware` so tools can stop pending work when clients cancel over sessionful legacy HTTP or stdio.
