// Drill-in: one part of the floor. Each panel compares one key number with its
// own last 90 days (the usual range is the middle half of those days), shows
// what arrived and left this week, and lists the oldest items. History comes from the daily floor.day records; until there
// are some, the panel shows today's numbers and no comparison.

import { state, DAY, openedBy, sinceLabel } from "../data.js";
import { rewind } from "./rewind.js";
import { header, strip, groups, chartBand, foot, byType } from "./page.js";

const panel = document.getElementById("drill");
const GH = "https://github.com/PrefectHQ/fastmcp";
const esc = (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[c]);
const days = (t) => Math.max(0, Math.floor((Date.now() - t) / DAY));
const ago = (ms) => { const m = Math.max(0, ms) / 6e4; return m < 60 ? `${Math.round(m)}m ago` : m < 1440 ? `${Math.round(m / 60)}h ago` : `${Math.round(m / 1440)}d ago`; };
const median = (xs) => { const s = [...xs].sort((a, b) => a - b); return s.length ? s[Math.floor(s.length / 2)] : 0; };
const quantile = (xs, q) => {
  const s = [...xs].sort((a, b) => a - b); if (!s.length) return null;
  const i = (s.length - 1) * q, lo = Math.floor(i), hi = Math.ceil(i);
  return s[lo] + (s[hi] - s[lo]) * (i - lo);
};
const round = (v) => Math.round(v);
const dnm = (x) => /\b(dnm|do not merge)\b/i.test(x.title);

// the last 90 daily records, oldest first, and a rolling 7-day sum
// the 90 daily records up to the moment shown (today, unless rewound)
const dayOf = (t) => new Date(t).toISOString().slice(0, 10);
const history = () => { const T = state.replayT; return (state.days || []).filter((d) => !T || d.day <= dayOf(T)).slice(-90); };
const roll7 = (D, f) => D.map((d, i) => (i >= 6 ? { day: d.day, v: D.slice(i - 6, i + 1).reduce((n, x) => n + f(x), 0) } : null)).filter(Boolean);
const last7 = (D, f) => D.slice(-7).reduce((n, d) => n + f(d), 0);

// What each panel measures. now: today's value from the snapshot. series: that
// value per day. flow: what arrived and what left over the last 7 days.
const PANELS = {
  front: {
    name: "new issues & PRs", tile: "opened this week", unit: "opened", count: true, high: "bad",
    now: (s) => s.in7,
    series: (D) => roll7(D, (d) => d.opened),
    flow: (D, s) => ({ in: s.in7, out: s.out7 }),
    say: (v) => `${v} issues and PRs were opened this week`,
    next: (s) => [...s.open].sort((a, b) => b.created - a.created), nextLabel: "newest first",
  },
  gate: {
    name: "PRs missing an issue link", tile: "open now", unit: "open", count: true, high: "bad",
    now: (s) => s.gated.length,
    series: (D) => D.map((d) => ({ day: d.day, v: d.gated })),
    flow: (D) => ({ in: last7(D, (d) => d.flow?.gate?.in || 0), out: last7(D, (d) => d.flow?.gate?.out || 0) }),
    say: (v) => `${v} open PRs are missing an issue link`,
    lever: (s) => { const n = s.gated.filter((x) => days(x.created) > 14).length; return n ? `${n} of ${s.gated.length} were opened more than 14 days ago.` : ""; },
    next: (s) => [...s.gated].sort((a, b) => a.created - b.created), nextLabel: "oldest first",
  },
  desk: {
    name: "ready for review", tile: "median wait, days", unit: "days", count: false, high: "bad",
    now: (s) => round(s.readyWait),
    series: (D) => D.map((d) => ({ day: d.day, v: d.readyWaitDays })),
    flow: (D) => ({ in: last7(D, (d) => d.flow?.ready?.in || 0), out: last7(D, (d) => d.flow?.ready?.out || 0), merged: last7(D, (d) => d.merged || 0) }),
    say: (v) => `The median PR ready for review has waited ${v} days`,
    lever: (s) => {
      const old = s.ready.filter((x) => days(x.created) > 60);
      if (!old.length) return "";
      const rest = s.ready.filter((x) => days(x.created) <= 60).map((x) => (Date.now() - x.created) / DAY);
      return `${old.length} of ${s.ready.length} PRs ready for review have been open over 60 days. Merging or closing them would bring the median wait from ${round(s.readyWait)} to ${round(median(rest))} days.`;
    },
    next: (s) => [...s.ready].sort((a, b) => a.created - b.created), nextLabel: "oldest first",
  },
  works: {
    name: "open issues", tile: "open", unit: "open", count: true, high: "bad",
    now: (s) => s.issues.length,
    series: (D) => D.map((d) => ({ day: d.day, v: d.issues })),
    flow: (D) => ({ in: last7(D, (d) => d.flow?.issues?.in || 0), out: last7(D, (d) => d.flow?.issues?.out || 0) }),
    say: (v) => `${v} issues are open`,
    lever: (s) => { const n = s.issues.filter(s.stale).length; return n ? `${n} of ${s.issues.length} open issues have had no activity for 30d+.` : ""; },
    next: (s) => [...s.issues].sort((a, b) => a.created - b.created), nextLabel: "oldest first",
  },
  out: {
    name: "closed & merged this week", tile: "merged this week", unit: "merged", count: true, high: "good",
    now: (s) => s.merged7,
    series: (D) => roll7(D, (d) => d.merged),
    flow: (D, s) => ({ in: s.merged7, out: Math.max(0, s.out7 - s.merged7) }),
  },
};
const STRIP = ["front", "gate", "desk", "works"];
// numbers the headline weighs that have no panel of their own
const EXTRA = {
  stale: { count: false, high: "bad", now: (s) => Math.round((100 * s.staleCount) / Math.max(1, s.open.length)), series: (D) => D.map((d) => ({ day: d.day, v: d.stalePermille / 10 })) },
  net: { count: true, high: "bad", now: (s) => s.in7 - s.out7, series: (D) => roll7(D, (d) => (d.opened || 0) - (d.closed || 0)) },
};
// The buildings the daily records count, as a rolling 7-day sum; today's
// number comes from the snapshot where it has one, as on the district pages.
// A day without flow numbers is a gap, not a zero; daily closed includes merged.
const gap = (f) => (d) => (d.flow ? f(d) : NaN);
const STATIONS = {
  dock: { name: "opened this week", high: "bad", now: (s) => s.in7, series: (D) => roll7(D, (d) => d.opened || 0) },
  gate: { name: "flagged this week", high: "bad", series: (D) => roll7(D, gap((d) => d.flow.gate?.in || 0)) },
  desk: { name: "became ready this week", high: "good", series: (D) => roll7(D, gap((d) => d.flow.ready?.in || 0)) },
  press: { name: "merged this week", high: "good", now: (s) => s.merged7, series: (D) => roll7(D, (d) => d.merged || 0) },
  recycle: { name: "closed without merging this week", high: "good", now: (s) => Math.max(0, s.out7 - s.merged7), series: (D) => roll7(D, (d) => Math.max(0, (d.closed || 0) - (d.merged || 0))) },
};
for (const [k, v] of Object.entries(STATIONS)) {
  EXTRA[`station:${k}`] = { count: true, now: () => { const pts = v.series(history()).filter((x) => Number.isFinite(x.v)); return pts.length ? pts.at(-1).v : 0; }, ...v };
}

// how today's value sits in its own last 90 days
function normal(key, s) {
  const p = PANELS[key] || EXTRA[key], pts = p.series(history()).filter((x) => Number.isFinite(x.v)), vs = pts.map((x) => x.v);
  const now = p.now(s);
  if (vs.length < 7) return { now, pts, ok: false };
  const lo = quantile(vs, 0.25), mid = quantile(vs, 0.5), hi = quantile(vs, 0.75);
  const min = Math.min(...vs), max = Math.max(...vs);
  const word = now > hi ? (now >= max ? (p.count ? "highest in 90 days" : "longest in 90 days") : "above usual")
    : now < lo ? (now <= min ? (p.count ? "lowest in 90 days" : "shortest in 90 days") : "below usual") : "within usual range";
  const bad = p.high === "bad" ? now > hi : now < lo;
  return { now, pts, ok: true, lo, mid, hi, word, bad, above: now > hi, below: now < lo };
}
const range = (n) => (n.ok ? `usual ${round(n.lo)}–${round(n.hi)}` : "no usual range yet");
// for the headline: this panel's key number against its usual range
export const usual = (key, s) => normal(key, s);
// a building's own number against its usual range, with its chart, where the
// daily records count it; null for the rest
export function stationTrend(k, s) {
  const key = `station:${k}`; if (!EXTRA[key]) return null;
  const n = normal(key, s);
  return { now: n.now, unit: EXTRA[key].name, ok: n.ok, word: n.ok ? n.word : "", bad: n.ok && n.bad, range: range(n), chart: chart(n, key, 720, 200) };
}
export const chartCaption = "band: the middle half of the last 90 days · dashed: median";

// One plain paragraph, only when the key number is outside its usual range,
// and never for merges, where more is simply good.
function explain(key, n, f, s) {
  const p = PANELS[key];
  if (key === "out") return "";
  if (key === "front" && n.ok && (n.above || n.below)) {
    const o = split(s);
    return `${p.say(n.now)}, ${n.above ? "above" : "below"} the usual ${round(n.lo)} to ${round(n.hi)}, which counts every author. ${o.partial ? `Since ${sinceLabel(o).slice(7)}, contributors` : "Contributors"} opened ${o.contributors} and maintainers and bots opened ${o.maintainers}.`;
  }
  if (!n.ok) return `Usual ranges need 7 days of daily records. ${p.say(n.now)}.`;
  if (!n.above && !n.below) return "";
  const where = n.above ? "above" : "below";
  const usual = `${round(n.lo)} to ${round(n.hi)}`;
  const week = key === "desk" ? `This week ${f.in} PRs became ready for review and ${f.out} left that list.`
    : key === "front" ? `This week ${f.out} were closed or merged.` : `This week ${f.in} arrived and ${f.out} left.`;
  return `${p.say(n.now)}, ${where} the usual ${usual}. ${week}`;
}

// 90 days of the key number: the normal band, a dashed median, today's dot.
// While rewound the line still runs to today, and a vertical line marks the
// moment shown; the band is what was normal at that moment.
function chart(n, key, W = 360, H = 124) {
  if (!n.ok || n.pts.length < 2) return "";
  const P = PANELS[key] || EXTRA[key];
  const T = state.replayT, pts = T ? P.series((state.days || []).slice(-90)).filter((p) => Number.isFinite(p.v)) : n.pts;
  if (pts.length < 2) return "";
  const at = T ? Math.max(0, pts.findLastIndex((p) => p.day <= dayOf(T))) : pts.length - 1;
  const top = 8, bottom = 6, vs = pts.map((x) => x.v);
  const lo = Math.min(...vs, n.lo, n.now), hi = Math.max(...vs, n.hi, n.now);
  const y = (v) => top + (1 - (v - lo) / Math.max(1, hi - lo)) * (H - top - bottom);
  const x = (i) => (i / (pts.length - 1)) * (W - 10) + 5;
  const line = pts.map((p, i) => `${i ? "L" : "M"}${x(i).toFixed(1)},${y(p.v).toFixed(1)}`).join("");
  const ticks = [...new Set([0, 1, 2, 3].map((k) => Math.round((k / 3) * (pts.length - 1))))];
  const label = (d) => new Date(`${d}T12:00:00Z`).toLocaleDateString([], { month: "short", day: "numeric" });
  const last = pts.length - 1;
  return `<svg class="chart" viewBox="0 0 ${W} ${H}" role="img" aria-label="${esc(P.name)}, last ${pts.length} days, usual range ${round(n.lo)} to ${round(n.hi)}">
    <rect x="0" y="${y(n.hi).toFixed(1)}" width="${W}" height="${Math.max(1, y(n.lo) - y(n.hi)).toFixed(1)}" fill="#ffffff14"/>
    <line x1="0" x2="${W}" y1="${y(n.mid).toFixed(1)}" y2="${y(n.mid).toFixed(1)}" stroke="#ffffff59" stroke-dasharray="3 4"/>
    <path d="${line}" fill="none" stroke="#ffffffb8" stroke-width="1.5" stroke-linejoin="round"/>
    ${T ? `<line x1="${x(at).toFixed(1)}" x2="${x(at).toFixed(1)}" y1="${top}" y2="${H - bottom}" stroke="var(--ink)" stroke-width="1"/>` : ""}
    <circle cx="${x(at).toFixed(1)}" cy="${y(n.now).toFixed(1)}" r="4" fill="${n.bad ? "var(--bad)" : "var(--ink)"}"/>
  </svg><p class="pg-axis">${ticks.map((i) => `<span>${esc(label(pts[i].day))}</span>`).join("")}</p>`;
}

const split = (s) => openedBy(rewind.events.length ? rewind.events : state.events, state.replayT || s.now || Date.now());

let current = null;
export function openDrill(key, snap, focus = null, refresh = false) {
  const p = PANELS[key];
  if (!p || !snap) return;
  const keep = refresh && { top: panel.scrollTop };
  current = { key, focus };
  const n = normal(key, snap), f = p.flow(history(), snap), why = explain(key, n, f, snap);
  // the item lists are today's items, so they stay out of a rewound panel
  const items = p.next && !state.replayT ? p.next(snap) : [];
  const list = focus ? [focus, ...items.filter((x) => x.number !== focus.number)] : items;
  const lever = p.lever && !state.replayT ? p.lever(snap) : "";
  const known = n.ok || key === "front" || key === "out";
  const by = key === "front" ? split(snap) : null;
  const recent = key === "out" && !state.replayT ? state.events.filter((e) => e.kind === "merged").slice(-12).reverse() : [];
  const sibs = STRIP.map((k) => { const m = normal(k, snap); return `<button type="button" class="lx-sib${k === key ? " on" : ""}" data-key="${k}"${k === key ? ' aria-current="page"' : ""}><span>${esc(PANELS[k].name)}</span><b class="${m.ok && m.bad ? "bad" : ""}">${m.now}</b></button>`; }).join("");
  const flow = key === "out" ? [[f.in, "PRs merged"], [f.out, "issues and PRs closed"]]
    : [[known ? f.in : "–", key === "desk" ? "became ready" : "arrived"], [known ? f.out : "–", "left"], ...(f.merged != null && n.ok ? [[f.merged, "PRs merged in the repo"]] : [])];
  const say = why || (p.say ? `${p.say(n.now)}, ${n.ok ? n.word : "no usual range yet"}.` : "");
  paint(districtView({ key, title: p.name, lead: n.now, unit: p.tile, word: n.ok ? n.word : "", bad: n.ok && n.bad, range: range(n), why: say, by, flow, chart: chart(n, key, 720, 200), lever, listLabel: p.nextLabel, items: list, focus, recent, sibs }), keep);
}
function show() {
  panel.hidden = false;
  document.body.dataset.drill = "1";
  reserve(); url();
}
export function closeDrill(popped = false) {
  if (!current) return;
  current = null;
  panel.hidden = true; document.body.dataset.drill = ""; reserve();
  if (!popped && window.history.state?.lx) window.history.back();
  document.dispatchEvent(new CustomEvent("drill:close"));
}
// A page for one building, yard or item. `render` returns its title,
// subtitle, its key numbers and the rest; it runs again on each live update.
export function openCard(id, render, refresh = false) {
  const c = render(); if (!c) return;
  const keep = refresh && { top: panel.scrollTop };
  current = { key: id, render };
  paint(cardView(c), keep);
}
export const drilled = () => current;
export function refreshDrill(snap) {
  if (!current) return;
  if (current.render) openCard(current.key, current.render, true);
  else openDrill(current.key, snap, current.focus, true);
}
addEventListener("keydown", (e) => { if (e.key === "Escape" && current) closeDrill(); });

// a tile switches the panel; the floor flies there too
panel.addEventListener("click", (e) => {
  if (e.target.closest(".x")) return closeDrill();
  const t = e.target.closest(".tile, [data-key]"); if (!t) return;
  document.dispatchEvent(new CustomEvent("drill:pick", { detail: t.dataset.key }));
});

// The panel is a page: beside the floor on wide screens, over its lower part
// on phones. The floor narrows to the space left, so the thing tapped stays
// in view. Rows sit straight on the page; numbers are in fixed columns.
const XSVG = '<svg viewBox="0 0 24 24" width="18" height="18" aria-hidden="true"><path d="M6 6l12 12M18 6L6 18" stroke="currentColor" stroke-width="2.2" stroke-linecap="round"/></svg>';
const rowsHead = `<div class="lx-rh" aria-hidden="true"><span></span><span>title</span><span>author</span><span class="d">open</span><span class="d">idle</span></div>`;
const rows = (xs, focus) => `<ol class="lx-rows">${xs.map((x) => `<li${focus && x.number === focus.number ? ' class="focus"' : ""}><a href="${esc(x.url)}" target="_blank" rel="noopener"><b class="n">#${x.number}</b><span class="t">${dnm(x) ? '<em class="tag">do not merge</em> ' : ""}${esc(x.title)}</span><span class="a">${esc(x.author || "")}</span><span class="d">${days(x.created)}d</span><span class="d">${days(x.updated)}d</span></a></li>`).join("")}</ol>`;
const top = (sibs = "") => `<nav class="lx-top"><button type="button" class="x lx-back" aria-label="back to the floor"><svg viewBox="0 0 24 24" width="18" height="18" aria-hidden="true"><path d="M15 5l-7 7 7 7" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"/></svg><span>floor</span></button>${sibs ? `<div class="lx-sibs">${sibs}</div>` : ""}</nav>`;
function districtView(m) {
  const stats = [{ v: m.lead, label: m.unit, lead: true, bad: m.bad, note: `${m.word && m.word !== "within usual range" ? `${m.word} · ` : ""}${m.range}`, noteBad: m.bad, noteGood: !!m.word && !m.bad && m.word !== "within usual range" }]
    .concat(m.flow.map(([v, l]) => ({ v, label: `${l} this week` })));
  const items = m.items.map((x) => ({ n: x.number, title: x.title, url: x.url, labels: x.labels, meta: `${days(x.created)}d` }));
  const sections = [
    header({ kicker: "district", title: m.title, purpose: esc(m.why) }),
    strip(stats),
    m.lever ? `<p class="pg-lever">${esc(m.lever)}</p>` : "",
    m.key === "works" || m.key === "front" ? groups({ title: "by label", groups: byType(items), per: 3 }) : "",
    chartBand({ title: "last 90 days", svg: m.chart, caption: chartCaption }),
    m.items.length ? `<section class="pg-list"><h2>${esc(m.listLabel)} <span>${m.items.length}</span></h2>${rowsHead}${rows(m.items.slice(0, 80), m.focus)}</section>` : "",
    m.recent.length ? `<section class="pg-list"><h2>recently merged <span>${m.recent.length}</span></h2><ol class="lx-rows">${m.recent.map((e) => `<li><a href="${esc(e.url || `${GH}/pull/${e.num}`)}" target="_blank" rel="noopener"><b class="n">#${e.num}</b><span class="t">${esc(e.title)}</span><span class="a">${esc(e.actor || "")}</span><span class="d"></span><span class="d">${ago(Date.now() - e.at)}</span></a></li>`).join("")}</ol></section>` : "",
    foot([m.by ? `${m.by.contributors} opened by contributors · ${m.by.maintainers} by maintainers and bots${esc(sinceLabel(m.by))}.` : ""]),
  ];
  return { html: `${top(m.sibs)}<div class="pg">${sections.join("")}</div>` };
}
function cardView(c) {
  return { html: `${top()}<div class="pg">${c.html}</div>` };
}
function paint(v, keep) {
  panel.innerHTML = v.html;
  show();
  panel.scrollTop = keep ? keep.top : 0;
}
// the floor gives up the space a page or pane takes, so nothing covers it
let reserved = "";
function reserve() {
  const open = !panel.hidden;
  const phone = matchMedia("(max-aspect-ratio: 1/1)").matches;
  const r = open ? panel.getBoundingClientRect() : null;
  const w = r && !phone ? Math.max(0, Math.round(innerWidth - r.left)) : 0;
  const h = r && phone ? Math.max(0, Math.round(innerHeight - r.top)) : 0;
  const k = `${w},${h}`; if (k === reserved) return;
  reserved = k;
  document.documentElement.style.setProperty("--pane-w", `${w}px`);
  document.documentElement.style.setProperty("--pane-h", `${h}px`);
  dispatchEvent(new Event("resize"));
}
addEventListener("resize", () => current && requestAnimationFrame(reserve));
// each open panel has a URL; Back closes it
function url() {
  const u = new URL(location.href); u.searchParams.set("d", current.key);
  if (window.history.state?.lx) window.history.replaceState({ lx: 1 }, "", u); else window.history.pushState({ lx: 1 }, "", u);
}
addEventListener("popstate", () => {
  if (window.history.state?.lx) return;
  const u = new URL(location.href); u.searchParams.delete("d"); window.history.replaceState(null, "", u);
  closeDrill(true);
});
