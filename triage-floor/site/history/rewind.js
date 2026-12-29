// Rewind: show the floor as it was at any moment since the daily history began.
// Counts come from that day's floor.day record; from the first item-level event
// on, the day's record is stepped back through each event after the moment, and
// playback runs those events across the floor as crates. Before that, each
// played day sends its flow across as unlabeled crates. Live events that arrive
// while rewound are kept and simply shown on return to Live.

import { state, DAY, STALE_DAYS, byMaintainer } from "../data.js";
import { allEvents } from "../feed.js";

// playback rates, as chips; "held" pauses on the moment shown. The floor's
// history runs to months, so the fastest plays a day in 10 seconds.
const SPEEDS = [[1, "real time"], [1440, "1 day = 1 min"], [8640, "1 day = 10 s"]];
const HISTORY_START = Date.parse("2026-07-26T00:00:00Z");
const dayKey = (t) => new Date(t).toISOString().slice(0, 10);
const dayStart = (key) => Date.parse(`${key}T00:00:00Z`);
const fmt = (t) => new Date(t).toLocaleString([], { month: "short", day: "numeric", hour: "numeric", minute: "2-digit" });

export const rewind = { active: false, t: 0, playing: false, speed: 1440, events: [], itemStart: Infinity };
let hooks = {};

// every event record, once, oldest first; binary searched by time
async function loadEvents() {
  rewind.events = await allEvents();
  rewind.itemStart = rewind.events[0]?.at ?? Infinity;
}
const after = (list, t, key = (x) => x.at) => { let lo = 0, hi = list.length; while (lo < hi) { const m = (lo + hi) >> 1; if (key(list[m]) <= t) lo = m + 1; else hi = m; } return lo; };
export const eventsUntil = (t) => rewind.events.slice(0, after(rewind.events, t));

// ---------- the floor at time T ----------

function countsAt(T) {
  const D = dayKey(T), days = state.days;
  const i = after(days, D, (d) => d.day);
  const rec = days[i - 1]?.day === D ? days[i - 1] : null;
  const prev = rec ? days[i - 2] : days[i - 1];
  // before item-level history a day shows how it began (the day before's
  // record) while its flow plays; after, the day's own record is stepped back
  const base = (T >= rewind.itemStart ? rec : prev) || rec || prev || days[0];
  if (!base) return null;
  const c = { issues: base.issues, ready: base.ready, gated: base.gated, drafts: base.drafts ?? 0, bots: base.bots ?? 0, readyWaitDays: base.readyWaitDays, stalePermille: base.stalePermille ?? 0 };
  if (rec && T >= rewind.itemStart) {
    // The day's record holds its state at the end of the day (or, for today,
    // at its last update). Step back from there through each event after T, so
    // the morning before item-level history began is never missing.
    const end = Math.min(Date.parse(rec.updatedAt) || Infinity, dayStart(D) + DAY);
    for (const e of rewind.events.slice(after(rewind.events, T), after(rewind.events, end))) {
      if (e.kind === "opened" || e.kind === "reopened") { if (!e.pr) c.issues--; else if (e.bot) c.bots--; else c.ready--; }
      else if (e.kind === "merged") c.ready++;
      else if (e.kind === "closed") { if (e.pr) c.ready++; else c.issues++; }
      else if (e.kind === "gated") { c.ready++; c.gated--; }
      else if (e.kind === "ungated") { c.ready--; c.gated++; }
    }
  }
  for (const k of ["issues", "ready", "gated", "drafts", "bots"]) c[k] = Math.max(0, c[k]);
  // the week up to T: whole earlier days, and today's share so far
  const week = { opened: 0, closed: 0, merged: 0 };
  for (let k = 0; k < 7; k++) {
    const d = days.find((x) => x.day === dayKey(T - k * DAY));
    if (!d) continue;
    const part = k === 0 ? Math.min(1, (T - dayStart(D)) / DAY) : 1;
    for (const f of ["opened", "closed", "merged"]) week[f] += Math.round((d[f] || 0) * part);
  }
  return { ...c, week };
}

// Placeholder items in the right numbers, dressed from today's open items so
// colours stay plausible; ages are set so the median wait and the untouched
// share match the record.
export function snapshotAt(T, live) {
  const c = countsAt(T);
  if (!c) return live;
  const staleShare = c.stalePermille / 1000;
  const fill = (templates, n, kind) => Array.from({ length: n }, (_, k) => {
    const base = templates[k % Math.max(1, templates.length)] || { number: 0, title: "", pr: kind !== "issue", labels: [], bot: kind === "bot", draft: kind === "draft" };
    const stale = k < Math.round(n * staleShare);
    const created = kind === "ready" ? T - c.readyWaitDays * DAY * (0.4 + (1.2 * k) / Math.max(1, n - 1)) : T - (k + 1) * DAY;
    return { ...base, created, updated: stale ? T - (STALE_DAYS + 5) * DAY : T - DAY };
  });
  const issues = fill(live.issues, c.issues, "issue"), ready = fill(live.ready, c.ready, "ready");
  const gated = fill(live.gated, c.gated, "gated"), drafts = fill(live.drafts, c.drafts, "draft"), bots = fill(live.bots, c.bots, "bot");
  const open = [...issues, ...gated, ...bots, ...drafts, ...ready];
  const stale = (x) => T - x.updated > STALE_DAYS * DAY;
  return {
    now: T, open, issues, prs: [...gated, ...bots, ...drafts, ...ready], gated, bots, drafts, ready, stale,
    staleCount: open.filter(stale).length,
    in7: c.week.opened, out7: c.week.closed, merged7: c.week.merged,
    readyWait: c.readyWaitDays,
  };
}

// ---------- the bar: activity strip, scales, playback ----------
// The strip is the scrubber: bars of items opened, closed and merged per
// bucket over the chosen span, a marker at the moment shown, hover for the
// bucket's numbers, click to jump in and play, drag to loop a stretch. Bars
// before item-level history come from the daily totals, spread over each day,
// in a dimmer tone.

const SCALES = { "24h": [DAY, 36e5, "hourly"], "7d": [7 * DAY, 4 * 36e5, "4-hourly"], "30d": [30 * DAY, 12 * 36e5, "12-hourly"], all: [0, DAY, "daily"] };
const COUNTED = new Set(["opened", "reopened", "closed", "merged"]);
const bar = document.getElementById("rewind");
bar.innerHTML = `
  <div class="top">
    <button type="button" class="play" aria-label="replay">▶ replay</button>
    <div class="rates" role="group" aria-label="playback rate">${SPEEDS.map(([v, l]) => `<button type="button" data-speed="${v}">${l}</button>`).join("")}<button type="button" data-speed="0">held</button></div>
    <button type="button" class="live" aria-label="back to live">live</button>
    <button type="button" class="hide" aria-label="close history">▾</button>
  </div>
  <div class="mid">
    <div class="scales" role="group" aria-label="span">${Object.keys(SCALES).map((k) => `<button type="button" data-scale="${k}">${k}</button>`).join("")}</div>
    <span class="when" aria-live="polite"></span>
  </div>
  <div class="strip" tabindex="0" role="slider" aria-label="time" aria-valuetext="">
    <canvas></canvas><div class="tip" hidden></div><div class="scrub" hidden></div>
  </div>
  <div class="axis"><span></span><span></span><span></span></div>`;
const ui = {
  play: bar.querySelector(".play"), rates: bar.querySelector(".rates"), scrub: bar.querySelector(".scrub"), when: bar.querySelector(".when"), live: bar.querySelector(".live"),
  scales: bar.querySelector(".scales"), strip: bar.querySelector(".strip"), canvas: bar.querySelector("canvas"), tip: bar.querySelector(".tip"), axis: [...bar.querySelectorAll(".axis span")],
  hide: bar.querySelector(".hide"),
};
// History opens from the time in the status line, as a band at the bottom;
// the floor and the HUD shrink above it, so it never covers them.
const KEY = "floor.timeline.open";
let open = (() => { try { return localStorage.getItem(KEY) === "1"; } catch { return false; } })();
let placed = -1;
function place() {
  const h = open ? Math.round(Math.max(0, innerHeight - bar.getBoundingClientRect().top + 6)) : 0;
  if (h === placed) return;
  placed = h;
  document.documentElement.style.setProperty("--bar-h", `${h}px`);
  dispatchEvent(new Event("resize")); // the floor re-fits its viewport
}
new ResizeObserver(() => place()).observe(bar); // the bar grows when its readout wraps
function setOpen(v) {
  open = v;
  try { localStorage.setItem(KEY, v ? "1" : "0"); } catch {}
  if (v && !rewind.active) scale = "24h"; // open on the last day, ready to play
  bar.hidden = !v;
  paint();
  requestAnimationFrame(place);
}
export const openHistory = () => setOpen(!open);
let scale = "7d";
const historyStart = () => (state.days[0] ? dayStart(state.days[0].day) : HISTORY_START);
function windowOf(sc = scale) {
  const [span, size] = SCALES[sc], end = Date.now();
  // buckets start on round boundaries (whole hours, 4-hour and 12-hour marks, days)
  const start = Math.floor((span ? end - span : historyStart()) / size) * size;
  return { start, end, size };
}
// items opened, closed and merged per bucket: from event records where they
// exist, from the day's totals spread over the day before that
const cache = new Map(); // per span, keyed by the minute and how much data there is
function buckets(sc = scale) {
  const w = windowOf(sc), key = `${sc}|${Math.floor(w.end / 6e4)}|${rewind.events.length}|${state.days.length}`;
  if (cache.get(sc)?.key === key) return cache.get(sc).out;
  const out = [];
  for (let t = w.start; t < w.end; t += w.size) {
    const b = Math.min(w.end, t + w.size);
    let n = 0, daily = 0, oc = 0, om = 0, cl = 0, mg = 0;
    const cut = Math.max(t, Math.min(b, rewind.itemStart));
    if (cut > t) {
      for (let d = dayKey(t); dayStart(d) < cut; d = dayKey(dayStart(d) + DAY)) {
        const rec = state.days.find((x) => x.day === d);
        if (!rec) continue;
        const overlap = Math.min(cut, dayStart(d) + DAY) - Math.max(t, dayStart(d));
        daily += ((rec.opened || 0) + (rec.closed || 0) + (rec.merged || 0)) * (overlap / DAY);
      }
    }
    if (b > cut) for (const e of rewind.events.slice(after(rewind.events, cut - 1), after(rewind.events, b - 1))) {
      if (!COUNTED.has(e.kind)) continue;
      n++;
      if (e.kind === "opened" || e.kind === "reopened") byMaintainer(e) ? om++ : oc++; else if (e.kind === "merged") mg++; else cl++;
    }
    out.push({ t, b, n: n + daily, daily: daily > 0 && n === 0, oc, om, cl, mg });
  }
  cache.set(sc, { key, out });
  return out;
}

let loop = null, hover = null;
function draw() {
  const c = ui.canvas, r = ui.strip.getBoundingClientRect(), dpr = Math.min(2, devicePixelRatio || 1);
  if (!r.width) return;
  c.width = Math.round(r.width * dpr); c.height = Math.round(r.height * dpr);
  const g = c.getContext("2d"); g.setTransform(dpr, 0, 0, dpr, 0, 0); g.clearRect(0, 0, r.width, r.height);
  const w = windowOf(), bs = buckets(), max = Math.max(1, ...bs.map((x) => x.n));
  const X = (t) => ((t - w.start) / (w.end - w.start)) * r.width;
  const H = r.height - 2, bw = Math.max(1, r.width / bs.length - 1);
  if (loop) { g.fillStyle = "#ffffff14"; g.fillRect(X(loop.a), 0, X(loop.b) - X(loop.a), r.height); }
  for (const b of bs) {
    const h = b.n ? Math.max(2, (b.n / max) * (H - 4)) : 1;
    g.fillStyle = b === hover ? "#f4ead8" : b.daily ? "#ffffff42" : b.t + w.size <= (rewind.active ? rewind.t : Infinity) ? "#ffffffb3" : "#ffffff8c";
    g.fillRect(X(b.t), H - h, bw, h);
  }
  // where item-level history begins: a quiet seam
  if (rewind.itemStart > w.start && rewind.itemStart < w.end) {
    g.strokeStyle = "#ffffff30"; g.setLineDash([2, 3]); g.beginPath(); g.moveTo(X(rewind.itemStart) + 0.5, 0); g.lineTo(X(rewind.itemStart) + 0.5, H); g.stroke(); g.setLineDash([]);
  }
  // the moment shown: a line with a knob; at the right edge when live
  const at = rewind.active ? rewind.t : w.end, x = Math.min(r.width - 1, Math.max(1, X(at)));
  if (at >= w.start) {
    g.fillStyle = "#f4ead8"; g.fillRect(Math.round(x) - 1, 0, 2, H);
    g.beginPath(); g.arc(x, H - 1, 4, 0, Math.PI * 2); g.fill();
  }
  const label = (t) => new Date(t).toLocaleString([], scale === "24h" ? { hour: "numeric", minute: "2-digit" } : { month: "short", day: "numeric" });
  [w.start, (w.start + w.end) / 2, w.end].forEach((t, i) => (ui.axis[i].textContent = i === 2 ? "now" : label(t)));
  ui.strip.setAttribute("aria-valuetext", rewind.active ? fmt(rewind.t) : "live");
}

function paint() {
  ui.play.textContent = rewind.playing ? "❚❚ pause" : rewind.active ? "▶ play" : "▶ replay";
  ui.play.setAttribute("aria-label", rewind.playing ? "pause" : "replay");
  for (const b of ui.rates.children) b.setAttribute("aria-pressed", String(Number(b.dataset.speed) === (rewind.active && !rewind.playing ? 0 : rewind.speed)));
  ui.when.textContent = rewind.active ? `${fmt(rewind.t)}${rewind.t < rewind.itemStart ? " · per-day totals only" : ""}${loop ? " · looping" : ""}` : "now";
  ui.live.classList.toggle("on", !rewind.active);
  ui.live.textContent = rewind.active ? "back to live" : "● live";
  for (const b of ui.scales.children) b.setAttribute("aria-pressed", String(b.dataset.scale === scale));
  document.body.dataset.replay = rewind.active ? "1" : "";
  document.body.dataset.history = open ? "1" : "";
  hooks.paint?.();
  draw();
}
let lastUrl = 0;
function url(force = false) {
  if (!force && performance.now() - lastUrl < 1000) return;
  lastUrl = performance.now();
  const u = new URL(location.href);
  if (rewind.active) u.searchParams.set("t", new Date(rewind.t).toISOString()); else u.searchParams.delete("t");
  history.replaceState(null, "", u);
}
async function seek(t, { play = rewind.playing } = {}) {
  hooks.clear?.();
  await loadEvents();
  rewind.active = true; rewind.t = Math.max(historyStart(), Math.min(Date.now(), t)); rewind.playing = play;
  state.replayT = rewind.t;
  // keep the marker on screen: widen the span if the moment falls outside it
  if (rewind.t < windowOf().start) scale = Object.keys(SCALES).find((k) => !SCALES[k][0] || Date.now() - SCALES[k][0] <= rewind.t) || "all";
  paint(); url(true); hooks.refresh?.();
}
export function goLive() {
  hooks.clear?.(); loop = null;
  rewind.active = false; rewind.playing = false; state.replayT = null;
  paint(); url(true); hooks.refresh?.();
}

let lastFrame = 0, lastRefresh = 0, lastDraw = 0;
function frame(ts) {
  const dt = Math.min(0.25, (ts - (lastFrame || ts)) / 1000); lastFrame = ts;
  if (rewind.active && rewind.playing) {
    const t0 = rewind.t, t1 = Math.min(Date.now(), t0 + dt * rewind.speed * 1000);
    rewind.t = t1; state.replayT = t1;
    const crossed = rewind.events.slice(after(rewind.events, t0), after(rewind.events, t1));
    for (const e of crossed.slice(-30)) hooks.event?.(e);
    for (let d = dayKey(t0); dayStart(d) <= t1; d = dayKey(dayStart(d) + DAY)) {
      const s = dayStart(d);
      if (s > t0 && s < rewind.itemStart) { const rec = state.days.find((x) => x.day === d); if (rec) hooks.day?.(rec, Math.min(4000, DAY / rewind.speed)); }
    }
    if (ts - lastRefresh > 250) { lastRefresh = ts; hooks.refresh?.(); }
    if (loop && t1 >= loop.b) seek(loop.a, { play: true });
    else if (t1 >= Date.now() - 1000) goLive();
    if (ts - lastDraw > 100) { lastDraw = ts; paint(); }
    url();
  }
  requestAnimationFrame(frame);
}

// pointer on the strip: hover reads a bucket, a click jumps there and plays,
// a drag marks a stretch to loop
function bucketAt(clientX) {
  const r = ui.strip.getBoundingClientRect(), w = windowOf();
  const t = w.start + ((clientX - r.left) / r.width) * (w.end - w.start);
  return { t: Math.max(w.start, Math.min(w.end, t)), b: buckets().find((x) => t >= x.t && t < x.b) };
}
function showTip(b, clientX) {
  if (!b) { ui.tip.hidden = true; hover = null; draw(); return; }
  hover = b;
  const span = scale === "all" ? new Date(b.t).toLocaleDateString([], { month: "short", day: "numeric" }) : `${fmt(b.t)}–${new Date(b.b).toLocaleTimeString([], { hour: "numeric", minute: "2-digit" })}`;
  ui.tip.innerHTML = b.daily
    ? `<b>${Math.round(b.n)}</b> opened, closed or merged<br><span>${span} · from per-day totals, which don't say who opened what</span>`
    : `opened by contributors <b>${b.oc}</b> · by maintainers and bots <b>${b.om}</b><br>closed <b>${b.cl}</b> · merged <b>${b.mg}</b><br><span>${span}</span>`;
  ui.tip.hidden = false;
  const r = ui.strip.getBoundingClientRect();
  ui.tip.style.left = `${Math.max(0, Math.min(r.width - ui.tip.offsetWidth, clientX - r.left - ui.tip.offsetWidth / 2))}px`;
  draw();
}
// A finger scrubs: dragging snaps the moment to each bucket's start, with the
// time shown large above the finger, and a tap jumps to that bucket and holds.
// A mouse hovers for numbers, clicks to jump and play, and drags to loop.
let press = null, scrubbed = null;
const showScrub = (t, x) => {
  ui.scrub.hidden = false; ui.scrub.textContent = fmt(t);
  const r = ui.strip.getBoundingClientRect();
  ui.scrub.style.left = `${Math.max(0, Math.min(r.width - ui.scrub.offsetWidth, x - r.left - ui.scrub.offsetWidth / 2))}px`;
};
function initStrip() {
  ui.strip.addEventListener("pointerdown", (e) => { press = { x: e.clientX, t: bucketAt(e.clientX).t, touch: e.pointerType !== "mouse" }; scrubbed = null; ui.strip.setPointerCapture(e.pointerId); });
  ui.strip.addEventListener("pointermove", (e) => {
    const at = bucketAt(e.clientX);
    if (press?.touch) {
      if (Math.abs(e.clientX - press.x) <= 6 && !scrubbed) return;
      const t = at.b ? at.b.t : at.t;
      if (t !== scrubbed) { scrubbed = t; navigator.vibrate?.(4); seek(t, { play: false }); }
      showScrub(t, e.clientX);
      return;
    }
    if (press && Math.abs(e.clientX - press.x) > 6) { loop = { a: Math.min(press.t, at.t), b: Math.max(press.t, at.t) }; draw(); }
    showTip(at.b, e.clientX);
  });
  ui.strip.addEventListener("pointerup", (e) => {
    if (!press) return;
    const dragged = Math.abs(e.clientX - press.x) > 6, at = bucketAt(e.clientX), touch = press.touch;
    press = null; ui.scrub.hidden = true;
    if (touch) { showTip(null); if (!scrubbed) seek(at.b ? at.b.t : at.t, { play: false }); scrubbed = null; return; }
    if (dragged && loop && loop.b - loop.a > 6e4) seek(loop.a, { play: true });
    else { loop = null; seek(at.b ? at.b.t : at.t, { play: true }); }
  });
  ui.strip.addEventListener("pointerleave", () => { if (!press) showTip(null); });
  // arrow keys step a bucket; space plays and pauses
  ui.strip.addEventListener("keydown", (e) => {
    const step = SCALES[scale][1];
    if (e.key === "ArrowLeft" || e.key === "ArrowRight") { e.preventDefault(); seek((rewind.active ? rewind.t : Date.now()) + (e.key === "ArrowLeft" ? -step : step), { play: false }); }
    else if (e.key === " ") { e.preventDefault(); ui.play.click(); }
    else if (e.key === "Escape" && loop) { loop = null; paint(); }
  });
}

export async function initRewind(h) {
  hooks = h;
  ui.rates.addEventListener("click", (e) => {
    const v = Number(e.target.dataset?.speed); if (!Number.isFinite(v) || !e.target.dataset.speed) return;
    if (v === 0) { if (rewind.active) { rewind.playing = false; paint(); url(true); } return; }
    rewind.speed = v;
    if (!rewind.active) return seek(windowOf().start, { play: true });
    rewind.playing = true; paint(); url(true); hooks.refresh?.();
  });
  ui.scales.addEventListener("click", (e) => { const k = e.target.dataset?.scale; if (k) { scale = k; showTip(null); paint(); } });
  ui.play.addEventListener("click", async () => {
    if (!rewind.active) return seek(windowOf().start, { play: true });
    rewind.playing = !rewind.playing; paint(); url(true); hooks.refresh?.();
  });
  ui.live.addEventListener("click", () => rewind.active && goLive());
  ui.hide.addEventListener("click", () => setOpen(false));
  initStrip();
  addEventListener("resize", () => open && draw());
  setInterval(() => !rewind.playing && open && draw(), 30e3); // the window's right edge is now
  const t = Date.parse(new URL(location.href).searchParams.get("t") || "");
  if (Number.isFinite(t)) open = true; // a shared moment opens on the timeline
  bar.hidden = !open;
  paint();
  requestAnimationFrame(place);
  requestAnimationFrame(frame);
  if (Number.isFinite(t)) await seek(t, { play: false });
  else { await loadEvents(); paint(); hooks.refresh?.(); }
}
export const replayLabel = () => (rewind.active ? `replaying ${fmt(rewind.t)}` : "");
