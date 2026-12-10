---
"@prefecthq/fastmcp-ts": patch
---

`FastMCP.close()` no longer hangs on an HTTP server when a client has not read the end of a response the server already finished, such as a proxy's idle event stream.
