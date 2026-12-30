---
"@prefecthq/fastmcp-ts": patch
---

Fix `MultiServerClient` sending calls to the wrong server when one server name starts with another, such as `team` and `team_docs`. If both servers produce the same tool or prompt name, it is now listed once.
