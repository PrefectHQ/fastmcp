// What the floor knows, from the live records (feed.js), and the parts and crew it draws.
// update() recomputes all of it; the exports are live bindings, so every module sees the new values.
import { state } from "./data.js";
import { ci, works, triaging } from "./signals.js";
import { PLAN, INTAKE_FLOW } from "./plan.js";
const seen = await (await fetch(new URL("./measured.json", import.meta.url))).json();
export const DAY = 864e5;
export let D, NOW, items = [], byNumber = new Map(), piles, groups, groupOf, owners, overWeek, parts, ciRed, flow, spots = new Map(), working = new Set(), queue, health, pressure, backed, weight, heat;
let plan = PLAN;
export const setPlan = (p) => (plan = p);
export const OWNER = {
  maintainer: { word: "maintainer", c: "#f5bd45" },
  contributor: { word: "contributor", c: "#74d19a" },
  follows: { word: "no action", c: "#93a1ad" },
  triage: { word: "triage", c: "#86aeff" },
};
export const INK = { bug: "#ee6f3c", enhancement: "#2fb7a6", documentation: "#b08cf0", other: "#dcbf7c", none: "#f1e4cc", pr: "#5c93f0", draft: "#93b6ee", bot: "#8393a6" };
export const CREW_INK = "#ff86b4";
const has = (x, l) => x.labels.includes(l);
export const colorOf = (x) => x.bot ? INK.bot : x.pr ? (x.draft ? INK.draft : INK.pr) : has(x, "bug") ? INK.bug : has(x, "enhancement") || has(x, "feature") ? INK.enhancement : has(x, "documentation") ? INK.documentation : x.labels.length ? INK.other : INK.none;
// nothing to do on it yet: its PR closes it, a maintainer put it on hold, or a bot keeps it
export const quiet = (x) => (groupOf.get(x.n)?.owner === "follows" ? 1 : 0);
export const SHORT = { merge: "mergeable PRs", guided: "fixes in revision", "own-prs": "maintainer PRs", "pr-clean": "passed review", "gate-assign": "need an assignee", "bot-prs": "bot PRs", other: "unsorted", "own-issues": "maintainer issues", "pr-inconclusive": "couldn't settle", "pr-answered": "author answered", decision: "need an answer", drafts: "drafts", "pr-findings": "author to fix", assigned: "assigned", "has-pr": "close with their PR", "bot-issues": "kept by a bot", "not-assessed": "not assessed", guide: "need notes for the author", takeover: "to finish for the author", waiting: "waiting on someone else", "batch-ready": "ready to merge together", "batch-question": "with a question", "batch-unwanted": "to turn down", "batch-changes": "to change first", "batch-apart": "pass alone, fail together", "batch-unproven": "not proven", close: "to close", "on-hold": "on hold", repair: "being redone", reproduced: "bugs to fix", "fix-pr-closed": "fix PR closed", "pr-unreviewed": "not reviewed yet", gated: "missing an issue link", lost: "no next step" };
export const age = (t) => { const ms = NOW - (typeof t === "number" ? t : Date.parse(t)); return ms < DAY ? `${Math.max(1, Math.round(ms / 36e5))}h` : `${Math.floor(ms / DAY)}d`; };
const roll = (k) => D.days.map((d, i) => ({ day: d.day, v: D.days.slice(Math.max(0, i - 6), i + 1).reduce((n, x) => n + (x[k] || 0), 0) })).slice(6);
const line = (k) => D.days.map((d) => ({ day: d.day, v: d[k] ?? 0 }));
const node = (id) => D.plan.nodes.find((n) => n.id === id);
const step = (id, what) => ({ name: id, kind: node(id)?.kind === "agent" ? `agent · ${node(id).model}` : "code step", agent: node(id)?.kind === "agent", what });
// the scheduled jobs. nothing passes through them: each one tends stops on the line, from → to
export const crew = {
  "follow-through": { name: "follow-through", when: "hourly, at :45", from: ["issues", "ready"], to: ["intake"], what: "Finds issues that changed or were missed, and sends them back through intake. Restarts missed PR reviews too." },
  health: { name: "health", when: "hourly, at :20", from: ["dock", "intake", "deliver", "issues", "ready"], to: ["desk"], what: "Checks that every job ran and every open item sits somewhere. Tells Slack only when something new stops." },
  "memory-sync": { name: "memory sync", when: "every 30 minutes", from: ["issues", "ready", "merged", "closed"], to: ["memory"], what: "Indexes every issue, PR and outcome that changed. Assess and review search that index." },
  "pr-review": { name: "PR review", when: "when a PR is ready", from: ["ready"], to: ["ready"], what: "Reviews the latest commit of every ready PR and posts the review on it. A contributor's PR is usually reviewed with its issue, further down the line." },
  "fix-batch": { name: "fix batch", when: "every day at 7am Chicago time", from: ["ready"], to: ["desk"], what: "Takes the library fixes that passed review and asks of each whether fastmcp wants it. Writes its own test, which has to fail on main and pass with the fix, then runs all the proven ones together. A maintainer says yes to the batch." },
  digest: { name: "digest", when: "every day at 8am Chicago time, and weekdays at 11:30 and 2:30", from: ["issues", "ready", "closed"], to: ["desk"], what: "Posts the day's fix batch and what else needs the maintainer in Slack, and flags mistakes triage made." },
  backlog: { name: "backlog", when: "hourly, at :40", from: ["issues", "ready"], to: ["desk", "closed"], what: "Decides the oldest items that nothing else is moving. Closes or assigns the clear ones, and leaves the rest to the maintainer as a yes or no question." },
};

// jobs with no place on the floor. they can still fail, so they still get a name and a card
export const offFloor = {
  goals: { name: "goals check", when: "hourly, at :55", what: "Compares how many issues and PRs are open with the goals, and works out why when one stays missed." },
  waiting: { name: "waiting check", when: "hourly, at :10", what: "Looks for people outside the project who are still waiting for a maintainer's answer." },
  stats: { name: "stats", when: "every day at 10:15 UTC", what: "Counts downloads." },
};

// How far over goal: 0 at the goal or under it, 1 at three times the goal. The colour runs from amber to red along it.
const HOT = 3;
export const over = (p) => (p && p.ratio > 1 ? Math.min(1, (p.ratio - 1) / (HOT - 1)) : 0);
export const hue = (p) => { const k = over(p), mix = (a, b) => Math.round(a + (b - a) * k); return `rgb(${mix(245, 236)},${mix(172, 74)},${mix(50, 52)})`; };
const median = (l) => { const s = [...l].sort((a, b) => a - b); return s.length ? s[Math.floor(s.length / 2)] : 0; };
// Waiting is measured only for what someone has to act on.
function findPressure() {
  const rec = state.queue, at = Date.parse(rec?.updatedAt), checked = Date.parse(rec?.health?.checkedAt);
  queue = { read: !!rec, at, late: !!rec && NOW - at > 1.5 * 36e5 };
  health = Number.isFinite(checked) && Array.isArray(rec.health.problems) ? { at: checked, late: NOW - checked > 3 * 36e5, problems: rec.health.problems } : null;
  const prs = items.filter((x) => x.pr).length, count = (key, open) => { const goal = rec?.pressure?.[key]?.goal; return { open, ...(goal > 0 && { goal, ratio: open / goal }) }; };
  pressure = { prs: count("prs", prs), issues: count("issues", items.length - prs) };
  const waits = (i) => Math.max(0, NOW - Date.parse(i.since)), sum = (l) => l.reduce((n, i) => n + waits(i), 0), acting = groups.filter((g) => g.owner !== "follows");
  backed = acting.map((g) => ({ g, total: sum(g.items), typical: median(g.items.map(waits)) })).sort((a, b) => b.total - a.total);
  // a stop's weight is its share of all that waiting, in twentieths so the floor isn't rebuilt every minute
  const all = sum(acting.flatMap((g) => g.items)) || 1, since = new Map(acting.flatMap((g) => g.items.map((i) => [i.n, i]))), step = (v) => Math.round(v * 20) / 20;
  weight = { desk: step(sum(acting.filter((g) => g.owner === "maintainer").flatMap((g) => g.items)) / all) }; heat = {};
  for (const k of ["issues", "ready", "drafts", "bots"]) {
    const p = pressure[k === "issues" ? "issues" : "prs"], share = piles[k].length / (p.open || 1);
    weight[k] = step(sum(piles[k].map((x) => since.get(x.n)).filter(Boolean)) / all);
    if (p.ratio > 1) heat[k] = { c: hue(p), k: step(share * (0.4 + 0.6 * over(p))) };
  }
}
const QUIET = new Set(["botcomment", "pushed", "labeled", "unlabeled", "checks", "assigned", "unassigned", "stage"]);
const iso = (t) => new Date(t || 0).toISOString();
function read() {
  const where = new Map(); for (const g of state.queue?.groups || []) for (const i of g.items) where.set(i.n, g.id);
  return {
    at: state.updatedAt,
    open: [...state.open.values()].map((x) => ({ n: x.number, t: x.title, pr: !!x.pr, draft: !!x.draft, bot: !!x.bot, labels: x.labels, created: iso(x.created), updated: iso(x.updated), a: x.author })),
    groups: (state.queue?.groups || []).map((g) => ({ ...g, items: g.items.filter((i) => state.open.has(i.n)) })), // closed since the queue was written
    days: state.days.slice(-90).map((d) => ({ ...d, wait: d.readyWaitDays })),
    runs: [...state.runs.values()].filter((r) => r.flow === INTAKE_FLOW).map((r) => ({ state: r.state, at: r.at, start: r.startedAt || r.createdAt, n: r.numbers || [] })).sort((a, b) => a.start.localeCompare(b.start)),
    events: state.events.filter((e) => !QUIET.has(e.kind)).slice(-25).reverse(),
    week: state.week || { opened: 0, merged: 0, closed: 0 },
    plan: { nodes: plan.nodes.map((n) => ({ id: n.id, kind: n.agent ? "agent" : "code", model: n.model })), edges: plan.edges },
  };
}
// Where each open item is: in triage, just arrived, or in its yard. One item is in one place.
const JUST = 5 * 6e4; // a new item stays by the door this long unless triage picks it up first
function findSpots() {
  const on = triaging(), out = new Map(), home = new Map();
  for (const k in piles) for (const x of piles[k]) home.set(x.n, k === "gated" ? "gate" : k);
  for (const x of items) {
    const run = on.get(x.n), born = Date.parse(x.created);
    if (run) {
      // the stage event names the step that decided it; until then all we know is that intake has it
      const e = state.events.findLast((v) => v.kind === "stage" && v.num === x.n && v.at >= Date.parse(run.createdAt));
      out.set(x.n, e && parts[e.stage] ? e.stage : "intake");
    } else if (home.get(x.n) !== "gate" && NOW - born < JUST && !D.runs.some((r) => r.n.includes(x.n) && /completed|failed|crashed|cancelled|degraded/.test(r.state))) {
      out.set(x.n, x.pr ? "gate" : state.events.some((v) => v.num === x.n && v.kind === "labeled" && v.actor === "github-actions[bot]") ? "labeler" : "dock");
    } else out.set(x.n, home.get(x.n));
  }
  return out;
}
// The buildings something is running in: a triage flow, or CI on main.
function findWorking() {
  const w = works();
  return new Set([...Object.keys(w).filter((k) => w[k].running.length), ...(ci().running.length ? ["merged"] : [])]);
}
export function update() {
  D = read(); NOW = Date.now(); items = D.open; byNumber = new Map(items.map((x) => [x.n, x]));
  const prs = items.filter((x) => x.pr), gated = prs.filter((x) => has(x, "missing-issue-link"));
  const bots = prs.filter((x) => x.bot && !gated.includes(x)), drafts = prs.filter((x) => x.draft && !gated.includes(x) && !bots.includes(x));
  const old = (a, b) => a.created.localeCompare(b.created);
  piles = { issues: items.filter((x) => !x.pr).sort(old), ready: prs.filter((x) => !gated.includes(x) && !bots.includes(x) && !drafts.includes(x)).sort(old), drafts: drafts.sort(old), bots: bots.sort(old), gated };
  groups = D.groups.filter((g) => g.items.length).map((g) => ({ ...g, items: [...g.items].sort((a, b) => a.since.localeCompare(b.since)) }));
  groups.sort((a, b) => (b.id === "batch-ready") - (a.id === "batch-ready")); // one yes clears all of these
  groupOf = new Map(groups.flatMap((g) => g.items.map((i) => [i.n, g])));
  owners = Object.fromEntries(Object.keys(OWNER).map((o) => [o, groups.filter((g) => g.owner === o).reduce((n, g) => n + g.items.length, 0)]));
  overWeek = groups.filter((g) => g.owner === "maintainer").flatMap((g) => g.items).filter((i) => NOW - Date.parse(i.since) > 7 * DAY).length;
  const count = (pr) => groups.filter((g) => g.owner === "maintainer").flatMap((g) => g.items).filter((i) => !!byNumber.get(i.n)?.pr === pr).length;
  findPressure();
  crew["fix-batch"].n = groups.find((g) => g.id === "batch-ready")?.items.length;
  parts = {
  dock: { name: "new", n: D.week.opened, unit: "opened this week", what: "Every new issue and PR arrives here.", series: roll("opened"), chart: "opened, rolling 7 days" },
  gate: { name: "gate", n: piles.gated.length, unit: "PRs missing an issue link", what: "Checks that a PR links an issue its author is assigned to. Closes it until they are.", series: line("gated"), chart: "PRs held at the gate", items: piles.gated },
  labeler: { name: "labeler", what: "Tags a new issue bug, enhancement or documentation, then sends it on.", kind: "GitHub Action" },
  drafts: { name: "drafts", n: piles.drafts.length, unit: "draft PRs", what: "Not up for review until the author marks them ready.", series: line("drafts"), chart: "open draft PRs", items: piles.drafts },
  bots: { name: "bot PRs", n: piles.bots.length, unit: "bot PRs", what: "Opened by a bot. A maintainer merges or closes them.", series: line("bots"), chart: "open bot PRs", items: piles.bots },
  intake: { name: "intake", n: D.runs.filter((r) => Date.parse(r.start) > NOW - DAY).length, unit: "runs in the last day", what: "Decides whether an event needs triage, and starts one run of the plan if it does.", kind: "Prefect flow" },
  memory: { name: "triage memory", what: "Past issues, PRs and their outcomes, indexed. Assess and review search it before they decide.", kind: "search index" },
  prepare: step("prepare", "Snapshots the issue and its PRs, and finishes early when there is nothing to assess."),
  assess: step("assess", "Reads the item, searches triage memory, and decides whether to reproduce it, verify a linked PR, or settle it as it stands."),
  reproduce: step("reproduce", "Tries to reproduce the reported behavior on main."),
  verify: step("verify", "Runs a linked PR's tests before and after the change, with no credentials."),
  settle: step("settle", "Turns the evidence into an outcome, and asks for a review when the outcome needs one."),
  review: step("review", "A second model tries to refute the outcome, and checks it against triage memory."),
  deliver: step("deliver", "Posts the review and keeps the outcome. The only step that writes."),
  issues: { name: "open issues", n: piles.issues.length, unit: "open issues", what: "Triaged issues wait here for a fix, an answer, or their PR to land.", series: line("issues"), chart: "open issues", items: piles.issues },
  ready: { name: "ready PRs", n: piles.ready.length, unit: "PRs ready for review", what: "Library fixes that passed review go through the fix batch. The rest go straight to a maintainer.", series: line("ready"), chart: "PRs ready for review", items: piles.ready },
  desk: { name: "maintainer", n: queue.read ? owners.maintainer : null, unit: "waiting on a maintainer", what: queue.read ? `${count(true)} PRs and ${count(false)} issues. ${overWeek} have waited over a week.` : "The queue couldn't be read, so what waits on a maintainer isn't known right now.", series: line("wait"), chart: "median days a ready PR has been open", owner: "maintainer" },
  merged: { name: "merged", n: D.week.merged, unit: "merged this week", what: "Landed on main.", series: roll("merged"), chart: "merged, rolling 7 days" },
  closed: { name: "closed", n: D.week.closed - D.week.merged, unit: "closed this week, not merged", what: "Answered, duplicate or declined.", series: roll("closed"), chart: "all closed, rolling 7 days" },
  pad: { name: "releases", what: "Ships what merged, to PyPI and npm.", kind: "PyPI and npm" },
};
  // a step the plan gained since this page was written still gets a stop and a card
  for (const n of D.plan.nodes) parts[n.id] ??= step(n.id, "A step in the triage plan.");
  spots = findSpots(); working = findWorking();
  ciRed = ci().red.map((r) => r.workflow);

  // how the plan's latest runs went: from the jobs record, or the measured sample until there is one
  flow = state.jobs?.plan?.runs ? state.jobs.plan : seen.item;
  if (flow.steps) flow = { ...flow, reached: Object.fromEntries(flow.steps.map((s) => [s.id, s.n])), edges: Object.fromEntries(flow.edges.map((e) => [`${e.from}>${e.to}`, e.n])) };
  flow = { ...flow, again: seen.intake.afterFollowThrough / seen.intake.runs };
  for (const [id, n] of Object.entries(flow.reached)) if (parts[id]) parts[id].what += ` ${n} of ${flow.runs} ${state.jobs?.plan?.runs ? "recent runs" : "runs from Dec 18 to 20"} got here.`;
}
crew["follow-through"].what += ` ${Math.round((100 * seen.intake.afterFollowThrough) / seen.intake.runs)}% of intake runs from Nov 23 to Dec 20 started just after it ran.`;
