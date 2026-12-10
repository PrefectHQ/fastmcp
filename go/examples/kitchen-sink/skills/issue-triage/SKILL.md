---
name: issue-triage
description: Triage a bug report against the notes server before filing or closing it.
---

# Issue triage

1. Call `search_notes` with the words of the report's title.
2. Read each matching note through its `note://{id}` resource.
3. When a note already covers the report, link it and stop.
4. Otherwise, write a new note that states the steps to reproduce.

Never call `delete_note` during triage. See [labels.md](labels.md) for the
labels to apply.
