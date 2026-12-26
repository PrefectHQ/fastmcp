---
"@prefecthq/fastmcp-ts": patch
---

Rewrite the sibling `$ref`s of an OpenAPI property named `$ref` to `#/$defs/...`, so tool schemas no longer keep dangling `#/components/schemas/...` references, matching the Python library.
