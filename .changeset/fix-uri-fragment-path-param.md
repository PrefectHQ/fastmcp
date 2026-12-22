---
"@prefecthq/fastmcp-ts": patch
---

Fix URI fragment (#...) leaking into the last path parameter captured by resource template matching. The fragment is now stripped before regex matching, so only the path portion is captured. A percent-encoded '#' (%23) is preserved correctly as a literal character.
