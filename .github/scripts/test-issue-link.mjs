import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { fileURLToPath } from "node:url";
import test from "node:test";

// Execute the workflow's actual scripts against a fake GitHub API. Run after
// uv sync: node --test .github/scripts/test-issue-link.mjs
const repoRoot = fileURLToPath(new URL("../../", import.meta.url));
const scripts = JSON.parse(
  execFileSync(
    "uv",
    [
      "run",
      "--no-sync",
      "python",
      "-c",
      `
import json
from pathlib import Path
import yaml
workflow = yaml.safe_load(Path('.github/workflows/require-issue-link.yml').read_text())
print(json.dumps({name: job['steps'][0]['with']['script'] for name, job in workflow['jobs'].items()}))
`,
    ],
    { cwd: repoRoot, encoding: "utf8" },
  ),
);
const NOW = "2026-12-11T00:00:00Z";
const AsyncFunction = Object.getPrototypeOf(async function () {}).constructor;
async function run(job, options = {}) {
  const calls = [];
  const failures = [];
  const pr = {
    number: 100,
    user: { login: "contributor", id: 5 },
    body: options.body ?? "Fixes #42",
    state: options.state ?? "open",
    labels: options.gated ? [{ name: "missing-issue-link" }] : [],
    head: { sha: "head" },
    draft: Boolean(options.draft),
    created_at: options.createdAt ?? NOW,
  };
  const context = {
    repo: { owner: "PrefectHQ", repo: "fastmcp" },
    runId: 1,
    eventName: options.sweep ? "schedule" : "pull_request_target",
    payload: {
      // A re-run carries the original event's payload, which may be stale.
      pull_request: options.stalePayload ? { ...pr, body: "No link" } : pr,
      action: "opened",
      sender: { login: "contributor" },
      issue: { number: 42 },
      assignee: { login: "contributor" },
    },
  };
  const record = (name) => async (args) => {
    calls.push({ name, args });
    return { data: {} };
  };
  const github = {
    rest: {
      repos: {
        // A public repository reports "read" for everyone, so only
        // checkCollaborator tells an org member from an outside author.
        getCollaboratorPermissionLevel: async () => ({
          data: { permission: options.maintainer ? "write" : "read" },
        }),
        checkCollaborator: async () => {
          if (options.collaboratorError) {
            throw Object.assign(new Error("boom"), {
              status: options.collaboratorError,
            });
          }
          if (options.maintainer || options.member) return { status: 204 };
          throw Object.assign(new Error("Not Found"), { status: 404 });
        },
      },
      issues: {
        getLabel: async () => ({ data: {} }),
        addLabels: record("addLabels"),
        removeLabel: record("removeLabel"),
        listLabelsOnIssue: async () => ({ data: [] }),
        get: async ({ issue_number }) => ({
          data:
            issue_number === 42
              ? {
                  assignees: options.assigned ? [{ login: "contributor" }] : [],
                  labels: options.welcome ? [{ name: "prs welcome" }] : [],
                }
              : { ...pr, labels: [{ name: "missing-issue-link" }] },
        }),
        listEvents: async () => options.events ?? [],
        listComments: async () => [],
        createComment: record("createComment"),
        updateComment: record("updateComment"),
      },
      pulls: {
        update: record("updatePR"),
        get: async () => ({ data: pr }),
        list: async () => ({ data: [pr] }),
      },
      search: {
        issuesAndPullRequests: async ({ q }) => {
          calls.push({ name: "search", args: q });
          const excluded = q.includes("is:closed") && pr.state === "open";
          return {
            data: {
              total_count: excluded ? 0 : 1,
              items: excluded ? [] : [{ number: 100 }],
            },
          };
        },
      },
      actions: {
        // Read through paginate, which yields the runs themselves.
        listWorkflowRuns: async () =>
          options.runs ?? [
            { id: 1, status: "completed", conclusion: "failure", created_at: NOW },
            { id: 7, status: "completed", conclusion: "failure", created_at: NOW },
          ],
        reRunWorkflowFailedJobs: record("rerun"),
      },
    },
    paginate: Object.assign(async (method, args) => method(args), {
      iterator: async function* (method, args) {
        yield await method(args);
      },
    }),
    graphql: record("graphql"),
  };
  const logged = [];
  const core = {
    setFailed: (message) => failures.push(message),
    warning: () => {},
  };
  process.env.ENFORCE_ISSUE_LINK = options.dryRun ? "false" : "true";
  await new AsyncFunction("github", "context", "core", "console", scripts[job])(
    github,
    context,
    core,
    { log: (line) => logged.push(line) },
  );
  return { calls, failures, logged };
}
const check = "check-issue-link";
const assign = "reopen-on-assignment";
test("linked but unassigned PR closes until assignment", async () => {
  const result = await run(check);
  assert.equal(result.failures.length, 1);
  assert.equal(
    result.calls.find((c) => c.name === "updatePR").args.state,
    "closed",
  );
  assert(
    result.calls
      .find((c) => c.name === "createComment")
      .args.body.includes("reopens by itself"),
  );
});

test("the hourly sweep closes an old draft nobody is assigned to", async () => {
  const result = await run(check, {
    sweep: true,
    draft: true,
    createdAt: "2026-10-01T00:00:00Z",
  });
  assert.equal(
    result.calls.find((c) => c.name === "updatePR").args.state,
    "closed",
  );
  assert.match(
    result.calls.find((c) => c.name === "createComment").args.body,
    /We'll read #42 and look/,
  );
  assert.equal(result.failures.length, 0);
});

test("the hourly sweep closes nothing while the contributor graph is down", async (t) => {
  process.env.CONTRIBUTOR_GRAPH_URL = "https://graph.invalid";
  process.env.CONTRIBUTOR_GRAPH_TOKEN = "token";
  t.mock.method(globalThis, "fetch", async () => ({ ok: false, status: 503 }));
  t.after(() => {
    delete process.env.CONTRIBUTOR_GRAPH_URL;
    delete process.env.CONTRIBUTOR_GRAPH_TOKEN;
  });
  const result = await run(check, { sweep: true });
  assert.deepEqual(result.calls, []);
  assert.match(result.failures[0], /graph unreachable/);
});

for (const standing of ["vouched", "skeptical", "denounced"]) {
  test(`the public log doesn't say someone is ${standing}`, async (t) => {
    process.env.CONTRIBUTOR_GRAPH_URL = "https://graph.invalid";
    process.env.CONTRIBUTOR_GRAPH_TOKEN = "token";
    const until = "2027-01-01T00:00:00Z";
    t.mock.method(globalThis, "fetch", async () => ({
      ok: true,
      json: async () => ({ standing, until }),
    }));
    t.after(() => {
      delete process.env.CONTRIBUTOR_GRAPH_URL;
      delete process.env.CONTRIBUTOR_GRAPH_TOKEN;
    });
    const { logged } = await run(check);
    assert.doesNotMatch(logged.join("\n"), /vouch|skeptic|denounc|2027/);
  });
}

test("the hourly sweep leaves an assigned author's PR open", async () => {
  const result = await run(check, { sweep: true, assigned: true });
  assert(!result.calls.some((c) => c.name === "updatePR"));
});

test("missing issue link closes the PR", async () => {
  const result = await run(check, { body: "No link" });
  assert.equal(result.failures.length, 1);
  assert.equal(
    result.calls.find((c) => c.name === "updatePR").args.state,
    "closed",
  );
});

for (const options of [
  { assigned: true },
  { welcome: true },
  { maintainer: true },
  { member: true },
]) {
  test(`eligible PR clears enforcement: ${JSON.stringify(options)}`, async () => {
    const result = await run(check, options);
    assert.equal(result.failures.length, 0);
    assert(result.calls.some((c) => c.name === "removeLabel"));
    assert(!result.calls.some((c) => c.name === "updatePR"));
  });
}

test("an org member's gate-closed PR reopens on its next event", async () => {
  const result = await run(check, {
    member: true,
    state: "closed",
    gated: true,
    body: "No link",
  });
  assert.equal(result.failures.length, 0);
  assert(result.calls.some((c) => c.name === "removeLabel"));
  assert.equal(
    result.calls.find((c) => c.name === "updatePR").args.state,
    "open",
  );
});

test("a failed collaborator check leaves the PR untouched", async () => {
  await assert.rejects(run(check, { collaboratorError: 502 }), /HTTP 502/);
});

test("assignment rechecks an open PR without reopening it", async () => {
  const result = await run(assign);
  assert(result.calls.some((c) => c.name === "rerun"));
  assert(result.calls.some((c) => c.name === "removeLabel"));
  assert(!result.calls.some((c) => c.name === "updatePR"));
});

test("assignment reopens a closed PR and reruns the check", async () => {
  const result = await run(assign, { state: "closed" });
  assert.equal(
    result.calls.find((c) => c.name === "updatePR").args.state,
    "open",
  );
  assert(result.calls.some((c) => c.name === "rerun"));
});

test("runs from before the fresh read are not re-run", async () => {
  const old = "2026-12-01T00:00:00Z";
  const runs = [
    { id: 7, status: "completed", conclusion: "failure", created_at: old },
  ];
  assert.deepEqual(reruns(await run(assign, { runs })), []);
  assert.deepEqual(reruns(await run(check, { assigned: true, runs })), []);
});

const reruns = (result) =>
  result.calls.filter((c) => c.name === "rerun").map((c) => c.args.run_id);

test("assignment re-runs every failed run on the head commit", async () => {
  const result = await run(assign, {
    runs: [
      { id: 7, status: "completed", conclusion: "failure", created_at: NOW },
      { id: 6, status: "completed", conclusion: "success", created_at: NOW },
      { id: 5, status: "completed", conclusion: "failure", created_at: NOW },
      { id: 4, status: "in_progress", conclusion: null, created_at: NOW },
    ],
  });
  assert.deepEqual(reruns(result), [7, 5]);
});

test("a passing check re-runs the PR's other failed runs", async () => {
  const result = await run(check, { assigned: true });
  assert.deepEqual(reruns(result), [7]);
});

test("a failing check re-runs nothing", async () => {
  const result = await run(check);
  assert.deepEqual(reruns(result), []);
});

test("a re-run checks the PR as it is now, not its old payload", async () => {
  const result = await run(check, { assigned: true, stalePayload: true });
  assert.equal(result.failures.length, 0);
  assert(!result.calls.some((c) => c.name === "updatePR"));
});

test("assignment does not change PRs for another issue", async () => {
  const result = await run(assign, { body: "Fixes #99" });
  assert(
    !result.calls.some((c) =>
      ["updatePR", "rerun", "removeLabel"].includes(c.name),
    ),
  );
});

const botClosure = { event: "closed", actor: { login: "github-actions[bot]" } };

test("adding a link to a gate-closed PR keeps it closed until assignment", async () => {
  const result = await run(check, {
    state: "closed",
    gated: true,
    events: [botClosure],
  });
  assert(!result.calls.some((c) => c.name === "updatePR"));
  assert.equal(result.failures.length, 1);
  assert(!result.calls.some((c) => c.name === "removeLabel"));
});

test("a later maintainer closure takes precedence over an earlier gate closure", async () => {
  const result = await run(check, {
    state: "closed",
    gated: true,
    events: [botClosure, { event: "closed", actor: { login: "maintainer" } }],
  });
  assert(!result.calls.some((c) => c.name === "updatePR"));
  assert.equal(result.failures.length, 1);
});

test("a closed PR without the gate label is not reopened", async () => {
  const result = await run(check, { state: "closed", events: [botClosure] });
  assert(!result.calls.some((c) => c.name === "updatePR"));
});

for (const job of [check, assign]) {
  test(`dry run does not mutate GitHub: ${job}`, async () => {
    const result = await run(job, {
      dryRun: true,
      state: "closed",
      gated: true,
      events: [botClosure],
    });
    assert.equal(result.failures.length, 0);
    assert(!result.calls.some((c) => c.name !== "search"));
  });
}
