import { T, Rig, Rides, U, cornersOf } from "./engine.js";
import { groupOf, byNumber, parts, crew, piles, quiet, colorOf, D, flow, owners, groups, heat, weight, offFloor, spots, update, setPlan } from "./model.js";
import { alerts, findAlerts } from "./alerts.js";
import { build } from "./iso.js";
import { ui, paint, say } from "./ui.js";
import { state } from "./data.js";
import { loadFeed, listen } from "./feed.js";
import { readPlan } from "./plan.js";
await Promise.all([document.fonts.load('700 96px "Fira Sans"'), document.fonts.load('800 96px "Fira Sans"')]);
const canvas = document.getElementById("view"), stage = document.getElementById("stage"), header = document.querySelector("header"), still = matchMedia("(prefers-reduced-motion: reduce)").matches;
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
function size(snap, keep) { const w = stage.clientWidth, h = stage.clientHeight; if (!w || !h) return; r.setSize(w, h, false); if (!rig) return; rig.resize(w, h); const ph = pinPx(); S.marks?.forEach((m) => { const k = (ph * 2 * Math.tan((S.fov * Math.PI) / 360)) / h; m.scale.set(k * 0.8 * m.k, k * m.k, 1); }); rig.inset = { t: header.offsetHeight + 6, b: 6, l: 4, r: 4 }; S.group.traverse((o) => o.material?.uniforms?.asp && (o.material.uniforms.asp.value = w / h)); if (!keep) frame(); if (snap) rig.step(0, true); dirty = true; }
function frame() {
  const b = sel?.kind === "part" ? [S.boxes[sel.id]] : sel?.kind === "crew" ? [S.crewBoxes[sel.id], ...(S.crewFrame?.(sel.id) || [])] : sel?.kind === "owner" && S.boxes[`owner:${sel.id}`] ? [S.boxes[`owner:${sel.id}`]] : sel?.kind === "item" ? [S.boxes[spots.get(+sel.id)]] : null;
  if (b?.[0]) rig.frame(b.filter(Boolean).flatMap(cornersOf), { ...S.close, ...(sel.kind === "crew" ? { pad: S.close.crewPad || 1.15, az: S.home.az, el: S.home.el } : {}) }); else rig.frame(S.home.points, { az: S.home.az, el: S.home.el, pad: S.home.pad || 1 });
  rig.near = S.near || 8; rig.cam.near = S.near ? S.near / 3 : 0.5; rig.cam.updateProjectionMatrix(); rig.far = Math.max(rig.want.d * 1.2, rig.far0 || 0); if (!sel) rig.far0 = rig.want.d * 1.1;
}
function apply() {
  S.select(sel?.kind === "crew" || sel?.kind === "part" ? sel.id : null);
  const test = sel?.kind === "owner" ? (x) => groupOf.get(x.n)?.owner === sel.id : sel?.kind === "group" ? (x) => groupOf.get(x.n)?.id === sel.id : sel?.kind === "pressure" ? (x) => x.pr === (sel.id === "prs") : sel?.kind === "item" ? (x) => x.n === +sel.id : null; S.crates.forEach((c) => c.pickOut(test)); dirty = true;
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
  for (const k in S.crewBoxes) test(S.crewBoxes[k], { kind: "crew", id: k }, 0);
  if (best.s) return best.s; for (const k in S.boxes) test(S.boxes[k], k.includes(":") ? { kind: "owner", id: k.split(":")[1] } : { kind: "part", id: k });
  const px = (S.crates[0].places[0].s * b.height) / (2 * Math.tan((rig.cam.fov * Math.PI) / 360) * rig.now.d); if (px > (e.pointerType === "mouse" ? 14 : 30)) for (const c of S.crates) { const q = ray.intersectObject(c)[0]; if (q) return { kind: "item", id: String(c.places[q.instanceId].item.n) }; }
  return best.s;
}
let last = performance.now(), t = 0, lit = true;
r.shadowMap.autoUpdate = false; // the light never moves, so shadows are redrawn only when something that casts one does
r.setAnimationLoop((now) => {
  if (!S || document.hidden) return void (last = now);
  const live = !still && (rides.live.length > 0 || S.moving), stirred = live || S.crates.some((c) => c.moving), on = state.feed === "live", drift = !still && (on || S.drifting);
  // belts idling on their own don't need every frame
  if (drift && !stirred && !dirty && now - last < 30) return;
  const dt = Math.min(0.05, (now - last) / 1000), go = rig.step(dt, still); last = now;
  if (!go && !stirred && !drift && !dirty) return;
  const cp = (S.crates[0].places[0].s * stage.clientHeight) / (2 * Math.tan((rig.cam.fov * Math.PI) / 360) * rig.now.d); U.ink.value = Math.min(1, Math.max(0, (cp - (S.inkAt ?? 17)) / 6));
  if (live) t += dt, rides.step(dt); S.crates.forEach((c) => c.step(still ? 1 : dt)); if (!still) S.tick(t, dt), S.drift(dt, on);
  if (stirred || lit) r.shadowMap.needsUpdate = true, lit = stirred;
  r.render(scene, rig.cam); dirty = go || stirred;
});
// the floor is redrawn only when something on it changed; the words are redrawn every time
function refresh() {
  const was = new Map(spots), had = new Map(byNumber); update(); findAlerts(); paint(); say(); move(was, had);
  const now = JSON.stringify([Object.values(piles).map((l) => l.map((x) => [x.n, x.labels, quiet(x)])), Object.values(parts).map((p) => p.n), crew["fix-batch"].n, owners, alerts.map((a) => [a.id, a.level]), D.plan, flow.edges, [...spots], heat, weight]);
  if ((sel?.kind === "item" && !byNumber.has(+sel.id)) || (sel?.kind === "group" && !groups.some((g) => g.id === sel.id))) sel = null;
  face.show(sel, true);
  if (now !== drawn) { drawn = now; open(!!S); }
}
let due = null; const soon = () => (due ??= setTimeout(() => { due = null; refresh(); }, 2000));
// The only thing that sets a crate moving: a record that came in just now about that item.
// Everything else (loading, catching up, the clock) puts crates where they are without a ride.
const news = new Map();
function heard(n, kind) { if (n == null || still || document.hidden || !S) return soon(); news.set(n, kind); clearTimeout(due); due = setTimeout(() => { due = null; refresh(); }, 100); }
function move(was, had) {
  if (!news.size) return;
  for (const [n, kind] of news) {
    const from = was.get(n) ?? (kind === "reopened" ? "closed" : null), to = spots.get(n) ?? (kind === "merged" || kind === "closed" ? kind : null);
    if (!to || (!from && to === kind)) continue;
    if (from !== to) rides.add({ n, from, to, start: S.spot(n), color: colorOf(byNumber.get(n) || had.get(n)) });
    else if (kind !== "run") S.crates.forEach((c) => c.hop(n)); // a run's heartbeat only says it's still going
  }
  news.clear(); rides.hide(); dirty = true;
}
document.addEventListener("visibilitychange", () => { if (document.hidden) news.clear(), rides.clear(); });
// ?d= opens a card: kind:id, or a link from the old floor (station:, yard:, item:)
function linked() {
  const [kind, id = ""] = (new URLSearchParams(location.search).get("d") || "").split(":"), k = { store: "issues", queue: "ready", gated: "gate", press: "merged", recycle: "closed" }[id] || id;
  if (["part", "crew", "station", "yard"].includes(kind)) return crew[k] ? { kind: "crew", id: k } : parts[k] ? { kind: "part", id: k } : null;
  if (kind === "item") return byNumber.has(+id) ? { kind, id } : null;
  if (kind === "owner") return owners[id] ? { kind, id } : null;
  if (kind === "group") return groups.some((g) => g.id === id) ? { kind, id } : null;
  if (kind === "pressure") return ["prs", "issues"].includes(id) ? { kind, id } : null;
  if (kind === "job") return offFloor[id] ? { kind, id } : null;
  return ["alerts", "waiting", "latest", "crewlist", "key"].includes(kind) ? { kind, id: "" } : null;
}
if (new URLSearchParams(location.search).has("t")) location.replace(`./history/${location.search}`);
for (let wait = 5e3; ; wait = Math.min(60e3, wait * 2)) {
  try { await loadFeed(); break; } catch (err) { console.warn("[floor]", err); document.getElementById("sub").textContent = "couldn't read the records. trying again"; await new Promise((go) => setTimeout(go, wait)); }
}
refresh(); const first = linked(); if (first) pick(first);
listen({
  onEvent: (e, isNews) => { if (isNews && e.kind === "release" && !still) S.poke("pad"); if (isNews) heard(e.num, e.kind); else soon(); },
  onSignal: (run, isNews) => { if (isNews) for (const n of run?.numbers || []) heard(n, "run"); soon(); },
  onStatus: say, onSnapshot: soon, onPlan: (rec) => { const next = readPlan(rec); if (next) setPlan(next), soon(); },
});
setInterval(soon, 6e4); setInterval(say, 1e4);
window.floor = { pick, rides, get S() { return S; }, get rig() { return rig; }, r };
