---
"@prefecthq/fastmcp-ts": patch
---

`GoogleSamplingAdapter` now defaults to `gemini-3.8-flash`, since `gemini-2.0-flash` was shut down on June 1, 2026. Replayed tool calls also carry a placeholder `thoughtSignature`, which Gemini 3 models require.
