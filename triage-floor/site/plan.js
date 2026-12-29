// The shape of triage, read from the plan that runs it. Each issue is one run
// of a Prefect execution plan; fastmcp publishes that plan's nodes and edges as
// an io.prefect.triage.floor.plan record. The town and the map are laid out
// from it, so a node added, dropped or rewired upstream moves here by itself.

import { DID, NSID, REPO, xrpc } from "./feed.js";

const RKEY = "prefecthq.fastmcp.item";

// the plan as of 2026-12-18, for when the record can't be read
const FALLBACK = {"$type":"io.prefect.triage.floor.plan","repo":"PrefectHQ/fastmcp","flow":"fastmcp-triage-item","nodes":[{"id":"prepare","kind":"code"},{"id":"assess","kind":"agent","model":"gpt-6-luna"},{"id":"reproduce","kind":"agent","model":"gpt-6-luna"},{"id":"verify","kind":"code"},{"id":"settle","kind":"code"},{"id":"review","kind":"agent","model":"gpt-6.1-sol"},{"id":"deliver","kind":"code"}],"edges":[{"from":"assess","to":"reproduce"},{"from":"assess","to":"settle"},{"from":"assess","to":"verify"},{"from":"prepare","to":"assess"},{"from":"prepare","to":"reproduce"},{"from":"prepare","to":"settle"},{"from":"prepare","to":"verify"},{"from":"reproduce","to":"settle"},{"from":"review","to":"deliver"},{"from":"settle","to":"deliver"},{"from":"settle","to":"review"},{"from":"verify","to":"settle"}]};

// Nodes with their rank (the longest way in from a start), and which edges are
// direct: an edge is direct when no longer way round joins the same two nodes.
// Returns null for a record that isn't a drawable plan.
export function readPlan(rec) {
  if (rec?.repo !== REPO || typeof rec.flow !== "string" || !Array.isArray(rec.nodes) || !rec.nodes.length || !Array.isArray(rec.edges)) return null;
  const ids = new Set(rec.nodes.map((n) => n?.id));
  if (ids.size !== rec.nodes.length || [...ids].some((id) => typeof id !== "string" || !/^[a-z0-9][a-z0-9_-]{0,39}$/i.test(id))) return null;
  const edges = rec.edges.filter((e) => ids.has(e?.from) && ids.has(e?.to) && e.from !== e.to);
  const into = (id) => edges.filter((e) => e.to === id).map((e) => e.from), out = (id) => edges.filter((e) => e.from === id).map((e) => e.to);
  const rank = new Map();
  for (let left = [...ids]; left.length; ) {
    const ready = left.filter((id) => into(id).every((f) => rank.has(f)));
    if (!ready.length) return null; // a cycle
    const at = ready.map((id) => Math.max(-1, ...into(id).map((f) => rank.get(f))) + 1);
    ready.forEach((id, i) => rank.set(id, at[i]));
    left = left.filter((id) => !rank.has(id));
  }
  const reaches = (a, b) => a === b || out(a).some((n) => reaches(n, b));
  const nodes = rec.nodes.map((n) => ({ id: n.id, name: n.id.replace(/[_-]+/g, " "), agent: n.kind === "agent", model: n.model || "", rank: rank.get(n.id), from: into(n.id), to: out(n.id) }));
  const ranks = Array.from({ length: Math.max(...rank.values()) + 1 }, (_, r) => nodes.filter((n) => n.rank === r));
  return {
    flow: rec.flow, nodes, ranks,
    edges: edges.map((e) => ({ ...e, direct: !out(e.from).some((n) => n !== e.to && reaches(n, e.to)) })),
    starts: nodes.filter((n) => !n.from.length), ends: nodes.filter((n) => !n.to.length),
    shape: JSON.stringify([rec.flow, rec.nodes.map((n) => [n.id, n.kind, n.model || ""]), edges.map((e) => `${e.from}>${e.to}`).sort()]),
  };
}

async function load() {
  const late = new Promise((_, no) => setTimeout(() => no(new Error("timed out")), 2500));
  try {
    const plan = readPlan((await Promise.race([xrpc("com.atproto.repo.getRecord", { repo: DID, collection: `${NSID}.plan`, rkey: RKEY }), late])).value);
    if (plan) return { ...plan, live: true };
    console.warn("[plan] the record isn't a plan this page can draw; using the built-in copy");
  } catch (err) { console.info("[plan] using the built-in copy:", err.message); }
  return { ...readPlan(FALLBACK), live: false };
}
export const PLAN = await load();

// The longest way from one node to another, ends included; empty when there is none.
export function pathBetween(from, to, plan = PLAN) {
  const node = (id) => plan.nodes.find((n) => n.id === id);
  if (from === to) return [from];
  let best = [];
  for (const e of plan.edges) if (e.from === from && node(e.to).rank <= node(to).rank) {
    const rest = pathBetween(e.to, to, plan);
    if (rest.length && rest.length + 1 > best.length) best = [from, ...rest];
  }
  return best;
}

export const kindOf = (n) => (n.agent ? `agent${n.model ? ` · ${n.model}` : ""}` : "code");

// What a step does, for the ones this page knows. The shape never depends on
// this: a step with no line here still gets its station, kind and paths.
const DOES = {
  prepare: "Snapshots the issue and its PRs, and finishes the item early when there is nothing to assess.",
  assess: "Reads the item and decides whether to reproduce it, verify a linked PR, or settle it as it stands.",
  reproduce: "Tries to reproduce the reported behavior on main.",
  verify: "Runs a linked PR's tests before and after the change, with no credentials.",
  settle: "Turns the evidence into an outcome and asks for a review when the outcome needs one.",
  review: "A second model tries to refute the outcome before anyone acts on it.",
  deliver: "Posts the review and keeps the outcome. It is the only step that writes.",
};
export const doesOf = (n) => DOES[n.id] || (n.agent ? "An agent step of the item plan." : "A code step of the item plan.");

// Triage flows that run beside the item plan: no record describes them, so
// this list is kept by hand. Schedules are from fastmcp's .github/agentic.
export const ROUTINES = [
  { id: "follow-through", flow: "fastmcp-triage-follow-through", name: "follow-through", when: "hourly", does: "Restarts intake and reviews that were missed." },
  { id: "health", flow: "fastmcp-triage-health", name: "health", when: "hourly", does: "Reports any part of triage that stopped." },
  { id: "memory-sync", flow: "triage-memory-sync", name: "memory sync", when: "every 30 min", does: "Keeps the index of past issues and PRs current." },
  { id: "pr-review", flow: "fastmcp-pr-review", name: "PR review", when: "on ready PRs", does: "Reviews the latest commit of every ready PR." },
  { id: "fix-batch", flow: "fastmcp-fix-batch", name: "fix batch", when: "daily at 7am", does: "Judges the ready library fixes, proves each one, and runs them together for one yes." },
  { id: "digest", flow: "fastmcp-stack-digest", name: "digest", when: "daily at 8am", does: "Posts the fix batch and what else needs a maintainer, then checks in through the day." },
  { id: "backlog", flow: "fastmcp-stack-backlog", name: "backlog", when: "hourly", does: "Decides the oldest items nothing else is moving." },
];
export const INTAKE_FLOW = "fastmcp-triage-intake";
