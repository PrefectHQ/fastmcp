---
"@prefecthq/fastmcp-ts": patch
---

`close()` on an HTTP server now closes every open client connection, so it no longer waits forever. Before, it could hang on a custom route that never responds, or on a keep-alive connection that Node did not count as idle, as Node 27.0.0-alpha.0.3.0 does after a proxy client's last request.
