import assert from "node:assert/strict";
import test from "node:test";
import {
  FORMAT_LABEL,
  MARKER,
  checkFormat,
  issueProblems,
  shouldCheck,
} from "./check-format.mjs";

const FORM_BUG =
  "### Library\n\nTypeScript\n\n### What happened?\n\nThe template never matches.\n\n" +
  "### Example Code\n\n```ts\nx\n```\n\n### Version Information\n\n```text\n1.19.1\n```";
// What an issue filed through the API with the old form's headings looks like.
const NO_LIBRARY =
  "### What happened?\n\nIt breaks.\n\n### Example Code\n\n```python\nx\n```\n\n" +
  "### Version Information\n\n```text\n4.2.10\n```";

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

function event(action, issue) {
  return {
    eventName: "issues",
    repo: { owner: "PrefectHQ", repo: "fastmcp" },
    payload: { action, issue },
  };
}
const person = { type: "User" };

const OLD = "2026-11-01T00:00:00Z";
const NOW = Date.parse("2026-12-16T12:00:00Z");

test("new issues, recent edits and flagged issues are checked; old edits are not", () => {
  const issue = { number: 1, user: person, body: "", created_at: OLD };
  assert.equal(shouldCheck(event("opened", issue), [], NOW), true);
  assert.equal(shouldCheck(event("edited", issue), [], NOW), false);
  assert.equal(shouldCheck(event("edited", issue), [FORMAT_LABEL], NOW), true);
  const fresh = { ...issue, created_at: "2026-12-16T11:59:00Z" };
  assert.equal(shouldCheck(event("edited", fresh), [], NOW), true);
  assert.equal(shouldCheck(event("opened", { ...issue, user: { type: "Bot" } }), [], NOW), false);
});

function fakeGithub(current, comments = []) {
  const calls = [];
  const record = (name) => async (args) => calls.push([name, args]);
  return {
    calls,
    paginate: async () => comments,
    rest: {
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
  await checkFormat(github, event("opened", issue), core);
  assert.deepEqual(github.calls.map(([name]) => name), ["addLabels", "createComment"]);
  assert.deepEqual(github.calls[0][1].labels, [FORMAT_LABEL]);
  assert.ok(github.calls[1][1].body.startsWith(MARKER));
  assert.match(github.calls[1][1].body, /CONTRIBUTING\.md#issue-and-pr-format/);
});

test("fixing the description clears the label and the comment", async () => {
  const issue = { number: 7, state: "open", user: person, labels: [{ name: FORMAT_LABEL }], body: FORM_BUG, created_at: OLD };
  const github = fakeGithub(issue, [{ id: 9, user: { type: "Bot" }, body: `${MARKER}\nold` }]);
  await checkFormat(github, event("edited", issue), core);
  assert.deepEqual(github.calls.map(([name]) => name), ["removeLabel", "deleteComment"]);
});

test("a still-incomplete edit updates the comment instead of adding another", async () => {
  const issue = { number: 7, state: "open", user: person, labels: [{ name: FORMAT_LABEL }], body: NO_LIBRARY, created_at: OLD };
  const github = fakeGithub(issue, [{ id: 9, user: { type: "Bot" }, body: `${MARKER}\nold` }]);
  await checkFormat(github, event("edited", issue), core);
  assert.deepEqual(github.calls.map(([name]) => name), ["updateComment"]);
});

test("the run reads the item's current body, not the event's", async () => {
  const stale = { number: 8, user: person, labels: [], body: NO_LIBRARY, created_at: OLD };
  const github = fakeGithub({ ...stale, state: "open", body: FORM_BUG });
  assert.deepEqual(await checkFormat(github, event("opened", stale), core), []);
  assert.deepEqual(github.calls, []);
});
