import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { fileURLToPath } from "node:url";
import test from "node:test";
import { LANGUAGE_CONFIG, languagesOf } from "./classify-changes.mjs";
import {
  labelLanguages,
  languagesFromIssueBody,
} from "./label-language.mjs";

const repoRoot = fileURLToPath(new URL("../../", import.meta.url));
const loaded = JSON.parse(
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
print(json.dumps({
  "forms": {name: yaml.safe_load(Path(f".github/ISSUE_TEMPLATE/{name}.yml").read_text())
            for name in ["bug", "enhancement"]},
  "labelers": {name: yaml.load(Path(f".github/workflows/{name}.yml").read_text(), Loader=yaml.BaseLoader)
               for name in ["label-pr-type", "label-issue-type"]},
}))
`,
    ],
    { cwd: repoRoot, encoding: "utf8" },
  ),
);

test("paths map to the languages that own them, docs included", () => {
  assert.deepEqual(languagesOf(["fastmcp_slim/fastmcp/server.py"]), ["python"]);
  assert.deepEqual(languagesOf(["docs/servers/tools.mdx"]), ["python"]);
  assert.deepEqual(languagesOf(["ts/src/server/index.ts"]), ["ts"]);
  assert.deepEqual(languagesOf(["ts/docs/index.mdx"]), ["ts"]);
  assert.deepEqual(languagesOf([".changeset/quick-fox.md"]), ["ts"]);
  assert.deepEqual(languagesOf(["go/client/client.go"]), ["go"]);
  assert.deepEqual(languagesOf(["rust/docs/tools.md"]), ["rust"]);
  assert.deepEqual(languagesOf(["zig/src/server.zig"]), ["zig"]);
  assert.deepEqual(
    languagesOf(["ts/src/a.ts", "tests/test_a.py", ".github/x.yml"]),
    ["python", "ts"],
  );
});

test("paths no language owns get no language", () => {
  assert.deepEqual(
    languagesOf([
      ".github/workflows/ci.yml",
      ".github/agentic/flows/github.py",
      ".agents/skills/triage/SKILL.md",
      "AGENTS.md",
    ]),
    [],
  );
});

test("every language names its tests and testing skill", () => {
  for (const [key, language] of Object.entries(LANGUAGE_CONFIG)) {
    assert.ok(language.name, key);
    assert.ok(Array.isArray(language.paths) && language.paths.length, key);
    assert.ok(Array.isArray(language.docs), key);
    assert.ok(new RegExp(language.tests), key);
    assert.match(language.skill, /^\.agents\/skills\/[a-z-]+\/SKILL\.md$/, key);
  }
});

test("the issue forms offer exactly the configured languages", () => {
  const names = Object.values(LANGUAGE_CONFIG).map((language) => language.name);
  for (const [name, form] of Object.entries(loaded.forms)) {
    const field = form.body.find((item) => item.id === "library");
    assert.ok(field, `${name} form has no Library field`);
    assert.equal(field.type, "dropdown");
    assert.equal(field.attributes.label, "Library");
    assert.deepEqual(field.attributes.options, names, name);
    assert.equal(field.validations.required, true);
  }
});

test("an issue form answer maps to its language", () => {
  const body = "### Library\n\nTypeScript\n\n### What happened?\n\nIt broke.";
  assert.deepEqual(languagesFromIssueBody(body), ["ts"]);
  assert.deepEqual(languagesFromIssueBody("### Library\n\nPython"), ["python"]);
  assert.deepEqual(languagesFromIssueBody("### Library\n\n_No response_"), []);
  assert.deepEqual(languagesFromIssueBody("no form here"), []);
  assert.deepEqual(languagesFromIssueBody(null), []);
});

function fakeGithub(files = []) {
  const added = [];
  return {
    added,
    paginate: async () => files,
    rest: {
      pulls: { listFiles: () => {} },
      issues: { addLabels: async ({ labels }) => added.push(...labels) },
    },
  };
}
const core = { info() {} };
const repo = { owner: "PrefectHQ", repo: "fastmcp" };

test("a PR gets a label per changed language and keeps existing ones", async () => {
  const github = fakeGithub([
    { filename: "ts/src/a.ts" },
    { filename: "fastmcp_slim/fastmcp/new.py", previous_filename: "x/old.py" },
  ]);
  const context = {
    eventName: "pull_request_target",
    repo,
    payload: { pull_request: { number: 5, labels: [{ name: "lang:ts" }] } },
  };
  assert.deepEqual(await labelLanguages(github, context, core), ["lang:python"]);
  assert.deepEqual(github.added, ["lang:python"]);
});

test("a CI-only PR and a blank issue get nothing", async () => {
  const github = fakeGithub([{ filename: ".github/workflows/ci.yml" }]);
  await labelLanguages(
    github,
    { eventName: "pull_request_target", repo, payload: { pull_request: { number: 1, labels: [] } } },
    core,
  );
  await labelLanguages(
    github,
    { eventName: "issues", repo, payload: { issue: { number: 2, labels: [], body: "help" } } },
    core,
  );
  assert.deepEqual(github.added, []);
});

test("an issue gets the language its form names", async () => {
  const github = fakeGithub();
  await labelLanguages(
    github,
    {
      eventName: "issues",
      repo,
      payload: { issue: { number: 3, labels: [], body: "### Library\n\nTypeScript" } },
    },
    core,
  );
  assert.deepEqual(github.added, ["lang:ts"]);
});

test("both labelers run the language job from base-branch scripts", () => {
  for (const [name, workflow] of Object.entries(loaded.labelers)) {
    const job = workflow.jobs.language;
    assert.ok(job, name);
    const checkout = job.steps.find((step) => step.uses?.startsWith("actions/checkout@"));
    assert.equal(checkout.with["sparse-checkout"], ".github/scripts", name);
    assert.equal(checkout.with.ref, undefined, `${name} must not check out PR code`);
    assert.match(job.steps.at(-1).with.script, /labelLanguages/, name);
  }
  assert.deepEqual(loaded.labelers["label-issue-type"].on.issues.types, ["opened", "edited"]);
});
