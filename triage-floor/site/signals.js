// Live signals from outside GitHub's issue stream, read from the push feed:
// - CI runs on pushes to main (floor.ci, one record per workflow run)
// - Prefect flow runs of the triage stack (floor.run, one record per run)
// Nothing here is guessed from crates: a machine moves only while a real run
// is in its stage, and the press smokes only while CI is really running.

import { state } from "./data.js";
import { PLAN, ROUTINES, INTAKE_FLOW } from "./plan.js";

const HOUR = 36e5;

// Which station each flow outside the item plan works in: intake, and the
// routines that run beside it.
export const STATION_OF = { [INTAKE_FLOW]: "intake", ...Object.fromEntries(ROUTINES.map((r) => [r.flow, r.id])) };
export const WORKS = new Set(Object.values(STATION_OF));

// Prefect sends a heartbeat every minute while a run is going, so that is what a
// running record mostly says
const RUNNING = new Set(["running", "retrying", "heartbeat"]);
const BROKE = new Set(["failed", "crashed"]);
const time = (r) => Date.parse(r.at || r.createdAt || 0) || 0;

// A run that has missed five heartbeats died without saying so.
const live = (r, now) => RUNNING.has(r.state) && now - time(r) < 5 * 6e4;

// The items triage is working on right now: number -> its run.
export function triaging(now = Date.now()) {
  const out = new Map();
  for (const r of state.runs.values()) if ((r.flow === INTAKE_FLOW || r.flow === PLAN.flow) && live(r, now)) for (const n of r.numbers || []) out.set(n, r);
  return out;
}

// What each works station is doing now: running runs (with the issue/PR
// numbers they're on), and whether its latest finished run just broke.
export function works(now = Date.now()) {
  const out = {};
  for (const k of WORKS) out[k] = { running: [], broke: null };
  const runs = [...state.runs.values()].sort((a, b) => time(a) - time(b));
  for (const r of runs) {
    const k = STATION_OF[r.flow];
    if (!k) continue;
    if (live(r, now)) out[k].running.push(r);
    // a failure lights up for 15 minutes, unless a newer run has started since
    if (BROKE.has(r.state) && now - time(r) < 15 * 6e4) out[k].broke = r;
    else if (out[k].broke && time(r) > time(out[k].broke)) out[k].broke = null;
  }
  return out;
}

// Where each item is in the plan. A run record says which issue is in it, and
// the item's stage event says which step decided it, so until that event comes
// the run lights the whole plan (`running`) and no single step (`at`).
export function items(now = Date.now()) {
  const out = { running: [], at: Object.fromEntries(PLAN.nodes.map((n) => [n.id, []])), broke: null };
  const runs = [...state.runs.values()].filter((r) => r.flow === PLAN.flow).sort((a, b) => time(a) - time(b));
  for (const r of runs) {
    if (BROKE.has(r.state) && now - time(r) < 15 * 6e4) out.broke = r;
    else if (out.broke && time(r) > time(out.broke)) out.broke = null;
    if (!live(r, now)) continue;
    const began = Date.parse(r.startedAt || r.createdAt || r.at);
    for (const n of r.numbers || []) {
      out.running.push(n);
      const e = state.events.findLast((x) => x.kind === "stage" && x.num === n && x.at >= began);
      if (e && out.at[e.stage]) out.at[e.stage].push(n);
    }
  }
  return out;
}

const CI_RUNNING = new Set(["requested", "queued", "waiting", "pending", "in_progress"]);
const CI_RED = new Set(["failure", "timed_out", "startup_failure"]);

// CI on main: what's running now, and which workflows' latest finished run failed.
export function ci(now = Date.now()) {
  const latest = new Map(); // workflow -> newest finished run
  const running = [];
  // rkeys are zero-padded run ids, so string order is run order
  const runs = [...state.ci.entries()].sort((a, b) => a[0].localeCompare(b[0])).map(([, r]) => r);
  for (const r of runs) {
    if (CI_RUNNING.has(r.status)) { if (now - time(r) < 3 * HOUR) running.push(r); }
    else if (r.status === "completed" && r.conclusion !== "cancelled" && r.conclusion !== "skipped") latest.set(r.workflow, r);
  }
  const red = [...latest.values()].filter((r) => CI_RED.has(r.conclusion));
  return { known: latest.size > 0 || running.length > 0, running, red };
}
