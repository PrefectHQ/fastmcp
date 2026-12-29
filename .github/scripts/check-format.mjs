// Checks that a new issue or pull request follows the format in CONTRIBUTING.md
// ("Issue and PR format"). A missing part gets the `needs:format` label and one
// comment that lists what is missing. Nothing is closed. When the author edits
// the item into shape, the label comes off and the comment is deleted, also on a
// PR the issue-link gate has closed.
//
// Only new items are checked: an item opened before this check existed is left
// alone unless it already carries the label.

import { LANGUAGE_CONFIG } from "./classify-changes.mjs";
import { languagesFromIssueBody } from "./label-language.mjs";

export const FORMAT_LABEL = "needs:format";
export const MARKER = "<!-- fastmcp-format-check -->";
const GUIDE =
  "https://github.com/PrefectHQ/fastmcp/blob/main/CONTRIBUTING.md#issue-and-pr-format";

const LIBRARIES = new Intl.ListFormat("en", { type: "disjunction" }).format(
  Object.values(LANGUAGE_CONFIG).map((language) => `\`${language.name}\``),
);

// Drops HTML comments; an unclosed one runs to the end. The result is only
// tested for being empty, never rendered.
function withoutComments(text) {
  let kept = "";
  let at = 0;
  for (;;) {
    const open = text.indexOf("<!--", at);
    if (open === -1) return kept + text.slice(at);
    kept += text.slice(at, open);
    const close = text.indexOf("-->", open + 4);
    if (close === -1) return kept;
    at = close + 3;
  }
}

// Text a person wrote: no HTML comments, headings, checklist lines, issue-closing
// lines or the issue forms' "_No response_" placeholder.
export function prose(text) {
  return withoutComments(text || "")
    .split("\n")
    .map((line) => line.trim())
    .filter(
      (line) =>
        line &&
        !line.startsWith("#") &&
        !/^[-*] \[[ xX]\]/.test(line) &&
        !/^_?No response_?$/i.test(line) &&
        !/^(?:close[sd]?|fix(?:e[sd])?|resolve[sd]?)\s+#\d*\s*$/i.test(line),
    )
    .join("\n");
}

// Heading text -> the text under it, for headings at exactly `level` (## or ###).
export function sections(body, level) {
  const found = new Map();
  const pattern = new RegExp(`^${"#".repeat(level)}\\s+(.+?)\\s*$`, "gm");
  const matches = [...(body || "").matchAll(pattern)];
  matches.forEach((match, index) => {
    const end = index + 1 < matches.length ? matches[index + 1].index : body.length;
    found.set(match[1], body.slice(match.index + match[0].length, end));
  });
  return found;
}

export function issueProblems(issue) {
  const body = issue.body || "";
  const problems = [];
  if (!languagesFromIssueBody(body).length) {
    problems.push(`a \`### Library\` section naming the library: ${LIBRARIES}`);
  }
  const parts = sections(body, 3);
  const described = ["What happened?", "Enhancement"].some((name) =>
    prose(parts.get(name)),
  );
  if (!described) {
    problems.push(
      "a `### What happened?` section for a bug, or an `### Enhancement` section for a request or docs change",
    );
  }
  return problems;
}

// `maintainer` means the author has access to this repository (see isMaintainer).
export function pullProblems(pull, maintainer) {
  const body = pull.body || "";
  if (maintainer) {
    return prose(body) ? [] : ["a description of the problem and the change"];
  }
  // The issue link is the contribution gate's job (require-issue-link.yml).
  if (prose(sections(body, 2).get("Description"))) return [];
  return ["the template's `## Description` section, saying what the change does and why"];
}

export function commentBody(kind, problems) {
  return [
    MARKER,
    `This ${kind} is missing part of the format FastMCP asks for:`,
    "",
    ...problems.map((problem) => `- ${problem}`),
    "",
    `Please edit the description to add it. The \`${FORMAT_LABEL}\` label and this comment go away on their own once it's complete. The format is in [CONTRIBUTING.md](${GUIDE}).`,
  ].join("\n");
}

const DAY_MS = 24 * 60 * 60 * 1000;

// Whether this event should check the item at all. `labels` are the item's
// current labels, not the event's snapshot. An edit is checked when the item is
// flagged, or opened within the last day: an edit that lands while the opening
// run is still working must not leave that run's stale flag behind.
export function shouldCheck(context, labels, now = Date.now()) {
  const action = context.payload.action;
  const item = context.payload.issue || context.payload.pull_request;
  if (!item || item.user?.type !== "User") return false;
  const pull = Boolean(context.payload.pull_request);
  if (pull && item.draft) return false;
  const opening = pull ? ["opened", "reopened", "ready_for_review"] : ["opened"];
  if (opening.includes(action)) return true;
  if (action !== "edited") return false;
  const recent = now - Date.parse(item.created_at) < DAY_MS;
  return labels.includes(FORMAT_LABEL) || recent;
}

// Maintainers, PrefectHQ org members (even private ones, whose
// author_association reads NONE) and collaborators: checkCollaborator answers
// 204 for all of them and 404 for everyone else, as in require-issue-link.yml.
async function isMaintainer(github, owner, repo, username) {
  try {
    await github.rest.repos.checkCollaborator({ owner, repo, username });
    return true;
  } catch (error) {
    if (error.status === 404) return false;
    throw error;
  }
}

export async function checkFormat(github, context, core) {
  const { owner, repo } = context.repo;
  const event = context.payload.pull_request || context.payload.issue;
  if (!event) return null;
  // Read the item now: an edit can land before this run, and its own run skips
  // an item the label isn't on yet.
  const { data: item } = await github.rest.issues.get({
    owner,
    repo,
    issue_number: event.number,
  });
  const labels = (item.labels || []).map((label) => label.name);
  // A closed PR is only checked to clear a flag it already has.
  const flaggedClosedPull =
    item.state === "closed" &&
    context.payload.pull_request &&
    !item.pull_request?.merged_at &&
    labels.includes(FORMAT_LABEL);
  if (!(item.state === "open" || flaggedClosedPull) || !shouldCheck(context, labels)) {
    core.info("Not checking this event");
    return null;
  }
  const pull = context.payload.pull_request;
  const kind = pull ? "pull request" : "issue";
  const problems = pull
    ? pullProblems(item, await isMaintainer(github, owner, repo, item.user.login))
    : issueProblems(item);
  const labeled = labels.includes(FORMAT_LABEL);
  const comments = await github.paginate(github.rest.issues.listComments, {
    owner,
    repo,
    issue_number: item.number,
    per_page: 100,
  });
  const existing = comments.find(
    (comment) => comment.user?.type === "Bot" && comment.body?.startsWith(MARKER),
  );

  if (problems.length) {
    if (!labeled) {
      await github.rest.issues.addLabels({
        owner,
        repo,
        issue_number: item.number,
        labels: [FORMAT_LABEL],
      });
    }
    const body = commentBody(kind, problems);
    if (!existing) {
      await github.rest.issues.createComment({ owner, repo, issue_number: item.number, body });
    } else if (existing.body !== body) {
      await github.rest.issues.updateComment({ owner, repo, comment_id: existing.id, body });
    }
    core.info(`#${item.number}: ${problems.length} missing`);
    return problems;
  }

  if (labeled) {
    await github.rest.issues.removeLabel({
      owner,
      repo,
      issue_number: item.number,
      name: FORMAT_LABEL,
    });
  }
  if (existing) {
    await github.rest.issues.deleteComment({ owner, repo, comment_id: existing.id });
  }
  core.info(`#${item.number}: format complete`);
  return [];
}
