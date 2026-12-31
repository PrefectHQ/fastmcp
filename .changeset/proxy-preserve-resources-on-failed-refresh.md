---
"@prefecthq/fastmcp-ts": patch
---

Keep cached resources and resource templates on a TypeScript proxy when a `resources/list` or `resources/templates/list` refresh fails, instead of pruning them until the next successful refresh.
