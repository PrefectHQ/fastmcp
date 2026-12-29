// Floor state, filled from the push feed (feed.js). The page never calls GitHub.

export const DAY = 864e5;
export const STALE_DAYS = 30;
export const GATE_LABEL = "missing-issue-link";

// Logins with push access to PrefectHQ/fastmcp (GitHub collaborators API,
// 2026-11-23); the page can't call GitHub, so this list is kept by hand. What
// they and bots open is maintainer work, not demand from contributors.
export const MAINTAINERS = new Set([
  "chrisguidry", "gaker", "jlowin", "strawgate", "mitchnielsen", "jimid27", "parkedwards", "jamiezieziula",
  "znicholasbrown", "zzstoatzz", "zhen0", "jakekaplan", "marvin-robot", "zangell44", "hh-sec",
]);
export const byMaintainer = (e) => !!e.bot || /\[bot\]$/.test(e.actor || "") || MAINTAINERS.has(e.actor);
// Who opened what over the 7 days up to `now`, from event records. Event
// records start later than the daily ones, so `from` can be later than 7 days
// ago; `partial` says so.
export function openedBy(events, now) {
  const from = Math.max(now - 7 * DAY, events[0]?.at ?? now);
  let contributors = 0, maintainers = 0;
  for (const e of events) if (e.kind === "opened" && e.at > from && e.at <= now) byMaintainer(e) ? maintainers++ : contributors++;
  return { contributors, maintainers, from, partial: from > now - 7 * DAY + 6e4 };
}
// events matching `pred` over the same 7-day window
export function weekCount(events, now, pred) {
  const from = Math.max(now - 7 * DAY, events[0]?.at ?? now);
  let n = 0;
  for (const e of events) if (e.at > from && e.at <= now && pred(e)) n++;
  return { n, from, partial: from > now - 7 * DAY + 6e4 };
}
export const sinceLabel = (o) => (o.partial ? ` since ${new Date(o.from).toLocaleDateString([], { month: "short", day: "numeric" })}` : "");

export const state = {
  open: new Map(),
  events: [],
  loadedAt: { open: 0, events: 0 },
  updatedAt: 0, // when the feed last wrote the snapshot
  error: "",
  week: null,   // opened, closed and merged in the last seven days
  days: [],     // daily history records (floor.day), oldest first
  ci: new Map(),   // CI runs on main (floor.ci), by rkey (zero-padded run id)
  runs: new Map(), // triage flow runs (floor.run), by rkey
  queue: null,     // where each open item is stuck and who acts next (floor.queue)
  jobs: null,      // scheduled jobs' latest runs and stuck items (floor.jobs)
  replayT: null, // while rewound, the moment being shown (ms); null when live
  feed: "",    // "live" when the push feed is serving
  listeners: new Set(),
};

// Where each open item sits on the floor right now.
export function snapshot() {
  const now = Date.now();
  const open = [...state.open.values()];
  const issues = open.filter((x) => !x.pr);
  const prs = open.filter((x) => x.pr);
  const gated = prs.filter((x) => x.labels.includes(GATE_LABEL));
  const bots = prs.filter((x) => x.bot && !gated.includes(x));
  const drafts = prs.filter((x) => x.draft && !gated.includes(x) && !bots.includes(x));
  const ready = prs.filter((x) => !gated.includes(x) && !bots.includes(x) && !drafts.includes(x));
  const stale = (x) => now - x.updated > STALE_DAYS * DAY;
  const week = state.week || { opened: 0, closed: 0, merged: 0 };
  return {
    now, open, issues, prs, gated, bots, drafts, ready, stale,
    staleCount: open.filter(stale).length,
    in7: week.opened,
    out7: week.closed,
    merged7: week.merged,
    readyWait: median(ready.map((x) => (now - x.created) / DAY)),
  };
}

const median = (xs) => {
  if (!xs.length) return 0;
  const s = xs.slice().sort((a, b) => a - b);
  return s[Math.floor(s.length / 2)];
};
