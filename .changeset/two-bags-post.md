---
"@prefecthq/fastmcp-ts": patch
---

Apply mount prefixes to `scheme://` resource links in tool and prompt results so clients read the child's resource. This includes external URLs such as `https://example.com/path`. Return external URLs as text to keep them unchanged.
