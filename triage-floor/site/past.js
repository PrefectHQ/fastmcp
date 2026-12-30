// The floor at a moment in the past, worked out from the same records it is drawn from now.
// From the first item-level event on, today's open items are stepped back through each event after the moment.
// Before that there are only daily totals, so the crates are placeholders in the right numbers.
import { state, DAY } from "./data.js";
import { allEvents } from "./feed.js";

export const dayKey = (t) => new Date(t).toISOString().slice(0, 10);
export const dayStart = (key) => Date.parse(`${key}T00:00:00Z`);
// the first index past t in a list sorted by time
export const after = (list, t, key = (x) => x.at) => { let lo = 0, hi = list.length; while (lo < hi) { const m = (lo + hi) >> 1; if (key(list[m]) <= t) lo = m + 1; else hi = m; } return lo; };

export const past = { events: [], start: Infinity };
let source = null, facts = new Map(), ends = new Map();
export const loadPast = async () => index(state.loadedAt.events ? state.events : await allEvents());
// every event, oldest first, with what each item looked like when it closed
function index(list) {
  if (list === source) return;
  source = list; past.events = [...list].sort((a, b) => a.at - b.at); past.start = past.events[0]?.at ?? Infinity;
  facts = new Map(); ends = new Map();
  for (const e of past.events) {
    if (e.num == null) continue;
    let x = facts.get(e.num); if (!x) facts.set(e.num, (x = { labels: [], created: 0, author: "", bot: false, draft: false }));
    if (e.kind === "opened") Object.assign(x, { created: e.at, author: e.actor, bot: !!e.bot });
    else if (e.kind === "labeled" || e.kind === "gated") x.labels = [...new Set([...x.labels, e.label])];
    else if (e.kind === "unlabeled" || e.kind === "ungated") x.labels = x.labels.filter((l) => l !== e.label);
    else if (e.kind === "drafted" || e.kind === "updated") x.draft = e.kind === "drafted";
    else if (e.kind === "closed" || e.kind === "merged") ends.set(e, { number: e.num, title: e.title, pr: !!e.pr, draft: x.draft, labels: x.labels, created: x.created, author: x.author || e.author, bot: x.bot });
  }
}

function openAt(T) {
  const open = new Map([...state.open].map(([n, x]) => [n, { ...x }]));
  for (let i = past.events.length - 1; i >= 0 && past.events[i].at > T; i--) {
    const e = past.events[i], x = open.get(e.num);
    if (e.kind === "opened" || e.kind === "reopened") open.delete(e.num);
    else if (ends.has(e)) open.set(e.num, { ...ends.get(e) });
    else if (!x) continue;
    else if (e.kind === "labeled" || e.kind === "gated") x.labels = x.labels.filter((l) => l !== e.label);
    else if (e.kind === "unlabeled" || e.kind === "ungated") x.labels = [...x.labels, e.label];
    else if (e.kind === "updated") x.draft = true; // it was marked ready then, so it was a draft before
    else if (e.kind === "drafted") x.draft = false;
  }
  return [...open.values()].sort((a, b) => a.created - b.created);
}

// a day without item-level events shows how it began, which is the record of the day before
function countsAt(T) {
  const D = dayKey(T), days = state.days, i = after(days, D, (d) => d.day), base = days[i - 1]?.day === D ? days[i - 2] || days[i - 1] : days[i - 1] || days[0];
  return base || {};
}
// placeholders are numbered below zero: they have a colour and a place, and no name
function placeholders(T) {
  const c = countsAt(T), out = [], like = { issues: (x) => !x.pr, ready: (x) => x.pr && !x.bot && !x.draft };
  for (const [key, more] of [["issues", {}], ["ready", { pr: true }], ["gated", { pr: true, gated: true }], ["drafts", { pr: true, draft: true }], ["bots", { pr: true, bot: true }]]) {
    // dressed from today's open items, so the colours stay plausible
    const looks = like[key] ? [...state.open.values()].filter(like[key]) : [];
    for (let k = 0; k < (c[key] || 0); k++) out.push({ number: -1 - out.length, title: "", pr: false, draft: false, bot: false, author: "", created: 0, labels: looks.length ? looks[k % looks.length].labels : [], ...more });
  }
  return out;
}

// the seven days up to T: whole earlier days, and that day's share so far
function weekAt(T) {
  const week = { opened: 0, closed: 0, merged: 0 };
  for (let k = 0; k < 7; k++) {
    const d = state.days.find((x) => x.day === dayKey(T - k * DAY)), part = k === 0 ? (T - dayStart(dayKey(T))) / DAY : 1;
    for (const f in week) week[f] += Math.round((d?.[f] || 0) * part);
  }
  return week;
}

const GATE = "missing-issue-link"; // GATE_LABEL in scripts/triage_floor_feed.py
// Which group each item was in. The queue record says when an item came to the section it is in now, and what left
// each group in its last day. Where neither reaches, the item goes by what it was, and its group says so.
const KINDS = {
  gated: { id: "gated", label: "PRs missing an issue link" }, drafts: { id: "drafts", label: "draft PRs" }, bots: { id: "bot-prs", label: "bot PRs" },
  ready: { id: "then-ready", like: "merge", label: "PRs ready for review", note: "the records don't say which section these were in" },
  issues: { id: "then-issues", like: "other", label: "issues", note: "the records don't say which section these were in" },
};
export const kindOf = (x) => (!x.pr ? "issues" : x.gated || x.labels.includes(GATE) ? "gated" : x.bot ? "bots" : x.draft ? "drafts" : "ready");
function groupsAt(T, open) {
  const known = new Set((state.queue?.sections || []).flatMap((s) => s.groups)), was = new Map(), named = new Map();
  for (const g of state.queue?.groups || []) { named.set(g.id, g.label); for (const i of g.items) if (Date.parse(i.since) <= T) was.set(i.n, { id: g.id, since: i.since }); }
  // the first one it left after the moment is the one it was in
  if (T >= sectionsKnownFrom()) for (const l of [...(state.queue?.left || [])].sort((a, b) => b.at.localeCompare(a.at))) if (Date.parse(l.at) > T && known.has(l.group)) was.set(l.n, { id: l.group, since: "" });
  const out = new Map(), put = (g, i) => { if (!out.has(g.id)) out.set(g.id, { action: "", ...g, items: [] }); out.get(g.id).items.push(i); };
  for (const x of open) {
    const w = was.get(x.number);
    if (w) put({ id: w.id, label: named.get(w.id) || w.id }, { n: x.number, since: w.since });
    else put(KINDS[kindOf(x)], { n: x.number, since: "" });
  }
  return [...out.values()];
}
// nothing before this says which section an item was in
export const sectionsKnownFrom = () => Math.min(...(state.queue?.left || []).map((l) => Date.parse(l.at)), Date.parse(state.queue?.updatedAt) || Infinity);

export function floorAt(T) {
  // what is open now already has the events that came in during the replay, so stepping back needs them too
  if (state.loadedAt.events) index(state.events);
  const open = T < past.start ? placeholders(T) : openAt(T), n = after(past.events, T);
  return { at: T, open, groups: groupsAt(T, open), days: state.days.filter((d) => d.day < dayKey(T)), events: past.events.slice(0, n), week: weekAt(T), like: KINDS, blank: T < past.start && !state.days.length };
}
