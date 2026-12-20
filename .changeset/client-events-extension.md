---
"@prefecthq/fastmcp-ts": minor
---

`Client` supports the MCP Events extension (SEP-3415). Opt in with `capabilities.extensions[EVENTS_EXTENSION_ID]`, then call `listEvents()` to see a server's event types and `subscribeEvents()` to receive their events. The subscription picks push or poll delivery, tracks the cursor, drops repeated events, and recovers from transient failures. The MCP SDK marks Events experimental, so these methods may change in a minor release. The MCP SDK packages now require 2.6.0 or later.
