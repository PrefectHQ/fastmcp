/**
 * Which docs pages get a screenshot, read from docs/docs.json so the list follows the site's
 * navigation without being maintained by hand.
 *
 * The rule: every page in the current version's "Documentation" dropdown, in navigation order,
 * each once, minus EXCLUDED. The generated SDK reference (python-sdk-pages.json) and the v2/v3
 * archives are left out: the reference is rebuilt from docstrings and is mostly the same template
 * hundreds of times, and the archives are frozen. VT_MAX_PAGES caps the list (default 250); the
 * run fails rather than silently dropping pages when the navigation outgrows it.
 */
import { existsSync, readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

export const DOCS_DIR = join(dirname(fileURLToPath(import.meta.url)), "..", "..", "docs");
const DROPDOWN = "Documentation";
const DEFAULT_MAX_PAGES = 250;

/**
 * Release-note feeds. Each is one page holding every release (the changelog is ~390,000 px tall,
 * thirteen 30,000 px screenshots), and each release adds an entry at the top, which moves
 * everything under it: every screenshot of the page would change on every release.
 */
const EXCLUDED = new Set(["changelog", "updates"]);

/**
 * @typedef {string | { pages?: Node[]; groups?: Node[] }} Node
 * @param {Node | Node[] | undefined} node
 * @param {string[]} out
 */
function collect(node, out) {
	if (node === undefined) return;
	if (Array.isArray(node)) {
		for (const child of node) collect(child, out);
	} else if (typeof node === "string") {
		out.push(node);
	} else {
		collect(node.groups, out);
		collect(node.pages, out);
	}
}

/** @returns {string[]} */
export function docsPages() {
	const config = JSON.parse(readFileSync(join(DOCS_DIR, "docs.json"), "utf8"));
	// The current version is the one written inline; older ones are `$ref`s to their own files.
	const current = config.navigation.versions.find((/** @type {{ $ref?: string }} */ version) => !version.$ref);
	const dropdown = current?.dropdowns?.find((/** @type {{ dropdown: string }} */ d) => d.dropdown === DROPDOWN);
	if (!dropdown) throw new Error(`docs.json has no "${DROPDOWN}" dropdown in its current version`);

	/** @type {string[]} */
	const all = [];
	collect(dropdown, all);
	const pages = [...new Set(all)].filter((page) => !EXCLUDED.has(page));
	for (const page of pages) {
		if (!existsSync(join(DOCS_DIR, `${page}.mdx`)) && !existsSync(join(DOCS_DIR, `${page}.md`))) {
			throw new Error(`docs.json lists ${page}, which has no .mdx or .md file`);
		}
	}

	const max = Number(process.env.VT_MAX_PAGES ?? DEFAULT_MAX_PAGES);
	if (pages.length > max) {
		throw new Error(`${pages.length} pages exceed VT_MAX_PAGES=${max}; raise the cap or narrow the rule in pages.mjs`);
	}
	return pages;
}
