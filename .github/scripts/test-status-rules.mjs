// The public rules page finds its list by a heading in the contributing guide.
// This runs the page's own script on the guide in this checkout, so a renamed
// heading or a reshaped list fails here instead of emptying the page.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const read = (path) => readFileSync(new URL(`../../${path}`, import.meta.url), "utf8");

class Element {
  children = [];
  hidden = false;
  append(...kids) {
    this.children.push(...kids);
  }
  replaceChildren(...kids) {
    this.children = kids;
  }
  get text() {
    return (
      this.textContent ??
      this.children.map((kid) => (typeof kid === "string" ? kid : kid.text)).join("")
    );
  }
}

async function page(guide) {
  const elements = { rules: new Element(), notice: new Element() };
  const document = {
    getElementById: (id) => elements[id],
    createElement: () => new Element(),
  };
  const fetch = async () => ({ ok: true, text: async () => guide });
  const quiet = { error() {} };
  vm.runInNewContext(read("status-site/rules/rules.js"), { document, fetch, URL, console: quiet });
  await new Promise((resolve) => setImmediate(resolve));
  return elements;
}

test("the page shows the guide's rules", async () => {
  const { rules, notice } = await page(read("docs/development/contributing.mdx"));
  assert.ok(rules.children.length >= 3, "found the list");
  assert.equal(notice.hidden, true);
  for (const rule of rules.children) assert.doesNotMatch(rule.text, /\]\(|\*\*|`/);
});

test("a rule that opens in bold has a title", async () => {
  const { rules } = await page("### The rules triage follows\n\n- **Short name.** What it `means`.\n");
  const [title, text] = rules.children[0].children[0].children;
  assert.equal(title.textContent, "Short name");
  assert.equal(text.text, "What it means.");
});

test("only the list under the heading is shown, with links resolved", async () => {
  const { rules } = await page(
    "- no\n### The rules triage follows\n\nintro\n\n- One **bold** [link](#x)\n  goes on\n- Two\n\nafter\n\n- no\n",
  );
  assert.deepEqual(rules.children.map((rule) => rule.text), ["One bold link goes on", "Two"]);
  const link = rules.children[0].children[0].children[0].children.find((kid) => kid.href);
  assert.equal(link.href, "https://gofastmcp.com/development/contributing#x");
});

test("a missing list says so", async () => {
  const { rules, notice } = await page("# nothing here\n");
  assert.equal(rules.children.length, 0);
  assert.match(notice.textContent, /couldn't be read/);
});
