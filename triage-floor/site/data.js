// Floor state, filled from the push feed (feed.js). The page never calls GitHub.

export const DAY = 864e5;

// Logins with push access to PrefectHQ/fastmcp (GitHub collaborators API,
// 2026-11-23); the page can't call GitHub, so this list is kept by hand. What
// they and bots open is maintainer work, not demand from contributors.
const MAINTAINERS = new Set([
  "chrisguidry", "gaker", "jlowin", "strawgate", "mitchnielsen", "jimid27", "parkedwards", "jamiezieziula",
  "znicholasbrown", "zzstoatzz", "zhen0", "jakekaplan", "marvin-robot", "zangell44", "hh-sec",
]);
export const byMaintainer = (e) => !!e.bot || /\[bot\]$/.test(e.actor || "") || MAINTAINERS.has(e.actor);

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
  replayT: null,   // the moment the floor is showing while it replays (rewind.js)
  feed: "",    // "live" when the push feed is serving
};
