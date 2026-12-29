// The words around the floor, in lists and cards. Nothing here covers it: the pane takes its own space and the canvas gets smaller.
import { D, NOW, OWNER, INK, items, byNumber, colorOf, quiet, parts, crew, groups, groupOf, SHORT, owners, offFloor, age, ciRed, queue, health, pressure, backed, hue } from "./model.js";
import { state } from "./data.js";
import { alerts, alertsAt, nameOf, jobOf, jobsFresh, verdict } from "./alerts.js";
const $ = (id) => document.getElementById(id), esc = (s) => String(s).replace(/[&<>"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" })[c]);
const gh = (x) => `https://github.com/PrefectHQ/fastmcp/${x.pr ? "pull" : "issues"}/${x.n}`;
const row = (x, since, more) => `<a class="row${more ? " asks" : ""}" target="_blank" rel="noopener" href="${gh(x)}"><u style="--c:${colorOf(x)}"></u><span>${esc(x.t)} <small>#${x.n}</small></span><em>${age(since || x.created)}</em></a>`;
const rows = (list, k = 60) => list.slice(0, k).map((x) => row(x)).join("") + (list.length > k ? `<p class="kind">${list.length - k} more on GitHub</p>` : "");
const go = (kind, id, name) => `<button data-go="${kind}:${id}">${esc(name)}</button>`;
const tenders = (id) => Object.entries(crew).filter(([, c]) => c.from.includes(id) || c.to.includes(id));
function chart(p) {
  if (!p.series) return ""; const v = p.series.map((s) => s.v), hi = Math.max(...v, 1), n = v.length, s = [...v].sort((a, b) => a - b), lo = s[Math.floor(n * 0.1)], up = s[Math.floor(n * 0.9)], y = (q) => 70 - (q / hi) * 62, pts = v.map((q, i) => `${((i / (n - 1)) * 340).toFixed(1)},${y(q).toFixed(1)}`);
  return `<figure class="chart"><svg viewBox="0 0 340 74" preserveAspectRatio="none" role="img" aria-label="${esc(p.chart)}, now ${v.at(-1)}, usual range ${lo} to ${up}"><rect x="0" width="340" y="${y(up)}" height="${Math.max(1, y(lo) - y(up))}" fill="#26404f"/><polyline points="${pts.join(" ")}" fill="none" stroke="#f5bd45" stroke-width="2" vector-effect="non-scaling-stroke"/></svg><figcaption><span>${esc(p.chart)}, ${n} days</span><span>usually ${lo}–${up}</span></figcaption></figure>`;
}
const warn = (id) => alertsAt(id).map((a) => `<div class="alert ${a.level}"><b>${esc(a.title)}</b><p>${esc(a.why)}</p>${a.ns.map((n) => byNumber.get(n)).filter(Boolean).slice(0, 8).map((x) => `<a target="_blank" rel="noopener" href="${gh(x)}">open #${x.n} on GitHub</a>`).join("")}${a.ns.length > 8 ? `<p>and ${a.ns.length - 8} more</p>` : ""}</div>`).join("");
const job = (id) => { const j = jobsFresh() && jobOf(id); return j ? `<p class="kind">last run ${esc(j.lastState)}, ${age(j.lastAt)} ago</p>` : ""; };
const WORD = { prs: ["PR", "PRs"], issues: ["issue", "issues"] }, many = (k, n) => WORD[k][n === 1 ? 0 : 1];
const times = (r) => (r >= 1.95 ? `${r >= 9.95 ? Math.round(r) : r.toFixed(1).replace(".0", "")} times the goal` : r > 1 ? "over the goal" : r === 1 ? "at the goal" : "under the goal");
const NO_QUEUE = "<p>The queue couldn't be read, so who acts next isn't known right now. This page asks for it again every minute.</p>";
// what is old or missing, said once under the counts
const missing = () => [!queue.read && "couldn't read the queue", queue.late && `the queue is ${age(queue.at)} old`, health?.late && `the last health check was ${age(health.at)} ago`].filter(Boolean);
const body = {
  alerts() {
    const v = verdict(), over = Object.entries(pressure).filter(([, p]) => p.ratio > 1);
    return [alerts.length ? "needs a look" : v.says, `${alerts.map((a) => `<button class="row full" data-go="${a.kind}:${esc(a.id)}"><i class="bang ${a.level}">!</i><span><b>${esc(nameOf(a))}</b> ${esc(a.title)} <small>${esc(a.why)}</small></span><em></em></button>`).join("")}${v.calm ? "<p>Open issues and PRs are at or under goal, every job ran on time, and the health check found nothing.</p>" : ""}${!alerts.length && jobsFresh() && !v.calm ? `<p>No scheduled job is failing${health && !health.late ? ", and the health check found nothing" : ""}.</p>` : ""}${over.length ? `<h3>over goal</h3>${over.map(([k, p]) => `<button class="row" data-go="pressure:${k}"><u style="--c:${hue(p)}"></u><span>${p.open} ${many(k, p.open)}, goal ${p.goal} <small>${times(p.ratio)}</small></span><em></em></button>`).join("")}` : ""}${missing().map((m) => `<p class="kind">${esc(m)}</p>`).join("")}${jobsFresh() ? "" : "<p class=\"kind\">How the scheduled jobs are doing isn't in the feed right now.</p>"}${health ? `<p class="kind">health checked ${age(health.at)} ago</p>` : ""}`];
  },
  // one count against its goal, and which groups it is made of
  pressure(k) {
    const p = pressure[k], list = groups.map((g) => ({ g, n: g.items.filter((i) => !!byNumber.get(i.n)?.pr === (k === "prs")).length })).filter((x) => x.n).sort((a, b) => b.n - a.n), left = p.open - list.reduce((n, x) => n + x.n, 0);
    const yards = k === "issues" ? ["issues"] : ["ready", "drafts", "bots", "gate"], series = D.days.map((d) => ({ day: d.day, v: (k === "issues" ? ["issues"] : ["ready", "drafts", "bots", "gated"]).reduce((n, key) => n + (d[key] ?? 0), 0) }));
    return [`open ${WORD[k][1]}`, `<p class="num" style="color:${p.ratio > 1 ? hue(p) : "inherit"}">${p.open}<small>${p.goal ? `goal ${p.goal}, ${times(p.ratio)}` : "the goal isn't in the feed right now"}</small></p>${gauge(p)}${chart({ series, chart: `open ${WORD[k][1]}` })}<h3>where they are</h3>${queue.read ? list.map(({ g, n }) => `<button class="row" data-go="group:${esc(g.id)}"><u style="--c:${OWNER[g.owner].c}"></u><span>${n} ${esc(SHORT[g.id] || g.label)} <small>${OWNER[g.owner].word}</small></span><em></em></button>`).join("") + (left > 0 ? `<p class="kind">${left} not sorted yet</p>` : "") : NO_QUEUE}<h3>on the floor</h3><div class="chips">${yards.map((id) => go("part", id, parts[id].name)).join("")}</div>`];
  },
  group(id) {
    const { g, typical } = backed.find((b) => b.g.id === id) || { g: groups.find((x) => x.id === id) };
    return [`${g.items.length} ${SHORT[g.id] || g.label}`, `<p>${esc(g.label)}</p><p><b>next:</b> ${esc(g.action)}</p>${typical ? `<p class="kind">half of these have waited ${age(NOW - typical)} or more</p>` : ""}<h3>longest wait first</h3>${g.items.map(asked).join("")}`];
  },
  job(id) { const j = offFloor[id]; return [nameOf({ id }), `${warn(id)}${j ? `<p class="crew">runs ${esc(j.when)}</p><p>${esc(j.what)}</p>` : ""}${job(id)}`]; },
  part(id) {
    const p = parts[id], t = tenders(id), own = p.owner && groups.filter((g) => g.owner === p.owner);
    return [p.name, `${warn(id)}${p.kind ? `<p class="kind">${esc(p.kind)}</p>` : ""}${p.n != null ? `<p class="num">${p.n}<small>${esc(p.unit)}</small></p>` : ""}<p>${esc(p.what)}</p>${chart(p)}${t.length ? `<h3>crew that works here</h3><div class="chips">${t.map(([k, c]) => go("crew", k, c.name)).join("")}</div>` : ""}${own ? own.map(group).join("") : p.items?.length ? `<h3>oldest first</h3>${rows(p.items)}` : ""}`];
  },
  crew(id) { const c = crew[id], l = (ids) => `<div class="chips">${ids.map((k) => go("part", k, parts[k].name)).join("")}</div>`; return [c.name, `${warn(id)}<p class="crew">runs ${esc(c.when)}</p><p>${esc(c.what)}</p>${job(id)}${id === "fix-batch" ? groups.filter((g) => g.id.startsWith("batch-")).map(group).join("") : ""}<div class="crewmore"><h3>looks at</h3>${l(c.from)}<h3>acts on</h3>${l(c.to)}</div>`]; },
  item(n) { const x = byNumber.get(+n), g = groupOf.get(+n); return [`#${n}`, `<p>${esc(x.t)}</p><p class="kind">${x.pr ? "PR" : "issue"} by ${esc(x.a)}, opened ${age(x.created)} ago${x.labels.length ? ` · ${esc(x.labels.join(", "))}` : ""}</p>${g ? `<h3>next: ${esc(g.action)}</h3><p class="kind">${esc(g.label)}</p>${slot(g.items.find((i) => i.n === +n), " whole")}` : ""}<div class="links"><a href="${gh(x)}" target="_blank" rel="noopener">open on GitHub</a></div>`]; },
  owner(o) { return !queue.read ? ["who acts next", NO_QUEUE] : [`${owners[o]} ${o === "follows" ? "need no action" : `on ${OWNER[o].word}`}`, groups.filter((g) => g.owner === o).map(group).join("")]; },
  waiting() { return ["who acts next", !queue.read ? NO_QUEUE : Object.keys(OWNER).map((o) => groups.filter((g) => g.owner === o).map(group).join("")).join("")]; },
  latest() { return ["latest", D.events.map((e) => `<a class="row" target="_blank" rel="noopener" href="${esc(/^https:\/\/github\.com\//.test(e.url) ? e.url : "https://github.com/PrefectHQ/fastmcp")}"><u style="--c:${byNumber.has(e.num) ? colorOf(byNumber.get(e.num)) : "#5f7482"}"></u><span><b>${esc(e.actor || "someone")}</b> ${esc(e.kind === "comment" ? "commented on" : e.kind)} ${e.num ? `#${e.num}` : ""} <small>${esc(e.title)}</small></span><em data-at="${e.at}">${age(e.at)}</em></a>`).join("") || `<p>${state.loadedAt.events ? "nothing yet" : "reading the events"}</p>`]; },
  crewlist() { return ["crew", `<p>Jobs that run beside the plan. PR review, the fix batch and follow-through have a building because items pass through them. The rest are trucks, parked by a stop they work on. The last few have no place on the floor.</p>${Object.entries({ ...crew, ...offFloor }).map(([k, c]) => `<button class="row" data-go="${crew[k] ? "crew" : "job"}:${k}"><u style="--c:${crew[k] ? "#ff86b4" : "#93a1ad"}"></u><span>${esc(c.name)} <small>${esc(c.when)}</small></span><em></em></button>`).join("")}`]; },
  key() { const L = [["bug", INK.bug], ["enhancement", INK.enhancement], ["documentation", INK.documentation], ["other label", INK.other], ["unlabeled", INK.none], ["PR", INK.pr], ["draft PR", INK.draft], ["bot PR", INK.bot]]; return ["key", `<div class="legend">${L.map(([w, c]) => `<div><u style="--c:${c}"></u>${w}</div>`).join("")}</div><p style="margin-top:12px">A grayed crate needs nothing yet: its PR will close it, a maintainer put it on hold, or a bot keeps it. Through the plan and back from follow-through, a wider belt carried a bigger share of the measured runs. Purple steps are agents, teal steps are code. Pink is the crew.</p><p><i class="bang red" style="display:inline-grid">!</i> is broken: a job keeps failing or stopped running, one item keeps failing at the same step, or CI is red. <i class="bang amber" style="display:inline-grid">!</i> is something triage missed, or a setting to correct.</p><p>A yard's edge turns amber once its issues or PRs are over goal, and red by three times the goal. It is brightest where most of them are. The bigger a yard's sign, or the maintainer's, the more of the waiting is there.</p><p>The belts run slowly while this page is connected to the records, and at a crate's speed when one is riding them. They stop if the connection drops. Nothing else moves on its own. A crate rides when its issue or PR just changed places: opened, picked up by triage, merged, closed. It hops when someone comments, labels, pushes or reviews. A building's machine turns while a run is in it.</p><h3>every stop</h3><div class="chips">${Object.entries(parts).map(([k, p]) => go("part", k, p.name)).join("")}</div><div class="links"><a href="https://github.com/PrefectHQ/fastmcp/actions" target="_blank" rel="noopener">CI on GitHub</a><a href="./map/">map of the steps</a></div><p class="kind">build ${esc($("build").textContent)}</p>`]; },
};
const asked = (i) => { const s = slot(i); return row(byNumber.get(i.n), i.since, s) + s; };
const group = (g) => `<h3>${g.items.length} ${esc(SHORT[g.id] || g.label)} <span>${esc(g.action)}</span></h3>${g.items.slice(0, 5).map(asked).join("")}${g.items.length > 5 ? `<details data-group="${esc(g.id)}"><summary class="row" style="display:flex">${g.items.length - 5} more</summary>${g.items.slice(5).map(asked).join("")}</details>` : ""}`;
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
function gauge(p) { if (!p.goal) return ""; const most = Math.max(p.open, p.goal); return `<i class="gauge" style="--v:${(100 * p.open) / most}%;--g:${(100 * p.goal) / most}%;--c:${p.ratio > 1 ? hue(p) : "#74d19a"}"></i>`; }
export function paint() {
  const n = owners.maintainer, v = verdict(), gone = missing();
  $("head").innerHTML = queue.read ? `<button data-go="owner:maintainer"><b>${n}</b> waiting on a maintainer</button>` : `<button data-go="waiting:">fastmcp triage floor</button>`;
  const at = new Date(D.at), late = NOW - D.at > 1.5 * 36e5;
  $("flags").innerHTML = alerts.length ? `<i class="bang ${v.level}">!</i>${v.says}` : v.says; $("flags").className = v.level;
  $("pressure").innerHTML = Object.entries(pressure).map(([k, p]) => `<button data-go="pressure:${k}" class="${p.ratio > 1 ? "over" : ""}" style="--c:${hue(p)}" aria-label="${p.open} ${many(k, p.open)} open${p.goal ? `, goal ${p.goal}, ${times(p.ratio)}` : ""}"><span><b>${p.open}</b> ${many(k, p.open)}${p.goal ? `, goal ${p.goal}` : " open"}</span>${gauge(p)}</button>`).join("");
  $("backed").innerHTML = backed.length ? `<span>longest waits</span>${backed.slice(0, 2).map(({ g, typical }) => `<button data-go="group:${esc(g.id)}" aria-label="${g.items.length} ${esc(SHORT[g.id] || g.label)}, half have waited ${age(NOW - typical)} or more"><b>${g.items.length}</b> ${esc(SHORT[g.id] || g.label)}, ${age(NOW - typical)}</button>`).join("")}` : "";
  $("stale").textContent = gone.join(" · "); $("stale").hidden = !gone.length;
  $("sub").className = late || ciRed.length ? "bad" : "";
  $("sub").innerHTML = `${ciRed.length ? `<b>ci red: ${esc(ciRed[0])}</b>` : "<i>ci green</i>"} · <time datetime="${at.toISOString()}"${late ? " class=\"late\"" : ""}>${late ? "no update since " : "counted "}${at.toLocaleDateString([], { month: "short", day: "numeric" })}, ${at.toLocaleTimeString([], { hour: "numeric", minute: "2-digit" })}</time>`;
  $("split").innerHTML = queue.read ? Object.entries(OWNER).filter(([o]) => owners[o]).map(([o, w]) => `<button data-go="owner:${o}" style="--n:${owners[o]};--c:${w.c}" aria-label="${owners[o]} ${w.word}"><b>${owners[o]}</b>${w.word}</button>`).join("") : "<p>who acts next couldn't be read</p>";
  $("tabs").innerHTML = [["waiting", "waiting"], ["latest", "latest"], ["crewlist", "crew"], ["key", "key"]].map(([k, w]) => `<button data-go="${k}:">${w}</button>`).join("") + '<a href="./history/">history</a>';
}
// the line under the counts: whether the feed is connected, and the last thing that happened
const SAID = { opened: "opened", reopened: "reopened", merged: "merged", closed: "closed", comment: "commented on", botcomment: "commented on", review: "reviewed", pushed: "pushed to", updated: "marked ready", drafted: "made a draft of", gated: "held at the gate", ungated: "let through the gate" };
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
  const run = [...state.runs.values()].filter((r) => r.numbers?.length && r.flow === "fastmcp-triage-intake").map((r) => /^(heartbeat|running)$/.test(r.state) ? { at: Date.parse(r.startedAt || r.at), what: `triage started on #${r.numbers[0]}` } : { at: Date.parse(r.at), what: /failed|crashed/.test(r.state) ? `triage failed on #${r.numbers[0]}` : /completed|degraded|cancelled/.test(r.state) ? `triage finished on #${r.numbers[0]}` : `#${r.numbers[0]} is waiting for triage` }).sort((a, b) => b.at - a.at)[0];
  const e = state.events.reduce((a, b) => (a && a.at > b.at ? a : b), null), last = [e && { at: e.at, what: said(e) }, run].filter(Boolean).sort((a, b) => b.at - a.at)[0], m = last && Math.floor((Date.now() - last.at) / 6e4);
  $("live").className = state.feed === "live" ? "on" : ""; $("live").textContent = `${state.feed === "live" ? "live" : state.feed ? "not live, reconnecting" : "connecting"}${last && state.loadedAt.events ? ` · ${m < 1 ? "just now" : m < 60 ? `${m}m ago` : `${Math.floor(m / 60)}h ago`}: ${last.what}` : ""}`;
}
export function ui(on) {
  let now = null;
  addEventListener("click", (e) => { const b = e.target.closest("[data-go],[data-close],#back"); if (!b) return; if (b.dataset.close != null || b.id === "back") return on.sel(null); const [kind, id] = b.dataset.go.split(":"); on.sel(now && now.kind === kind && now.id === id && !b.closest("#pane") ? null : { kind, id }); });
  addEventListener("keydown", (e) => e.key === "Escape" && on.sel(null));
  return { show(sel, again) { now = sel; const p = $("pane"); p.hidden = !sel; $("back").hidden = true; if (!again) wide.clear(); if (sel) { const [h, b] = body[sel.kind](sel.id), opened = new Set(again ? [...p.querySelectorAll("details[open]")].map((d) => d.dataset.group) : []), at = again ? p.scrollTop : 0; p.innerHTML = `<div class="top"><h2>${esc(h)}</h2><button data-close>close</button></div>${b}`; p.querySelectorAll("details").forEach((d) => (d.open = opened.has(d.dataset.group))); fillNeeds(p); p.scrollTop = at; } document.querySelectorAll("footer [data-go]").forEach((b) => b.setAttribute("aria-pressed", !!sel && b.dataset.go === `${sel.kind}:${sel.id}`)); $("split").classList.toggle("on", sel?.kind === "owner"); } };
}
