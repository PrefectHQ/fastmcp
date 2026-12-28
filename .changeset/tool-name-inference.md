---
"@prefecthq/fastmcp-ts": patch
---

`server.tool()` now takes the tool's `name` and `description` from the handler function when the config leaves them out, as the docs describe and as `server.prompt()` already does.
