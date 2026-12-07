---
"@prefecthq/fastmcp-ts": patch
---

OpenAPI resources whose upstream API answers with a vendor JSON media type now return that body as JSON text instead of a base64 blob. `application/vnd.api+json`, `application/problem+json` and every other RFC 6839 `+json` type were only matched by the literal `application/json` check, so the structured body fell through to the binary branch. The response media type is reported back as the content type, matching Python FastMCP.
