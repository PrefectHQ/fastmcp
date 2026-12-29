# Docs visual tests

Playwright captures full-page screenshots of the Mintlify Python docs in `docs/`.
The suite runs from this standalone npm project.

```bash
cd tests/visual
npm ci
npm exec -- playwright install chromium
npm test                         # starts the local Mintlify server
```

## CI

The **Docs visual tests** workflow captures screenshots on pull requests and pushes to `main`
that change the docs, the screenshot suite, or the workflow.

Connect the repository with the [Visualtests GitHub App](https://github.com/apps/visualtests-dev)
so the action can send screenshots directly to Visualtests. Run **Docs visual tests** on `main`
to create the baseline.

For fork pull requests, enable **Allow fork PR uploads** in the repository’s Visualtests settings.
The GitHub App needs **Actions: Read-only**. Once the baseline exists, rerun the fork workflow
to get an advisory comparison. The action uses a small GitHub artifact to authenticate the fork run.

## Which pages

`pages.mjs` reads `docs/docs.json`: every page in the current version's **Documentation**
dropdown, in navigation order, each once. Left out:

- the SDK reference (`python-sdk-pages.json`): generated from docstrings, the same template
  hundreds of times;
- the v2 and v3 archives: frozen;
- `changelog` and `updates`: each holds every release on one page, and each release adds an entry
  at the top that moves everything below it.

`VT_MAX_PAGES` (default 250) fails the run if the navigation outgrows it. Each screenshot is
named `docs/<page path>`. A page taller than 30,000 px (visualtests takes at most 40 megapixels)
is captured in parts: `docs/<page path>`, then `docs/<page path>/part-2`, and so on.

The shared sidebar stays visible in each page screenshot, but its pixels are ignored during
comparison. Review sidebar changes in `site/navigation`, which captures the sidebar on the
welcome page. Article content and previous/next links still count in each page comparison.

## What keeps screenshots stable

- Mintlify's site client is pinned (`--client-version` in `playwright.config.ts`); the CLI would
  otherwise fetch the latest at every start.
- In CI, browser, fonts and OS come from the pinned Playwright container image.
- Every request off localhost is refused except Font Awesome's icon CDN: no analytics, no GitHub
  star count, no YouTube players, no CDN assets inside the Prefab demo frames.
- Videos are paused at the first frame and masked; iframes are masked.
- The tests fix the page clock and seed `Math.random`. The capture SDK waits for fonts and images
  and samples animations to get a stable frame.
- The theme's fixed-height shell is unwrapped so the document grows with the page. Side-scrolling
  code blocks are set to clip, because Chromium leaves scroll containers far below the viewport
  unpainted. A scroll event is sent so the "On this page" highlight always matches the scroll
  position.
- Chromium gets a larger GPU memory budget, so long pages don't randomly lose tiles.

Light theme, 1280×800 viewport, device scale factor 1.
