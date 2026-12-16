import { defineConfig } from "@playwright/test";
import type { VisualtestsOptions } from "@visualtests/playwright";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { DOCS_DIR } from "./pages.mjs";

const MINT = join(dirname(fileURLToPath(import.meta.url)), "node_modules", ".bin", "mint");

const PORT = Number(process.env.VT_DOCS_PORT ?? 3333);
// Mintlify's CLI downloads its site client separately from the npm package and takes the latest
// unless told otherwise; pinning it keeps a client release from changing every screenshot.
const MINT_CLIENT_VERSION = "0.0.4540";

export default defineConfig<VisualtestsOptions>({
	testDir: ".",
	testMatch: "docs.spec.ts",
	fullyParallel: true,
	forbidOnly: !!process.env.CI,
	retries: process.env.CI ? 1 : 0,
	workers: process.env.CI ? 2 : 4,
	timeout: 120_000,
	reporter: process.env.CI ? [["list"], ["github"]] : "list",
	use: {
		baseURL: `http://localhost:${PORT}`,
		browserName: "chromium",
		viewport: { width: 1280, height: 800 },
		deviceScaleFactor: 1,
		colorScheme: "light",
		locale: "en-US",
		timezoneId: "UTC",
		reducedMotion: "reduce",
		serviceWorkers: "block",
		trace: "retain-on-failure",
		launchOptions: {
			// Chromium rasterises a full-page capture in tiles within a GPU memory budget; on the
			// longest pages (servers/tools is ~42,000 px) the default budget drops tiles near the
			// bottom, at random, and the two captures differ. A larger budget keeps every tile.
			// Partial raster repaints only the changed part of a tile, which on CI occasionally left
			// antialiased card edges a shade different from a full repaint; repaint whole tiles.
			args: ["--force-gpu-mem-available-mb=8192", "--disable-partial-raster"],
		},
	},
	webServer: {
		command: `"${MINT}" dev --no-open --telemetry=false --port ${PORT} --client-version ${MINT_CLIENT_VERSION}`,
		cwd: DOCS_DIR,
		url: `http://localhost:${PORT}/getting-started/welcome`,
		timeout: 300_000,
		reuseExistingServer: !process.env.CI,
		env: { MINTLIFY_DISABLE_AUTOUPDATE: "1", DO_NOT_TRACK: "1" },
		stdout: "ignore",
		stderr: "pipe",
	},
});
