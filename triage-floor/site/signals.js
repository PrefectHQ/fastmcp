// Live signals from outside GitHub's issue stream, read from the push feed:
// - CI runs on pushes to main (floor.ci, one record per workflow run)
// - Prefect flow runs of the triage stack (floor.run, one record per run)
// Nothing here is guessed from crates: a machine moves only while a real run
// is in its stage, and the press smokes only while CI is really running.

import { state } from "./data.js";

const HOUR = 36e5;

// the flow that takes in each new issue and PR
export const INTAKE_FLOW = "fastmcp-triage-intake";

// Prefect sends a heartbeat every minute while a run is going, so that is what a
// running record mostly says
const RUNNING = new Set(["running", "retrying", "heartbeat"]);
const time = (r) => Date.parse(r.at || r.createdAt || 0) || 0;

// A run that has missed five heartbeats died without saying so.
const live = (r, now) => RUNNING.has(r.state) && now - time(r) < 5 * 6e4;

// The flows with a run going right now.
export const running = (now = Date.now()) => new Set([...state.runs.values()].filter((r) => live(r, now)).map((r) => r.flow));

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
