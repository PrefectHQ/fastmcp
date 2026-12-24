---
"@prefecthq/fastmcp-ts": patch

---

Fix `Client.connect()` leaking references when concurrent calls fail so a single successful retry needs only one `close()`.
