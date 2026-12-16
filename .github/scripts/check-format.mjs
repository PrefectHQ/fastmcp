// Checks that a new issue or pull request follows the format in CONTRIBUTING.md
// ("Issue and PR format"). A missing part gets the `needs:format` label and one
// comment that lists what is missing. Nothing is closed. When the author edits
// the item into shape, the label comes off and the comment is deleted.
//
// Only new items are checked: an item opened before this check existed is left
// alone unless it already carries the label.

import { languagesFromIssueBody } from "./label-language.mjs";

export const FORMAT_LABEL = "needs:format";
export const MARKER = "<!-- fastmcp-format-check -->";
const GUIDE =
  "https://github.com/PrefectHQ/fastmcp/blob/main/CONTRIBUTING.md#issue-and-pr-format";
const MAINTAINERS = ["OWNER", "MEMBER", "COLLABORATOR"];

// Text a person wrote: no HTML comments, headings, checklist lines, issue-closing
// lines or the issue forms' "_No response_" placeholder.
export function prose(text) {
  return (text || "")
    .replace(/<!--[\s\S]*?-->/g, "")
    // An unclosed comment marker is not prose either.
    .replace(/<!--|-->/g, "")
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

export function pullProblems(pull) {
  const body = pull.body || "";
  if (MAINTAINERS.includes(pull.author_association)) {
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

// Whether this event should check the item at all.
export function shouldCheck(context) {
  const action = context.payload.action;
  const item = context.payload.issue || context.payload.pull_request;
  if (!item || item.user?.type !== "User") return false;
  const labeled = (item.labels || []).some((label) => label.name === FORMAT_LABEL);
  if (context.payload.pull_request) {
    if (item.draft) return false;
    if (["opened", "reopened", "ready_for_review"].includes(action)) return true;
    return action === "edited" && labeled;
  }
  if (action === "opened") return true;
  return action === "edited" && labeled;
}

export async function checkFormat(github, context, core) {
  if (!shouldCheck(context)) {
    core.info("Not checking this event");
    return null;
  }
  const { owner, repo } = context.repo;
  const pull = context.payload.pull_request;
  const item = pull || context.payload.issue;
  const kind = pull ? "pull request" : "issue";
  const problems = pull ? pullProblems(pull) : issueProblems(item);
  const labeled = (item.labels || []).some((label) => label.name === FORMAT_LABEL);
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
