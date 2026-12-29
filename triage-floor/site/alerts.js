// What is wrong with triage right now, worked out from the same records the floor is drawn from. Each one shows at the section it belongs to.
// red: something is broken. amber: something was missed, or needs correcting. How much is open is not an alert: the header and the yards show it.
import { state } from "./data.js";
import { INTAKE_FLOW } from "./plan.js";
import { parts, jobs, homeOf, spots, byNumber, ciRed, age, queue, health, pressure } from "./model.js";
export let alerts = [];
export const alertsAt = (at) => alerts.filter((a) => a.at === at);
export const jobName = (id) => String(id).replace(/\.ya?ml$/, "").replace(/-/g, " ");
export const nameOf = (a) => (a.on ? jobName(a.on) : parts[a.at]?.name);
export const jobOf = (id) => state.jobs?.jobs?.find((j) => j.id === id);
// the jobs record is rewritten every half hour; an old one says nothing about now
export const jobsFresh = () => !!state.jobs && Date.now() - Date.parse(state.jobs.updatedAt) < 3 * 36e5;
const BROKE = new Set(["failed", "crashed"]), times = (n) => (n === 2 ? "twice" : `${n} times`);
const every = (m) => (m >= 1440 ? "day" : m >= 60 ? "hour" : `${m} minutes`);
// what the health check reports, in words. first the ones about a job or a file
const ABOUT = {
  "job-late": ["red", "stopped running", "It hasn't finished a run in the time it should have."],
  "runs-bad": ["red", "has failed runs", "Some of its latest runs failed or were cut short."],
  "actions-blocked": ["red", "can't start", "This GitHub Action fails before it starts, so it isn't running at all."],
  "actions-failed": ["red", "is failing", "This GitHub Action's latest runs failed."],
  "actions-unreadable": ["amber", "couldn't be checked", "The health check couldn't read this GitHub Action's runs."],
  "schedule-late": ["red", "missed its schedule", "This GitHub Action's scheduled run hasn't started in the time it should have."],
  setting: ["amber", "needs correcting", "Triage can't use this setting as it's written."],
};
// the ones about items show at the section the items are in: what to say of one or several, and why
const DROPPED = {
  "issue-untracked": ["issue never picked up", "issues never picked up", "Triage has no record of having seen them."],
  "handoff-missing": ["issue with no next step", "issues with no next step", "Triage finished with them and didn't say who acts next."],
  "handoff-broken": ["write-up to redo", "write-ups to redo", "The reviewer said triage's write-up is wrong, and it hasn't been redone."],
  "ci-unapproved": ["PR whose CI isn't approved", "PRs whose CI isn't approved", "Their checks are waiting for an approval that should be automatic."],
  "pr-unreviewed": ["PR without a review", "PRs without a review", "The latest commit has had no triage review."],
  "pr-held": ["PR held back from review", "PRs held back from review", "Something in the PR reads as a hold, so the reviewer skips it."],
};

export function findAlerts() {
  const found = [], add = (on, level, title, why) => found.push({ at: homeOf(on)?.id, on, level, title, why, ns: [] });
  if (jobsFresh()) {
    const at = Date.parse(state.jobs.updatedAt);
    for (const j of state.jobs.jobs) {
      if (j.failed >= 2) add(j.id, "red", `failed ${times(j.failed)} in a row`, `It started failing ${age(j.failingSince)} ago and hasn't finished a run since.`);
      // late once two of its runs should have happened and neither did
      if (j.every && at - Date.parse(j.lastAt) > 2 * j.every * 6e4) add(j.id, "red", "stopped running", `It last ran ${age(j.lastAt)} ago, and it should run every ${every(j.every)}.`);
    }
    for (const s of state.jobs.stuck) if (spots.has(s.n)) found.push({ at: spots.get(s.n), level: "red", title: `#${s.n} failed ${times(s.times)} at ${jobName(s.at)}`, why: `Last tried ${age(s.lastAt)} ago.`, ns: [s.n] });
  }
  // intake's runs come one by one instead of in the jobs record
  const intake = [...jobs.values()].find((j) => j.flow === INTAKE_FLOW);
  const ended = [...state.runs.values()].filter((r) => r.flow === INTAKE_FLOW && !/running|heartbeat|pending|retry|scheduled|late/.test(r.state)).sort((a, b) => Date.parse(b.at) - Date.parse(a.at)), ok = ended.findIndex((r) => !BROKE.has(r.state)), bad = ok < 0 ? ended.length : ok;
  if (intake && bad >= 2) add(intake.id, "red", `failed ${times(bad)} in a row`, `The latest was ${age(ended[0].at)} ago.`);
  if (ciRed.length) found.push({ at: "merged", level: "red", title: "CI is red on main", why: `${ciRed.join(", ")} failed on its latest run.`, ns: [] });
  const dropped = new Map(), known = new Set(found.map((a) => a.on));
  for (const p of health?.problems || []) {
    if (p?.n != null) { const at = spots.get(+p.n), k = `${p.kind}:${at}`; if (at) dropped.set(k, { kind: p.kind, at, ns: [...(dropped.get(k)?.ns || []), +p.n] }); continue; }
    // the jobs record already said this job is broken, and in more detail
    if (!p?.on || (/^(job-late|runs-bad)$/.test(p.kind) && known.has(p.on))) continue;
    const [level, title, why] = ABOUT[p.kind] || ["amber", "needs a look", "The health check reported it."];
    add(p.on, level, title, why);
  }
  for (const { kind, at, ns } of dropped.values()) {
    const [one, many, why] = DROPPED[kind] || ["item needs a look", "items need a look", "The health check reported them."];
    found.push({ at, level: "amber", title: `${ns.length} ${ns.length === 1 ? one : many}`, why, ns });
  }
  alerts = found.sort((a, b) => (a.level === "red" ? 0 : 1) - (b.level === "red" ? 0 : 1));
}
// How triage itself is doing, in a few words. "nothing unusual" is only for when every count is known, recent and fine.
export function verdict() {
  if (alerts.length) return { level: alerts[0].level, says: `${alerts.length} need${alerts.length === 1 ? "s" : ""} a look` };
  if (health?.late) return { level: "unknown", says: `no health check for ${age(health.at)}` };
  if (!jobsFresh()) return { level: "unknown", says: "no job status" };
  if (!health || queue.late) return { level: "", says: "jobs are running" };
  return { level: "", says: Object.values(pressure).every((p) => p.ratio <= 1) ? "nothing unusual" : "triage is healthy", calm: Object.values(pressure).every((p) => p.ratio <= 1) };
}
