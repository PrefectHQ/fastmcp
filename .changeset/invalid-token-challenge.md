---
"@prefecthq/fastmcp-ts": patch
---

A 401 for a rejected bearer token now says `error="invalid_token"` in `WWW-Authenticate` with every token verifier, not only with `remoteAuth`. Clients can tell a bad token from a missing one.
