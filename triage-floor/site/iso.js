// Between today's floor and mockup 1: the live floor's turned, low camera over a floor that is laid out from the data.
// The plan record decides the steps and their order, the measured runs decide how wide each belt is, and the open items decide how big each yard is.
import { T, V, Kit, sign, halo, way, dashes, crates, contact, sky, paint, box3, Spring, setLamps } from "./engine.js";
import { make, truck, WALLS } from "./stations.js";
import { Belts, outside, TOP } from "./belts.js";
import { parts, crew, items, piles, colorOf, quiet, CREW_INK, D, flow, spots, working, heat, weight } from "./model.js";
import { alerts, alertsAt } from "./alerts.js";
const BG = { red: "rgba(176,36,24,.95)", amber: "rgba(150,88,0,.95)" }, flag = (id) => BG[alertsAt(id)[0]?.level];
const { min, max, floor, ceil, PI, abs } = Math;
const BEHIND = -2.4; // the belt round the back of the fix batch

const LOOK = { az: -0.16, azUp: -0.1, el: 0.77, sky: ["#0d1f22", "#16393b", "#2c5a55", 0.5], land: "#2f5a43", slab: "#41654f", paving: "#858a90", trees: 46, sun: [-46, 27, 34], sunC: "#dbe3ee", sunK: 2.1, hemi: ["#8ea4bf", "#2a2a26", 1.15], lamp: 0.7, yard: "#4a3d2e", fence: "#b9ab8c", road: "#2c3a3c" };

// the plan's steps by rank: the longest way in from a start
function ranks() {
  const ids = D.plan.nodes.map((n) => n.id), into = (id) => D.plan.edges.filter((e) => e.to === id).map((e) => e.from), r = {};
  const of = (id) => (r[id] ??= max(-1, ...into(id).map(of)) + 1); ids.forEach(of);
  return Array.from({ length: max(...Object.values(r)) + 1 }, (_, k) => ids.filter((id) => r[id] === k));
}

function layout(up) {
  const R = ranks(), B = {}, put = (k, x, z) => (B[k] = { x, z }), Y = {};
  const yard = (k, w, x, z, list, gap = 0.72, deep = 4) => { const c = floor((w - 0.35) / gap), rows = min(deep, ceil(list.length / c)); Y[k] = [w, max(1.6, rows * gap + 0.45)]; put(k, x, z); };
  if (!up) {
    const p = 5.15, h = ((max(...R.map((ids) => ids.length)) - 1) / 2) * 6.2, top = -h - 8.1, low = h + 7.9; // more steps side by side push the rows apart
    yard("drafts", 4.9, 0, top, piles.drafts, 0.64); put("dock", 0, -4.6); yard("bots", 4.1, 0, 1, piles.bots, 0.64);
    put("gate", p, top + 2.4); put("labeler", p, 0); put("intake", p * 1.95, 0); put("pr-review", p * 2.6, top);
    R.forEach((ids, i) => ids.forEach((id, j) => put(id, p * (2.9 + i * 0.98), (j - (ids.length - 1) / 2) * 6.2)));
    const end = p * (2.9 + (R.length - 1) * 0.98); yard("ready", 8.2, p * 4.6, top, piles.ready);
    put("fix-batch", p * 5.95, top); put("desk", p * 7.1, top); put("merged", p * 8.36, top); put("pad", p * 9.28, top);
    put("follow-through", p * 1.95, low); put("memory", p * 0.55, low); yard("issues", 10.4, p * 5.55, low, piles.issues); put("closed", end, low);
    return { B, Y, R, lanes: [-h - 3.6, h + 3.9, h + 12.2], over: -h - 2.05 };
  }
  const p = 5.7, s = 7.2; let row = 0;
  yard("drafts", 4.9, 0.1, -5.4, piles.drafts, 0.64); yard("bots", 4.1, p, -5.4, piles.bots, 0.64);
  put("labeler", 0, 0); put("dock", p, 0); put("gate", p * 2, 0); row = 1; put("intake", 0, s); put("pr-review", p * 2, s);
  let col = 1; const free = [];
  R.forEach((ids) => { if (ids.length > 1) { if (col) row++; ids.forEach((id, j) => put(id, j * p, row * s)); row++; col = 0; return; } const at = row; put(ids[0], col * p, row * s); if (row > 1 && col === 1 && !Object.values(B).some((b) => b.x === 0 && b.z === at * s)) free.push(at); if (col === 1) row++; col = col === 1 ? 1 : 1; });
  const last = row; put("memory", 0, (free[0] ?? 2) * s);
  yard("ready", 4.7, p * 2, s * 2.55, piles.ready, 0.72, 10); put("fix-batch", p * 2, s * 4); put("desk", p * 2, s * 5);
  yard("issues", 8.2, p * 0.42, last * s, piles.issues); put("merged", p * 2, s * 6);
  put("follow-through", 0, (last + 1) * s); put("closed", p, (last + 1) * s); put("pad", p * 2, (last + 1) * s);
  return { B, Y, R, lanes: Array.from({ length: last + 2 }, (_, i) => i * s + 4) };
}

// the crew with a building of their own, and which one
const job = { "pr-review": "agent", "follow-through": "code", "fix-batch": "batch" };
const kindOf = (k) => job[k] || (parts[k].agent !== undefined ? (parts[k].agent ? "agent" : "code") : k);

export function build(up) {
  const L = LOOK, g = new T.Group(), { B, Y, lanes, over } = layout(up), boxes = {}, crewBoxes = {}, P = {}, lamps = [];
  const bs = Object.entries(B), half = (k) => (Y[k]?.[0] ?? 3.4) / 2, x0 = min(...bs.map(([k, b]) => b.x - half(k))) - 1.5, x1 = max(...bs.map(([k, b]) => b.x + half(k))) + 1.5, z0 = min(...bs.map(([k, b]) => b.z - (Y[k]?.[1] ?? 2.8) / 2), up ? 1e9 : B.desk.z + BEHIND + 0.1) - 1, z1 = max(...bs.map(([k, b]) => b.z + (Y[k]?.[1] ?? 2.8) / 2)) + 2.6, W = x1 - x0, H = z1 - z0, cx = (x0 + x1) / 2, cz = (z0 + z1) / 2;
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
  for (const [k, b] of bs) {
    const y = Y[k], isCrew = !!job[k], p = isCrew ? { name: crew[k].name } : parts[k];
    if (y) { const f = new Kit(), hot = heat[k], tone = (c) => (hot ? `#${new T.Color(c).lerp(new T.Color(hot.c), hot.k).getHexString()}` : c); if (hot) f.box(y[0] + 0.3 + hot.k * 0.5, 0.08, y[1] + 0.3 + hot.k * 0.5, tone(L.yard), b.x, 0.07, b.z, { r: 0.03 }); f.box(y[0], 0.1, y[1], L.yard, b.x, 0.09, b.z); for (const s of [-1, 1]) f.box(y[0], 0.22, 0.1, tone(L.fence), b.x, 0.2, b.z + (s * y[1]) / 2).box(0.1, 0.22, y[1], tone(L.fence), b.x + (s * y[0]) / 2, 0.2, b.z); g.add(f.mesh()); P[k] = { tick() {}, spring: new Spring(), group: new T.Group() }; boxes[k] = box3(b.x, 0, b.z, y[0], 1.4, y[1]); }
    else { const m = make[kindOf(k)](k); m.group.position.set(b.x, 0.02, b.z); g.add(m.group); P[k] = { ...m, spring: new Spring() }; (isCrew ? crewBoxes : boxes)[k] = box3(b.x, 0, b.z, 3.3, 3, 2.7); lamps.push({ x: b.x, y: 1.5, z: b.z + 2, e: (k === "desk" ? 1.6 : 0.8) * L.lamp, k: 0.3 }); if (k === "desk") g.add(halo(b.x, 1.15, b.z + 1.9, 2.4, "#ffbf6e", 0.5)); }
    const z = b.z + (y ? y[1] / 2 + 0.45 : 1.95); plate(k === "ready" ? "ready PRs" : p.name, k === "intake" || k === "gate" ? null : isCrew ? crew[k].n || null : p.n, b.x + (k === "gate" ? (up ? 1.45 : -1.5) : 0), k === "gate" ? b.z + (up ? 1.8 : 0.75) : z, (up ? 0.72 : 0.74) * (1 + 0.45 * (weight[k] || 0)), { numC: k === "desk" ? "#ffc84d" : heat[k]?.k >= 0.3 ? heat[k].c : "#fff", c: flag(k) ? "#fff" : isCrew ? "#ffc3da" : "#fbf0d8", ...(flag(k) && { bg: flag(k) }) }); (isCrew ? crewBoxes : boxes)[k].max.z = z + 0.5;
  }
  for (const k of ["issues", "ready"]) lamps.push({ x: B[k].x, y: 3, z: B[k].z + 1, e: 1.2 * L.lamp, k: 0.09, c: "#ffd9a0" }); setLamps(lamps.slice(0, 24));

  const places = [], pile = (k, all, s = 0.6, gap = 0.72) => { const list = all.filter((x) => spots.get(x.n) === k), b = B[k], [w, d] = Y[k], cols = floor((w - 0.35) / gap), rows = max(1, floor((d - 0.3) / gap)), layer = cols * rows; list.forEach((item, i) => { const l = floor(i / layer), r = i % layer; places.push({ item, s, x: b.x - ((cols - 1) * gap) / 2 + (r % cols) * gap, y: 0.14 + s / 2 + l * s, z: b.z + ((rows - 1) * gap) / 2 - floor(r / cols) * gap, ry: (((item.n * 7919) % 13) - 6) * 0.012 }); }); };
  pile("issues", piles.issues); pile("ready", piles.ready); pile("drafts", piles.drafts, 0.52, 0.64); pile("bots", piles.bots, 0.52, 0.64);
  // an item that is somewhere else than its yard waits in front of that building, clear of its sign
  const line = {}; for (const item of items) { const k = spots.get(item.n), b = B[k]; if (!b || Y[k]) continue; const i = (line[k] = (line[k] ?? -1) + 1); places.push({ item, s: 0.56, x: b.x - 1.28 + (i % 5) * 0.64, y: 0.14 + 0.28, z: b.z + 3.3 + floor(i / 5) * 0.64, ry: 0 }); }
  const cr = crates(places, colorOf, { stale: quiet }); g.add(cr);

  // belts. width is a share of what was measured for that stretch
  const at = (k, dx = 0, dz = 0) => [B[k].x + dx, TOP, B[k].z + dz], join = (a, b, way1) => { const A = at(a), Z = at(b); if (abs(A[0] - Z[0]) < 0.3 || abs(A[2] - Z[2]) < 0.3) return [A, [Z[0], TOP, Z[2]]]; if (way1 === "x") return [A, [Z[0], TOP, A[2]], Z]; if (way1 === "z") return [A, [A[0], TOP, Z[2]], Z]; const m = way1 === "mz" ? (A[2] + Z[2]) / 2 : (A[0] + Z[0]) / 2; return way1 === "mz" ? [A, [A[0], TOP, m], [Z[0], TOP, m], Z] : [A, [m, TOP, A[2]], [m, TOP, Z[2]], Z]; };
  const foot = (k) => { const s = Y[k] ? [Y[k][0] + 0.8, Y[k][1] + 0.8] : WALLS[kindOf(k)]; return s && { x: B[k].x, z: B[k].z, w: s[0], d: s[1] }; };
  // e: the way a crate takes from one stop to the next. runs: the belts drawn for them, one per stretch unless they go on through the gate
  const E = flow.edges, N = flow.runs, e = {}, runs = [], runOf = {}, wide = (share) => 0.52 + 0.7 * share;
  const lay = (keys, shares, pts, drawn = pts.flatMap((l, i) => (i ? l.slice(1) : l))) => { const name = keys.join("+"); keys.forEach((k, i) => { e[k] = pts[i]; runOf[k] = name; }); runs.push({ name, pts: drawn, joints: shares.map((s, i) => ({ at: pts[i][0], width: wide(s) })), from: foot(keys[0].split(">")[0]), to: foot(keys.at(-1).split(">")[1]) }); };
  // on a phone the plan zigzags between two columns, so a step that skips a row goes down the middle
  const skip = (a, b) => { const A = at(a), Z = at(b), next = min(...D.plan.edges.filter((x) => x.from === a).map((x) => B[x.to].z)), prev = max(...D.plan.edges.filter((x) => x.to === b).map((x) => B[x.from].z)), x = 2.85; return next < Z[2] - 1 && prev > A[2] + 1 && [A, [A[0], TOP, (A[2] + next) / 2], [x, TOP, (A[2] + next) / 2], [x, TOP, (prev + Z[2]) / 2], [Z[0], TOP, (prev + Z[2]) / 2], Z]; };
  const hop = (a, b, share, how) => lay([`${a}>${b}`], [share], [join(a, b, how)]);
  lay(["dock>gate", "gate>pr-review"], [0.5, 0.8], [join("dock", "gate", "x"), join("gate", "pr-review", up ? null : "mx")]); hop("dock", "labeler", 0.5, up ? null : "x"); hop("labeler", "intake", 0.5); hop("pr-review", "ready", 0.8);
  const aside = up ? [at("gate", -1.5), at("gate", -1.5, 3.2), at("intake", 0.9, -2.9), at("intake", 0.9)] : [[B.gate.x + 2.4, TOP, B.gate.z], [B.gate.x + 2.4, TOP, -1.9], [B.intake.x, TOP, -1.9], at("intake")];
  lay(["gate>intake"], [0.2], [up ? aside : [at("gate"), ...aside]], up ? [at("dock"), ...aside] : [at("gate"), ...aside]);
  hop("intake", "prepare", 1);
  // a stretch no measured run took stays off the floor, unless it leads to or from a step too new to have been measured
  const steps = D.plan.edges.flatMap(({ from: a, to: b }) => { const n = E[`${a}>${b}`] || 0, fresh = [a, b].some((k) => flow.reached[k] === undefined); return n || fresh ? [[a, b, n / N]] : []; });
  steps.sort((p, q) => join(...p.slice(0, 2)).length - join(...q.slice(0, 2)).length).forEach(([a, b, share]) => { const round = up && skip(a, b); if (round) lay([`${a}>${b}`], [share], [round]); else hop(a, b, share, up ? "mz" : "mx"); }); // the straight ones print the arrows where others join them
  const last = D.plan.nodes.find((n) => !D.plan.edges.some((x) => x.from === n.id)).id;
  hop(last, "issues", 0.8, "mz"); lay([`${last}>ready`], [(E["assess>verify"] || 0) / N], [up ? [at(last), [B.ready.x - 2.95, TOP, B[last].z], [B.ready.x - 2.95, TOP, B.ready.z], at("ready")] : [at(last), [B[last].x, TOP, over], [B.ready.x + 3.3, TOP, over], at("ready", 3.3)]]);
  hop("ready", "fix-batch", 0.4); hop("fix-batch", "desk", 0.4);
  // what the batch doesn't take goes round it
  lay(["ready>desk"], [0.2], [up ? [at("ready", 2), at("ready", 2, 7.6), at("desk", 2.6, -3.2), at("desk", 2.6), at("desk")] : [at("ready", 2.8), at("ready", 2.8, BEHIND), at("desk", -1, BEHIND), at("desk", -1)]]); hop("desk", "merged", 0.6); hop("merged", "pad", 0.15); hop("issues", "closed", 0.35, up ? "mz" : undefined);
  const again = flow.again; hop("issues", "follow-through", again, up ? "mz" : undefined);
  lay(["follow-through>intake"], [again], [up ? [at("follow-through"), [x0 + 0.6, TOP, B["follow-through"].z], [x0 + 0.6, TOP, B.intake.z], at("intake")] : join("follow-through", "intake")]);
  const belts = new Belts(runs); g.add(belts.group);
  // a doorway wherever a belt meets a wall
  const doors = new Kit(), seen = new Map(); for (const l of belts.lines) for (const [k, q] of [[l.name.split(">")[0], l.table[0]], [l.name.split(">").at(-1), l.table.at(-1)]]) { const f = foot(k); if (!f || Y[k] || k === "pad") continue; const side = abs(q.dx) > abs(q.dz), x = side ? f.x + (Math.sign(q.x - f.x) * f.w) / 2 : q.x, z = side ? q.z : f.z + (Math.sign(q.z - f.z) * f.d) / 2, id = `${k}${x.toFixed(1)}${z.toFixed(1)}`; seen.set(id, { x, z, side, w: max(q.w + 0.12, 0.86, seen.get(id)?.w || 0) }); }
  for (const { x, z, side, w } of seen.values()) { const o = { ry: side ? PI / 2 : 0 }; doors.box(w + 0.26, 1.08, 0.14, "#5d6875", x, 0.54, z, { ...o, r: 0.04 }).box(w, 0.95, 0.18, "#0d1016", x, 0.475, z, { ...o, r: 0.02 }); } g.add(doors.mesh());

  // how a crate gets from where an item was to where it is: along the belts when they join the two, otherwise lifted straight across
  const through = new Set([...D.plan.nodes.map((n) => n.id), "labeler", "desk"]);
  const byBelt = (from, to) => { const seen = new Set([from]); let edge = [[from]]; while (edge.length) { const next = []; for (const p of edge) for (const k in e) { const [a, b] = k.split(">"); if (a !== p.at(-1) || seen.has(b)) continue; if (b === to) return [...p, b]; if (through.has(b)) seen.add(b), next.push([...p, b]); } edge = next; } return null; };
  const spot = (n) => { const p = places.find((q) => q.item.n === n); return p && V(p.x, p.y, p.z); };
  // over the fence and onto the belt, or back off it. the ends are where the crate's middle is
  const lift = (A, Z, h) => { const d = A.distanceTo(Z); return { len: max(1, d + h), at: (s) => { const u = s / max(1, d + h), k = u * u * (3 - 2 * u); return A.clone().lerp(Z, k).add(V(0, h * Math.sin(PI * k), 0)); } }; };
  const route = ({ n, from, to, start }) => {
    const ids = from !== to && byBelt(from || "dock", to), Z = spot(n);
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

  // the rest of the crew: a truck beside the stop it acts on, with a faint line to it at all times
  const trail = { value: 0 }, C = {}, sides = [x0 + 0.55, x1 - 0.55], laneOf = (k) => lanes.reduce((a, l) => (abs(l - B[k].z - 2.5) < abs(a - B[k].z - 2.5) ? l : a)), road = new Kit();
  lanes.forEach((z) => road.box(sides[1] - sides[0], 0.04, 0.5, L.road, cx, 0.035, z, { r: 0.01 })); sides.forEach((x) => road.box(0.5, 0.04, lanes.at(-1) - lanes[0] + 0.5, L.road, x, 0.035, (lanes.at(-1) + lanes[0]) / 2, { r: 0.01 })); g.add(road.mesh(paint({ rough: 0.8, grain: 1.2 })));
  const park = up ? { "memory-sync": ["memory", 2.85], health: ["merged", 2.5], digest: ["desk", 2.5], backlog: ["issues", 4.9] } : { "memory-sync": ["memory", 0.2], health: ["desk", 1.5], digest: ["desk", -1.3], backlog: ["issues", 0.4] };
  for (const id in crew) {
    const c = crew[id], y = 0.12, routes = [], stop = (k) => [B[k].x, y, laneOf(k)], link = (A, Z) => { if (A[2] === Z[2]) return [A, Z]; const s = abs(A[0] - sides[0]) + abs(Z[0] - sides[0]) < abs(A[0] - sides[1]) + abs(Z[0] - sides[1]) ? sides[0] : sides[1]; return [A, [s, y, A[2]], [s, y, Z[2]], Z]; };
    let t, home; if (!job[id]) { const [by, dx] = park[id], z = laneOf(by); t = truck(id, CREW_INK); home = [B[by].x + dx, y, z]; t.position.set(home[0], 0.06, z); t.scale.setScalar(1.25); g.add(t); const m = plate(c.name, null, 0, z + 0.75, 0.54, flag(id) ? { c: "#fff", bg: flag(id) } : { c: "#ffc3da", bg: "rgba(14,24,31,.78)" }); m.position.x = home[0]; crewBoxes[id] = box3(home[0], 0, z + 0.2, 2.4, 1.3, 1.5); } else home = stop(id);
    const add = (A, Z, main) => { if (abs(A[0] - Z[0]) + abs(A[2] - Z[2]) < 0.2) return; const w = way(link(A, Z), 0.6), m = dashes(w, 0.2, CREW_INK, trail, { side: 0.12, shift: main ? 0 : -w.total }); m.way = w; m.main = main; m.position.y = 0.03; m.visible = false; g.add(m); routes.push(m); };
    if (!job[id]) { c.from.forEach((f) => add(stop(f), home)); c.to.forEach((f) => add(home, stop(f), true)); }
    const pads = new T.Group(); for (const k of new Set([...c.from, ...c.to])) { const b = boxes[k]; if (!b) continue; const m = new Kit().box(b.max.x - b.min.x + 0.8, 0.05, b.max.z - b.min.z + 0.4, CREW_INK, (b.min.x + b.max.x) / 2, 0.035, (b.min.z + b.max.z) / 2, { r: 0.02 }).mesh(new T.MeshBasicMaterial({ color: CREW_INK, transparent: true, opacity: c.to.includes(k) ? 0.7 : 0.28 })); m.children[0].castShadow = false; pads.add(m); } pads.visible = false; g.add(pads);
    C[id] = { pads, routes, t };
  }
  const rest = () => { for (const k in C) C[k].routes.forEach((m) => { m.visible = !!m.main; m.material.uniforms.on.value = 0; }); }; rest();
  // one pin per flagged stop, over its roof. main keeps it the same size on screen at any zoom
  const marks = [...new Set(alerts.map((a) => a.id))].flatMap((id) => { const b = boxes[id] || crewBoxes[id]; if (!b) return []; const a = alertsAt(id)[0], m = pin(a.level), truck = crew[id] && !job[id]; m.k = truck ? 0.72 : 1; m.position.set(truck ? b.max.x + 0.35 : Y[id] ? (b.min.x + b.max.x) / 2 : up ? b.min.x + 0.45 : b.max.x - 0.45, Y[id] ? 1.3 : truck ? 0.1 : 1.9, truck ? b.max.z - 0.3 : B[id].z); m.to = { kind: a.kind, id }; g.add(m); return [m]; });
  let sel = null;
  const pts = [x0, x1].flatMap((x) => [z0, z1].map((z) => V(x, 0, z))); if (!up) pts.push(V(x0, 1.6, z0), V(x1, 1.6, z0));
  return {
    group: g, marks, fov: 7, near: 40, ground: true, crates: [cr], boxes, crewBoxes, limit: new T.Box3(V(x0, 0, z0), V(x1, 2, z1)), size: max(W, H),
    home: { points: pts, az: up ? L.azUp : L.az, el: L.el + (up ? 0.1 : 0), pad: up ? 1.01 : 1 }, close: { az: up ? L.azUp : L.az, el: L.el * 0.92, pad: up ? 1.25 : 2.1, crewPad: 1.2 },
    crewFrame: (id) => [...crew[id].from, ...crew[id].to].map((k) => boxes[k]).filter(Boolean),
    sun: { pos: L.sun, color: L.sunC, k: L.sunK }, hemi: L.hemi, route, spot, belts,
    select(id) { sel = id; if (!C[id]) rest(); for (const k in C) { const on = k === id; C[k].pads.visible = on; if (C[id]) C[k].routes.forEach((m) => { m.visible = on; m.material.uniforms.on.value = 1; }); } },
    poke(id) { P[id]?.spring.hit(); if (P[id]) P[id].busy = 1.4; },
    // the belts, and the dashes of a crew member someone picked, which run from what it looks at to what it acts on
    get drifting() { return belts.moving || !!C[sel]?.routes.length; },
    drift(dt, on) { belts.step(dt, on); if (C[sel]) trail.value += dt; },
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
