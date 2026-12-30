import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import { SKIP, closes, label, labelType } from "./label.mjs";

const core = { info() {}, setFailed() {} };
const repo = { owner: "PrefectHQ", repo: "fastmcp" };
const person = { type: "User", login: "someone" };
delete process.env.ANTHROPIC_API_KEY; // Never call the model from a test.

function fake(files = [], issues = {}) {
  const changes = [];
  return {
    changes,
    paginate: async () => files.map((filename) => ({ filename })),
    rest: {
      pulls: { listFiles() {} },
      issues: {
        get: async ({ issue_number }) => ({ data: issues[issue_number] }),
        addLabels: async ({ labels }) => changes.push(...labels.map((name) => `+${name}`)),
        removeLabel: async ({ name }) => changes.push(`-${name}`),
      },
    },
  };
}

function pull(fields) {
  const pull_request = { number: 5, user: person, labels: [], title: "", body: "", ...fields };
  return { eventName: "pull_request_target", repo, payload: { action: "opened", pull_request } };
}

async function typeOf(fields, files = ["fastmcp_slim/fastmcp/a.py"], issues = {}) {
  const github = fake(files, issues);
  await labelType(github, pull(fields), core);
  return github.changes;
}

test("a PR's type comes from its issue, then its template, its paths, then its title", async () => {
  const issues = { 7: { labels: [{ name: "bug" }, { name: "documentation" }] } };
  const boxed = "- [ ] Bug fix\n- [x] Enhancement";
  assert.deepEqual(await typeOf({ body: `Fixes #7\n${boxed}` }, undefined, issues), ["+bug"]);
  assert.deepEqual(await typeOf({ body: boxed, title: "fix: x" }), ["+enhancement"]);
  assert.deepEqual(await typeOf({ title: "fix: x" }, ["docs/a.mdx"]), ["+documentation"]);
  assert.deepEqual(await typeOf({ title: "fix(server): x" }), ["+bug"]);
  assert.deepEqual(await typeOf({ title: "Something" }), []);
});

test("a type someone set stays, and a bot's PR gets none", async () => {
  assert.deepEqual(await typeOf({ title: "fix: x", labels: [{ name: "enhancement" }] }), []);
  assert.deepEqual(await typeOf({ title: "fix: x", user: { type: "Bot", login: "a[bot]" } }), []);
});

test("a tooling PR stays out of the notes until it changes the library", async () => {
  const tooling = ["tests/test_a.py", ".github/x.yml"];
  assert.deepEqual(await typeOf({ title: "fix: x" }, tooling), [`+${SKIP}`]);
  const skipped = { title: "fix: x", labels: [{ name: SKIP }] };
  assert.deepEqual(await typeOf(skipped, tooling), []);
  assert.deepEqual(await typeOf(skipped, ["ts/src/a.ts", ...tooling]), [`-${SKIP}`, "+bug"]);
});

test("closing references name issues in this repository only", () => {
  const body =
    "Fixes #1, closes: PrefectHQ/fastmcp#2 and resolves https://github.com/PrefectHQ/fastmcp/issues/3. " +
    "Fixes other/repo#4. See #5.";
  assert.deepEqual(closes(body, "PrefectHQ", "fastmcp"), [1, 2, 3]);
});

test("one label failing is reported and doesn't stop the others", async () => {
  const github = fake(["ts/src/a.ts"]);
  github.rest.issues.addLabels = async ({ labels }) => {
    if (labels[0] === "bug") throw new Error("GitHub is down");
    github.changes.push(...labels);
  };
  const failed = [];
  const bot = { type: "Organization", login: "someone" };
  await label(github, pull({ title: "fix: x", user: bot }), {
    ...core,
    setFailed: (why) => failed.push(why),
  });
  assert.deepEqual(github.changes, ["lang:ts"]);
  assert.deepEqual(failed, ["labelType: GitHub is down"]);
});

test("the labeler runs the base branch's scripts, never a pull request's", () => {
  const text = readFileSync(new URL("../workflows/label.yml", import.meta.url), "utf8");
  assert.match(text, /sparse-checkout: \.github\/scripts/);
  assert.doesNotMatch(text, /\bref:/);
});

test("a label another run already took off is not an error", async () => {
  const github = fake(["fastmcp_slim/fastmcp/a.py"]);
  github.rest.issues.removeLabel = async () => {
    throw Object.assign(new Error("Label does not exist"), { status: 404 });
  };
  const context = pull({ title: "fix: a", labels: [{ name: "ignore in release notes" }] });
  await labelType(github, context, { info() {} });
  assert.deepEqual(github.changes, ["+bug"]);
});
