---
"@prefecthq/fastmcp-ts": patch
---

OpenAPI tools now send object-valued headers in simple style. A value like `{role: "admin"}` becomes `role,admin` by default or `role=admin` with `explode: true`. Previously it was sent as `[object Object]`.
