---
"@prefecthq/fastmcp-ts": patch
---

`fastmcp run server.ts` now stops the server when the CLI gets SIGTERM or SIGINT, and waits for it to finish shutting down. Before, the server could keep running and hold its port. `--reload` also waits for the old server to exit before starting the new one. There is no time limit on that wait: a server that ignores SIGTERM keeps the CLI running until something kills it. If a `.js` or `.mjs` server crashes by signal, such as when it runs out of memory, the CLI now exits with 128 plus the signal number instead of 0, as it already did for TypeScript servers.
