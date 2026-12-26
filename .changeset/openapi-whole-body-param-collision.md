---
"@prefecthq/fastmcp-ts": patch
---

Include whole-body OpenAPI parameter names (`body` for `$ref` bodies, normalized `title` or `body_data` otherwise) in collision detection so same-named path, query, header, or cookie parameters keep their `__<location>` suffix instead of being overwritten.
