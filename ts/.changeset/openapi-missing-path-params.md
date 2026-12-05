---
"@prefecthq/fastmcp-ts": patch
---

OpenAPI tools called without a path argument (omitted or null) now return the tool error `Missing required arguments: <name>` and send no request, instead of sending the literal `{name}` placeholder to the API. Request building also rejects any unfilled path template placeholder.
