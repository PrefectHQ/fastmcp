---
"@prefecthq/fastmcp-ts": patch
---

OpenAPI tools with an `application/x-www-form-urlencoded` body now send object fields, and arrays holding objects or arrays, as JSON. Other arrays send one field per item. Before, an object was sent as `[object Object]` and an array was joined into one comma-separated value.
