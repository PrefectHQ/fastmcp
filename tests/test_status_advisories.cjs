const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const test = require("node:test");
const vm = require("node:vm");

const NOW = Date.parse("2026-12-22T18:00:00Z");

function element() {
  return {
    children: [],
    attributes: {},
    style: {},
    dataset: {},
    isConnected: true,
    clientWidth: 900,
    append(...children) {
      this.children.push(...children);
    },
    replaceChildren(...children) {
      this.children = children;
    },
    setAttribute(name, value) {
      this.attributes[name] = String(value);
    },
    addEventListener() {},
    querySelector: () => null,
  };
}

const text = (node) =>
  typeof node === "string" ? node : [node.textContent || "", ...node.children.map(text)].join(" ");

const COLLECTION = "io.prefect.security.advisory";

// Mounts the panel against a PDS that serves these pages of advisory records
// and has no release records.
async function renderPanel(pages) {
  const slot = element();
  const urls = [];
  const window = {};
  const context = vm.createContext({
    window,
    URLSearchParams,
    Date: class extends Date {
      constructor(...args) {
        super(...(args.length ? args : [NOW]));
      }
      static now() {
        return NOW;
      }
    },
    document: {
      createElement: element,
      createElementNS: element,
      getElementById: (id) => (id === "slot" ? slot : null),
    },
    addEventListener() {},
    setInterval() {},
    ResizeObserver: class {
      observe() {}
      disconnect() {}
    },
    fetch: async (url) => {
      if (!url.includes(COLLECTION)) return { ok: true, json: async () => ({ records: [] }) };
      urls.push(url);
      const page = pages.shift();
      return { ok: Boolean(page), status: page ? 200 : 502, json: async () => page };
    },
  });
  for (const file of ["release-site.js", "advisories-panel.js"]) {
    vm.runInContext(fs.readFileSync(path.join(__dirname, "../status-site", file), "utf8"), context);
    context.ReleaseSite = window.ReleaseSite;
  }
  await window.ReleaseSite.mount(
    {
      did: "did:plc:x",
      pds: "https://pds.example",
      panels: [{ type: "advisories", records: false, collection: COLLECTION, repo: "PrefectHQ/fastmcp" }],
    },
    { advisories: "slot" },
  );
  return { slot, urls, shown: text(slot) };
}

const record = (publishedAt, severity, more = {}) => ({
  uri: "at://x",
  value: { repo: "PrefectHQ/fastmcp", ghsaId: "GHSA-x", summary: `flaw ${publishedAt}`, url: "https://github.com/x", publishedAt, severity, ...more },
});

test("counts published advisories by severity and month, across pages", async () => {
  const pages = [
    { records: [record("2026-10-16T12:00:00Z", "critical"), record("2026-12-22T05:00:00Z", "high")], cursor: "c" },
    { records: [record("2026-12-01T03:00:00Z", "low")] },
  ];
  const { shown, urls } = await renderPanel(pages);
  assert.equal(urls.length, 2);
  assert.match(urls[1], /cursor=c/);
  assert.match(shown, /3 advisories since October 2026 · 1 critical · 1 high · 1 low/);
  // Dec 1 03:00 UTC is still November in Chicago, so December has one
  assert.match(shown, /december\s+1\s+this month so far/);
});

test("leaves out withdrawn advisories and other repositories", async () => {
  const { shown } = await renderPanel([
    {
      records: [
        record("2026-12-02T12:00:00Z", "medium"),
        record("2026-12-03T12:00:00Z", "high", { withdrawnAt: "2026-12-04T00:00:00Z" }),
        record("2026-12-03T12:00:00Z", "high", { repo: "PrefectHQ/other" }),
      ],
    },
  ]);
  assert.match(shown, /1 advisory since December 2026 · 1 medium/);
});

test("shows nothing before the first record, and says so when the read fails", async () => {
  assert.equal((await renderPanel([{ records: [] }])).slot.children.length, 0);
  assert.match((await renderPanel([])).shown, /security advisories: .*502/);
});
