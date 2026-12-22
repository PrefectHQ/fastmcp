---
"@prefecthq/fastmcp-ts": patch
---

Preserve the JSON type passed to `fastmcp call --input-json` when a tool parameter accepts both that type and a string. This also keeps numeric-looking strings such as `"007"` intact.
