---
"@prefecthq/fastmcp-ts": patch
---

OpenAPI query and header parameters declared with JSON content are now sent as one JSON value. Before, an object in a header was sent as `[object Object]`, and an object in a query parameter was split into separate parameters. A string value now has JSON quotes.
