// Decides which language stacks a CI run must test. ci.yml runs this once and
// skips the stacks a pull request cannot affect. Pushes to main and manual runs
// test everything.
//
// Each language owns a set of paths, listed in .github/languages.json. The same
// file drives the language labels on issues and PRs and the triage workflow, so
// adding a language there (and a job for it in ci.yml) is all CI needs. A change
// to a path that no language owns (CI config, shared scripts, unknown files)
// tests every language, so an unclassified file can never skip coverage. The
// exceptions are the paths in UNTESTED, which no language's tests read.

import { readFileSync } from "node:fs";

export const LANGUAGE_CONFIG = JSON.parse(
  readFileSync(new URL("../languages.json", import.meta.url), "utf8"),
);

export const LANGUAGES = Object.fromEntries(
  Object.entries(LANGUAGE_CONFIG).map(([key, language]) => [
    key,
    language.paths.map((pattern) => new RegExp(pattern)),
  ]),
);

// Prose that only the Python documentation tests read. Changing it runs those
// tests and nothing else.
const PYTHON_DOCS = LANGUAGE_CONFIG.python.docs.map(
  (pattern) => new RegExp(pattern),
);

const UNTESTED = [
  /^triage-floor\//,
  /^\.github\/workflows\/deploy-status-site\.yml$/,
];

// The languages a set of changed paths belongs to, for the `lang:` labels.
// Documentation counts for its language. Paths no language owns count for none,
// so a CI-only change gets no language label.
export function languagesOf(paths) {
  const found = new Set();
  for (const path of paths) {
    for (const [key, language] of Object.entries(LANGUAGE_CONFIG)) {
      if (
        [...language.paths, ...language.docs].some((pattern) =>
          new RegExp(pattern).test(path),
        )
      )
        found.add(key);
    }
  }
  return Object.keys(LANGUAGE_CONFIG).filter((key) => found.has(key));
}

const ALL = Object.fromEntries(
  [...Object.keys(LANGUAGES), "python-docs"].map((key) => [key, true]),
);

export function classifyPaths(paths) {
  const result = Object.fromEntries(Object.keys(ALL).map((key) => [key, false]));
  for (const path of paths) {
    if (UNTESTED.some((pattern) => pattern.test(path))) continue;
    if (PYTHON_DOCS.some((pattern) => pattern.test(path))) {
      result["python-docs"] = true;
      continue;
    }
    const owners = Object.keys(LANGUAGES).filter((language) =>
      LANGUAGES[language].some((pattern) => pattern.test(path)),
    );
    if (!owners.length) return { ...ALL };
    for (const owner of owners) result[owner] = true;
  }
  return result;
}

// Lists a pull request's files and classifies them. Anything short of a
// complete, current file list tests every language.
export async function classifyEvent(github, context, core) {
  if (context.eventName !== "pull_request") return { ...ALL };
  const pr = context.payload.pull_request;
  try {
    const files = await github.paginate(github.rest.pulls.listFiles, {
      ...context.repo,
      pull_number: pr.number,
      per_page: 100,
    });
    const { data: current } = await github.rest.pulls.get({
      ...context.repo,
      pull_number: pr.number,
    });
    if (current.head.sha !== pr.head.sha || current.base.sha !== pr.base.sha)
      return { ...ALL };
    // The API caps results at 3,000 files. Never skip on an incomplete or
    // empty list, including when the PR changed during pagination.
    if (
      !files.length ||
      files.length !== pr.changed_files ||
      files.length >= 3000
    )
      return { ...ALL };
    // A rename counts at both its old and its new path.
    const paths = files.flatMap((file) =>
      file.previous_filename
        ? [file.filename, file.previous_filename]
        : [file.filename],
    );
    return classifyPaths(paths);
  } catch (error) {
    core.warning(
      `Could not classify changes; testing every language: ${error.message}`,
    );
    return { ...ALL };
  }
}
