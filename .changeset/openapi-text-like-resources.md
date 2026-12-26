---
"@prefecthq/fastmcp-ts": patch
---

Read OpenAPI resources that return YAML, `+xml` (such as Atom) or NDJSON as text instead of base64 blobs, matching the Python library. They are decoded with their declared charset and stay blobs if they do not decode. SVG stays a blob.
