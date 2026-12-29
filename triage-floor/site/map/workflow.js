// The stations on the map. Triage's own steps and paths come from the plan
// record (../plan.js); what surrounds them, the GitHub side and the outcomes
// triage can reach, has no record and is kept here.
import { PLAN, doesOf, kindOf } from "../plan.js";

// a plan step can share an id with a station here, so each gets a prefix
export const stepId = (id) => `step:${id}`;
const steps = Object.fromEntries(PLAN.nodes.map((n) => [stepId(n.id), {
  name: n.name,
  kind: kindOf(n),
  tone: n.agent ? "agent" : "prefect",
  shape: n.agent ? "agent" : "code",
  ...(/^gpt-/.test(n.model) ? { mark: "openai.png" } : { symbol: n.agent ? "✦" : "▦" }),
  detail: doesOf(n),
  from: n.from.length ? n.from.map(stepId) : ["intake"],
}]));
const ends = PLAN.ends.map((n) => stepId(n.id));

// git, intake, the plan's ranks, outcomes, then GitHub
const OUTCOMES = 2 + PLAN.ranks.length, GITHUB = OUTCOMES + 1;
export const levels = ["GitHub events", "Intake", ...PLAN.ranks.map((r) => r.map((n) => n.name).join(" · ")), "Outcomes", "GitHub"];

export const stations = {
  git: {
    name: "GitHub event",
    kind: "GitHub",
    tone: "github",
    mark: "github.svg",
    detail: "An issue changes or a ready pull request references an issue.",
    from: [],
  },
  intake: {
    name: "Intake",
    kind: "Prefect flow",
    tone: "prefect",
    symbol: "⊣",
    detail: "Filter maintainer events and start one run of the item plan for each eligible issue.",
    from: ["git"],
  },
  quiet: {
    name: "Skip or defer",
    kind: "Intake exit",
    symbol: "⇱",
    detail: "Intake can finish without a run when the sender or evidence rules exclude the item. No GitHub label.",
    from: ["intake"],
  },
  ...steps,
  fault: {
    name: "Try again",
    kind: "Operational",
    tone: "fault",
    symbol: "!",
    detail: "A step that did not finish leaves no outcome. The item is tried again, never acted on.",
    from: ends,
  },
  delivery: {
    name: "Review linked PR",
    kind: "Maintainer can merge",
    tone: "ship",
    mark: "github.svg",
    detail: "A contribution is ready for maintainer review. The workflow can post or suppress feedback. A maintainer owns the merge.",
    from: ends,
  },
  fix: {
    name: "Prepare a fix",
    kind: "Reproduced",
    tone: "fix",
    symbol: "+",
    detail: "A verified reproduction gives a maintainer a starting point for a fix.",
    from: ends,
  },
  evidence: {
    name: "Get more evidence",
    kind: "Evidence needed",
    tone: "evidence",
    symbol: "?",
    detail: "Ask for a reproduction or refresh incomplete evidence before deciding.",
    from: ends,
  },
  desk: {
    name: "Decide direction",
    kind: "Maintainer decision",
    tone: "decision",
    symbol: "◇",
    detail: "Escalate a compatibility, design, or scope question to a maintainer.",
    from: ends,
  },
  close: {
    name: "Propose closure",
    kind: "Maintainer can close",
    tone: "close",
    symbol: "×",
    detail: "Surface a duplicate, a completed issue, or a settled decision for a maintainer to close.",
    from: ends,
  },
  unchanged: {
    name: "No action",
    kind: "Unchanged",
    tone: "quiet",
    symbol: "−",
    detail: "Retain the outcome without asking a maintainer to act. No GitHub label.",
    from: ends,
  },
  "needs-triage": {
    name: "needs:triage",
    kind: "Label",
    tone: "decision",
    symbol: "◇",
    lane: "triage",
    level: GITHUB,
    detail: "Mark an issue whose next step needs a person. Removing the label clears it, and triage doesn't add it again.",
    from: ["delivery", "fix", "evidence", "desk", "close"],
  },
  maintainer: {
    name: "A maintainer decides",
    kind: "Merge, fix, answer or close",
    tone: "decision",
    symbol: "◇",
    lane: "triage",
    level: GITHUB,
    detail: "Act on the next step triage recorded. The morning digest and the floor show both.",
    from: ["needs-triage"],
  },
  mre: {
    name: "needs MRE",
    kind: "Label · closes after 7 days",
    tone: "evidence",
    symbol: "?",
    lane: "triage",
    level: GITHUB,
    detail: "Ask the author for a reproduction. The issue closes if they don't respond within 7 days.",
    from: ["maintainer"],
  },
  duplicate: {
    name: "potential-duplicate",
    kind: "Label · closes after 3 days",
    tone: "close",
    symbol: "=",
    lane: "triage",
    level: GITHUB,
    detail: "Mark a likely duplicate. The issue closes after 3 days unless a person objects.",
    from: ["maintainer"],
  },
  batch: {
    name: "Fix batch",
    kind: "Prefect schedule · daily 7am CT",
    tone: "prefect",
    symbol: "↻",
    lane: "batch",
    level: GITHUB,
    detail: "Take the library fixes that passed review, decide which ones fastmcp wants, prove each with its own test, and run them together.",
    from: [],
  },
  "batch-yes": {
    name: "Merge the batch",
    kind: "On a maintainer's yes",
    tone: "ship",
    symbol: "✓",
    lane: "batch",
    level: GITHUB,
    detail: "Merge the fixes a maintainer said yes to. The batch never merges by itself.",
    from: ["batch"],
  },
  backlog: {
    name: "Backlog pass",
    kind: "Prefect schedule · hourly",
    tone: "prefect",
    symbol: "↻",
    lane: "backlog",
    level: GITHUB,
    detail: "Decide the oldest items that nothing else is moving, and have a second agent try to refute each decision.",
    from: [],
  },
  "backlog-act": {
    name: "Close or assign",
    kind: "Only the clear ones",
    tone: "close",
    symbol: "×",
    lane: "backlog",
    level: GITHUB,
    detail: "Close a duplicate, a finished item or an idle draft, or assign a fix's author. Everything else becomes a yes or no question for a maintainer.",
    from: ["backlog"],
  },
  gate: {
    name: "Issue-link gate",
    kind: "GitHub Actions · PR events",
    tone: "github",
    mark: "github.svg",
    lane: "gate",
    level: GITHUB,
    detail: "Check that a pull request links an issue its author is assigned to.",
    from: [],
  },
  "gate-close": {
    name: "Closed until assigned",
    kind: "Pull request",
    tone: "close",
    symbol: "×",
    lane: "gate",
    level: GITHUB,
    detail: "Keep the pull request closed until its author is assigned to the linked issue. Triage assigns the author of a good fix itself.",
    from: ["gate"],
  },
  types: {
    name: "Type labels",
    kind: "GitHub Actions · opened",
    tone: "github",
    mark: "github.svg",
    lane: "types",
    level: GITHUB,
    detail: "Classify a newly opened issue.",
    from: [],
  },
  typed: {
    name: "Type label",
    kind: "bug · enhancement · documentation",
    tone: "quiet",
    symbol: "#",
    lane: "types",
    level: GITHUB,
    detail: "Apply bug, enhancement, or documentation.",
    from: ["types"],
  },
};

export const depths = new Map();
function depth(id) {
  if (!depths.has(id)) {
    const { from, level } = stations[id];
    depths.set(id, level ?? (from.length ? 1 + Math.max(...from.map(depth)) : 0));
  }
  return depths.get(id);
}

export const byLevel = levels.map((_, index) => Object.keys(stations).filter((id) => depth(id) === index));

// Every station that can lead to this one: an outcome can be reached more than
// one way through the plan, and tracing it lights them all.
function upstream(id, seen = new Set()) {
  if (!seen.has(id)) { seen.add(id); stations[id].from.forEach((source) => upstream(source, seen)); }
  return seen;
}

// the ends of every path: the stations nothing leaves, and the plan's outcomes
const sources = new Set(Object.values(stations).flatMap((s) => s.from));
export const streams = Object.fromEntries(Object.keys(stations)
  .filter((id) => !sources.has(id) || depth(id) === OUTCOMES)
  .map((id) => [id, [...upstream(id)]]));
