// Puts a `lang:<key>` label on each issue and pull request for every language
// it is about, using the languages in .github/languages.json. A pull request's
// languages come from the paths it changes; an issue's from the "Library" field
// of the issue forms. Labels are only added, never removed, so a maintainer's
// correction stands. Items this can't place (blank issues, CI-only changes) get
// their language from triage instead.

import { LANGUAGE_CONFIG, languagesOf } from "./classify-changes.mjs";

export const LABEL_PREFIX = "lang:";

export function labelFor(key) {
  return `${LABEL_PREFIX}${key}`;
}

// The issue forms render a dropdown answer as a "### Library" heading followed
// by the selected option's text.
export function languagesFromIssueBody(body) {
  const match = /^###\s+Library\s*\n+([^\n]+)/m.exec(body || "");
  if (!match) return [];
  const answers = match[1].split(",").map((answer) => answer.trim());
  return Object.entries(LANGUAGE_CONFIG)
    .filter(([, language]) => answers.includes(language.name))
    .map(([key]) => key);
}

async function pullLanguages(github, owner, repo, number) {
  const files = await github.paginate(github.rest.pulls.listFiles, {
    owner,
    repo,
    pull_number: number,
    per_page: 100,
  });
  return languagesOf(
    files.flatMap((file) =>
      file.previous_filename
        ? [file.filename, file.previous_filename]
        : [file.filename],
    ),
  );
}

async function addMissing(github, owner, repo, number, current, keys, core) {
  const missing = keys.map(labelFor).filter((name) => !current.includes(name));
  if (!missing.length) {
    core.info(`#${number}: nothing to add (found ${keys.join(", ") || "none"})`);
    return [];
  }
  await github.rest.issues.addLabels({
    owner,
    repo,
    issue_number: number,
    labels: missing,
  });
  core.info(`#${number}: added ${missing.join(", ")}`);
  return missing;
}

export async function labelLanguages(github, context, core) {
  const { owner, repo } = context.repo;
  const item = context.payload.issue || context.payload.pull_request;
  const current = item.labels.map((label) => label.name);
  const keys =
    context.eventName === "issues"
      ? languagesFromIssueBody(item.body)
      : await pullLanguages(github, owner, repo, item.number);
  return addMissing(github, owner, repo, item.number, current, keys, core);
}
