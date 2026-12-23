---
"@prefecthq/fastmcp-ts": patch
---

Type checking no longer needs `@anthropic-ai/sdk`, `openai` and `@google/genai` installed. The client types imported all three, so `tsc` failed without them unless `skipLibCheck` was on.
