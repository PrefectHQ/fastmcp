---
"@prefecthq/fastmcp-ts": patch
---

`@prefecthq/fastmcp-ts/server` and `/client` now load in projects without `"type": "module"`, so `fastmcp run server.ts` no longer fails with `ERR_PACKAGE_PATH_NOT_EXPORTED` there.
