// The belts between stops. A run is one belt from a building or yard to the next, or on through an open stop like the gate.
// Runs share a stretch where they split or meet, so each is drawn as a rail with the belt standing a little above it:
// whichever belt is there covers the other's rail, and the two join with one outline. Only one of them prints arrows on that stretch.
// A belt goes at the speed of the crate on it. Empty, it idles while the feed is connected, and stops when it isn't.
import { T, V, paint, way } from "./engine.js";
const { min, max, abs, ceil, floor, hypot, exp } = Math;
export const TOP = 0.24;
const RAIL = 0.18, LIP = 0.1, GAP = 0.92, IDLE = 0.5, STEP = 0.1, EMPTY = new T.Color("#c08f2c"), LOADED = new T.Color("#ffd25a");
const smooth = (a, b, x) => { const t = max(0, min(1, (x - a) / (b - a))); return t * t * (3 - 2 * t); };
// how far along each belt is, by name, so a rebuilt floor carries on where the last one was
const kept = new Map();

// the stretch of a way that lies outside the stops at its two ends. a stop is { x, z, w, d }
export function outside(path, from, to, inset = 0) {
  const inn = (b, p) => b && abs(p.x - b.x) < b.w / 2 - inset && abs(p.z - b.z) < b.d / 2 - inset;
  let a = 0, b = path.total; while (a < b && inn(from, path.at(a).p)) a += 0.04; while (b > a && inn(to, path.at(b).p)) b -= 0.04; return [a, b];
}

export class Belts {
  // runs: [{ name, pts, joints: [{ at, width }], from, to }]. earlier runs print the arrows where two overlap
  constructor(runs) {
    this.group = new T.Group(); this.lines = runs.map((r) => this.lay(r)); this.byName = new Map(this.lines.map((l) => [l.name, l]));
    this.lines.forEach((l, i) => {
      l.with = new Set(); l.show = l.table.map(() => 1);
      for (const o of this.lines.slice(0, i)) {
        if (l.box[0] > o.box[1] || l.box[1] < o.box[0] || l.box[2] > o.box[3] || l.box[3] < o.box[2]) continue;
        l.table.forEach((q, j) => { for (const p of o.table) { const d = hypot(p.x - q.x, p.z - q.z), clear = (p.w + q.w) / 2; if (d < clear) l.with.add(o), l.show[j] = min(l.show[j], smooth(clear * 0.72, clear * 0.98, d)); } });
      }
    });
    const shape = new T.Shape([[-0.5, -0.5], [-0.02, -0.5], [0.5, 0], [-0.02, 0.5], [-0.5, 0.5], [0.02, 0]].map(([x, y]) => new T.Vector2(x, y)));
    this.arrows = new T.InstancedMesh(new T.ShapeGeometry(shape).rotateX(-Math.PI / 2), new T.MeshBasicMaterial({ toneMapped: false, polygonOffset: true, polygonOffsetFactor: -1, polygonOffsetUnits: -2 }), this.lines.reduce((n, l) => n + l.n, 0));
    this.arrows.frustumCulled = false; this.group.add(this.arrows); this.print();
  }
  lay({ name, pts, joints, from, to, r = 1.1 }) {
    const path = way(pts, r), [s0, s1] = outside(path, from, to, 0.35), stops = joints.map((j) => ({ s: path.near(V(...j.at)), w: j.width }));
    const widthAt = (s) => stops.slice(1).reduce((w, j) => w + (j.w - w) * smooth(j.s - 0.9, j.s + 0.9, s), stops[0].w);
    const sample = (s) => { const { p, d } = path.at(s); return { x: p.x, z: p.z, dx: d.x, dz: d.z, w: widthAt(s) }; }, n = max(2, ceil((s1 - s0) / STEP) + 1);
    const table = Array.from({ length: n }, (_, i) => sample(s0 + ((s1 - s0) * i) / (n - 1)));
    // headings halfway between the two straight pieces that meet at a point, so the edges stay smooth round a bend
    table.forEach((q, i) => { const a = table[max(0, i - 1)], b = table[min(n - 1, i + 1)], l = hypot(b.x - a.x, b.z - a.z) || 1; q.dx = (b.x - a.x) / l; q.dz = (b.z - a.z) / l; });
    const mesh = new T.Mesh(strip(table), rubber); mesh.castShadow = mesh.receiveShadow = true; this.group.add(mesh);
    if (!kept.has(name)) kept.set(name, { phase: 0, v: 0, lit: 0 });
    const xs = table.map((q) => q.x), zs = table.map((q) => q.z);
    return { name, table, box: [min(...xs) - 1, max(...xs) + 1, min(...zs) - 1, max(...zs) + 1], length: s1 - s0, n: ceil((s1 - s0) / GAP) + 1, run: kept.get(name), load: 0 };
  }
  // a crate is on this belt now, going this fast
  carry(name, speed) { const l = this.byName.get(name); if (l) for (const o of [l, ...l.with]) o.load = max(o.load, speed); }
  get moving() { return this.lines.some((l) => l.load > 0 || l.run.v > 0.01 || l.run.lit > 0.01); }
  step(dt, on) {
    for (const l of this.lines) {
      const q = l.run, want = max(l.load, on ? IDLE : 0);
      q.v += (want - q.v) * (l.load ? 1 : 1 - exp(-dt * 2.4)); if (abs(want - q.v) < 0.005) q.v = want;
      q.lit += ((l.load ? 1 : 0) - q.lit) * (1 - exp(-dt * (l.load ? 9 : 1.6))); q.phase = (q.phase + q.v * dt) % (l.n * GAP); l.load = 0;
    }
    this.print();
  }
  print() {
    const M = new T.Matrix4(), Q = new T.Quaternion(), up = V(0, 1, 0), P = V(), S = V(), c = new T.Color(); let i = 0;
    for (const l of this.lines) for (let k = 0; k < l.n; k++) {
      const s = (k * GAP + l.run.phase) % (l.n * GAP), f = min(l.table.length - 1.001, (s / l.length) * (l.table.length - 1)), j = floor(f), t = f - j, a = l.table[j], b = l.table[j + 1], mix = (u, v) => u + (v - u) * t;
      const grow = s > l.length ? 0 : min(1, s / 0.35, (l.length - s) / 0.35) * mix(l.show[j], l.show[j + 1]), w = mix(a.w, b.w);
      this.arrows.setMatrixAt(i, M.compose(P.set(mix(a.x, b.x), TOP + 0.006, mix(a.z, b.z)), Q.setFromAxisAngle(up, Math.atan2(-mix(a.dz, b.dz), mix(a.dx, b.dx))), S.set(grow * 0.44, 1, grow * min(0.7, w * 0.62))));
      this.arrows.setColorAt(i++, c.lerpColors(EMPTY, LOADED, l.run.lit));
    }
    this.arrows.instanceMatrix.needsUpdate = this.arrows.instanceColor.needsUpdate = true;
  }
}

const rubber = paint({ rough: 0.7, grain: 0.5 });
// the cross-section swept along the samples: rail, lip, the belt's rounded shoulder, its flat top, and the same back down
function strip(table) {
  const steel = new T.Color("#7d8794"), black = new T.Color("#2b2f38"), pos = [], nor = [], col = [];
  const profile = (w) => { const h = w / 2; return [[-h - LIP, 0], [-h - LIP, RAIL], [-h, RAIL], [-h + 0.05, TOP], [h - 0.05, TOP], [h, RAIL], [h + LIP, RAIL], [h + LIP, 0]]; };
  const at = (q, [o, y]) => [q.x - q.dz * o, y, q.z + q.dx * o];
  for (let i = 1; i < table.length; i++) {
    const a = table[i - 1], b = table[i], A = profile(a.w), B = profile(b.w);
    for (let k = 1; k < A.length; k++) {
      const o = A[k][0] - A[k - 1][0], y = A[k][1] - A[k - 1][1], l = hypot(o, y), n = (q) => [(-q.dz * -y) / l, o / l, (q.dx * -y) / l], c = k > 2 && k < 6 ? black : steel;
      const p = [at(a, A[k - 1]), at(a, A[k]), at(b, B[k - 1]), at(b, B[k])], N = [n(a), n(a), n(b), n(b)];
      for (const v of [0, 1, 2, 1, 3, 2]) pos.push(...p[v]), nor.push(...N[v]), col.push(c.r, c.g, c.b);
    }
  }
  const g = new T.BufferGeometry(); for (const [name, list] of [["position", pos], ["normal", nor], ["color", col]]) g.setAttribute(name, new T.Float32BufferAttribute(list, 3)); return g;
}
