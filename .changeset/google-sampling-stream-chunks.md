---
"@prefecthq/fastmcp-ts": patch
---

Accumulate streamed text and `functionCalls` across all chunks in `GoogleSamplingAdapter` instead of building the result from only the final `generateContentStream()` chunk.
