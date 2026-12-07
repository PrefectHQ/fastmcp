---
"@prefecthq/fastmcp-ts": patch
---

OpenAPI query parameters with `style: spaceDelimited` or `style: pipeDelimited` now honor the OpenAPI `explode` default of `false` when the field is omitted, joining array values with the style's delimiter instead of repeating the query key. This matches the Python FastMCP request director.
