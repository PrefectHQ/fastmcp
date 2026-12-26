---
"@prefecthq/fastmcp-ts": patch
---

Keep an OpenAPI whole-body argument from overwriting a path, query, header, or cookie parameter with the same name. The parameter is now suffixed, as other collisions already are, so `body` and `items` arguments route correctly.
