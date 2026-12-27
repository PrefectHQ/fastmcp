---
"@prefecthq/fastmcp-ts": patch
---

`FastMCPOptions.cacheHints` now accepts `skills/list` and `skills/get`, so a server can tell clients how long its skill listings stay fresh. Both still answer `ttlMs: 0` and `cacheScope: 'private'` when no hint is set.
