---
"@prefecthq/fastmcp-ts": patch
---

Fix `Client` staying connected when `close()` is called while `connect()` is still running. The pending `connect()` now rejects.
