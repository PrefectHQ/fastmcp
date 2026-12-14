---
"@prefecthq/fastmcp-ts": patch
---

`createOpenAPIServer` now rejects path parameter values that contain slashes or `.` and `..` segments, encoded or not, because they could reach an endpoint the spec doesn't declare. If your API needs slashes in path values, pass `allowPathSlashes: true`.
