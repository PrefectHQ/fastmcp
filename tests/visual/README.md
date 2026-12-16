# Docs visual tests

Playwright captures full-page screenshots of the Mintlify Python docs in `docs/`.
The suite runs from this standalone npm project.

```bash
cd tests/visual
npm ci
npm exec -- playwright install chromium
npm test                         # starts the local Mintlify server
npm run cogs -- collect          # summarizes the PNGs in test-results/
```

## CI

The **Docs visual tests** workflow runs when docs or the screenshot suite change.
Fork pull requests get downloadable `docs-screenshots-*` artifacts for manual
review.

To enable visual comparisons, install the [Visualtests GitHub App](https://visualtests.dev)
for the repository, set the Actions repository variable `VISUALTESTS_ENABLED` to
`true`, and run **Docs visual tests** on `main` to create the baseline. Future
runs on `main` update it, and same-repository pull requests get a comparison
through GitHub OIDC.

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

## What keeps screenshots stable

- Mintlify's site client is pinned (`--client-version` in `playwright.config.ts`); the CLI would
  otherwise fetch the latest at every start.
- In CI, browser, fonts and OS come from the pinned Playwright container image.
- Every request off localhost is refused except Font Awesome's icon CDN: no analytics, no GitHub
  star count, no YouTube players, no CDN assets inside the Prefab demo frames.
- Videos are paused at the first frame and masked; iframes are masked.
- The visualtests fixture freezes `Date` and seeds `Math.random`, turns off animations and
  transitions, and waits for fonts, images and the network.
- The theme's fixed-height shell is unwrapped so the document grows with the page. Side-scrolling
  code blocks are set to clip, because Chromium leaves scroll containers far below the viewport
  unpainted. A scroll event is sent so the "On this page" highlight always matches the scroll
  position.
- Chromium gets a larger GPU memory budget, so long pages don't randomly lose tiles.

Light theme, 1280×800 viewport, device scale factor 1.
