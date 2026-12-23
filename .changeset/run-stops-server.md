---
"@prefecthq/fastmcp-ts": patch
---

`fastmcp run server.ts` now stops the server when the CLI gets SIGTERM or SIGINT, and waits for it to finish shutting down. Before, the server could keep running and hold its port. `--reload` also waits for the old server to exit before starting the new one.
