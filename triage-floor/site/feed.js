// Push feed for the triage floor, and its only data source. A GitHub Action in
// PrefectHQ/fastmcp writes each triage event and a snapshot of everything open
// as atproto records under fastmcp-triage.prefect.io; this page reads the snapshot once and
// then listens on Jetstream, so changes arrive within seconds and no viewer
// ever calls GitHub.

import { state } from "./data.js";

export const DID = "did:plc:p4mkz4tnb5fd5oulmwug2e4n";
export const PDS = "https://pds.prefect.io";
export const NSID = "io.prefect.triage.floor";
// the triage account can publish for several repos: keep only this one's records
export const REPO = "PrefectHQ/fastmcp";
const KEY = "prefecthq.fastmcp";
export const ours = (record) => record?.repo === REPO;
const JETSTREAMS = ["wss://jetstream2.us-west.bsky.network", "wss://jetstream1.us-west.bsky.network", "wss://jetstream2.us-east.bsky.network"];

export const xrpc = async (method, params) => {
  const res = await fetch(`${PDS}/xrpc/${method}?${new URLSearchParams(params)}`);
  if (!res.ok) throw new Error(`feed ${res.status}`);
  return res.json();
};

// a queue the page can't use counts as one it couldn't read, never as an empty one
const readQueue = (rec) => (ours(rec) && Array.isArray(rec.groups) && rec.groups.every((g) => Array.isArray(g?.items)) && Number.isFinite(Date.parse(rec.updatedAt)) ? rec : null);

const fromSnapshot = (rec) => {
  state.open = new Map(rec.open.map((x) => [x.n, {
    number: x.n, title: x.t, pr: x.pr, draft: x.draft, labels: x.labels || [],
    created: Date.parse(x.created), updated: Date.parse(x.updated), bot: x.bot, author: x.a || "", association: x.as || "",
    url: `https://github.com/PrefectHQ/fastmcp/${x.pr ? "pull" : "issues"}/${x.n}`,
  }]));
  state.week = rec.week;
  state.updatedAt = Date.parse(rec.updatedAt);
  state.loadedAt.open = Date.now();
  // what happened after the snapshot was taken is still true
  for (const e of state.events) if (e.at >= state.updatedAt) applyEvent(e);
};

// An event changes what is open as soon as it arrives; the next snapshot, about a
// minute later, fills in what an event doesn't carry (a new PR's draft flag).
function applyEvent(e) {
  if (e.num == null) return;
  if (e.kind === "closed" || e.kind === "merged") return void state.open.delete(e.num);
  let x = state.open.get(e.num);
  if (!x && (e.kind === "opened" || e.kind === "reopened")) {
    x = { number: e.num, title: e.title, pr: e.pr, draft: false, labels: [], created: e.at, updated: e.at, bot: e.kind === "opened" && !!e.bot, author: e.kind === "opened" ? e.actor : "", association: e.association, url: e.url };
    state.open.set(e.num, x);
  }
  if (!x) return;
  if ((e.kind === "labeled" || e.kind === "gated") && !x.labels.includes(e.label)) x.labels = [...x.labels, e.label];
  if (e.kind === "unlabeled" || e.kind === "ungated") x.labels = x.labels.filter((l) => l !== e.label);
  if (e.kind === "drafted") x.draft = true;
  if (e.kind === "updated") x.draft = false; // the feed's word for "ready for review"
}

// an excerpt is the start of a comment body: drop HTML comments and spare whitespace
const clean = (s) => String(s || "").replace(/<!--[\s\S]*?(-->|$)/g, " ").replace(/\s+/g, " ").trim();
export const fromEvent = (rkey, r) => ({
  id: rkey, at: Date.parse(r.createdAt), actor: r.actor, bot: r.bot, num: r.number ?? null,
  title: r.title || "", url: r.url, pr: r.pr, kind: r.kind, label: r.label,
  // newer records also say whose item it is, quote the comment, and give a review's state
  author: r.author || "", excerpt: clean(r.excerpt), state: r.state || "",
  // since fastmcp#6768: who opened it relative to the repo, why it closed, the issues a PR closes
  association: r.association || "", reason: r.reason || "", links: Array.isArray(r.links) ? r.links : [],
  reviewer: r.reviewer || "", assignee: r.assignee || "", workflow: r.workflow || "", conclusion: r.conclusion || "",
  additions: r.additions ?? null, deletions: r.deletions ?? null, files: r.files ?? null,
  // since fastmcp#6770: one "stage" event per item, naming the step that decided it
  stage: r.stage || "", decision: r.decision || "", outcome: r.outcome || "", destination: r.destination || "",
});

// one record per UTC day, rkey "prefecthq.fastmcp:YYYY-MM-DD"; the drill-ins read up to 120 of them
const upsertDay = (rec) => {
  const i = state.days.findIndex((d) => d.day === rec.day);
  if (i >= 0) state.days[i] = rec; else state.days = [...state.days, rec].sort((a, b) => a.day.localeCompare(b.day));
};
async function loadDays() {
  const out = [];
  let cursor;
  for (let i = 0; i < 2 && out.length < 120; i++) {
    const r = await xrpc("com.atproto.repo.listRecords", { repo: DID, collection: `${NSID}.day`, limit: "100", ...(cursor ? { cursor } : {}) });
    out.push(...r.records.map((x) => x.value).filter(ours));
    if (!r.cursor) break;
    cursor = r.cursor;
  }
  return out.filter((d) => /^\d{4}-\d{2}-\d{2}$/.test(d.day)).sort((a, b) => a.day.localeCompare(b.day)).slice(-120);
}

// Jetstream time (µs) just before the reads: the socket replays from here, so a
// record written between the reads and the socket opening, or during an outage
// on a quiet stream, still arrives
let readAt = 0;
const reads = () => (readAt = Date.now() * 1000, Promise.allSettled([
  xrpc("com.atproto.repo.getRecord", { repo: DID, collection: `${NSID}.snapshot`, rkey: KEY }),
  loadDays(),
  // the latest CI runs on main and triage flow runs: what's running right now
  xrpc("com.atproto.repo.listRecords", { repo: DID, collection: `${NSID}.ci`, limit: "40" }),
  xrpc("com.atproto.repo.listRecords", { repo: DID, collection: `${NSID}.run`, limit: "100" }),
  // which group each open item is stuck in and who acts next (written every 30 min)
  xrpc("com.atproto.repo.getRecord", { repo: DID, collection: `${NSID}.queue`, rkey: KEY }),
  // how each scheduled job's latest runs ended, and the items that keep failing at one plan step
  xrpc("com.atproto.repo.getRecord", { repo: DID, collection: `${NSID}.jobs`, rkey: KEY }),
]));
const byRkey = (list) => new Map(list.records.filter((r) => ours(r.value)).map((r) => [r.uri.split("/").pop(), r.value]));
// The first reads start when this module is evaluated, before world.js builds
// the scene, so the network overlaps that work instead of queueing behind it.
let pending = reads();

// Event rkeys are webhook delivery ids, so listRecords returns them in no useful
// order: one page is an arbitrary sample, never the latest. Finding the newest
// means reading them all, so the key space is split and read side by side.
const SPLITS = [..."fedcba987654321"].map((h) => `wh${h}`);
async function eventRange(from, to) {
  const out = [];
  let cursor = from;
  for (;;) {
    const r = await xrpc("com.atproto.repo.listRecords", { repo: DID, collection: `${NSID}.event`, limit: "100", ...(cursor ? { cursor } : {}) });
    for (const x of r.records) {
      const rkey = x.uri.split("/").pop();
      // a cursor is exclusive, so the key equal to the split belongs to this range
      if (to && rkey < to) return out;
      if (ours(x.value)) out.push(fromEvent(rkey, x.value));
    }
    if (!r.cursor || !r.records.length) return out;
    cursor = r.cursor;
  }
}
const inOrder = (lists) => [...new Map(lists.flat().map((e) => [e.id, e])).values()].filter((e) => Number.isFinite(e.at)).sort((a, b) => a.at - b.at);
let events = null;
// Every event record, oldest first, read once per page.
export const allEvents = () => (events ??= Promise.all([undefined, ...SPLITS].map((from, i) => eventRange(from, SPLITS[i])))
  .then(inOrder).catch((err) => { events = null; throw err; }));

// Load the snapshot; throws when it can't be read. Events follow from listen().
export async function loadFeed() {
  const [snap, history, ci, runs, queue, jobs] = await (pending || reads());
  pending = null;
  if (snap.status === "rejected") throw snap.reason;
  if (!ours(snap.value.value)) throw new Error("feed: snapshot is not for " + REPO);
  fromSnapshot(snap.value.value);
  if (history.status === "fulfilled") state.days = history.value;
  if (ci.status === "fulfilled") state.ci = byRkey(ci.value);
  if (runs.status === "fulfilled") state.runs = byRkey(runs.value);
  if (queue.status === "fulfilled") state.queue = readQueue(queue.value.value);
  if (jobs.status === "fulfilled" && ours(jobs.value.value)) state.jobs = jobs.value.value;
}

// Stay subscribed while the page is visible; Jetstream replays what we missed
// from the cursor (the last message, or the reads) when we come back.
// Records are only news while they are fresh. The ones Jetstream replays to catch
// this page up, after loading or an outage, change what it knows and move nothing.
const FRESH = 20e3;
export function listen({ onEvent, onSnapshot, onSignal = () => {}, onPlan = () => {}, onStatus = () => {} }) {
  let ws = null, cursor = readAt, tries = 0, idle = null, dayTimer = null, lastLive = Date.now(), skew = 0;
  (async () => {
    for (let wait = 5e3; ; wait = Math.min(60e3, wait * 2)) {
      try { state.events = inOrder([await allEvents(), state.events]); break; }
      catch (err) { console.warn("[feed]", err); await new Promise((go) => setTimeout(go, wait)); }
    }
    state.loadedAt.events = Date.now();
    for (const e of state.events) if (e.at >= state.updatedAt) applyEvent(e);
    onSnapshot();
  })();
  // Jetstream replays hours slowly and keeps only a day or two, so a page that
  // was asleep or cut off for long starts over instead of replaying
  const fresh = () => {
    const away = Date.now() - lastLive > 30 * 60e3;
    if (away && !document.hidden) location.reload();
    else if (!away && ws?.readyState === WebSocket.OPEN) lastLive = Date.now();
    return !away;
  };
  setInterval(fresh, 30e3);
  // the socket only brings the next queue, up to half an hour away, so one that couldn't be read is asked for again
  setInterval(async () => {
    if (state.queue || document.hidden) return;
    const r = await xrpc("com.atproto.repo.getRecord", { repo: DID, collection: `${NSID}.queue`, rkey: KEY }).catch(() => null);
    if (!state.queue && (state.queue = readQueue(r?.value))) onSnapshot();
  }, 60e3);
  const open = () => {
    if (ws || document.hidden) return;
    const host = JETSTREAMS[tries % JETSTREAMS.length];
    const q = new URLSearchParams({ wantedDids: DID });
    for (const c of ["snapshot", "event", "day", "ci", "run", "queue", "plan", "jobs"]) q.append("wantedCollections", `${NSID}.${c}`);
    q.set("cursor", String(cursor - 5e6));
    ws = new WebSocket(`${host}/subscribe?${q}`);
    ws.onopen = () => { tries = 0; state.feed = "live"; state.error = ""; onStatus(); };
    ws.onmessage = (m) => {
      let msg; try { msg = JSON.parse(m.data); } catch { return; }
      cursor = msg.time_us || cursor;
      // how late it is; one that seems to come from the future says the viewer's clock is slow
      const late = Date.now() - msg.time_us / 1000; skew = Math.min(skew, late);
      const isNews = (at) => late - skew < FRESH && msg.time_us / 1000 - Date.parse(at) < 2 * 6e4;
      const c = msg.commit;
      if (msg.kind !== "commit" || !c || c.operation === "delete" || !ours(c.record)) return;
      if (c.collection === `${NSID}.snapshot`) { fromSnapshot(c.record); onSnapshot(); }
      else if (c.collection === `${NSID}.queue`) { state.queue = readQueue(c.record) || state.queue; onSnapshot(); }
      else if (c.collection === `${NSID}.jobs`) { state.jobs = c.record; onSnapshot(); }
      else if (c.collection === `${NSID}.plan`) onPlan(c.record, c.rkey);
      // history is data for the drill-in charts; a backfill writes many at once
      else if (c.collection === `${NSID}.day`) { upsertDay(c.record); clearTimeout(dayTimer); dayTimer = setTimeout(onSnapshot, 800); }
      // a CI or flow run record is rewritten as the run moves along; keep the latest
      else if (c.collection === `${NSID}.ci` || c.collection === `${NSID}.run`) {
        const run = c.collection === `${NSID}.run`;
        (run ? state.runs : state.ci).set(c.rkey, c.record);
        onSignal(run ? c.record : null, isNews(c.record.at));
      }
      // only a newly created event counts; a redelivery rewrites the same record
      else if (c.collection === `${NSID}.event` && c.operation === "create" && !state.events.some((e) => e.id === c.rkey)) {
        const e = fromEvent(c.rkey, c.record);
        state.events = [...state.events, e];
        applyEvent(e);
        onEvent(e, isNews(c.record.createdAt));
      }
    };
    ws.onclose = () => {
      ws = null; tries++;
      if (!document.hidden) { state.feed = "reconnecting"; setTimeout(open, Math.min(30e3, 1e3 * 2 ** tries)); }
      onStatus();
    };
  };
  document.addEventListener("visibilitychange", () => {
    clearTimeout(idle);
    if (document.hidden) idle = setTimeout(() => ws?.close(), 60e3);
    else if (fresh()) open();
  });
  open();
}

