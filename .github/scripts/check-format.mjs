// Checks that a new issue follows the format in CONTRIBUTING.md
// ("Issue and PR format"). A missing part gets the `needs:format` label and one
// comment that lists what is missing. Nothing is closed. When the author edits
// the issue into shape, the label comes off and the comment is deleted. Pull
// requests aren't checked: what lets one in is its issue (require-issue-link.yml).
//
// Only new issues are checked: one opened before this check existed is left
// alone unless it already carries the label.

import { languagesFromIssueBody } from "./label-language.mjs";

export const FORMAT_LABEL = "needs:format";
export const MARKER = "<!-- fastmcp-format-check -->";
const GUIDE =
  "https://github.com/PrefectHQ/fastmcp/blob/main/CONTRIBUTING.md#issue-and-pr-format";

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
    problems.push("a `### Library` section naming the library: `Python` or `TypeScript`");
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

export function commentBody(problems) {
  return [
    MARKER,
    `This issue is missing part of the format FastMCP asks for:`,
    "",
    ...problems.map((problem) => `- ${problem}`),
    "",
    `Please edit the description to add it. The \`${FORMAT_LABEL}\` label and this comment go away on their own once it's complete. The format is in [CONTRIBUTING.md](${GUIDE}).`,
  ].join("\n");
}

const DAY_MS = 24 * 60 * 60 * 1000;

// Whether this event should check the issue at all. `labels` are its current
// labels, not the event's snapshot. An edit is checked when the issue is
// flagged, or opened within the last day: an edit that lands while the opening
// run is still working must not leave that run's stale flag behind.
export function shouldCheck(context, labels, now = Date.now()) {
  const action = context.payload.action;
  const item = context.payload.issue;
  if (item?.user?.type !== "User") return false;
  if (action === "opened") return true;
  if (action !== "edited") return false;
  const recent = now - Date.parse(item.created_at) < DAY_MS;
  return labels.includes(FORMAT_LABEL) || recent;
}

export async function checkFormat(github, context, core) {
  const { owner, repo } = context.repo;
  const event = context.payload.issue;
  if (!event) return null;
  // Read the item now: an edit can land before this run, and its own run skips
  // an item the label isn't on yet.
  const { data: item } = await github.rest.issues.get({
    owner,
    repo,
    issue_number: event.number,
  });
  const labels = (item.labels || []).map((label) => label.name);
  if (item.state !== "open" || !shouldCheck(context, labels)) {
    core.info("Not checking this event");
    return null;
  }
  const problems = issueProblems(item);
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
    const body = commentBody(problems);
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
