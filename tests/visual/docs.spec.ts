import { expect, type Page, test } from "@playwright/test";
import { freeze, screenshot } from "@visualtests/playwright";
import { docsPages } from "./pages.mjs";

// Requests that may leave localhost: Font Awesome's icon CDN, which Mintlify draws every icon
// from at a pinned version. Everything else (analytics, the GitHub star count, embedded
// YouTube players, the CDN assets of the Prefab demo frames) is refused, so a third party's
// outage or change can't alter a screenshot.
const ALLOWED_HOSTS = new Set(["localhost", "127.0.0.1", "d3gk2c5xim1je2.cloudfront.net"]);

// The almond theme renders the page in a fixed-height shell whose <main> scrolls, so the document
// itself never grows and a full-page capture would stop at the viewport. Let the shell grow with
// its content instead; the header, banner and sidebar stay fixed at the top.
const UNWRAP_SHELL_CSS = `
html, body { height: auto !important; overflow: visible !important; }
.almond-layout { position: absolute !important; bottom: auto !important; }
.almond-layout > div { height: auto !important; }
#content-container { overflow: visible !important; }
`;

// visualtests takes images of at most 40 megapixels (31,250 px tall at 1280 wide). A page taller
// than this is captured in parts, each a window this tall onto the page's content.
const MAX_HEIGHT = 30_000;

// Painted over and ignored by the comparison: autoplaying videos and every iframe (YouTube
// embeds and the Prefab demo frames, whose contents come from blocked CDNs).
const MASK = ["video", "iframe"];

async function prepare(page: Page): Promise<void> {
	await page.route("**/*", (route) => {
		const url = new URL(route.request().url());
		if (url.protocol === "data:" || url.protocol === "blob:" || ALLOWED_HOSTS.has(url.hostname)) {
			return route.continue();
		}
		return route.abort("blockedbyclient");
	});
}

function sidebar(page: Page) {
	return page.getByRole("navigation", { name: "Pages", exact: true });
}

/**
 * The "On this page" list highlights the section in view, which it works out on scroll events, a
 * little later on a slow machine. Whether one arrives after the shell is unwrapped is a race, so
 * send one, then wait until the highlight has stayed put for half a second (5 s at most), so it
 * always reflects the current scroll position and can't move between the two captures.
 */
async function syncTableOfContents(page: Page): Promise<void> {
	await page.evaluate(async () => {
		document.getElementById("content-container")?.dispatchEvent(new Event("scroll"));
		window.dispatchEvent(new Event("scroll"));
		const state = () => {
			const list = document.getElementById("table-of-contents-content");
			const active = list?.querySelector("a[data-active]")?.getAttribute("href");
			const scroller = list?.closest("[data-component-part=scroll-area-viewport]");
			return `${active}@${scroller?.scrollTop ?? 0}`;
		};
		let last = state();
		let same = 0;
		for (let i = 0; i < 50 && same < 5; i++) {
			await new Promise((resolve) => setTimeout(resolve, 100));
			const now = state();
			same = now === last ? same + 1 : 0;
			last = now;
		}
	});
}

async function settle(page: Page): Promise<void> {
	await page.locator("#content-container h1").first().waitFor();
	await page.addStyleTag({ content: UNWRAP_SHELL_CSS });
	await page.evaluate(() => {
		for (const video of document.querySelectorAll("video")) {
			video.pause();
			video.currentTime = 0;
		}
		// Code blocks and wide tables scroll sideways in their own scroll containers, and Chromium
		// paints a scroll container only near the viewport: one far down a full-page capture comes
		// out blank. Clipping looks the same unscrolled but isn't a scroll container.
		const main = document.getElementById("content-container");
		for (const element of main?.querySelectorAll("*") ?? []) {
			const style = getComputedStyle(element);
			if (/auto|scroll/.test(style.overflowX + style.overflowY)) {
				(element as HTMLElement).style.setProperty("overflow", "clip", "important");
			}
		}
	});
	await syncTableOfContents(page);
}

/**
 * Turn the content container into a window `height` px tall scrolled `offset` px down its content,
 * so the document (and the full-page capture) is that window plus the header above it.
 */
async function showWindow(page: Page, offset: number, height: number): Promise<void> {
	await page.evaluate(
		([offset, height]) => {
			const main = document.getElementById("content-container");
			if (!main) throw new Error("no #content-container");
			main.style.setProperty("height", `${height}px`, "important");
			main.style.setProperty("overflow", "hidden", "important");
			// Positioned, so it clips its absolutely positioned descendants too.
			main.style.setProperty("position", "relative", "important");
			main.scrollTop = offset;
		},
		[offset, height],
	);
	await syncTableOfContents(page);
}

test.beforeEach(async ({ page }) => {
	await freeze(page);
	await prepare(page);
});

test("docs navigation", async ({ page }, testInfo) => {
	await page.goto("/getting-started/welcome");
	const navigation = sidebar(page);
	await expect(navigation.locator('a[aria-current="page"]')).toBeVisible();
	await screenshot(page, "site/navigation", { testInfo, target: navigation });
});

for (const path of docsPages()) {
	test(path, async ({ page }, testInfo) => {
		await page.goto(`/${path}`);
		await settle(page);
		const name = `docs/${path}`;
		const options = { testInfo, fullPage: true, mask: MASK, ignore: [sidebar(page)] };

		const { total, content } = await page.evaluate(() => ({
			total: document.documentElement.scrollHeight,
			content: document.getElementById("content-container")?.offsetHeight ?? 0,
		}));
		if (total <= MAX_HEIGHT) {
			await screenshot(page, name, options);
			return;
		}
		// Everything that isn't the content (header, banner, margins) appears in every part.
		const window = MAX_HEIGHT - (total - content);
		const parts = Math.ceil(content / window);
		for (let part = 0; part < parts; part++) {
			const offset = part * window;
			await showWindow(page, offset, Math.min(window, content - offset));
			await screenshot(page, part === 0 ? name : `${name}/part-${part + 1}`, options);
		}
	});
}
