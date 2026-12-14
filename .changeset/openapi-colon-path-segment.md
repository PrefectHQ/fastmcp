---
"@prefecthq/fastmcp-ts": patch
---

`fromOpenAPI` tools now call the right URL for a path whose first segment contains a colon, such as `/{job}:cancel` or `/things:batchGet`. The segment was read as a URL scheme, so the request lost its base URL.
