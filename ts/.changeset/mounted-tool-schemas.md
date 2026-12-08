---
"@prefecthq/fastmcp-ts": patch
---

Preserve auto-generated input and output JSON schemas on tools mirrored by `mount()`. Mounted tools now advertise the same schemas as the child server, while validation stays delegated to the child.
