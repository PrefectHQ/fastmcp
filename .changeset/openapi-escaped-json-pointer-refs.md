---
"@prefecthq/fastmcp-ts": patch
---

Resolve OpenAPI `$ref` pointers that use JSON Pointer escapes (`~1`, `~0`) or percent-encoding, such as `#/paths/~1pets~1%7BpetId%7D/...`, instead of dropping the referenced body or response schema.
