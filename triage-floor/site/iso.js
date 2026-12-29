// The floor: one building for each section of triage with its open items in a yard beside it, then what comes out.
// Which sections there are, their names and what is in them come from the records; this file only knows where to put each id.
import { T, V, Kit, sign, halo, way, crates, contact, sky, paint, box3, Spring, setLamps } from "./engine.js";
import { make, WALLS } from "./stations.js";
import { Belts, outside, TOP } from "./belts.js";
import { parts, sections, sectionOf, piles, colorOf, quiet, working, heat } from "./model.js";
import { alerts, alertsAt } from "./alerts.js";
const BG = { red: "rgba(176,36,24,.95)", amber: "rgba(150,88,0,.95)" }, flag = (id) => BG[alertsAt(id)[0]?.level];
const { min, max, floor, ceil, PI, abs } = Math;

const LOOK = { az: -0.16, azUp: -0.1, el: 0.77, sky: ["#0d1f22", "#16393b", "#2c5a55", 0.5], land: "#2f5a43", slab: "#41654f", paving: "#858a90", trees: 46, sun: [-46, 27, 34], sunC: "#dbe3ee", sunK: 2.1, hemi: ["#8ea4bf", "#2a2a26", 1.15], lamp: 0.7, yard: "#4a3d2e", fence: "#b9ab8c", road: "#2c3a3c" };

// where each section's building goes, and its yard: [x, z, yard's width, yard's x, yard's z, rows]. across on a wide screen, two columns on a tall one
const T0 = -6.6, L0 = 7.2, S = 7.4;
const WIDE = { arriving: [0, 0, 3.2, 0, 3.1], checking: [6.6, 0, 3.2, 6.6, 3.1], deciding: [13.6, 0, 6.1, 13.6, 4], writing: [21.4, T0, 4, 25.4, T0], asking: [39.8, T0, 8.2, 33.6, T0, 6], answering: [21.4, L0, 4, 25.4, L0], holding: [31.4, L0, 6.1, 36.5, L0], watching: [13.6, T0 - 0.4] };
const TALL = { arriving: [0, 0, 4, -4.3, 0], checking: [0, S, 4, -4.3, S], deciding: [0, 2 * S, 4.7, -4.6, 2 * S, 6], writing: [0, 3 * S, 4, -4.3, 3 * S], answering: [7, 0, 4.7, 11.6, 0], holding: [7, S, 4.7, 11.6, S, 6], asking: [7, 2 * S, 6.1, 12.3, 2 * S, 6], watching: [0, 4 * S] };
const OUT = { true: { merged: [7, 3 * S], pad: [13.4, 3 * S], closed: [7, 4 * S] }, false: { merged: [46, T0], pad: [51.8, T0], closed: [46, L0] } };
const yardOf = (k) => `${k}_y`;
function layout(up) {
  const B = {}, Y = {}, at = up ? TALL : WIDE; let spare = 0;
  for (const { id, yard } of sections) {
    // a section this page has no place for yet gets one past the end
    const [x, z, w, yx, yz, deep = 5] = at[id] || (up ? [0, (5 + spare++) * S, 4, -4.3, (4 + spare) * S] : [52 + 8 * spare++, L0, 4, 44 + 8 * spare, L0 + 3.1]);
    B[id] = { x, z }; if (!yard) continue;
    const c = floor((w - 0.35) / 0.72), rows = min(deep, ceil(piles[id].length / c));
    Y[yardOf(id)] = [w, max(1.6, rows * 0.72 + 0.45)]; B[yardOf(id)] = { x: yx, z: yz };
  }
  for (const [k, [x, z]] of Object.entries(OUT[up])) B[k] = { x, z };
  return { B, Y, trunk: up ? 3.5 : 0 };
}

// the building each section gets. the rest are drawn as themselves
const KIND = { arriving: "intake", checking: "agent", deciding: "batch", writing: "code", asking: "desk", answering: "dock", holding: "memory", watching: "labeler" };
const kindOf = (k) => KIND[k] || (sectionOf.has(k) ? "code" : k);

export function build(up) {
  const L = LOOK, g = new T.Group(), { B, Y, trunk } = layout(up), boxes = {}, P = {}, lamps = [];
  const bs = Object.entries(B), half = (k) => (Y[k]?.[0] ?? 3.4) / 2, x0 = min(...bs.map(([k, b]) => b.x - half(k))) - 1.5, x1 = max(...bs.map(([k, b]) => b.x + half(k))) + 1.5, z0 = min(...bs.map(([k, b]) => b.z - (Y[k]?.[1] ?? 2.8) / 2)) - 1, z1 = max(...bs.map(([k, b]) => b.z + (Y[k]?.[1] ?? 2.8) / 2)) + 2.6, W = x1 - x0, H = z1 - z0, cx = (x0 + x1) / 2, cz = (z0 + z1) / 2;
  g.add(sky(...L.sky));
  if (L.land) { const land = new T.Mesh(new T.PlaneGeometry(400, 400).rotateX(-PI / 2).translate(cx, -0.7, cz), new T.MeshStandardMaterial({ color: L.land, roughness: 1 })); land.receiveShadow = true; g.add(land); }
  const slab = new Kit(); slab.box(W, 1.4, H, L.slab, cx, -0.74, cz, { r: 0.4 }); g.add(slab.mesh());
  // paving only where work passes: a pad under every stop, as deep as the deepest in its row, so a row's pads run together with straight edges
  const pave = new Kit(), deep = (z) => max(...bs.filter(([, b]) => abs(b.z - z) < 0.1).map(([k]) => Y[k]?.[1] ?? 2.8)); for (const [k, b] of bs) {
    const w = half(k) + (up ? 1.2 : 0.95), d = deep(b.z) / 2 + 1.45, l = max(x0 + 0.45, b.x - w), r = min(x1 - 0.45, b.x + w), t = max(z0 + 0.45, b.z + 0.35 - d), n = min(z1 - 0.45, b.z + 0.35 + d);
    pave.box(r - l, 0.1, n - t, L.paving, (l + r) / 2, -0.04, (t + n) / 2, { r: 0.04 });
  }
  g.add(pave.mesh(paint({ rough: 0.95, grain: 0.75, tile: 1.6 })));
  g.add(contact(bs.map(([k, b]) => (Y[k] ? [b.x, b.z, ...Y[k]] : [b.x, b.z, 3, 2.6])), W, H, cx, cz, 0.03));
  if (L.trees) trees(g, L.trees, [x0, x1, z0, z1], L.az);

  const tilt = -L.el * 0.92, plate = (text, n, x, z, h, o) => { const m = sign(text, n, h, o); m.rotation.x = tilt; m.position.set(x, 0.14 + (h * 1.5 * Math.sin(-tilt)) / 2 * 0.9, z); m.renderOrder = 6; g.add(m); return m; };
  const main = (k) => sectionOf.get(k)?.acts === "maintainer";
  for (const [k, b] of bs) {
    const y = Y[k];
    if (y) {
      const f = new Kit(), hot = heat[k.slice(0, -2)], tone = (c) => (hot ? `#${new T.Color(c).lerp(new T.Color(hot.c), hot.k).getHexString()}` : c);
      if (hot) f.box(y[0] + 0.3 + hot.k * 0.5, 0.08, y[1] + 0.3 + hot.k * 0.5, tone(L.yard), b.x, 0.07, b.z, { r: 0.03 });
      f.box(y[0], 0.1, y[1], L.yard, b.x, 0.09, b.z); for (const s of [-1, 1]) f.box(y[0], 0.22, 0.1, tone(L.fence), b.x, 0.2, b.z + (s * y[1]) / 2).box(0.1, 0.22, y[1], tone(L.fence), b.x + (s * y[0]) / 2, 0.2, b.z);
      g.add(f.mesh()); boxes[k] = box3(b.x, 0, b.z, y[0], 1.4, y[1]); continue;
    }
    const m = make[kindOf(k)](k), p = parts[k], big = main(k); m.group.position.set(b.x, 0.02, b.z); g.add(m.group); P[k] = { ...m, spring: new Spring() }; boxes[k] = box3(b.x, 0, b.z, 3.3, 3, 2.7);
    lamps.push({ x: b.x, y: 1.5, z: b.z + 2, e: (big ? 1.6 : 0.8) * L.lamp, k: 0.3 }); if (big) g.add(halo(b.x, 1.15, b.z + 1.9, 2.4, "#ffbf6e", 0.5));
    // the sign goes in front of the building and its yard, between them when they stand side by side
    const yb = B[yardOf(k)], yd = Y[yardOf(k)], front = yb && yb.x === b.x, z = front ? yb.z + yd[1] / 2 + 0.55 : max(b.z + 1.95, yd ? b.z + yd[1] / 2 + 0.55 : -1e9); boxes[k].max.z = max(boxes[k].max.z, front ? 0 : z + 0.5);
    if (p.name) plate(p.name, p.n, yb && !front ? (b.x + yb.x) / 2 : b.x, z, big ? 1.2 : 1, { numC: flag(k) ? "#fff" : big ? "#ffc84d" : heat[k]?.k >= 0.5 ? heat[k].c : "#fff", c: flag(k) ? "#fff" : "#fbf0d8", ...(flag(k) && { bg: flag(k) }) });
  }
  for (const k in Y) if (piles[k.slice(0, -2)].length > 20) lamps.push({ x: B[k].x, y: 3, z: B[k].z + 1, e: 1.2 * L.lamp, k: 0.09, c: "#ffd9a0" });
  setLamps(lamps.slice(0, 24));

  const places = [], pile = (k, list, s = 0.6, gap = 0.72) => { const b = B[yardOf(k)], [w, d] = Y[yardOf(k)], cols = floor((w - 0.35) / gap), rows = max(1, floor((d - 0.3) / gap)), layer = cols * rows; list.forEach((item, i) => { const l = floor(i / layer), r = i % layer; places.push({ item, s, x: b.x - ((cols - 1) * gap) / 2 + (r % cols) * gap, y: 0.14 + s / 2 + l * s, z: b.z + ((rows - 1) * gap) / 2 - floor(r / cols) * gap, ry: (((item.n * 7919) % 13) - 6) * 0.012 }); }); };
  for (const k in piles) pile(k, piles[k]);
  const cr = crates(places, colorOf, { stale: quiet }); g.add(cr);

  // belts, wider where more has gone
  const at = (k, dx = 0, dz = 0) => [B[k].x + dx, TOP, B[k].z + dz], join = (a, b, way1) => { const A = at(a), Z = at(b); if (abs(A[0] - Z[0]) < 0.3 || abs(A[2] - Z[2]) < 0.3) return [A, [Z[0], TOP, Z[2]]]; if (way1 === "x") return [A, [Z[0], TOP, A[2]], Z]; if (way1 === "z") return [A, [A[0], TOP, Z[2]], Z]; const m = way1 === "mz" ? (A[2] + Z[2]) / 2 : (A[0] + Z[0]) / 2; return way1 === "mz" ? [A, [A[0], TOP, m], [Z[0], TOP, m], Z] : [A, [m, TOP, A[2]], [m, TOP, Z[2]], Z]; };
  const foot = (k) => { const s = Y[k] ? [Y[k][0] + 0.8, Y[k][1] + 0.8] : WALLS[kindOf(k)]; return s && { x: B[k].x, z: B[k].z, w: s[0], d: s[1] }; };
  // e: the way a crate takes from one stop to the next. runs: the belts drawn for them, one per stretch unless they go on through the gate
  const e = {}, runs = [], runOf = {}, wide = (share) => 0.52 + 0.7 * share;
  const stretch = (name, pts, w, from, to) => { runs.push({ name, pts, joints: [{ at: pts[0], width: wide(w) }], from: from && foot(from), to: to && foot(to) }); };
  const hop = (a, b, w) => { if (!B[a] || !B[b]) return; const k = `${a}>${b}`; e[k] = join(a, b); runOf[k] = k; stretch(k, e[k], w, a, b); };
  hop("arriving", "checking", 0.8); hop("checking", "deciding", 0.8);
  // everything triage has decided leaves on one belt, and turns off where it goes
  const hub = "deciding", outs = B[hub] ? ["writing", "asking", "answering", "holding", "closed"].filter((k) => B[k]) : [], share = (k) => 0.25 + 0.5 * min(1, (piles[k]?.length || 8) / 55), turn = (k) => (up ? [trunk, TOP, B[k].z] : [B[k].x, TOP, trunk]);
  if (outs.length) {
    const last = up ? outs.reduce((a, k) => (abs(B[k].z - B[hub].z) < abs(B[a].z - B[hub].z) ? k : a)) : "closed", off = [trunk, TOP, B[hub].z];
    stretch(`${hub}>${last}`, [at(hub), ...(up ? [off] : []), turn(last), at(last)], 0.6, hub, last);
    for (const k of outs) { e[`${hub}>${k}`] = [at(hub), ...(up ? [off] : []), turn(k), at(k)]; runOf[`${hub}>${k}`] = `${hub}>${last}`; if (k !== last) stretch(`trunk>${k}`, up ? [off, turn(k), at(k)] : [turn(k), at(k)], share(k), null, k); }
  }
  hop("asking", "merged", 0.6); hop("merged", "pad", 0.15);
  const belts = new Belts(runs); g.add(belts.group);
  // a doorway wherever a belt meets a wall
  const doors = new Kit(), seen = new Map(); for (const l of belts.lines) for (const [k, q] of [[l.name.split(">")[0], l.table[0]], [l.name.split(">").at(-1), l.table.at(-1)]]) { if (!B[k]) continue; const f = foot(k); if (!f || Y[k] || k === "pad") continue; const side = abs(q.dx) > abs(q.dz), x = side ? f.x + (Math.sign(q.x - f.x) * f.w) / 2 : q.x, z = side ? q.z : f.z + (Math.sign(q.z - f.z) * f.d) / 2, id = `${k}${x.toFixed(1)}${z.toFixed(1)}`; seen.set(id, { x, z, side, w: max(q.w + 0.12, 0.86, seen.get(id)?.w || 0) }); }
  for (const { x, z, side, w } of seen.values()) { const o = { ry: side ? PI / 2 : 0 }; doors.box(w + 0.26, 1.08, 0.14, "#5d6875", x, 0.54, z, { ...o, r: 0.04 }).box(w, 0.95, 0.18, "#0d1016", x, 0.475, z, { ...o, r: 0.02 }); } g.add(doors.mesh());

  // how a crate gets from where an item was to where it is: along the belts when they join the two, otherwise lifted straight across
  const through = new Set(["checking", "deciding", "asking"]);
  const byBelt = (from, to) => { const seen = new Set([from]); let edge = [[from]]; while (edge.length) { const next = []; for (const p of edge) for (const k in e) { const [a, b] = k.split(">"); if (a !== p.at(-1) || seen.has(b)) continue; if (b === to) return [...p, b]; if (through.has(b)) seen.add(b), next.push([...p, b]); } edge = next; } return null; };
  const spot = (n) => { const p = places.find((q) => q.item.n === n); return p && V(p.x, p.y, p.z); };
  // over the fence and onto the belt, or back off it. the ends are where the crate's middle is
  const lift = (A, Z, h) => { const d = A.distanceTo(Z); return { len: max(1, d + h), at: (s) => { const u = s / max(1, d + h), k = u * u * (3 - 2 * u); return A.clone().lerp(Z, k).add(V(0, h * Math.sin(PI * k), 0)); } }; };
  const route = ({ n, from, to, start }) => {
    const ids = from !== to && from && byBelt(from, to), Z = spot(n);
    if (!ids) { const end = Z || V(...at(to)).setY(0.6), A = from ? start?.clone() || V(...at(from)).setY(0.6) : end.clone().setY(5), l = lift(A, end, from ? min(5, 1.2 + A.distanceTo(end) * 0.16) : 0); return { total: l.len, time: max(1.2, min(5, l.len / 7)), ease: (u) => u, at: l.at, door: [false, !Z], on: () => [] }; }
    const keys = ids.slice(1).map((k, i) => `${ids[i]}>${k}`), w = way(keys.flatMap((k, i) => (i ? e[k].slice(1) : e[k])), 1.1), rests = !!start && !!from, rise = V(0, 0.41, 0);
    const [s0, s1] = outside(w, foot(ids[0]), foot(to), rests && Z ? 0 : 0.2), a = w.at(s0).p.add(rise), b = w.at(s1).p.add(rise), on = rests && lift(start, a, 0.9), off = Z && lift(b, Z, 0.9), l0 = on ? on.len : 0, l1 = l0 + s1 - s0, total = l1 + (off ? off.len : 0);
    const joints = [...keys.map((k) => w.near(V(...e[k][0]))), w.total], ramp = min(0.4, 1.6 / total), cruise = 3.6;
    return {
      total, time: max(1.4, min(15, total / cruise / (1 - ramp))), door: [!on, !off],
      // up to speed, steady along the belts, and slowing at the end
      ease: (u) => (u < ramp ? (u * u) / (2 * ramp * (1 - ramp)) : u > 1 - ramp ? 1 - (1 - u) ** 2 / (2 * ramp * (1 - ramp)) : (u - ramp / 2) / (1 - ramp)),
      at: (d, size) => (on && d < l0 ? on.at(d) : off && d > l1 ? off.at(d - l1) : w.at(s0 + d - l0).p.add(V(0, size / 2 + 0.01, 0))),
      // the belts it is on, and the one it is about to reach
      on: (d) => { const s = s0 + d - l0; return d > l1 ? [] : keys.filter((_, i) => s > joints[i] - 1.5 && s < joints[i + 1]).map((k) => runOf[k]); },
    };
  };

  // one pin per flagged stop, over its roof. main keeps it the same size on screen at any zoom
  const marks = [...new Set(alerts.map((a) => a.at))].flatMap((id) => { const b = boxes[id]; if (!b) return []; const m = pin(alertsAt(id)[0].level); m.k = 1; m.position.set(up ? b.min.x + 0.45 : b.max.x - 0.45, 1.9, B[id].z); m.to = { kind: "part", id }; g.add(m); return [m]; });
  let sel = null;
  const pts = [x0, x1].flatMap((x) => [z0, z1].map((z) => V(x, 0, z))); if (!up) pts.push(V(x0, 1.6, z0), V(x1, 1.6, z0));
  return {
    group: g, marks, fov: 7, near: 40, ground: true, crates: [cr], boxes, limit: new T.Box3(V(x0, 0, z0), V(x1, 2, z1)), size: max(W, H),
    home: { points: pts, az: up ? L.azUp : L.az, el: L.el + (up ? 0.1 : 0), pad: up ? 1.01 : 1 }, close: { az: up ? L.azUp : L.az, el: L.el * 0.92, pad: up ? 1.25 : 2.1 },
    sun: { pos: L.sun, color: L.sunC, k: L.sunK }, hemi: L.hemi, route, spot, belts,
    select(id) { sel = id; },
    poke(id) { P[id]?.spring.hit(); if (P[id]) P[id].busy = 1.4; },
    get drifting() { return belts.moving; },
    drift(dt, on) { belts.step(dt, on); },
    // a building's machine turns while a real run is in it, and for a moment when a crate gets there
    get moving() { return [...working].some((k) => P[k]) || Object.values(P).some((p) => p.busy > 0 || p.settle > 0 || !p.spring.calm); },
    tick(t, dt) { for (const k in P) { const p = P[k], s = p.spring.step(dt), on = working.has(k); p.busy = max(0, (p.busy || 0) - dt); p.settle = on || p.busy > 0 ? 1.5 : max(0, (p.settle || 0) - dt); p.tick(t, dt, on || p.busy > 0); p.group.scale.set(1 + s * 0.5, 1 - s, 1 + s * 0.5); if (p.glow) p.glow.color.setScalar(0.8 + 0.9 * (on ? 1 : min(1, p.busy)) + (sel === k ? 0.6 : 0)); } },
  };
}

function pin(level) {
  const c = document.createElement("canvas"); c.width = 192; c.height = 240; const x = c.getContext("2d");
  x.beginPath(); x.arc(96, 92, 78, PI * 0.82, PI * 0.18); x.lineTo(96, 232); x.closePath(); x.lineJoin = "round"; x.lineWidth = 14; x.strokeStyle = "#fff"; x.stroke(); x.fillStyle = level === "red" ? "#e0301e" : "#f0a30a"; x.fill();
  x.fillStyle = level === "red" ? "#fff" : "#1c1206"; x.beginPath(); x.roundRect(83, 40, 26, 66, 13); x.fill(); x.beginPath(); x.arc(96, 131, 15, 0, 7); x.fill();
  const t = new T.CanvasTexture(c); t.colorSpace = T.SRGBColorSpace; t.anisotropy = 8;
  const s = new T.Sprite(new T.SpriteMaterial({ map: t, depthTest: false, depthWrite: false, toneMapped: false, sizeAttenuation: false })); s.center.set(0.5, 0.03); s.renderOrder = 20; return s;
}

// a few pines round the edge for depth: none in front of the line, none on it
function trees(g, n, [x0, x1, z0, z1]) {
  const k = new Kit(), rnd = (i) => { const x = Math.sin(i * 127.1 + 311.7) * 43758.5453; return x - floor(x); };
  for (let i = 0, made = 0; made < n && i < 600; i++) { const x = x0 - 16 + rnd(i) * (x1 - x0 + 32), z = z0 - 14 + rnd(i + 900) * (z1 - z0 + 20), s = 0.8 + rnd(i + 50) * 0.9; if (x > x0 - 1.6 && x < x1 + 1.6 && z > z0 - 1.6 && z < z1 + 3.5) continue; made++; k.cyl(0.14 * s, 0.18 * s, 0.7 * s, "#5a4030", x, -0.35, z, { seg: 6 }).cyl(0, 1.15 * s, 2.6 * s, rnd(i + 7) > 0.5 ? "#2f6b46" : "#3a7a4c", x, 1.1 * s, z, { seg: 7, ry: rnd(i) * 3 }); }
  g.add(k.mesh());
}
