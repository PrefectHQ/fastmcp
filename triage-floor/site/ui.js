// The words around the floor, in lists and cards. Nothing here covers it: the pane takes its own space and the canvas gets smaller.
import { D, NOW, INK, tint, byNumber, colorOf, parts, sections, sectionOf, jobs, groups, groupOf, SHORT, waits, age, ciRed, queue, health, pressure, receipts, hue } from "./model.js";
import { state } from "./data.js";
import { fmt } from "./rewind.js";
import { INTAKE_FLOW } from "./signals.js";
import { alerts, alertsAt, nameOf, jobName, jobOf, jobsFresh, verdict } from "./alerts.js";
const $ = (id) => document.getElementById(id), esc = (s) => String(s).replace(/[&<>"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" })[c]);
const gh = (x) => `https://github.com/PrefectHQ/fastmcp/${x.pr ? "pull" : "issues"}/${x.n}`;
const row = (x, since, more) => `<a class="row${more ? " asks" : ""}" target="_blank" rel="noopener" href="${gh(x)}"><u style="--c:${colorOf(x)}"></u><span>${esc(x.t)} <small>#${x.n}</small></span><em>${age(since || x.created)}</em></a>`;
const go = (kind, id, name) => `<button data-go="${kind}:${esc(id)}">${esc(name)}</button>`;
function chart(p) {
  if (!p.series) return ""; const v = p.series.map((s) => s.v), hi = Math.max(...v, 1), n = v.length, s = [...v].sort((a, b) => a - b), lo = s[Math.floor(n * 0.1)], up = s[Math.floor(n * 0.9)], y = (q) => 70 - (q / hi) * 62, pts = v.map((q, i) => `${((i / (n - 1)) * 340).toFixed(1)},${y(q).toFixed(1)}`);
  return `<figure class="chart"><svg viewBox="0 0 340 74" preserveAspectRatio="none" role="img" aria-label="${esc(p.chart)}, now ${v.at(-1)}, usual range ${lo} to ${up}"><rect x="0" width="340" y="${y(up)}" height="${Math.max(1, y(lo) - y(up))}" fill="var(--line)"/><polyline points="${pts.join(" ")}" fill="none" stroke="var(--bright)" stroke-width="2" vector-effect="non-scaling-stroke"/></svg><figcaption><span>${esc(p.chart)}, ${n} days</span><span>usually ${lo}–${up}</span></figcaption></figure>`;
}
const warn = (list) => list.map((a) => `<div class="alert ${a.level}"><b>${a.on ? `${esc(nameOf(a))} ` : ""}${esc(a.title)}</b><p>${esc(a.why)}</p>${a.ns.map((n) => byNumber.get(n)).filter(Boolean).slice(0, 8).map((x) => `<a target="_blank" rel="noopener" href="${gh(x)}">open #${x.n} on GitHub</a>`).join("")}${a.ns.length > 8 ? `<p>and ${a.ns.length - 8} more</p>` : ""}</div>`).join("");
const lastRun = (id) => { const j = jobsFresh() && jobOf(id); return j ? `<p class="kind">last run ${esc(j.lastState)}, ${age(j.lastAt)} ago</p>` : ""; };
const WORD = { prs: ["PR", "PRs"], issues: ["issue", "issues"] }, many = (k, n) => WORD[k][n === 1 ? 0 : 1];
const times = (r) => (r >= 1.95 ? `${r >= 9.95 ? Math.round(r) : r.toFixed(1).replace(".0", "")} times the goal` : r > 1 ? "over the goal" : r === 1 ? "at the goal" : "under the goal");
const NO_QUEUE = "<p>The queue couldn't be read, so who acts next isn't known right now. This page asks for it again every minute.</p>";
const replaying = () => state.replayT != null, NOT_THEN = "<p>This is only known for now. Go back to live to see it.</p>";
// before item-level history there are totals and no names
const named = (g) => g.items.filter((i) => i.n > 0), TOTALS = "<p class=\"kind\">The records from then only hold daily totals.</p>";
// what is old or missing, said once under the counts
const missing = () => [!queue.read && "couldn't read the queue", queue.late && `the queue is ${age(queue.at)} old`, health?.late && `the last health check was ${age(health.at)} ago`].filter(Boolean);
const body = {
  alerts() {
    if (replaying()) return ["needs a look", NOT_THEN];
    const v = verdict(), over = Object.entries(pressure).filter(([, p]) => p.ratio > 1);
    return [alerts.length ? "needs a look" : v.says, `${alerts.map((a) => `<button class="row full" data-go="${a.on && jobs.has(a.on) ? `job:${esc(a.on)}` : `part:${esc(a.at)}`}"><i class="bang ${a.level}">!</i><span><b>${esc(nameOf(a))}</b> ${esc(a.title)} <small>${esc(a.why)}</small></span><em></em></button>`).join("")}${v.calm ? "<p>Open issues and PRs are at or under goal, every job ran on time, and the health check found nothing.</p>" : ""}${!alerts.length && jobsFresh() && !v.calm ? `<p>No scheduled job is failing${health && !health.late ? ", and the health check found nothing" : ""}.</p>` : ""}${over.length ? `<h3>over goal</h3>${over.map(([k, p]) => `<button class="row" data-go="pressure:${k}"><u style="--c:${hue(p)}"></u><span>${p.open} ${many(k, p.open)}, goal ${p.goal} <small>${times(p.ratio)}</small></span><em></em></button>`).join("")}` : ""}${missing().map((m) => `<p class="kind">${esc(m)}</p>`).join("")}${jobsFresh() ? "" : "<p class=\"kind\">How the scheduled jobs are doing isn't in the feed right now.</p>"}${health ? `<p class="kind">health checked ${age(health.at)} ago</p>` : ""}`];
  },
  // the steps triage has to follow on every item, and the items where it didn't
  receipts() {
    if (replaying()) return ["by the rules", NOT_THEN];
    if (!receipts) return ["by the rules", NO_QUEUE];
    const { items: all, passing, checks } = receipts, link = (n) => (byNumber.has(n) ? row(byNumber.get(n)) : `<a class="row" target="_blank" rel="noopener" href="https://github.com/PrefectHQ/fastmcp/issues/${+n}"><u style="--c:#5f7482"></u><span>#${+n} <small>closed today</small></span><em></em></a>`);
    return ["by the rules", `<p class="num">${passing}<small>of ${all} pass every check</small></p>${gauge({ open: passing, goal: all, ratio: 0 })}<p>Every open item, and what triage closed today, checked each half hour. This shows whether triage followed its steps, not whether a decision was wise.</p>${checks.map((c) => (c.failing.length ? `<details data-group="check-${esc(c.id)}"><summary class="row" style="display:flex">${esc(c.label)} <small>${c.failing.length} fail</small></summary>${c.failing.map(link).join("")}</details>` : `<p class="row">${esc(c.label)} <small>all pass</small></p>`)).join("")}`];
  },
  // one count against its goal, and which groups it is made of
  pressure(k) {
    const p = pressure[k], list = groups.map((g) => ({ g, n: g.items.filter((i) => !!byNumber.get(i.n)?.pr === (k === "prs")).length })).filter((x) => x.n).sort((a, b) => b.n - a.n), left = p.open - list.reduce((n, x) => n + x.n, 0);
    const series = D.days.map((d) => ({ day: d.day, v: (k === "issues" ? ["issues"] : ["ready", "drafts", "bots", "gated"]).reduce((n, key) => n + (d[key] ?? 0), 0) }));
    return [`open ${WORD[k][1]}`, `<p class="num" >${p.open}<small>${p.goal ? `goal ${p.goal}, ${times(p.ratio)}` : replaying() ? "then" : "the goal isn't in the feed right now"}</small></p>${gauge(p)}${chart({ series, chart: `open ${WORD[k][1]}` })}<h3>where they are</h3>${queue.read ? list.map(({ g, n }) => `<button class="row" data-go="group:${esc(g.id)}"><u style="--c:${tint(g.at)}"></u><span>${n} ${esc(SHORT[g.id] || g.label)} <small>${esc(sectionOf.get(g.at).name)}</small></span><em></em></button>`).join("") + (left > 0 ? `<p class="kind">${left} more this floor leaves out</p>` : "") : NO_QUEUE}`];
  },
  group(id) {
    const g = groups.find((x) => x.id === id), typical = g.items.filter((i) => i.since).map(waits).sort((a, b) => a - b)[Math.floor(g.items.length / 2)];
    return [`${g.items.length} ${SHORT[g.id] || g.label}`, `<p>${esc(g.label)}</p>${g.action ? `<p><b>next:</b> ${esc(g.action)}</p>` : ""}${g.note ? `<p class="kind">${esc(g.note)}</p>` : ""}${typical >= 0 ? `<p class="kind">half of these have waited ${age(NOW - typical)} or more</p><h3>longest wait first</h3>` : ""}${named(g).map(asked).join("") || TOTALS}`];
  },
  job(id) { const j = jobs.get(id); return [jobName(id), `${warn(alerts.filter((a) => a.on === id))}<p>${esc(j.does)}</p><h3>when it runs</h3><p>${esc(j.starts)}</p>${lastRun(id)}<h3>where it works</h3><div class="chips">${go("part", j.at, sectionOf.get(j.at).name)}</div>`]; },
  part(id) {
    const p = parts[id], s = p.section, own = groups.filter((g) => g.at === id);
    return [p.name, `${warn(alertsAt(id))}${p.n != null ? `<p class="num">${p.n}<small>${esc(replaying() ? p.unit.replace("now", "then").replace("this week", "in the week before") : p.unit)}</small></p>` : ""}${s?.yard && queue.read && !replaying() ? flow(s) : ""}<p>${esc(p.what)}</p>${chart(p)}${own.map(group).join("")}${s?.yard && !queue.read ? NO_QUEUE : ""}${s?.jobs.length ? `<h3>jobs that work here</h3>${s.jobs.map(jobRow).join("")}` : ""}`];
  },
  item(n) { const x = byNumber.get(+n), g = groupOf.get(+n); return [`#${n}`, `<p>${esc(x.t)}</p><p class="kind">${x.pr ? "PR" : "issue"} by ${esc(x.a)}, ${x.created ? `opened ${age(x.created)} ago` : "opened before these records began"}${x.labels.length ? ` · ${esc(x.labels.join(", "))}` : ""}</p>${g ? `${g.action ? `<h3>next: ${esc(g.action)}</h3>` : ""}<p class="kind">${esc(g.label)}</p>${slot(g.items.find((i) => i.n === +n), " whole")}` : ""}<div class="links"><a href="${gh(x)}" target="_blank" rel="noopener">open on GitHub</a></div>`]; },
  waiting() { return ["everything open", !queue.read ? NO_QUEUE : sections.filter((s) => s.n).map((s) => `${head(s, s.n)}<p class="what">${esc(s.what)}</p>${groups.filter((g) => g.at === s.id).map((g) => `<button class="row two" data-go="group:${esc(g.id)}"><b>${g.items.length}</b><span>${esc(SHORT[g.id] || g.label)} <small>${esc(g.action || g.note || "")}</small></span><em>${age(g.items[0].since)}</em></button>`).join("")}`).join("")]; },
  latest() { return ["latest", D.events.map((e) => `<a class="row" target="_blank" rel="noopener" href="${esc(/^https:\/\/github\.com\//.test(e.url) ? e.url : "https://github.com/PrefectHQ/fastmcp")}"><u style="--c:${byNumber.has(e.num) ? colorOf(byNumber.get(e.num)) : "#5f7482"}"></u><span><b>${esc(e.actor || "someone")}</b> ${esc(e.kind === "comment" ? "commented on" : e.kind)} ${e.num ? `#${e.num}` : ""} <small>${esc(e.title)}</small></span><em data-at="${e.at}">${age(e.at)}</em></a>`).join("") || `<p>${state.loadedAt.events ? (replaying() ? "nothing recorded by then" : "nothing yet") : "reading the events"}</p>`]; },
  jobs() { return ["jobs", sections.filter((s) => s.jobs.length).map((s) => `${head(s)}${s.jobs.map(jobRow).join("")}`).join("") || NO_QUEUE]; },
  key() { const L = [["bug", INK.bug], ["enhancement", INK.enhancement], ["documentation", INK.documentation], ["other label", INK.other], ["unlabeled", INK.none], ["PR", INK.pr], ["draft PR", INK.draft], ["bot PR", INK.bot]]; return ["key", `<div class="legend">${L.map(([w, c]) => `<div><u style="--c:${c}"></u>${w}</div>`).join("")}</div><p style="margin-top:12px">A grayed crate needs nothing until something else happens: its PR lands, a dependency ships, or a maintainer lifts a hold.</p><p><i class="bang red" style="display:inline-grid">!</i> is broken: a job keeps failing or stopped running, one item keeps failing at the same step, or CI is red. <i class="bang amber" style="display:inline-grid">!</i> is something triage missed, or a setting to correct.</p><p>A yard's edge turns amber once something in it has waited past that section's limit, and red as more of it has.</p><p>The belts run slowly while this page is connected to the records, and at a crate's speed when one is riding them. They stop if the connection drops. Nothing else moves on its own. A crate rides when its issue or PR just changed places. It hops when someone comments, labels, pushes or reviews. A building's machine turns while one of its jobs is running. While history plays, crates ride and hop for what happened then.</p><h3>every stop</h3><div class="chips">${Object.entries(parts).filter(([, p]) => p.name).map(([k, p]) => go("part", k, p.name)).join("")}</div><div class="links"><a href="https://github.com/PrefectHQ/fastmcp/actions" target="_blank" rel="noopener">CI on GitHub</a></div><p class="kind">build ${esc($("build").textContent)}</p>`]; },
};
// a section's name over its part of a list, in its color, and a way to its card
const head = (s, n) => `<h3 class="band" style="--c:${tint(s.id)}"><button data-go="part:${esc(s.id)}">${esc(s.name)}${n == null ? "" : `<b>${n}</b>`}</button></h3>`;
// what came and went today, and what is past the limit
const flow = (s) => `<p class="kind">${s.cameToday} came and ${s.leftToday} left in the last day${s.n ? `, the oldest has waited ${age(s.oldest)}` : ""}</p>${s.limitHours ? `<p class="kind${s.late ? " late" : ""}">${s.late ? `${s.late} past the limit of ${span(s.limitHours)}` : `none past the limit of ${span(s.limitHours)}`}</p>` : ""}`;
const span = (h) => (h >= 48 ? `${Math.round(h / 24)} days` : `${h} hours`);
const jobRow = (j) => { const bad = alerts.find((a) => a.on === j.id); return `<button class="row two${bad ? "" : " bare"}" data-go="job:${esc(j.id)}">${bad ? `<i class="bang ${bad.level}">!</i>` : ""}<span>${esc(jobName(j.id))} <small>${esc(j.starts.split(/(?<=\.) /)[0])}</small></span><em></em></button>`; };
const asked = (i) => { const s = slot(i); return row(byNumber.get(i.n), i.since, s) + s; };
const group = (g) => `<h3>${g.items.length} ${esc(SHORT[g.id] || g.label)} <span>${esc(g.action || g.note || "")}</span></h3>${named(g).slice(0, 5).map(asked).join("") || TOTALS}${named(g).length > 5 ? `<details data-group="${esc(g.id)}"><summary class="row" style="display:flex">${named(g).length - 5} more</summary>${named(g).slice(5).map(asked).join("")}</details>` : ""}`;
// What an item needs quotes strangers' reports, so it only ever enters the page as text, and #123 as a link built here.
const words = new Map();
const slot = (i, whole = "") => { if (typeof i.needs !== "string" || !i.needs.trim()) return ""; words.set(+i.n, i.needs.trim()); return `<div class="needs${whole}" data-needs="${+i.n}"></div>`; };
const wide = new Set(); // the ones someone opened to read in full, while this card is up
const fits = (p) => p.scrollHeight <= p.clientHeight + 1, clamped = new ResizeObserver((list) => { for (const { target: p } of list) if (p.clientHeight && !p.parentElement.matches(".wide")) p.nextElementSibling.hidden = fits(p); });
function fillNeeds(pane) {
  clamped.disconnect();
  for (const el of pane.querySelectorAll("[data-needs]")) {
    const n = +el.dataset.needs, p = document.createElement("p");
    for (const [k, bit] of words.get(n).split(/(?<![\w/&#])#(\d{1,7})\b/).entries()) {
      if (k % 2 === 0) { p.append(bit); continue; }
      const a = document.createElement("a"); a.href = `https://github.com/PrefectHQ/fastmcp/issues/${bit}`; a.target = "_blank"; a.rel = "noopener"; a.textContent = `#${bit}`; p.append(a);
    }
    el.append(p); if (el.matches(".whole")) continue;
    const b = document.createElement("button"), set = (on) => { el.classList.toggle("wide", on); b.textContent = on ? "less" : "more"; b.setAttribute("aria-expanded", on); b.setAttribute("aria-label", `${on ? "less" : "more"} on #${n}`); };
    set(wide.has(n)); el.append(b); b.hidden = !wide.has(n) && fits(p); clamped.observe(p);
    b.onclick = () => { const on = !wide.has(n); on ? wide.add(n) : wide.delete(n); set(on); };
    // a link past the third line can still take focus
    p.addEventListener("focusin", (e) => { if (!wide.has(n) && e.target.offsetTop >= p.offsetTop + p.clientHeight) wide.add(n), set(true), b.hidden = false; });
  }
}
// how much is open, with a mark at the goal. over goal, the bar runs past the mark
function gauge(p) { if (!p.goal) return ""; const most = Math.max(p.open, p.goal); return `<i class="gauge" style="--v:${(100 * p.open) / most}%;--g:${(100 * p.goal) / most}%;--c:${p.ratio > 1 ? hue(p) : "var(--good)"}"></i>`; }
export function paint() {
  const mine = sections.filter((s) => s.acts === "maintainer"), n = mine.reduce((t, s) => t + s.n, 0), v = verdict(), gone = missing(), late = sections.filter((s) => s.late).sort((a, b) => b.late - a.late);
  $("head").innerHTML = queue.read && mine.length ? `<button data-go="part:${esc(mine[0].id)}"><b>${n}</b> waiting on a maintainer</button>` : `<button data-go="waiting:">fastmcp triage floor</button>`;
  const at = new Date(D.at), old = NOW - D.at > 1.5 * 36e5;
  if (replaying()) $("head").innerHTML = `<button data-go="waiting:">${D.blank ? "no records from then" : `<b>${D.open.length}</b> open then`}</button>`;
  $("flags").innerHTML = replaying() ? "replaying" : alerts.length ? `<i class="bang ${v.level}">!</i>${v.says}` : v.says; $("flags").className = replaying() ? "amber" : v.level;
  $("pressure").innerHTML = D.blank ? "" : Object.entries(pressure).map(([k, p]) => `<button data-go="pressure:${k}" class="${p.ratio > 1 ? "over" : ""}" style="--c:${hue(p)}" aria-label="${p.open} ${many(k, p.open)} open${p.goal ? `, goal ${p.goal}, ${times(p.ratio)}` : ""}"><span><b>${p.open}</b> ${many(k, p.open)}${p.goal ? `, goal ${p.goal}` : " open"}</span>${gauge(p)}</button>`).join("") + (receipts ? `<button data-go="receipts:" class="rules"><span><b>${receipts.passing}</b> of ${receipts.items} by the rules</span>${gauge({ open: receipts.passing, goal: receipts.items, ratio: 0 })}</button>` : "");
  $("late").innerHTML = late.length ? `<span>past the limit</span>${late.map((s) => `<button data-go="part:${esc(s.id)}" aria-label="${s.late} of ${s.n} in ${esc(s.name)} are past the limit of ${span(s.limitHours)}"><b>${s.late}</b> ${esc(s.name)}</button>`).join("")}` : "";
  $("stale").textContent = gone.join(" · "); $("stale").hidden = !gone.length;
  $("sub").className = old || ciRed.length ? "bad" : "";
  const when = `<button data-history-toggle aria-label="history"><time datetime="${at.toISOString()}"${old ? " class=\"late\"" : ""}>${replaying() ? "" : old ? "no update since " : "counted "}${fmt(at)}</time></button>`;
  $("sub").innerHTML = replaying() ? when : `${ciRed.length ? `<b>ci red: ${esc(ciRed[0])}</b>` : "<i>ci green</i>"} · ${when}`;
  $("split").innerHTML = queue.read ? sections.filter((s) => s.n).map((s) => `<button data-go="part:${esc(s.id)}" style="--n:${s.n};--c:${tint(s.id)}" aria-label="${s.n} in ${esc(s.name)}"><b>${s.n}</b>${esc(s.name)}</button>`).join("") : "<p>the sections couldn't be read</p>";
  $("tabs").innerHTML = [["waiting", "waiting"], ["latest", "latest"], ["jobs", "jobs"], ["key", "key"]].map(([k, w]) => `<button data-go="${k}:">${w}</button>`).join("") + `<button data-history-toggle aria-pressed="${!!document.body.dataset.history}">history</button>`;
}
// the line under the counts: whether the feed is connected, and the last thing that happened
const SAID = { opened: "opened", reopened: "reopened", merged: "merged", closed: "closed", comment: "commented on", botcomment: "commented on", review: "reviewed", pushed: "pushed to", updated: "marked ready", drafted: "made a draft of", gated: "asked for an issue link on", ungated: "cleared the issue link on" };
function said(e) {
  const n = `#${e.num}`, who = (e.actor || "someone").replace(/\[bot\]$/, "");
  if (e.kind === "release") return `${e.title} released`;
  if (e.kind === "checks") return `${e.workflow || "checks"} ${e.conclusion === "success" ? "passed" : e.conclusion === "failure" ? "failed" : "finished"} on ${n}`;
  if (e.kind === "stage") return `triage settled ${n} at ${e.stage}`;
  if (e.kind === "labeled" || e.kind === "unlabeled") return `${who} ${e.kind === "labeled" ? "labeled" : "unlabeled"} ${n} ${e.label}`;
  if (e.kind === "assigned" || e.kind === "unassigned") return `${n} ${e.kind}${e.assignee ? ` ${e.kind === "assigned" ? "to" : "from"} ${e.assignee}` : ""}`;
  if (e.kind === "review_requested") return `review requested on ${n}`;
  return `${who} ${SAID[e.kind] || e.kind} ${n}`;
}
export function say() {
  if (replaying()) return void ($("live").className = "then", $("live").textContent = D.last ? `last thing then: ${said(D.last)}` : "");
  const run = [...state.runs.values()].filter((r) => r.numbers?.length && r.flow === INTAKE_FLOW).map((r) => /^(heartbeat|running)$/.test(r.state) ? { at: Date.parse(r.startedAt || r.at), what: `triage started on #${r.numbers[0]}` } : { at: Date.parse(r.at), what: /failed|crashed/.test(r.state) ? `triage failed on #${r.numbers[0]}` : /completed|degraded|cancelled/.test(r.state) ? `triage finished on #${r.numbers[0]}` : `#${r.numbers[0]} is waiting for triage` }).sort((a, b) => b.at - a.at)[0];
  const e = state.events.reduce((a, b) => (a && a.at > b.at ? a : b), null), last = [e && { at: e.at, what: said(e) }, run].filter(Boolean).sort((a, b) => b.at - a.at)[0], m = last && Math.floor((Date.now() - last.at) / 6e4);
  $("live").className = state.feed === "live" ? "on" : ""; $("live").textContent = `${state.feed === "live" ? "live" : state.feed ? "not live, reconnecting" : "connecting"}${last && state.loadedAt.events ? ` · ${m < 1 ? "just now" : m < 60 ? `${m}m ago` : `${Math.floor(m / 60)}h ago`}: ${last.what}` : ""}`;
}
export function ui(on) {
  let now = null;
  addEventListener("click", (e) => { const b = e.target.closest("[data-go],[data-close],#back"); if (!b) return; if (b.dataset.close != null || b.id === "back") return on.sel(null); const [kind, id] = b.dataset.go.split(":"); on.sel(now && now.kind === kind && now.id === id && !b.closest("#pane") ? null : { kind, id }); });
  addEventListener("keydown", (e) => e.key === "Escape" && on.sel(null));
  return { show(sel, again) { now = sel; const p = $("pane"); p.hidden = !sel; $("back").hidden = true; if (!again) wide.clear(); if (sel) { const [h, b] = body[sel.kind](sel.id), opened = new Set(again ? [...p.querySelectorAll("details[open]")].map((d) => d.dataset.group) : []), at = again ? p.scrollTop : 0; p.innerHTML = `<div class="top"><h2>${esc(h)}</h2><button data-close>close</button></div>${b}`; p.querySelectorAll("details").forEach((d) => (d.open = opened.has(d.dataset.group))); fillNeeds(p); p.scrollTop = at; } document.querySelectorAll("footer [data-go]").forEach((b) => b.setAttribute("aria-pressed", !!sel && b.dataset.go === `${sel.kind}:${sel.id}`)); $("split").classList.toggle("on", sel?.kind === "part" && !!parts[sel.id]?.section?.yard); } };
}
