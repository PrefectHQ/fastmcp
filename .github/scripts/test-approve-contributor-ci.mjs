import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { fileURLToPath } from "node:url";
import test from "node:test";

// Execute the workflow's actual script against a fake GitHub API. Run after
// uv sync: node --test .github/scripts/test-approve-contributor-ci.mjs
const repoRoot = fileURLToPath(new URL("../../", import.meta.url));
const script = execFileSync(
  "uv",
  [
    "run",
    "--no-sync",
    "python",
    "-c",
    `
import yaml
from pathlib import Path
workflow = yaml.safe_load(Path('.github/workflows/approve-contributor-ci.yml').read_text())
print(workflow['jobs']['approve']['steps'][0]['with']['script'])
`,
  ],
  { cwd: repoRoot, encoding: "utf8" },
);
const AsyncFunction = Object.getPrototypeOf(async function () {}).constructor;

async function run({ held, pulls, files, moved = {}, compare = {}, refuse = [] }) {
  const approved = [];
  const listWorkflowRunsForRepo = () => held;
  const list = () => pulls;
  const listFiles = ({ pull_number }) => files[pull_number] ?? [];
  const github = {
    paginate: async (method, args) => method(args),
    rest: {
      actions: {
        listWorkflowRunsForRepo,
        approveWorkflowRun: async ({ run_id }) => {
          if (refuse.includes(run_id)) throw new Error("not from a fork");
          approved.push(run_id);
        },
      },
      repos: {
        compareCommitsWithBasehead: async ({ basehead }) => ({
          data: { files: compare[basehead] ?? [] },
        }),
      },
      pulls: {
        list,
        listFiles,
        get: async ({ pull_number }) => {
          const pull = pulls.find((p) => p.number === pull_number);
          return { data: { ...pull, head: { sha: moved[pull_number] ?? pull.head.sha } } };
        },
      },
    },
  };
  const context = { repo: { owner: "PrefectHQ", repo: "fastmcp" } };
  const quiet = { log: () => {} };
  await new AsyncFunction("github", "context", "console", script)(
    github,
    context,
    quiet,
  );
  return approved;
}

const pull = (number, sha, extra = {}) => ({
  number,
  head: { sha },
  base: { sha: "main", ref: "main" },
  draft: false,
  ...extra,
});

test("approves held runs for a PR that leaves .github/ alone", async () => {
  const approved = await run({
    held: [
      { id: 1, head_sha: "a", name: "Tests" },
      { id: 2, head_sha: "a", name: "Run static analysis" },
    ],
    pulls: [pull(10, "a")],
    files: { 10: [{ filename: "fastmcp_slim/fastmcp/server/server.py" }] },
  });
  assert.deepEqual(approved, [1, 2]);
});

test("leaves runs for PRs that touch .github/, drafts, and unknown heads", async () => {
  const approved = await run({
    held: [
      { id: 1, head_sha: "workflow" },
      { id: 2, head_sha: "renamed" },
      { id: 3, head_sha: "draft" },
      { id: 4, head_sha: "gone" },
    ],
    pulls: [
      pull(10, "workflow"),
      pull(11, "renamed"),
      pull(12, "draft", { draft: true }),
    ],
    files: {
      10: [{ filename: ".github/workflows/run-tests.yml" }],
      // Moving a file out of .github/ is a change to .github/ too.
      11: [{ filename: "scripts/x.sh", previous_filename: ".github/scripts/x.sh" }],
      12: [{ filename: "README.md" }],
    },
  });
  assert.deepEqual(approved, []);
});

test("leaves a PR whose file list GitHub truncated", async () => {
  const many = Array.from({ length: 3000 }, (_, i) => ({ filename: `f${i}.py` }));
  const approved = await run({
    held: [{ id: 1, head_sha: "big" }],
    pulls: [pull(10, "big")],
    files: { 10: many },
  });
  assert.deepEqual(approved, []);
});

test("does nothing when no run is waiting", async () => {
  assert.deepEqual(await run({ held: [], pulls: [], files: {} }), []);
});

test("leaves a run whose PR moved while it was checked", async () => {
  // A force-push between reading the files and approving could hide .github/ changes.
  const approved = await run({
    held: [{ id: 1, head_sha: "old" }],
    pulls: [pull(10, "old")],
    files: { 10: [{ filename: "README.md" }] },
    moved: { 10: "new" },
  });
  assert.deepEqual(approved, []);
});

test("leaves a head commit shared by several open PRs", async () => {
  const approved = await run({
    held: [{ id: 1, head_sha: "shared" }],
    pulls: [pull(10, "shared"), pull(11, "shared")],
    files: { 10: [{ filename: "a.py" }], 11: [{ filename: "a.py" }] },
  });
  assert.deepEqual(approved, []);
});

test("leaves a run that carries .github/ changes from before a retarget", async () => {
  // The PR was opened against a release branch, CI was held, then it was
  // retargeted to main: its current file list is clean, but the held commit
  // still carries a workflow change that main doesn't have.
  const approved = await run({
    held: [{ id: 1, head_sha: "head" }],
    pulls: [pull(10, "head")],
    files: { 10: [{ filename: "README.md" }] },
    compare: { "main...head": [{ filename: ".github/workflows/run-tests.yml" }] },
  });
  assert.deepEqual(approved, []);
});

test("skips same-repository runs and keeps going past a refused approval", async () => {
  const approved = await run({
    held: [
      { id: 1, head_sha: "same", head_repository: { full_name: "PrefectHQ/fastmcp" } },
      { id: 2, head_sha: "fork", head_repository: { full_name: "someone/fastmcp" } },
      { id: 3, head_sha: "fork", head_repository: { full_name: "someone/fastmcp" } },
    ],
    pulls: [pull(10, "same"), pull(11, "fork")],
    files: { 10: [{ filename: "a.py" }], 11: [{ filename: "a.py" }] },
    refuse: [2],
  });
  assert.deepEqual(approved, [3]);
});
