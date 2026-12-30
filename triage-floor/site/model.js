// What the floor knows, from the live records (feed.js), and the stops it draws.
// update() recomputes all of it; the exports are live bindings, so every module sees the new values.
//
// The sections, their names, what is in each and which jobs work there all come with the queue record,
// from .github/agentic/sections.toml. Nothing on this page types a section's name: code uses its id.
import { state } from "./data.js";
import { ci, running } from "./signals.js";
import { floorAt } from "./past.js";
export const DAY = 864e5;
export let D, NOW, items = [], byNumber = new Map(), piles, groups, groupOf, sections, sectionOf, jobs, parts, ciRed, spots = new Map(), working = new Set(), queue, health, pressure, receipts, heat, entry;
// colour by section id. a section this page hasn't met is grey
const TINT = { arriving: "#9fb2bf", checking: "#b79bf0", deciding: "#86aeff", writing: "#ee8a5c", asking: "#f5bd45", answering: "#74d19a", holding: "#93a1ad" };
export const tint = (id) => TINT[id] || "#93a1ad";
export const INK = { bug: "#ee6f3c", enhancement: "#2fb7a6", documentation: "#b08cf0", other: "#dcbf7c", none: "#f1e4cc", pr: "#5c93f0", draft: "#93b6ee", bot: "#8393a6" };
const has = (x, l) => x.labels.includes(l);
export const colorOf = (x) => x.bot ? INK.bot : x.pr ? (x.draft ? INK.draft : INK.pr) : has(x, "bug") ? INK.bug : has(x, "enhancement") || has(x, "feature") ? INK.enhancement : has(x, "documentation") ? INK.documentation : x.labels.length ? INK.other : INK.none;
// nothing to do on it until something else happens
export const quiet = (x) => (sectionOf.get(spots.get(x.n))?.acts === "follows" ? 1 : 0);
export const SHORT = { merge: "mergeable PRs", "own-prs": "maintainer PRs", "pr-clean": "passed review", "gate-assign": "need an assignee", "bot-prs": "bot PRs", other: "waiting for a verdict", "own-issues": "maintainer issues", "pr-inconclusive": "couldn't settle", "pr-answered": "author answered", drafts: "drafts", "pr-findings": "author to fix", assigned: "assigned", "has-pr": "close with their PR", "bot-issues": "kept by a bot", "not-assessed": "not assessed", waiting: "waiting on something else", "on-hold": "on hold", reproduced: "open to anyone", "pr-unreviewed": "not reviewed yet", gated: "missing an issue link" };
export const age = (t) => { if (!t) return ""; const ms = NOW - (typeof t === "number" ? t : Date.parse(t)); return ms < DAY ? `${Math.max(1, Math.round(ms / 36e5))}h` : `${Math.floor(ms / DAY)}d`; };
const roll = (k) => D.days.map((d, i) => ({ day: d.day, v: D.days.slice(Math.max(0, i - 6), i + 1).reduce((n, x) => n + (x[k] || 0), 0) })).slice(6);
// How far over goal: 0 at the goal or under it, 1 at three times the goal. The colour runs from amber to red along it.
const HOT = 3;
const over = (p) => (p && p.ratio > 1 ? Math.min(1, (p.ratio - 1) / (HOT - 1)) : 0);
const mix = (k) => { const to = (a, b) => Math.round(a + (b - a) * k); return `rgb(${to(245, 236)},${to(172, 74)},${to(50, 52)})`; };
export const hue = (p) => { return mix(over(p)); };
// The sections the queue record names. Until it can be read, the ones this page can draw, without a name or a count.
function readSections() {
  const known = state.queue?.sections;
  sections = (known || [...Object.keys(TINT), "watching"].map((id) => ({ id, name: "", what: "", acts: "", groups: id === "watching" ? [] : [""], jobs: [], problems: [] }))).map((s) => ({ jobs: [], ...s, yard: s.groups.length > 0 }));
  jobs = new Map(sections.flatMap((s) => s.jobs.map((j) => [j.id, { ...j, at: s.id }])));
}
// the section something wrong belongs to: the one its job works in, or the one that watches over the rest
export const homeOf = (on) => sections.find((s) => s.problems.includes(on) || s.jobs.some((j) => j.id === on || j.workflow === on)) || sections.find((s) => s.jobs.some((j) => j.id === "health")) || sections.at(-1);
export const waits = (i) => Math.max(0, NOW - Date.parse(i.since));
const isLate = (s, i) => s.limitHours > 0 && waits(i) > s.limitHours * 36e5;
function findHealth() {
  // the queue, the health check and the goals are only known for now
  if (state.replayT != null) {
    const prs = items.filter((x) => x.pr).length;
    queue = { read: !!state.queue?.sections, at: NOW, late: false }; health = receipts = null; pressure = { prs: { open: prs }, issues: { open: items.length - prs } };
    return;
  }
  const rec = state.queue, at = Date.parse(rec?.updatedAt), checked = Date.parse(rec?.health?.checkedAt);
  queue = { read: !!rec?.sections, at, late: !!rec && NOW - at > 1.5 * 36e5 };
  // a check that stopped says nothing about now, so what it found goes with it
  const overdue = NOW - checked > 3 * 36e5;
  health = Number.isFinite(checked) && Array.isArray(rec.health.problems) ? { at: checked, late: overdue, problems: overdue ? [] : rec.health.problems } : null;
  // how many items triage handled by its own rules, and which it didn't
  receipts = rec?.receipts?.items > 0 && Array.isArray(rec.receipts.checks) ? rec.receipts : null;
  const prs = items.filter((x) => x.pr).length, count = (key, open) => { const goal = rec?.pressure?.[key]?.goal; return { open, ...(goal > 0 && { goal, ratio: open / goal }) }; };
  pressure = { prs: count("prs", prs), issues: count("issues", items.length - prs) };
}
const QUIET = new Set(["botcomment", "pushed", "labeled", "unlabeled", "checks", "assigned", "unassigned", "stage"]);
const iso = (t) => new Date(t || 0).toISOString(), recent = (list) => list.filter((e) => !QUIET.has(e.kind)).slice(-25).reverse();
const item = (x) => ({ n: x.number, t: x.title, pr: !!x.pr, draft: !!x.draft, bot: !!x.bot, labels: x.labels, created: x.created ? iso(x.created) : "", a: x.author });
function read() {
  const then = state.replayT != null && floorAt(state.replayT);
  if (then) return { ...then, open: then.open.map(item), days: then.days.slice(-90), last: then.events.at(-1), events: recent(then.events) };
  return {
    at: state.updatedAt,
    open: [...state.open.values()].map(item),
    groups: (state.queue?.groups || []).map((g) => ({ ...g, items: g.items.filter((i) => state.open.has(i.n)) })), // closed since the queue was written
    days: state.days.slice(-90),
    events: recent(state.events),
    week: state.week || { opened: 0, merged: 0, closed: 0 },
  };
}
export function update() {
  D = read(); NOW = state.replayT ?? Date.now(); items = D.open; byNumber = new Map(items.map((x) => [x.n, x])); readSections(); findHealth();
  const yards = sections.filter((s) => s.yard), first = yards[0], at = (id) => yards.find((s) => s.groups.includes(id)) || first;
  groups = D.groups.filter((g) => g.items.length).map((g) => ({ ...g, at: at(g.like || g.id).id, items: [...g.items].sort((a, b) => a.since.localeCompare(b.since)) }));
  entry = first?.id;
  // what opened or reopened since the queue was written, twice an hour, waits in the first section
  const sorted = new Set(groups.flatMap((g) => g.items.map((i) => i.n))), back = new Map(state.events.filter((e) => e.kind === "reopened" && e.at > queue.at).map((e) => [e.num, iso(e.at)]));
  const fresh = items.filter((x) => !sorted.has(x.n) && (!queue.read || back.has(x.n) || Date.parse(x.created) > queue.at));
  if (fresh.length) groups.push({ id: "", label: "not sorted yet", action: "sorted twice an hour", at: first.id, items: fresh.map((x) => ({ n: x.n, since: back.get(x.n) || x.created })) });
  groupOf = new Map(groups.flatMap((g) => g.items.map((i) => [i.n, g])));
  piles = {}; heat = {}; parts = {};
  for (const s of sections) {
    const own = groups.filter((g) => g.at === s.id).flatMap((g) => g.items).sort((a, b) => a.since.localeCompare(b.since));
    s.n = own.length; s.late = state.replayT != null ? 0 : own.filter((i) => isLate(s, i)).length; s.oldest = own[0]?.since;
    if (s.yard) piles[s.id] = own.map((i) => byNumber.get(i.n));
    // a yard's edge turns amber once something in it is past the limit, and red as more of it is
    const share = Math.round((20 * s.late) / (s.n || 1)) / 20; if (s.late) heat[s.id] = { c: mix(share), k: 0.35 + 0.65 * share };
    parts[s.id] = { name: s.name, n: s.yard && queue.read ? s.n : null, unit: "here now", what: s.what, section: s };
  }
  sectionOf = new Map(sections.map((s) => [s.id, s]));
  parts.merged = { name: "merged", n: D.week.merged, unit: "merged this week", what: "Landed on main.", series: roll("merged"), chart: "merged, rolling 7 days" };
  parts.closed = { name: "closed", n: D.week.closed - D.week.merged, unit: "closed this week, not merged", what: "Answered, duplicate or declined.", series: roll("closed"), chart: "all closed, rolling 7 days" };
  parts.pad = { name: "releases", what: "Ships what merged, to PyPI and npm." };
  spots = new Map([...groupOf].map(([n, g]) => [n, g.at]));
  if (state.replayT != null) return void (working = new Set(), ciRed = []);
  // the buildings something is running in: one of the section's jobs, or CI on main
  const flows = running(), on = sections.filter((s) => s.jobs.some((j) => flows.has(j.flow))).map((s) => s.id);
  working = new Set([...on, ...(ci().running.length ? ["merged"] : [])]);
  ciRed = ci().red.map((r) => r.workflow);
}
