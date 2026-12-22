---
name: release-notes
description: Write release notes for a version from the pull requests merged since the last tag. Use when cutting a release.
---

# Release notes

1. Call the `merged` tool with the last tag to get what landed since.
2. Group the pull requests by their label: `feature`, `fix`, then `chore`.
3. Fill in `template.md`. One line per pull request, in the reader's words,
   not the commit's. Leave `chore` out unless a user would notice it.
4. Name a breaking change first, with what to do about it.
