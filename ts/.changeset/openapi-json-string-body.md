---
"@prefecthq/fastmcp-ts": patch
---

OpenAPI tools with an `application/json` or `application/*+json` request body whose schema is a string now send the value JSON-encoded, instead of the bare unquoted string that fails to parse as JSON. The declared content type, including parameters such as `charset`, is preserved, and non-JSON scalar bodies such as `text/plain` are unchanged.
