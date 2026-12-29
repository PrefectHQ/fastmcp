import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { fileURLToPath } from "node:url";
import test from "node:test";
import {
  classifyEvent,
  classifyPaths,
  LANGUAGE_CONFIG,
  LANGUAGES,
} from "./classify-changes.mjs";

const repoRoot = fileURLToPath(new URL("../../", import.meta.url));
const workflows = JSON.parse(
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
# BaseLoader preserves the GitHub Actions 'on' key rather than YAML 1.1's boolean.
print(json.dumps({name: yaml.load(Path(f'.github/workflows/{name}.yml').read_text(), Loader=yaml.BaseLoader)
                  for name in ['ci', 'run-tests', 'run-static', 'ts-ci', 'go-ci', 'rust-ci', 'zig-ci', 'run-upgrade-checks']}))
`,
    ],
    { cwd: repoRoot, encoding: "utf8" },
  ),
);
const ci = workflows.ci;
const tests = workflows["run-tests"];
const STACKS = [...Object.keys(LANGUAGES), "python-docs"];
const NONE = Object.fromEntries(STACKS.map((key) => [key, false]));
const ALL = Object.fromEntries(STACKS.map((key) => [key, true]));
const only = (...keys) => ({
  ...NONE,
  ...Object.fromEntries(keys.map((key) => [key, true])),
});

async function classify(
  files,
  {
    event = "pull_request",
    count = files.length,
    error = false,
    moved = false,
  } = {},
) {
  const warnings = [];
  let calls = 0;
  const result = await classifyEvent(
    {
      rest: {
        pulls: {
          listFiles: "listFiles",
          get: async () => ({
            data: {
              head: { sha: moved ? "new-head" : "head" },
              base: { sha: "base" },
            },
          }),
        },
      },
      paginate: async (route, args) => {
        calls++;
        assert.equal(route, "listFiles");
        assert.deepEqual(args, {
          owner: "PrefectHQ",
          repo: "fastmcp",
          pull_number: 42,
          per_page: 100,
        });
        if (error) throw new Error("API unavailable");
        return files;
      },
    },
    {
      eventName: event,
      repo: { owner: "PrefectHQ", repo: "fastmcp" },
      payload: {
        pull_request: {
          number: 42,
          changed_files: count,
          head: { sha: "head" },
          base: { sha: "base" },
        },
      },
    },
    { warning: (message) => warnings.push(message) },
  );
  return { result, calls, warnings };
}

// Reads the two JSON lists out of a `fromJSON(pr && '[...]' || '[...]')` matrix.
function matrixLists(expression) {
  const lists = [...expression.matchAll(/'(\[[^']*\])'/g)].map((m) =>
    JSON.parse(m[1]),
  );
  assert.equal(lists.length, 2, expression);
  assert.match(expression, /github\.event_name == 'pull_request' &&/);
  return { pr: lists[0], full: lists[1] };
}

for (const filename of [
  "README.md",
  "CONTRIBUTING.md",
  "CODE_OF_CONDUCT.md",
  "docs/clients/tools.mdx",
  "docs/v3/guide.md",
  "docs/python-sdk-pages.json",
]) {
  test(`documentation prose runs only the docs tests: ${filename}`, async () => {
    assert.deepEqual((await classify([{ filename }])).result, only("python-docs"));
  });
}
for (const filename of [
  "fastmcp_slim/fastmcp/server.py",
  "fastmcp_remote/cli.py",
  "fastmcp_tasks/extension.py",
  "fastmcp_events/extension.py",
  "tests/test_client.py",
  "examples/demo.py",
  ".github/actions/setup-uv/action.yml",
  ".github/workflows/run-tests.yml",
  "pyproject.toml",
  "uv.lock",
  ".pre-commit-config.yaml",
]) {
  test(`Python change runs Python only: ${filename}`, async () => {
    assert.deepEqual(
      (await classify([{ filename: "README.md" }, { filename }])).result,
      only("python", "python-docs"),
    );
  });
}
for (const filename of [
  "ts/src/server.ts",
  "ts/docs/index.mdx",
  ".changeset/fix-close.md",
  "package.json",
  "package-lock.json",
  ".github/workflows/ts-ci.yml",
]) {
  test(`TypeScript change runs TypeScript only: ${filename}`, async () => {
    assert.deepEqual((await classify([{ filename }])).result, only("ts"));
  });
}
for (const [language, filenames] of Object.entries({
  go: ["go/server.go", "go/docs/tools.md", ".github/workflows/go-ci.yml"],
  rust: [
    "rust/crates/fastmcp-sdk/src/lib.rs",
    ".github/workflows/rust-release.yml",
    ".github/actions/setup-rust/action.yml",
  ],
  zig: [
    "zig/src/server.zig",
    ".github/workflows/zig-ci.yml",
    ".github/actions/setup-zig/action.yml",
  ],
})) {
  for (const filename of filenames) {
    test(`${LANGUAGE_CONFIG[language].name} change runs ${language} only: ${filename}`, async () => {
      assert.deepEqual((await classify([{ filename }])).result, only(language));
    });
  }
}
for (const filename of [
  ".github/workflows/ci.yml",
  ".github/scripts/classify-changes.mjs",
  ".github/scripts/test-ci-workflows.mjs",
  "docs/script.js",
  "docs/docs.json",
  "docs/other/python-sdk-pages.json",
  "docs/snippets/example.py",
  "new-package/README.md",
  "haskell/src/Main.hs",
  "AGENTS.md",
  "justfile",
]) {
  test(`a path no language owns runs everything: ${filename}`, async () => {
    assert.deepEqual(
      (await classify([{ filename: "ts/src/a.ts" }, { filename }])).result,
      ALL,
    );
  });
}
test("Python and TypeScript changes together run both", () => {
  assert.deepEqual(
    classifyPaths(["fastmcp_slim/fastmcp/x.py", "ts/src/x.ts"]),
    only("python", "ts"),
  );
});
test("renaming code to documentation still runs that code's tests", async () => {
  assert.deepEqual(
    (
      await classify([
        { filename: "docs/old.md", previous_filename: "fastmcp_slim/old.py" },
      ])
    ).result,
    only("python", "python-docs"),
  );
});
test("a change to the triage floor's page runs no language's tests", async () => {
  const page = [
    { filename: "triage-floor/site/main.js" },
    { filename: ".github/workflows/triage-floor-page.yml" },
  ];
  assert.deepEqual((await classify(page)).result, NONE);
  assert.deepEqual(
    (await classify([...page, { filename: "scripts/x.py" }])).result,
    ALL,
  );
});
test("renaming documentation to unowned code runs everything", async () => {
  assert.deepEqual(
    (await classify([{ filename: "new.py", previous_filename: "docs/old.md" }]))
      .result,
    ALL,
  );
});
test("complete paginated editorial diff runs only the docs tests", async () => {
  assert.deepEqual(
    (
      await classify(
        Array.from({ length: 150 }, (_, i) => ({ filename: `docs/${i}.md` })),
      )
    ).result,
    only("python-docs"),
  );
});
test("empty, incomplete, changed and capped lists run everything", async () => {
  for (const count of [0, 2, 3001]) {
    assert.deepEqual(
      (await classify([{ filename: "README.md" }], { count })).result,
      ALL,
    );
  }
  assert.deepEqual((await classify([])).result, ALL);
  assert.deepEqual(
    (
      await classify(
        Array.from({ length: 3000 }, () => ({ filename: "README.md" })),
      )
    ).result,
    ALL,
  );
});
test("API failure falls back to full coverage", async () => {
  const result = await classify([], { error: true });
  assert.deepEqual(result.result, ALL);
  assert.equal(result.warnings.length, 1);
});
for (const event of ["push", "workflow_dispatch"]) {
  test(`${event} runs everything without consulting PR files`, async () => {
    const result = await classify([], { event });
    assert.deepEqual(result.result, ALL);
    assert.equal(result.calls, 0);
  });
}
test("a PR updated during classification gets full coverage", async () => {
  assert.deepEqual(
    (await classify([{ filename: "README.md" }], { moved: true })).result,
    ALL,
  );
});

test("CI runs on PRs, main and manual runs, and PRs never cancel main", () => {
  assert.deepEqual(ci.on.push, { branches: ["main"] });
  assert.ok(Object.hasOwn(ci.on, "pull_request"));
  assert.ok(Object.hasOwn(ci.on, "workflow_dispatch"));
  assert.deepEqual(ci.concurrency, {
    group:
      "${{ github.workflow }}-${{ github.event.pull_request.number || github.run_id }}",
    "cancel-in-progress": "${{ github.event_name == 'pull_request' }}",
  });
});
test("each stack's workflow is only reachable through ci.yml and has no concurrency of its own", () => {
  // Inside a called workflow github.workflow is the caller's name, so a
  // concurrency group there would collide across stacks.
  const called = { static: "run-static", python: "run-tests" };
  for (const key of Object.keys(LANGUAGES)) called[key] ??= `${key}-ci`;
  for (const [job, name] of Object.entries(called)) {
    assert.deepEqual(Object.keys(workflows[name].on), ["workflow_call"], name);
    assert.equal(workflows[name].concurrency, undefined, name);
    assert.equal(ci.jobs[job].uses, `./.github/workflows/${name}.yml`);
  }
  assert.equal(ci.jobs.static.if, undefined);
});
test("every language has a job gated on its classification", () => {
  for (const language of Object.keys(LANGUAGES)) {
    const job = ci.jobs[language];
    assert.ok(job, `no CI job for ${language}`);
    assert.equal(job.needs, "changes");
    assert.equal(job.if, `needs.changes.outputs.${language} == 'true'`);
    assert.ok(Object.hasOwn(ci.jobs.changes.outputs, language));
  }
  assert.equal(
    ci.jobs["python-docs"].if,
    "needs.changes.outputs.python-docs == 'true' && needs.changes.outputs.python != 'true'",
  );
});
test("CI OK waits on every other job and always runs", () => {
  const gate = ci.jobs["ci-ok"];
  assert.equal(gate.name, "CI OK");
  assert.equal(gate.if, "always()");
  assert.deepEqual(
    [...gate.needs].sort(),
    Object.keys(ci.jobs)
      .filter((name) => name !== "ci-ok")
      .sort(),
  );
});
test("pull requests run the oldest and newest Linux Python and one Windows", () => {
  const linux = matrixLists(tests.jobs.run_tests.strategy.matrix["python-version"]);
  const windows = matrixLists(
    tests.jobs.run_windows_tests.strategy.matrix["python-version"],
  );
  assert.deepEqual(linux.pr, ["3.11", "3.15"]);
  assert.deepEqual(linux.full, ["3.11", "3.12", "3.13", "3.14", "3.15"]);
  assert.deepEqual(windows.pr, ["3.14"]);
  assert.deepEqual(windows.full, ["3.11", "3.14"]);
  for (const job of Object.values(tests.jobs)) {
    assert.equal(job.needs, undefined);
    assert.equal(job.if, undefined);
  }
});
test("upgrade coverage remains nightly and covers every main cell", () => {
  const upgrade = workflows["run-upgrade-checks"];
  assert.deepEqual(upgrade.on, {
    schedule: [{ cron: "0 2 * * *" }],
    workflow_dispatch: "",
  });
  const matrix = upgrade.jobs.run_tests.strategy.matrix;
  const nightly = [
    ...matrix.os.flatMap((os) =>
      matrix["python-version"].map((version) => `${os} ${version}`),
    ),
    ...matrix.include.map((cell) => `${cell.os} ${cell["python-version"]}`),
  ];
  const linux = matrixLists(tests.jobs.run_tests.strategy.matrix["python-version"]);
  const windows = matrixLists(
    tests.jobs.run_windows_tests.strategy.matrix["python-version"],
  );
  for (const cell of [
    ...linux.full.map((v) => `ubuntu-latest ${v}`),
    ...windows.full.map((v) => `windows-latest ${v}`),
  ])
    assert.ok(nightly.includes(cell), `${cell} has no nightly run`);
  assert.ok(upgrade.jobs.notify);
  assert.ok(upgrade.jobs["close-on-success"]);
});
