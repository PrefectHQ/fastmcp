---
"@prefecthq/fastmcp-ts": patch
---

`OAuth` and `BrowserOAuth` accept an `issuer` for pre-registered clients. When it is set, `clientId` and `clientSecret` are only sent to that authorization server, and the flow fails if the MCP server advertises a different one. Set it whenever you pass a `clientSecret`; `OAuth` now warns if you don't.
