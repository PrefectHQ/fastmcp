import { T, Rig, Rides, U, cornersOf } from "./engine.js";
import { D, INK, entry, groupOf, byNumber, parts, sections, jobs, piles, quiet, colorOf, groups, heat, spots, working, update } from "./model.js";
import { alerts, findAlerts } from "./alerts.js";
import { build } from "./iso.js";
import { ui, paint, say } from "./ui.js";
import { state } from "./data.js";
import { loadFeed, listen } from "./feed.js";
import { rewind, initRewind, openHistory } from "./rewind.js";
await Promise.all([document.fonts.load('700 96px "Geist Mono"'), document.fonts.load('800 96px "Geist Mono"')]);
const canvas = document.getElementById("view"), stage = document.getElementById("stage"), still = matchMedia("(prefers-reduced-motion: reduce)").matches;
const r = new T.WebGLRenderer({ canvas, antialias: true, powerPreference: "high-performance" });
r.setPixelRatio(Math.min(devicePixelRatio, 2)); r.shadowMap.enabled = true; r.shadowMap.type = T.PCFShadowMap; r.toneMapping = T.ACESFilmicToneMapping; r.toneMappingExposure = 1.12;
let S, scene, rig, sel = null, upright = null, dirty = true, drawn = "";
const rides = new Rides(0.8);
const face = ui({ sel: pick });
const isUp = () => stage.parentElement.clientWidth < stage.parentElement.clientHeight;
// builds the floor from the current records. `keep` leaves the camera where the viewer put it
function open(keep = false) {
  const up = isUp(); upright = up;
  scene?.remove(rides.group); scene?.traverse((o) => { o.geometry?.dispose(); o.shadow?.dispose?.(); o.material?.map?.dispose(); if (o.isInstancedMesh) o.dispose(); });
  S = build(up); scene = new T.Scene(); scene.background = new T.Color("#0c1822"); scene.add(S.group, new T.HemisphereLight(...S.hemi));
  const sun = new T.DirectionalLight(S.sun.color, S.sun.k), c = S.limit.getCenter(new T.Vector3()), h = S.size * 0.62; sun.position.set(...S.sun.pos).add(c); sun.target.position.copy(c); sun.castShadow = true; sun.shadow.mapSize.set(2048, 2048); Object.assign(sun.shadow.camera, { left: -h, right: h, top: h, bottom: -h, near: 0.1, far: 200 }); sun.shadow.bias = -0.0006; sun.shadow.normalBias = 0.05; sun.shadow.radius = 4; scene.add(sun, sun.target);
  if (!keep) rig = new Rig(S.fov); rig.ground = S.ground; rig.limit = S.limit;
  scene.add(rides.group); rides.use(S);
  size(!keep, keep); apply(); lit = true;
}
function size(snap, keep) { const w = stage.clientWidth, h = stage.clientHeight; if (!w || !h) return; r.setSize(w, h, false); if (!rig) return; rig.resize(w, h); const ph = pinPx(); S.marks?.forEach((m) => { const k = (ph * 2 * Math.tan((S.fov * Math.PI) / 360)) / h; m.scale.set(k * 0.8 * m.k, k * m.k, 1); }); rig.inset = { t: 6, b: 6, l: 4, r: 4 }; S.group.traverse((o) => o.material?.uniforms?.asp && (o.material.uniforms.asp.value = w / h)); if (!keep) frame(); if (snap) rig.step(0, true); dirty = true; }
function frame() {
  const k = sel?.kind === "item" ? spots.get(+sel.id) : sel?.kind === "part" ? sel.id : sel?.kind === "group" ? groups.find((g) => g.id === sel.id)?.at : sel?.kind === "job" ? jobs.get(sel.id)?.at : null, b = [S.boxes[k], S.boxes[`${k}_y`]].filter(Boolean);
  if (b.length) rig.frame(b.flatMap(cornersOf), S.close); else rig.frame(S.home.points, { az: S.home.az, el: S.home.el, pad: S.home.pad || 1 });
  rig.near = S.near || 8; rig.cam.near = S.near ? S.near / 3 : 0.5; rig.cam.updateProjectionMatrix(); rig.far = Math.max(rig.want.d * 1.2, rig.far0 || 0); if (!sel) rig.far0 = rig.want.d * 1.1;
}
function apply() {
  S.select(sel?.kind === "part" ? sel.id : null);
  const test = sel?.kind === "part" && piles[sel.id] ? (x) => spots.get(x.n) === sel.id : sel?.kind === "group" ? (x) => groupOf.get(x.n)?.id === sel.id : sel?.kind === "pressure" ? (x) => x.pr === (sel.id === "prs") : sel?.kind === "item" ? (x) => x.n === +sel.id : null; S.crates.forEach((c) => c.pickOut(test)); dirty = true;
}
function pick(s) { sel = s; face.show(s); const u = new URL(location.href); if (s) u.searchParams.set("d", `${s.kind}:${s.id}`); else u.searchParams.delete("d"); history.replaceState(null, "", u); apply(); size(); }
new ResizeObserver(() => { if (!S) return; if (isUp() !== upright) open(); else size(); }).observe(stage); 
// touch: one finger pans, two zoom, a tap picks
const roam = () => (document.getElementById("back").hidden = !!sel);
const ptr = new Map(); let moved = 0, gap = 0;
canvas.addEventListener("pointerdown", (e) => { canvas.setPointerCapture(e.pointerId); ptr.set(e.pointerId, [e.clientX, e.clientY]); if (ptr.size === 1) moved = 0; gap = 0; });
canvas.addEventListener("pointermove", (e) => { const p = ptr.get(e.pointerId); if (!p) { if (e.pointerType === "mouse") canvas.style.cursor = hit(e) ? "pointer" : "grab"; return; } const dx = e.clientX - p[0], dy = e.clientY - p[1]; moved += Math.hypot(dx, dy); ptr.set(e.pointerId, [e.clientX, e.clientY]); if (moved > 6) roam(), rig.pan(dx / ptr.size, dy / ptr.size); if (ptr.size === 2) { const [a, b] = [...ptr.values()], d = Math.hypot(a[0] - b[0], a[1] - b[1]); if (gap) rig.zoom(gap / d); gap = d; } dirty = true; });
const up = (e) => { if (!ptr.delete(e.pointerId)) return; gap = 0; };
canvas.addEventListener("pointerup", up); canvas.addEventListener("pointercancel", up);
// a tap acts on click, not on lift: the pane opens under the finger, and a late click would press whatever lands there
canvas.addEventListener("click", (e) => { if (moved > 6) return; const h = hit(e); if (h) pick(h); });
canvas.addEventListener("wheel", (e) => { e.preventDefault(); roam(); if (e.ctrlKey || Math.abs(e.deltaY) >= 40) rig.zoom(Math.exp(e.deltaY * (e.ctrlKey ? 0.01 : 0.0014))); else rig.pan(-e.deltaX, -e.deltaY); dirty = true; }, { passive: false });
const pinPx = () => (stage.clientWidth < 600 ? 34 : 46);
const ray = new T.Raycaster(), tmp = new T.Vector3();
function hit(e) {
  if (!S) return null; const b = canvas.getBoundingClientRect(); ray.setFromCamera(new T.Vector2(((e.clientX - b.left) / b.width) * 2 - 1, 1 - ((e.clientY - b.top) / b.height) * 2), rig.cam);
  let near = 26, mark = null; for (const m of S.marks || []) { tmp.copy(m.position).project(rig.cam); const d = Math.hypot(b.left + ((tmp.x + 1) / 2) * b.width - e.clientX, b.top + ((1 - tmp.y) / 2) * b.height - pinPx() * 0.6 * m.k - e.clientY); if (d < near) near = d, mark = m.to; } if (mark) return mark;
  const best = { d: 1e9, s: null }, test = (box, s, slack = 0) => { const q = ray.ray.intersectBox(box.clone().expandByScalar(slack), tmp); if (q) { const d = q.distanceTo(ray.ray.origin) - slack * 2; if (d < best.d) Object.assign(best, { d, s }); } };
  for (const k in S.boxes) test(S.boxes[k], { kind: "part", id: k.replace(/_y$/, "") });
  const px = ((S.crates[0].places[0]?.s ?? 0.6) * b.height) / (2 * Math.tan((rig.cam.fov * Math.PI) / 360) * rig.now.d); if (px > (e.pointerType === "mouse" ? 14 : 30)) for (const c of S.crates) { const q = ray.intersectObject(c)[0]; if (q && c.places[q.instanceId].item.n > 0) return { kind: "item", id: String(c.places[q.instanceId].item.n) }; }
  return best.s;
}
let last = performance.now(), t = 0, lit = true;
r.shadowMap.autoUpdate = false; // the light never moves, so shadows are redrawn only when something that casts one does
r.setAnimationLoop((now) => {
  if (!S || document.hidden) return void (last = now);
  const live = !still && (rides.live.length > 0 || S.moving), stirred = live || S.crates.some((c) => c.moving), on = rewind.active ? rewind.playing : state.feed === "live", drift = !still && (on || S.drifting);
  // belts idling on their own don't need every frame
  if (drift && !stirred && !dirty && now - last < 30) return;
  const dt = Math.min(0.05, (now - last) / 1000), go = rig.step(dt, still); last = now;
  if (!go && !stirred && !drift && !dirty) return;
  const cp = ((S.crates[0].places[0]?.s ?? 0.6) * stage.clientHeight) / (2 * Math.tan((rig.cam.fov * Math.PI) / 360) * rig.now.d); U.ink.value = Math.min(1, Math.max(0, (cp - (S.inkAt ?? 17)) / 6));
  if (live) t += dt, rides.step(dt); S.crates.forEach((c) => c.step(still ? 1 : dt)); if (!still) S.tick(t, dt), S.drift(dt, on);
  if (stirred || lit) r.shadowMap.needsUpdate = true, lit = stirred;
  r.render(scene, rig.cam); dirty = go || stirred;
});
// the floor is redrawn only when something on it changed; the words are redrawn every time
function refresh() {
  const was = new Map(spots), had = new Map(byNumber); update(); findAlerts(); paint(); say(); move(was, had);
  const now = JSON.stringify([Object.values(piles).map((l) => l.map((x) => [x.n, x.labels, quiet(x)])), Object.entries(parts).map(([k, p]) => [k, p.name, p.n]), alerts.map((a) => [a.at, a.level]), heat]);
  const gone = { item: () => !byNumber.has(+sel.id), group: () => !groups.some((g) => g.id === sel.id), part: () => !parts[sel.id], job: () => !jobs.has(sel.id) };
  if (gone[sel?.kind]?.()) sel = null;
  face.show(sel, true);
  if (now !== drawn) { drawn = now; open(!!S); }
  for (const n of stayed.splice(0)) S.crates.forEach((c) => c.hop(n));
}
let due = null; const soon = () => rewind.active || (due ??= setTimeout(() => { due = null; refresh(); }, 2000));
// The only thing that sets a crate moving: a record that came in just now about that item.
// Everything else (loading, catching up, the clock) puts crates where they are without a ride.
const news = new Map();
function heard(n, kind) { if (rewind.active) return; if (n == null || still || document.hidden || !S) return soon(); news.set(n, kind); clearTimeout(due); due = setTimeout(() => { due = null; refresh(); }, 100); }
function move(was, had) {
  if (rewind.active) return replayed(was, had);
  if (!news.size) return;
  for (const [n, kind] of news) {
    const from = was.get(n) ?? (kind === "reopened" ? "closed" : null), to = spots.get(n) ?? (kind === "merged" || kind === "closed" ? kind : null);
    if (!to || (!from && to === kind)) continue;
    if (from !== to) rides.add({ n, from, to, start: S.spot(n), color: colorOf(byNumber.get(n) || had.get(n)) });
    else if (kind !== "run") S.crates.forEach((c) => c.hop(n)); // a run's heartbeat only says it's still going
  }
  news.clear(); rides.hide(); dirty = true;
}
// While history plays, every item that changed places since the last look rides there, up to as many as the belts can show.
const MOST = 40, MOVES = new Set(["opened", "reopened", "merged", "closed"]); let stayed = [];
function replayed(was, had) {
  if (rewind.playing && !still) for (const n of new Set([...was.keys(), ...spots.keys(), ...news.keys()])) {
    const kind = news.get(n), from = was.get(n) ?? (kind === "reopened" ? "closed" : entry), to = spots.get(n) ?? (kind === "merged" || kind === "closed" ? kind : null);
    if (!(n > 0) || !to) continue;
    if (was.get(n) === to) { if (kind) stayed.push(n); continue; }
    if (from === to || rides.live.length >= MOST) continue;
    rides.add({ n, from, to, start: S.spot(n), color: colorOf(byNumber.get(n) || had.get(n) || { labels: [] }) });
  }
  news.clear(); rides.hide(); dirty = true;
}
// A day from before item-level history: its flow rides the floor as unlabeled crates, spread over the time the day
// takes to play, so busy days look busy. At most 40 crates a day.
const waiting = new Set(); let unnamed = 0;
function rideDay(rec, ms) {
  if (still || !S) return;
  const f = rec.flow || {}, merged = rec.merged || 0, yard = (k) => sections.find((s) => s.groups.includes(D.like[k].like || D.like[k].id))?.id || entry, out = f.ready?.out || 0;
  const all = [[f.issues?.in, entry, yard("issues"), INK.none], [f.issues?.out, yard("issues"), "closed", INK.none], [f.ready?.in, entry, yard("ready"), INK.pr], [Math.min(merged, out || merged), yard("ready"), "merged", INK.pr], [out - merged, yard("ready"), "closed", INK.pr], [f.gate?.in, null, yard("gated"), INK.pr]].flatMap(([n, from, to, color]) => Array.from({ length: Math.max(0, n || 0) }, () => ({ from, to, color })));
  const step = Math.max(1, all.length / MOST), mix = (i) => (i * 0.618034) % 1;
  all.filter((_, i) => i % step < 1).map((c, i) => [mix(i), c]).sort((a, b) => a[0] - b[0]).forEach(([, c], i, list) => { const id = setTimeout(() => { waiting.delete(id); if (rides.live.length < MOST) rides.add({ n: --unnamed - 1e6, ...c }), dirty = true; }, (i / list.length) * ms); waiting.add(id); });
}
const clearRides = () => { news.clear(); rides.clear(); waiting.forEach(clearTimeout); waiting.clear(); dirty = true; };
document.addEventListener("visibilitychange", () => { if (document.hidden) news.clear(), rides.clear(); });
// ?d= opens a card: kind:id
function linked() {
  const [kind, id = ""] = (new URLSearchParams(location.search).get("d") || "").split(":");
  if (kind === "part") return parts[id] ? { kind, id } : null;
  if (kind === "item") return byNumber.has(+id) ? { kind, id } : null;
  // a link from the floor before this one: whose move it was
  if (kind === "owner") { const s = sections.find((x) => x.acts === id); return s ? { kind: "part", id: s.id } : null; }
  if (kind === "group") return groups.some((g) => g.id === id) ? { kind, id } : null;
  if (kind === "pressure") return ["prs", "issues"].includes(id) ? { kind, id } : null;
  if (kind === "job" || kind === "crew") return jobs.has(id) ? { kind: "job", id } : null;
  return ["alerts", "receipts", "waiting", "latest", "jobs", "key"].includes(kind) ? { kind, id: "" } : null;
}
for (let wait = 5e3; ; wait = Math.min(60e3, wait * 2)) {
  try { await loadFeed(); break; } catch (err) { console.warn("[floor]", err); document.getElementById("sub").textContent = "couldn't read the records. trying again"; await new Promise((go) => setTimeout(go, wait)); }
}
refresh(); const first = linked(); if (first) pick(first);
listen({
  onEvent: (e, isNews) => { if (isNews && e.kind === "release" && !still) S.poke("pad"); if (isNews) heard(e.num, e.kind); else soon(); },
  onSignal: (run, isNews) => { if (isNews) for (const n of run?.numbers || []) heard(n, "run"); soon(); },
  onStatus: say, onSnapshot: soon,
});
setInterval(soon, 6e4); setInterval(say, 1e4);
document.addEventListener("click", (e) => e.target.closest("[data-history-toggle]") && openHistory());
initRewind({ refresh, event: (e) => e.num != null && (MOVES.has(e.kind) || !news.has(e.num)) && news.set(e.num, e.kind), day: rideDay, clear: clearRides });
window.floor = { pick, rides, get S() { return S; }, get rig() { return rig; }, r, rewind };
