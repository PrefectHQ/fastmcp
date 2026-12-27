import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import {
  FORMAT_LABEL,
  MARKER,
  checkFormat,
  issueProblems,
  pullProblems,
  shouldCheck,
} from "./check-format.mjs";
import { LANGUAGE_CONFIG } from "./classify-changes.mjs";
import { backfillLanguages } from "./label-language.mjs";

const FORM_BUG =
  "### Library\n\nTypeScript\n\n### What happened?\n\nThe template never matches.\n\n" +
  "### Example Code\n\n```ts\nx\n```\n\n### Version Information\n\n```text\n1.19.1\n```";
// What an issue filed through the API with the old form's headings looks like.
const NO_LIBRARY =
  "### What happened?\n\nIt breaks.\n\n### Example Code\n\n```python\nx\n```\n\n" +
  "### Version Information\n\n```text\n4.2.10\n```";
const TEMPLATE_PR =
  "## Description\n\n<!-- What does this PR do? Link to the issue it addresses. -->\n\n" +
  "Keeps the wrapped name.\n\nCloses #7452\n\n## Contribution type\n\n- [x] Bug fix\n\n" +
  "## Checklist\n\n- [x] I have read CONTRIBUTING.md";
const EMPTY_TEMPLATE_PR =
  "## Description\n\n<!-- What does this PR do? Link to the issue it addresses. -->\n\n" +
  "Closes #\n\n## Contribution type\n\n- [ ] Bug fix";

test("an issue from the form passes", () => {
  assert.deepEqual(issueProblems({ body: FORM_BUG }), []);
  assert.deepEqual(
    issueProblems({ body: "### Library\n\nPython\n\n### Enhancement\n\nAdd a flag." }),
    [],
  );
});

test("an issue without the Library answer or a description is flagged", () => {
  assert.equal(issueProblems({ body: NO_LIBRARY }).length, 1);
  assert.match(issueProblems({ body: NO_LIBRARY })[0], /Library/);
  assert.equal(issueProblems({ body: "### Library\n\n_No response_" }).length, 2);
  assert.equal(issueProblems({ body: "### Library\n\nPython\n\n### What happened?\n\n_No response_" }).length, 1);
  assert.equal(issueProblems({ body: null }).length, 2);
});

test("every library is a valid answer, and the message names them all", () => {
  const [missing] = issueProblems({ body: NO_LIBRARY });
  for (const { name } of Object.values(LANGUAGE_CONFIG)) {
    const body = `### Library\n\n${name}\n\n### What happened?\n\nIt breaks.`;
    assert.deepEqual(issueProblems({ body }), [], name);
    assert.ok(missing.includes(`\`${name}\``), name);
  }
});

test("an outside PR needs the template's Description", () => {
  assert.deepEqual(pullProblems({ body: TEMPLATE_PR }, false), []);
  assert.equal(pullProblems({ body: EMPTY_TEMPLATE_PR }, false).length, 1);
  assert.equal(
    pullProblems({ body: "Fixes #7423\n\nReserve flags." }, false).length,
    1,
  );
});

test("a maintainer PR needs only a description", () => {
  assert.deepEqual(pullProblems({ body: "Drops closed diffs first." }, true), []);
  assert.equal(pullProblems({ body: "<!-- x -->\nCloses #12" }, true).length, 1);
});

function event(kind, action, item) {
  return {
    eventName: kind === "issue" ? "issues" : "pull_request_target",
    repo: { owner: "PrefectHQ", repo: "fastmcp" },
    payload: { action, [kind === "issue" ? "issue" : "pull_request"]: item },
  };
}
const person = { type: "User" };

const OLD = "2026-11-01T00:00:00Z";
const NOW = Date.parse("2026-12-16T12:00:00Z");

test("new items, recent edits and flagged items are checked; old edits are not", () => {
  const issue = { number: 1, user: person, body: "", created_at: OLD };
  assert.equal(shouldCheck(event("issue", "opened", issue), [], NOW), true);
  assert.equal(shouldCheck(event("issue", "edited", issue), [], NOW), false);
  assert.equal(shouldCheck(event("issue", "edited", issue), [FORMAT_LABEL], NOW), true);
  const fresh = { ...issue, created_at: "2026-12-16T11:59:00Z" };
  assert.equal(shouldCheck(event("issue", "edited", fresh), [], NOW), true);
  assert.equal(shouldCheck(event("issue", "opened", { ...issue, user: { type: "Bot" } }), [], NOW), false);
  const pull = { number: 2, user: person, body: "", draft: false, created_at: OLD };
  assert.equal(shouldCheck(event("pull", "opened", pull), [], NOW), true);
  assert.equal(shouldCheck(event("pull", "ready_for_review", pull), [], NOW), true);
  assert.equal(shouldCheck(event("pull", "synchronize", pull), [], NOW), false);
  assert.equal(shouldCheck(event("pull", "opened", { ...pull, draft: true }), [], NOW), false);
});

function fakeGithub(current, comments = [], collaborator = false) {
  const calls = [];
  const record = (name) => async (args) => calls.push([name, args]);
  return {
    calls,
    paginate: async () => comments,
    rest: {
      repos: {
        checkCollaborator: async () => {
          if (!collaborator) throw Object.assign(new Error("Not Found"), { status: 404 });
        },
      },
      issues: {
        get: async () => ({ data: current }),
        listComments: () => {},
        addLabels: record("addLabels"),
        removeLabel: record("removeLabel"),
        createComment: record("createComment"),
        updateComment: record("updateComment"),
        deleteComment: record("deleteComment"),
      },
    },
  };
}
const core = { info() {} };

test("a flagged issue gets the label and one comment, never a close", async () => {
  const issue = { number: 7, state: "open", user: person, labels: [], body: NO_LIBRARY, created_at: OLD };
  const github = fakeGithub(issue);
  await checkFormat(github, event("issue", "opened", issue), core);
  assert.deepEqual(github.calls.map(([name]) => name), ["addLabels", "createComment"]);
  assert.deepEqual(github.calls[0][1].labels, [FORMAT_LABEL]);
  assert.ok(github.calls[1][1].body.startsWith(MARKER));
  assert.match(github.calls[1][1].body, /CONTRIBUTING\.md#issue-and-pr-format/);
});

test("fixing the description clears the label and the comment", async () => {
  const issue = { number: 7, state: "open", user: person, labels: [{ name: FORMAT_LABEL }], body: FORM_BUG, created_at: OLD };
  const github = fakeGithub(issue, [{ id: 9, user: { type: "Bot" }, body: `${MARKER}\nold` }]);
  await checkFormat(github, event("issue", "edited", issue), core);
  assert.deepEqual(github.calls.map(([name]) => name), ["removeLabel", "deleteComment"]);
});

test("fixing a gate-closed PR clears its flag; merged and unflagged PRs are left alone", async () => {
  const flagged = {
    number: 7, state: "closed", user: { type: "User", login: "c" }, labels: [{ name: FORMAT_LABEL }],
    body: TEMPLATE_PR, draft: false, created_at: OLD, pull_request: { merged_at: null },
  };
  const old = [{ id: 9, user: { type: "Bot" }, body: `${MARKER}\nold` }];
  const names = async (pull, action = "edited") => {
    const github = fakeGithub(pull, old);
    await checkFormat(github, event("pull", action, pull), core);
    return github.calls.map(([name]) => name);
  };
  assert.deepEqual(await names(flagged), ["removeLabel", "deleteComment"]);
  assert.deepEqual(await names({ ...flagged, pull_request: { merged_at: OLD } }), []);
  const unflagged = { ...flagged, labels: [], body: EMPTY_TEMPLATE_PR, created_at: new Date().toISOString() };
  assert.deepEqual(await names(unflagged), []);
  assert.deepEqual(await names(unflagged, "opened"), []);
});

test("a still-incomplete edit updates the comment instead of adding another", async () => {
  const issue = { number: 7, state: "open", user: person, labels: [{ name: FORMAT_LABEL }], body: NO_LIBRARY, created_at: OLD };
  const github = fakeGithub(issue, [{ id: 9, user: { type: "Bot" }, body: `${MARKER}\nold` }]);
  await checkFormat(github, event("issue", "edited", issue), core);
  assert.deepEqual(github.calls.map(([name]) => name), ["updateComment"]);
});

test("the run reads the item's current body, not the event's", async () => {
  const stale = { number: 8, user: person, labels: [], body: NO_LIBRARY, created_at: OLD };
  const github = fakeGithub({ ...stale, state: "open", body: FORM_BUG });
  assert.deepEqual(await checkFormat(github, event("issue", "opened", stale), core), []);
  assert.deepEqual(github.calls, []);
});

test("a PR author with repository access counts as a maintainer", async () => {
  const pull = { number: 9, state: "open", user: { type: "User", login: "m" }, labels: [], body: "Short and clear.", draft: false, created_at: OLD };
  const member = fakeGithub(pull, [], true);
  assert.deepEqual(await checkFormat(member, event("pull", "opened", pull), core), []);
  const outside = fakeGithub(pull, [], false);
  assert.equal((await checkFormat(outside, event("pull", "opened", pull), core)).length, 1);
});

test("backfill labels old issues Python, reads forms and PR files, skips labeled and bots", async () => {
  const added = [];
  const items = [
    { number: 1, user: person, labels: [], body: NO_LIBRARY, created_at: "2026-11-30T00:00:00Z" },
    { number: 2, user: person, labels: [], body: NO_LIBRARY, created_at: "2026-12-15T00:00:00Z" },
    { number: 3, user: person, labels: [], body: FORM_BUG, created_at: "2026-12-15T00:00:00Z" },
    { number: 4, user: person, labels: [{ name: "lang:ts" }], body: "", created_at: "2026-11-01T00:00:00Z" },
    { number: 5, user: { type: "Bot" }, labels: [], body: "", created_at: "2026-11-01T00:00:00Z" },
    { number: 6, user: person, labels: [], body: "", pull_request: {}, created_at: "2026-12-15T00:00:00Z" },
  ];
  const github = {
    paginate: async (method, args) =>
      args.pull_number ? [{ filename: "ts/src/a.ts" }] : items,
    rest: {
      issues: {
        listForRepo: () => {},
        addLabels: async ({ issue_number, labels }) => added.push([issue_number, labels]),
      },
      pulls: { listFiles: () => {} },
    },
  };
  const result = await backfillLanguages(github, { repo: { owner: "o", repo: "r" } }, core);
  assert.deepEqual(result, { 1: ["lang:python"], 3: ["lang:ts"], 6: ["lang:ts"] });
});

test("both labelers run the format check from base-branch scripts", () => {
  for (const name of ["label-issue-type", "label-pr-type"]) {
    const text = readFileSync(new URL(`../workflows/${name}.yml`, import.meta.url), "utf8");
    const job = text.slice(text.indexOf("\n  format:"));
    assert.match(job, /sparse-checkout: \.github\/scripts/, name);
    assert.doesNotMatch(job, /\bref:/, `${name} must not check out PR code`);
    assert.match(job, /checkFormat\(github, context, core\)/, name);
  }
});
