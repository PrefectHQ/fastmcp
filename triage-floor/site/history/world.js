// The triage floor: a live diorama of FastMCP triage.
// Every open issue and PR is a crate somewhere on the floor. Every GitHub
// event is a crate riding the belts between machines. Counts, piles and
// movement all come from data.js; nothing on the floor is made up.

import * as THREE from "three";
import { loadFeed, listen } from "../feed.js";
import { buildStation } from "./buildings.js";
import { openDrill, openCard, closeDrill, refreshDrill, drilled, usual, stationTrend, chartCaption } from "./drill.js";
import { header, strip, groups, chartBand, table, timeline, foot, byType, question, hbars, vbars, vinout } from "./page.js";
import { state, snapshot, DAY, STALE_DAYS, openedBy, weekCount, sinceLabel, MAINTAINERS as TEAM } from "../data.js";
import { rewind, initRewind, openHistory, goLive, snapshotAt, eventsUntil } from "./rewind.js";
import { works, items, ci, WORKS, STATION_OF } from "../signals.js";
import { PLAN, ROUTINES, readPlan, pathBetween, kindOf, doesOf } from "../plan.js";
import { headline, renderBoard } from "./hurts.js";

// ---------- layout: x east, z south ----------
// Work enters at the west end and leaves at the east. Between them stands the
// item plan: one column per rank, one building per node, as long as the plan
// needs. Everything east of it moves over by `E` to make room.

const PITCH = 7, TRUNK = 18;
const colX = (rank) => 27 + PITCH * rank;
const LAST = colX(PLAN.ranks.length - 1), E = LAST - 44;
const W = 64 + E, D = 36, N = -8, MID = (N + D + 3) / 2; // N: the north edge, MID: halfway down
// one node sits on the trunk; several share the column, evenly spread
const rowZ = (i, n) => (n === 1 ? TRUNK : n <= 3 ? 9 + (18 * i) / (n - 1) : 7 + (22 * i) / (n - 1));

const B = {
  dock:     { x: 5,  z: 18, w: 6, d: 7, h: 3.2, name: "new",       sub: "issues and PRs",         wall: "#2b3f63", roof: "#3d5a8a", top: 4.6 },
  gate:     { x: 13, z: 18, w: 2, d: 6, h: 2.2, name: "gate",      sub: "issue link check", wall: "#e8b931", roof: "#2a2a2a", stripes: true, top: 3.8 },
  intake:   { x: 20, z: 18, w: 5, d: 5, h: 3.0, name: "intake",    sub: "starts a run per issue",          wall: "#efe3cf", roof: "#2f6f6a", chimney: true, top: 5.7 },
  desk:     { x: 53 + E, z: 18, w: 5, d: 6, h: 4.2, name: "maintainer", sub: "decides, merges",  wall: "#d9704a", roof: "#8a5a3b", top: 5.2 },
  press:    { x: 61 + E, z: 10, w: 5, d: 6, h: 4.8, name: "merged",    sub: "into main",        wall: "#2f6f6a", roof: "#e8b931", chimney: true, top: 5.4 },
  pad:      { x: 61 + E, z: 21.5, w: 4, d: 4, h: 0.4, name: "releases", sub: "on PyPI",          wall: "#3b4048", roof: "#565d66", pad: true, top: 2.4 },
  recycle:  { x: 56 + E, z: 30, w: 5, d: 5, h: 2.6, name: "closed",    sub: "not merged",         wall: "#8a3b34", roof: "#5a2d2d", top: 3.9 },
  labeler:  { x: 13, z: 28, w: 4, d: 4, h: 2.4, name: "labeler",   sub: "tags it, sends it on", wall: "#efe3cf", roof: "#d9704a", top: 4.6 },
};
// the routines stand in a row along the north edge, beside the plan and not in it
ROUTINES.forEach((r, i) => { B[r.id] = { x: 20 + ((LAST - 20) * i) / Math.max(1, ROUTINES.length - 1), z: -1.5, w: 3.2, d: 2.8, h: 1.9, name: r.name, sub: r.when, shape: "routine", top: 2.9 }; });
// the plan's nodes, by node id (a node that shares a fixed building's name gets a suffix)
const NODE = {}, keyOf = {};
const DOMES = ["#b9b3c9", "#d8a657", "#7fb3c8", "#c98a9a"], models = [...new Set(PLAN.nodes.filter((n) => n.agent).map((n) => n.model))];
for (const column of PLAN.ranks) column.forEach((n, i) => {
  const k = n.id in B ? `${n.id}-step` : n.id;
  keyOf[n.id] = k; NODE[k] = n;
  B[k] = { x: colX(n.rank), z: rowZ(i, column.length), w: 4.6, d: 5, h: 2.6, name: n.name, sub: kindOf(n), shape: n.agent ? "agent" : "code", tint: DOMES[models.indexOf(n.model) % DOMES.length], top: n.agent ? 4.8 : 5.2 };
});
const STEPS = Object.keys(NODE), FIRST_STEP = keyOf[PLAN.starts[0].id], LAST_STEP = keyOf[PLAN.ends[0].id];

// Fenced yards: real items pile up here, one crate per item, stacked when full.
const Y = {
  store:  { x: 33 + E / 2, z: 32.5, w: 16, d: 5.2, name: "open issues" },
  queue:  { x: 52 + E, z: 6.5, w: 5.2, d: 4.4, name: "PRs ready for review" },
  gated:  { x: 13, z: 8,  w: 6,  d: 5,   name: "PRs missing an issue link" },
  drafts: { x: 5,  z: 8,  w: 5,  d: 4.6, name: "draft PRs" },
  bots:   { x: 5,  z: 28, w: 5,  d: 4,   name: "bot PRs" },
};

// Four districts you can point at: where work comes in, where it gets
// triaged, where a person decides, and where it leaves. Each is a set of
// rectangles on the floor [x0, z0, x1, z1].
export const DISTRICTS = {
  front:  { n: 1, name: "new issues & PRs", color: "#5b8fe0", rects: [[-3, N, 16.5, 39]], stations: ["dock", "gate", "labeler"], yards: ["gated", "drafts", "bots"] },
  works:  { n: 2, name: "open issues", color: "#a77be0", rects: [[16.5, N, 47.5 + E, 39]], stations: ["intake", ...STEPS, ...ROUTINES.map((r) => r.id)], yards: ["store"] },
  desk:   { n: 3, name: "ready for review", color: "#e8b931", rects: [[47.5 + E, N, 57.6 + E, 24.5]], stations: ["desk"], yards: ["queue"] },
  out:    { n: 4, name: "closed & merged this week", color: "#62c46f", rects: [[57.6 + E, N, 67 + E, 39], [47.5 + E, 24.5, 57.6 + E, 39]], stations: ["press", "pad", "recycle"], yards: [] },
};
export const districtOf = (kind, key) => Object.keys(DISTRICTS).find((d) => DISTRICTS[d][kind === "yard" ? "yards" : "stations"].includes(key));

const P = (k, dx = 0, dz = 0) => [B[k].x + dx, B[k].z + dz];

// The way from one building to the next: straight along a row, else out of the
// trunk and along the other row, or along that row and back into the trunk.
const leg = (a, b) => {
  const [ax, az] = P(a), [bx, bz] = P(b);
  return az === bz ? [P(a), P(b)] : [P(a), az === TRUNK ? [ax, bz] : [bx, az], P(b)];
};
const along = (keys) => keys.slice(1).reduce((pts, k, i) => [...pts, ...leg(keys[i], k).slice(1)], [P(keys[0])]);
// Does another building stand between these two on the way?
const blocked = (a, b) => {
  const pts = leg(a, b);
  return pts.slice(1).some(([x, z], i) => Object.keys(B).some((k) => {
    if (k === a || k === b) return false;
    const o = B[k], [px, pz] = pts[i];
    return Math.max(x, px) > o.x - o.w / 2 && Math.min(x, px) < o.x + o.w / 2 && Math.max(z, pz) > o.z - o.d / 2 && Math.min(z, pz) < o.z + o.d / 2;
  }));
};

// Each belt with the week's traffic it carries (sizeBelts). The plan's steps
// have no counts of their own: its trunk takes the issues, its branches half.
const BELTS = [], TRAFFIC = [];
const belt = (traffic, ...pts) => { BELTS.push(pts); TRAFFIC.push(traffic); };
const J = 48.5 + E; // where triaged work leaves the trunk for its yard
belt((v, q) => (q.x < 13 ? v.opened : v.issuesIn + v.readyIn), P("dock"), P("gate"), P("intake"));
for (const n of PLAN.starts) belt((v) => v.issuesIn, ...leg("intake", keyOf[n.id]));
// Every edge of the plan gets a belt, except a shortcut past a building in its
// way: work that takes one passes that building on the belts already there.
for (const e of PLAN.edges) {
  const a = keyOf[e.from], b = keyOf[e.to];
  if (!blocked(a, b)) belt((v) => (B[a].z === B[b].z ? v.issuesIn : v.issuesIn * 0.5), ...leg(a, b));
  else if (e.direct) belt((v) => v.issuesIn * 0.5, P(a), [B[a].x, 13.5], [B[b].x, 13.5], P(b));
}
for (const n of PLAN.ends) belt((v) => v.readyIn, ...leg(keyOf[n.id], "desk"));
belt((v) => v.merged, P("desk"), [57 + E, 18], [57 + E, 10], P("press"));
belt((v) => v.merged * 0.15, P("press"), [61 + E, 17], P("pad"));
belt((v) => v.closed, P("desk"), [53 + E, 30], P("recycle"));
const TO_STORE = [[J, 18], [J, 32.5], [Y.store.x + 8.5, 32.5]], TO_QUEUE = [[J, 18], [J, 6.5], [49.4 + E, 6.5]];
belt((v) => v.issuesIn, ...TO_STORE);
belt((v) => v.gateIn, P("gate"), [13, 10.5]);
// labeling is a side pass, not an exit: the loop drops items back on the main belt before intake
belt((v) => v.issuesIn, P("gate"), P("labeler"), [16, 28], [16, 18]);
belt((v) => v.readyIn, ...TO_QUEUE);
belt((v) => v.opened * 0.1, P("dock"), [5, 10.8]);

// What an event does on the floor: the way its crate rides, and the buildings it lights.
const REVIEWER = "fastmcp-triage-reviewer[bot]"; // the account the plan's last step posts as
const RIDES = {
  arrived:  { way: [P("dock"), P("gate"), P("intake")], lit: ["dock", "gate", "intake"] },
  asked:    { way: [P("gate"), P("intake")], lit: ["intake"] },
  gated:    { way: [P("dock"), P("gate"), [13, 10.5]], lit: ["dock", "gate"] },
  labeled:  { way: [P("gate"), P("labeler"), [16, 28], [16, 18], P("intake")], lit: ["labeler"] },
  posted:   { way: [P(LAST_STEP), ...TO_STORE], lit: [LAST_STEP] },
  postedPr: { way: [P(LAST_STEP), ...TO_QUEUE], lit: [LAST_STEP] },
  review:   { way: [[J, 18], P("desk")], lit: ["desk"] },
  merged:   { way: [P("desk"), [57 + E, 18], [57 + E, 10], P("press")], lit: ["desk", "press"] },
  closed:   { way: [P("desk"), [53 + E, 30], P("recycle")], lit: ["recycle"] },
};
// a ride through the plan, from one step (or intake) to another
function planRide(from, to) {
  const ids = pathBetween(from || PLAN.starts[0].id, to).map((id) => keyOf[id]);
  if (!ids.length) return null;
  const keys = from ? ids : ["intake", ...ids];
  return keys.length > 1 ? { way: along(keys), lit: keys } : null;
}
const triaged = (e) => e.actor === REVIEWER && (e.kind === "botcomment" || e.kind === "comment" || e.kind === "review");
function rideOf(e) {
  if (triaged(e)) return RIDES[e.pr ? "postedPr" : "posted"];
  switch (e.kind) {
    case "opened": case "reopened": return RIDES.arrived;
    case "comment": return e.pr ? RIDES.review : RIDES.asked;
    case "review_requested": case "review": case "updated": return RIDES.review;
    case "gated": case "labeled": case "merged": case "closed": return RIDES[e.kind];
    // the step that decided an item, then the end of its run (see followRuns)
    case "stage": return NODE[keyOf[e.stage]] ? planRide(null, e.stage) : null;
    case "finished": return planRide(e.stage, PLAN.ends[0].id);
    default: return null;
  }
}

const COLOR = {
  bug: "#e8743f", enhancement: "#3fb8a8", documentation: "#b49be8", other: "#d8c08a", none: "#efe3cf",
  pr: "#5b8fe0", prOld: "#e0533f", draft: "#9db9e6", bot: "#7d8a99", stale: "#6e6a60",
};

// ---------- renderer, camera, lights ----------

const canvas = document.getElementById("world");
const small = Math.min(innerWidth, innerHeight) < 700;
const renderer = new THREE.WebGLRenderer({ canvas, antialias: true, alpha: true, powerPreference: "high-performance" });
renderer.setPixelRatio(Math.min(window.devicePixelRatio || 1, small ? 2 : 1.75));
renderer.shadowMap.enabled = true;
renderer.shadowMap.type = THREE.PCFSoftShadowMap;
renderer.outputColorSpace = THREE.SRGBColorSpace;

const scene = new THREE.Scene();
const camera = new THREE.OrthographicCamera(-1, 1, 1, -1, 0.1, 400);
const target = new THREE.Vector3(W / 2, 0, MID);

// dusk: a cool, dim ambient and one low key light for long shadows; the
// buildings are the only warm light
const hemi = new THREE.HemisphereLight("#7f93ad", "#2a2320", 0.85);
scene.add(hemi);
const sun = new THREE.DirectionalLight("#cdd8e6", 1.7);
sun.position.set(W / 2 - 46, 24, MID + 34);
sun.target.position.copy(target);
sun.castShadow = true;
sun.shadow.mapSize.set(small ? 1024 : 2048, small ? 1024 : 2048);
Object.assign(sun.shadow.camera, { left: -W / 2 - 10, right: W / 2 + 10, top: 34, bottom: -34, near: 1, far: 180 });
sun.shadow.bias = -0.0008;
sun.shadow.normalBias = 0.04;
scene.add(sun, sun.target);

const mat = (c, extra = {}) => new THREE.MeshLambertMaterial({ color: c, flatShading: true, ...extra });
const box = (w, h, d, m) => { const o = new THREE.Mesh(new THREE.BoxGeometry(w, h, d), m); o.castShadow = o.receiveShadow = true; return o; };
const hash = (n) => { const x = Math.sin(n * 127.1 + 311.7) * 43758.5453; return x - Math.floor(x); };

// ---------- the land ----------
// The factory sits on a raised plot in a wide valley that runs past every edge
// of the screen, so zooming and panning never find the end of the world.

const BG = "#16393b";
scene.fog = new THREE.Fog(BG, 150, 330);
renderer.setClearColor(BG, 1);
{
  const ground = new THREE.Mesh(new THREE.PlaneGeometry(700, 700), mat("#3d6a4a"));
  ground.rotation.x = -Math.PI / 2; ground.position.set(W / 2, -0.6, D / 2); ground.receiveShadow = true;
  scene.add(ground);
  const plotD = D + 5.5 - N, plot = box(W + 8, 0.6, plotD, [mat("#6b4a34"), mat("#6b4a34"), mat("#3f6b4e"), mat("#3b281c"), mat("#6b4a34"), mat("#6b4a34")]);
  plot.position.set(W / 2, -0.3, D + 4 - plotD / 2); plot.castShadow = false; scene.add(plot);
  const floor = box(W - 2, 0.12, 17, mat("#c9b99a"));
  floor.position.set(W / 2 + 2, 0.06, 18); floor.castShadow = false; scene.add(floor);
  // a lake and a river south of the plot, low hills beyond
  const water = mat("#3f8fa0", { emissive: "#123c48", emissiveIntensity: 0.4 });
  const lake = new THREE.Mesh(new THREE.CircleGeometry(1, 9), water);
  lake.rotation.x = -Math.PI / 2; lake.scale.set(26, 15, 1); lake.position.set(-24, -0.55, D + 22); scene.add(lake);
  const river = new THREE.Mesh(new THREE.PlaneGeometry(260, 5), water);
  river.rotation.x = -Math.PI / 2; river.rotation.z = 0.12; river.position.set(W / 2 + 60, -0.56, D + 20); scene.add(river);
  const hillMat = [mat("#4a7d55"), mat("#557f4c"), mat("#41704d")];
  for (let i = 0; i < 46; i++) {
    const ang = hash(i + 50) * Math.PI * 2, r = 70 + hash(i + 80) * 120;
    const h = new THREE.Mesh(new THREE.IcosahedronGeometry(1, 0), hillMat[i % 3]);
    h.scale.set(10 + hash(i) * 18, 4 + hash(i + 2) * 12, 10 + hash(i + 4) * 18);
    h.position.set(W / 2 + Math.cos(ang) * r * 1.3, -2, D / 2 + Math.sin(ang) * r);
    h.receiveShadow = true; scene.add(h);
  }
  // trees: instanced so a forest costs two draw calls
  // On the plot, scenery keeps its own radius plus a margin clear of the paved
  // floor, every building and yard, every belt and every district edge.
  const segDist = (x, z, [ax, az], [bx, bz]) => {
    const dx = bx - ax, dz = bz - az, l2 = dx * dx + dz * dz || 1;
    const t = Math.max(0, Math.min(1, ((x - ax) * dx + (z - az) * dz) / l2));
    return Math.hypot(x - ax - t * dx, z - az - t * dz);
  };
  const edges = Object.values(DISTRICTS).flatMap((d) => d.rects.flatMap(([x0, z0, x1, z1]) => [[[x0, z0], [x1, z0]], [[x1, z0], [x1, z1]], [[x1, z1], [x0, z1]], [[x0, z1], [x0, z0]]]));
  const belts = BELTS.flatMap((b) => b.slice(1).map((p, i) => [b[i], p]));
  const taken = (x, z, s) => {
    const r = 0.9 * s + 0.6;
    if (x > 3 - r && x < W - 1 + r && z > 9.5 - r && z < 26.5 + r) return true;
    if ([...Object.values(B), ...Object.values(Y)].some((o) => Math.abs(x - o.x) < o.w / 2 + r + 0.8 && Math.abs(z - o.z) < o.d / 2 + r + 0.8)) return true;
    if (belts.some(([a, b]) => segDist(x, z, a, b) < r + 0.5)) return true;
    return edges.some(([a, b]) => segDist(x, z, a, b) < r);
  };
  const inLake = (x, z) => ((x + 24) / 27) ** 2 + ((z - D - 22) / 16) ** 2 < 1 || (Math.abs(z - (D + 20) - (x - W / 2 - 60) * 0.12) < 4 && x > -10);
  const spots = [];
  for (let i = 0; i < 2600 && spots.length < 1100; i++) {
    let x, z;
    const s = 0.7 + hash(i + 7) * (i < 400 ? 0.9 : 1.4);
    if (i < 400) { x = -3 + hash(i) * (W + 6); z = N + hash(i + 999) * (D + 3 - N); if (taken(x, z, s)) continue; }
    else {
      x = W / 2 + (hash(i) - 0.5) * 300; z = D / 2 + (hash(i + 999) - 0.5) * 240;
      if (x > -5 && x < W + 5 && z > N - 2 && z < D + 5) continue;
      if (inLake(x, z)) continue;
      if (hash(Math.floor(x / 14) * 31 + Math.floor(z / 14) * 7) < 0.3) continue; // clearings
    }
    spots.push([x, z, s, hash(i + 3) > 0.12]);
  }
  const trees = spots.filter((t) => t[3]), rocks = spots.filter((t) => !t[3]);
  const cone = new THREE.InstancedMesh(new THREE.ConeGeometry(0.9, 2.2, 6), mat("#ffffff"), trees.length);
  const stem = new THREE.InstancedMesh(new THREE.BoxGeometry(0.25, 0.8, 0.25), mat("#6b4a34"), trees.length);
  const stone = new THREE.InstancedMesh(new THREE.DodecahedronGeometry(0.45, 0), mat("#8b8f86"), rocks.length);
  const leaf = ["#4f8a5b", "#3f7a4f", "#6aa86a", "#5d955c"].map((c) => new THREE.Color(c));
  const M = new THREE.Matrix4(), P = new THREE.Vector3(), Q = new THREE.Quaternion(), S = new THREE.Vector3();
  trees.forEach(([x, z, s], i) => {
    const y0 = x > -5 && x < W + 5 && z > N - 2 && z < D + 5 ? 0 : -0.6;
    cone.setMatrixAt(i, M.compose(P.set(x, y0 + 1.7 * s, z), Q.identity(), S.set(s, s, s)));
    cone.setColorAt(i, leaf[i % 4]);
    stem.setMatrixAt(i, M.compose(P.set(x, y0 + 0.4 * s, z), Q, S));
  });
  rocks.forEach(([x, z, s], i) => stone.setMatrixAt(i, M.compose(P.set(x, (x > -5 && x < W + 5 && z > N - 2 && z < D + 5 ? 0 : -0.6) + 0.25 * s, z), Q.identity(), S.set(s, s, s))));
  for (const m of [cone, stem, stone]) { m.castShadow = true; scene.add(m); }
}

// ---------- buildings ----------
// Each station has its own shape and motion (buildings.js). A hook for other
// things that live on the floor (agent workers) can add to `extras`.

const glow = {};   // station -> material that glows while it works
const stations = {};
for (const [k, o] of Object.entries(B)) {
  const st = buildStation(k, o);
  stations[k] = st; glow[k] = st.glow;
  scene.add(st.group);
}
export const extras = new THREE.Group();
scene.add(extras);

// districts: a tint on the ground and a painted border, so the floor reads
// as four places instead of a dozen buildings
for (const [key, d] of Object.entries(DISTRICTS)) {
  const tint = new THREE.MeshBasicMaterial({ color: d.color, transparent: true, opacity: 0.1, depthWrite: false });
  const edge = new THREE.MeshBasicMaterial({ color: d.color, transparent: true, opacity: 0.55 });
  d.mats = { tint, edge };
  for (const [x0, z0, x1, z1] of d.rects) {
    const plane = new THREE.Mesh(new THREE.PlaneGeometry(x1 - x0, z1 - z0), tint);
    plane.rotation.x = -Math.PI / 2; plane.position.set((x0 + x1) / 2, 0.14, (z0 + z1) / 2);
    plane.renderOrder = 1;
    scene.add(plane);
    const t = 0.18, y = 0.15;
    for (const [w, dd, x, z] of [[x1 - x0, t, (x0 + x1) / 2, z0 + t], [x1 - x0, t, (x0 + x1) / 2, z1 - t], [t, z1 - z0, x0 + t, (z0 + z1) / 2], [t, z1 - z0, x1 - t, (z0 + z1) / 2]]) {
      const e = new THREE.Mesh(new THREE.PlaneGeometry(w, dd), edge);
      e.rotation.x = -Math.PI / 2; e.position.set(x, y, z); scene.add(e);
    }
  }
}

// ---------- belts ----------
// Each belt is one continuous path: straight runs joined by arcs where it
// turns, so the surface and its chevrons flow round corners with no seam. A
// belt that starts or ends on the side of another belt (a split or a merge)
// begins or ends flush with that belt's edge while the main belt runs on
// unbroken. Chevrons are spaced evenly over the whole path, a whole number of
// them, and grow in and out at the ends so none is ever cut by a wall.

const BELT_W = 0.95, CHEVRON = 0.9, BELT_SPEED = 1.08;

// A path through points with every corner rounded to radius r. at(s) gives the
// position and heading s units along it.
function makePath(points, r = BELT_W) {
  const V = (x, z) => new THREE.Vector2(x, z);
  const pts = points.map(([x, z]) => V(x, z));
  const pieces = [];
  const line = (a, b) => { const len = a.distanceTo(b); if (len > 1e-6) pieces.push({ a: a.clone(), d: b.clone().sub(a).divideScalar(len), len }); };
  let cur = pts[0];
  for (let i = 1; i < pts.length; i++) {
    const p = pts[i];
    if (i === pts.length - 1) { line(cur, p); break; }
    const din = p.clone().sub(pts[i - 1]).normalize(), dout = pts[i + 1].clone().sub(p).normalize();
    const cross = din.x * dout.y - din.y * dout.x;
    if (Math.abs(cross) < 1e-6) continue;
    const turn = Math.acos(Math.max(-1, Math.min(1, din.dot(dout))));
    // a corner may use what is left of the run into it, and half the run out
    // of it unless that run ends the path; a short last stub becomes all arc
    // rather than a tight one whose inner edge would fold over itself
    const out = p.distanceTo(pts[i + 1]);
    const t = Math.min(r * Math.tan(turn / 2), cur.distanceTo(p), i + 1 === pts.length - 1 ? out : out / 2);
    const rr = t / Math.tan(turn / 2);
    const s = p.clone().addScaledVector(din, -t), e = p.clone().addScaledVector(dout, t);
    line(cur, s);
    const n = cross > 0 ? V(-din.y, din.x) : V(din.y, -din.x);
    const c = s.clone().addScaledVector(n, rr);
    const a0 = Math.atan2(s.y - c.y, s.x - c.x);
    let da = Math.atan2(e.y - c.y, e.x - c.x) - a0;
    if (da > Math.PI) da -= 2 * Math.PI; else if (da < -Math.PI) da += 2 * Math.PI;
    pieces.push({ c, r: rr, a0, da, len: Math.abs(da) * rr });
    cur = e;
  }
  const total = pieces.reduce((n, q) => n + q.len, 0);
  const at = (s) => {
    s = Math.max(0, Math.min(total, s));
    for (const q of pieces) {
      if (s > q.len && q !== pieces.at(-1)) { s -= q.len; continue; }
      if (q.d) return { x: q.a.x + q.d.x * s, z: q.a.y + q.d.y * s, dx: q.d.x, dz: q.d.y };
      const a = q.a0 + q.da * (s / q.len), sg = Math.sign(q.da);
      return { x: q.c.x + q.r * Math.cos(a), z: q.c.y + q.r * Math.sin(a), dx: -Math.sin(a) * sg, dz: Math.cos(a) * sg };
    }
    return { x: pts[0].x, z: pts[0].y, dx: 1, dz: 0 };
  };
  // centerline samples: ends of straight runs, and every few degrees round arcs
  const samples = () => {
    const out = [];
    let s0 = 0;
    for (const q of pieces) {
      const steps = q.d ? 1 : Math.max(4, Math.ceil(Math.abs(q.da) / 0.15));
      for (let k = out.length ? 1 : 0; k <= steps; k++) out.push(at(s0 + (q.len * k) / steps));
      s0 += q.len;
    }
    return out;
  };
  return { total, at, samples };
}

const BELT_H = 0.22;
function beltStrip(c, widthAt = () => BELT_W) {
  const top = [], side = [];
  const L = c.map((q) => { const h = widthAt(q) / 2; return [q.x + q.dz * h, q.z - q.dx * h]; });
  const R = c.map((q) => { const h = widthAt(q) / 2; return [q.x - q.dz * h, q.z + q.dx * h]; });
  // each triangle wound to face `want` (up, or out from the belt)
  const tri = (to, a, b, d, want) => {
    const ux = b[0] - a[0], uy = b[1] - a[1], uz = b[2] - a[2], vx = d[0] - a[0], vy = d[1] - a[1], vz = d[2] - a[2];
    const n = [uy * vz - uz * vy, uz * vx - ux * vz, ux * vy - uy * vx];
    to.push(...(n[0] * want[0] + n[1] * want[1] + n[2] * want[2] >= 0 ? [...a, ...b, ...d] : [...a, ...d, ...b]));
  };
  const quad = (to, a, b, d, e, want) => { tri(to, a, b, d, want); tri(to, b, e, d, want); };
  const at = ([x, z], y) => [x, y, z];
  for (let i = 0; i + 1 < c.length; i++) {
    quad(top, at(L[i], BELT_H), at(R[i], BELT_H), at(L[i + 1], BELT_H), at(R[i + 1], BELT_H), [0, 1, 0]);
    const q = c[i];
    quad(side, at(L[i], 0), at(L[i], BELT_H), at(L[i + 1], 0), at(L[i + 1], BELT_H), [q.dz, 0, -q.dx]);
    quad(side, at(R[i], 0), at(R[i], BELT_H), at(R[i + 1], 0), at(R[i + 1], BELT_H), [-q.dz, 0, q.dx]);
  }
  for (const [k, s] of [[0, -1], [c.length - 1, 1]]) quad(side, at(L[k], 0), at(L[k], BELT_H), at(R[k], 0), at(R[k], BELT_H), [c[k].dx * s, 0, c[k].dz * s]);
  const g = new THREE.BufferGeometry();
  g.setAttribute("position", new THREE.Float32BufferAttribute([...top, ...side], 3));
  g.addGroup(0, top.length / 3, 0); g.addGroup(top.length / 3, side.length / 3, 1);
  g.computeVertexNormals();
  return g;
}

const belts = [];
{
  const footprints = [...Object.values(B), ...Object.values(Y)];
  const inside = ([x, z], o, m = 0) => Math.abs(x - o.x) <= o.w / 2 + m && Math.abs(z - o.z) <= o.d / 2 + m;
  const onSegInterior = ([px, pz], [ax, az], [bx, bz]) => {
    const dx = bx - ax, dz = bz - az, l2 = dx * dx + dz * dz;
    const t = ((px - ax) * dx + (pz - az) * dz) / l2;
    return t > 1e-3 && t < 1 - 1e-3 && Math.abs((px - ax) * dz - (pz - az) * dx) / Math.sqrt(l2) < 1e-3;
  };
  const sameBelt = (b, belt) => b === belt;
  // where an end meets: a building or yard wall, the side of another belt, or open floor
  const settle = (belt, p, q) => {
    const [ux, uz] = (() => { const dx = q[0] - p[0], dz = q[1] - p[1], l = Math.hypot(dx, dz); return [dx / l, dz / l]; })();
    if (BELTS.some((b) => !sameBelt(b, belt) && b.slice(1).some((r, i) => onSegInterior(p, b[i], r))))
      return [p[0] + ux * BELT_W / 2, p[1] + uz * BELT_W / 2];
    const o = footprints.find((f) => inside(p, f, 0.6));
    if (!o) return p;
    return ux ? [o.x + Math.sign(ux) * o.w / 2, p[1]] : [p[0], o.z + Math.sign(uz) * o.d / 2];
  };
  const topMat = mat("#3a3328"), sideMat = mat("#232019");
  for (const belt of BELTS) {
    const pts = belt.map((p) => [...p]);
    pts[0] = settle(belt, belt[0], belt[1]);
    pts[pts.length - 1] = settle(belt, belt.at(-1), belt.at(-2));
    const path = makePath(pts);
    // the belt's surface: a strip of quads between the centerline offset half a
    // width each side, so its width holds through every straight and arc
    // (one polygon triangulated whole filled in wrong wherever an edge folded)
    const base = new THREE.Mesh(beltStrip(path.samples()), [topMat, sideMat]);
    base.receiveShadow = true; scene.add(base);
    const n = Math.max(1, Math.round(path.total / CHEVRON));
    belts.push({ path, n, gap: path.total / n, mesh: base, samples: path.samples() });
  }
}
// After Minard's flow map: each belt is as wide as its stage's last 7 days of
// traffic, from 0.6x to 1.8x, so a busy stage feeding a quiet one reads at a
// glance. The main belt changes width at each station it passes.
let beltsFor = "";
function sizeBelts(T) {
  const day = new Date(T).toISOString().slice(0, 10), D7 = (state.days || []).filter((d) => d.day <= day).slice(-7);
  const key = `${day}|${D7.map((d) => d.updatedAt).join()}`;
  if (key === beltsFor || !D7.length) return;
  beltsFor = key;
  const sum = (f) => D7.reduce((n, d) => n + (f(d) || 0), 0);
  const v = { opened: sum((d) => d.opened), issuesIn: sum((d) => d.flow?.issues?.in), gateIn: sum((d) => d.flow?.gate?.in), readyIn: sum((d) => d.flow?.ready?.in), merged: sum((d) => d.merged), closed: sum((d) => d.closed) };
  const max = Math.max(1, ...Object.values(v));
  const w = (x) => BELT_W * Math.min(1.8, Math.max(0.6, 0.6 + (1.2 * (x || 0)) / max));
  belts.forEach((b, i) => { b.widthAt = (q) => w(TRAFFIC[i](v, q)); b.mesh.geometry.dispose(); b.mesh.geometry = beltStrip(b.samples, b.widthAt); });
}
// chevrons ride every belt as one instanced mesh, placed along each path each frame
const chevrons = (() => {
  const s = new THREE.Shape([[-0.2, -0.3], [0.05, 0], [-0.2, 0.3], [-0.07, 0.3], [0.18, 0], [-0.07, -0.3]].map(([x, y]) => new THREE.Vector2(x, y)));
  const g = new THREE.ShapeGeometry(s); g.rotateX(-Math.PI / 2);
  const m = new THREE.InstancedMesh(g, new THREE.MeshBasicMaterial({ color: "#e8b931" }), belts.reduce((n, b) => n + b.n, 0));
  m.frustumCulled = false; scene.add(m);
  return m;
})();
let beltPhase = 0;
const beltM = new THREE.Matrix4(), beltQ = new THREE.Quaternion(), beltP = new THREE.Vector3(), beltS = new THREE.Vector3(), UP = new THREE.Vector3(0, 1, 0);
function moveBelts(dt) {
  beltPhase += dt * BELT_SPEED;
  let i = 0;
  for (const b of belts) {
    for (let k = 0; k < b.n; k++) {
      const s = (k * b.gap + beltPhase) % b.path.total;
      const q = b.path.at(s);
      // grow in from the start and shrink into the end, so no chevron is cut
      const grow = Math.max(0, Math.min(1, s / 0.3, (b.path.total - s) / 0.3));
      beltQ.setFromAxisAngle(UP, Math.atan2(-q.dz, q.dx));
      // chevrons widen with their belt but never shrink below 80%, so they stay legible
      const wide = b.widthAt ? Math.max(0.8, b.widthAt(q) / BELT_W) : 1;
      chevrons.setMatrixAt(i++, beltM.compose(beltP.set(q.x, 0.225, q.z), beltQ, beltS.set(grow, 1, grow * wide)));
    }
  }
  chevrons.instanceMatrix.needsUpdate = true;
}
moveBelts(0);

// ---------- yards ----------

{
  const posts = [];
  for (const y of Object.values(Y)) {
    const pad = box(y.w, 0.08, y.d, mat("#7d6a52")); pad.position.set(y.x, 0.04, y.z); pad.castShadow = false; scene.add(pad);
    for (let x = -y.w / 2; x <= y.w / 2 + 0.01; x += 1) posts.push([y.x + x, y.z - y.d / 2], [y.x + x, y.z + y.d / 2]);
    for (let z = -y.d / 2 + 1; z < y.d / 2; z += 1) posts.push([y.x - y.w / 2, y.z + z], [y.x + y.w / 2, y.z + z]);
  }
  // every yard's fence posts in one draw
  const inst = new THREE.InstancedMesh(new THREE.BoxGeometry(0.12, 0.6, 0.12), mat("#d8cdb6"), posts.length);
  const m4 = new THREE.Matrix4();
  posts.forEach(([px, pz], i) => inst.setMatrixAt(i, m4.makeTranslation(px, 0.3, pz)));
  inst.castShadow = true; scene.add(inst);
}

// ---------- crates ----------

const CRATE = 0.62, GAP = 0.78;
const crateGeo = new THREE.BoxGeometry(1, 1, 1);
const crateMat = new THREE.MeshLambertMaterial({ flatShading: true });
const crates = new THREE.InstancedMesh(crateGeo, crateMat, 1400);
crates.castShadow = crates.receiveShadow = true;
crates.count = 0;
scene.add(crates);
let crateItems = [];

const movers = new THREE.InstancedMesh(crateGeo, new THREE.MeshLambertMaterial({ flatShading: true }), 300);
movers.castShadow = true; movers.count = 0; movers.frustumCulled = false;
scene.add(movers);
let flying = [];

const tmpM = new THREE.Matrix4(), tmpQ = new THREE.Quaternion(), tmpE = new THREE.Euler(), tmpV = new THREE.Vector3(), tmpS = new THREE.Vector3(), tmpC = new THREE.Color();

function issueColor(x) {
  if (x.labels.includes("bug")) return COLOR.bug;
  if (x.labels.includes("enhancement") || x.labels.includes("feature")) return COLOR.enhancement;
  if (x.labels.includes("documentation")) return COLOR.documentation;
  return x.labels.length ? COLOR.other : COLOR.none;
}

function placeCrates(s) {
  crateItems = [];
  let i = 0;
  const now = s.now;
  const pile = (yard, items, colorOf) => {
    const cols = Math.max(1, Math.floor((yard.w - 0.4) / GAP));
    const rows = Math.max(1, Math.floor((yard.d - 0.4) / GAP));
    const layer = cols * rows;
    items.forEach((x, n) => {
      if (i >= crates.instanceMatrix.count) return;
      const L = Math.floor(n / layer), r = n % layer;
      const cx = yard.x - yard.w / 2 + 0.2 + GAP / 2 + (r % cols) * GAP;
      const cz = yard.z + yard.d / 2 - 0.2 - GAP / 2 - Math.floor(r / cols) * GAP;
      const stale = now - x.updated > STALE_DAYS * DAY;
      const h = stale ? CRATE * 0.85 : CRATE;
      const tilt = stale ? (hash(x.number) - 0.5) * 0.5 : 0;
      tmpE.set(0, tilt, stale ? (hash(x.number + 1) - 0.5) * 0.12 : 0);
      tmpQ.setFromEuler(tmpE);
      tmpV.set(cx, 0.08 + h / 2 + L * CRATE, cz);
      tmpS.set(CRATE, h, CRATE);
      crates.setMatrixAt(i, tmpM.compose(tmpV, tmpQ, tmpS));
      crates.setColorAt(i, tmpC.set(stale ? COLOR.stale : colorOf(x)));
      crateItems[i] = { item: x, stale, yard };
      i++;
    });
  };
  const newest = (a, b) => b.created - a.created, oldest = (a, b) => a.created - b.created;
  pile(Y.store, s.issues.slice().sort(newest), issueColor);
  pile(Y.queue, s.ready.slice().sort(oldest), (x) => `#${tmpC.set(COLOR.pr).lerp(new THREE.Color(COLOR.prOld), Math.min(1, (now - x.created) / (60 * DAY))).getHexString()}`);
  pile(Y.gated, s.gated.slice().sort(newest), () => COLOR.pr);
  pile(Y.drafts, s.drafts.slice().sort(newest), () => COLOR.draft);
  pile(Y.bots, s.bots.slice().sort(newest), () => COLOR.bot);
  crates.count = i;
  crates.instanceMatrix.needsUpdate = true;
  if (crates.instanceColor) crates.instanceColor.needsUpdate = true;
  crates.computeBoundingSphere();
}

// ---------- events -> crates on belts ----------

const active = {};
// Only events that arrive over Jetstream after the page loads move on the
// floor; each crate carries its number. Earlier events stay in the log.
function spawn(e) {
  const at = performance.now();
  if (e.kind === "release") { launches.push({ at, tag: e.title }); active.pad = at; return; }
  const ride = rideOf(e);
  if (!ride) return;
  // crates take the same rounded corners the belts do
  const path = makePath(ride.way);
  const color = e.pr ? COLOR.pr : e.kind === "closed" ? "#b0796a" : COLOR.none;
  let tag = null;
  if (e.num) { tag = document.createElement("div"); tag.className = "sign tag"; tag.textContent = `#${e.num}`; tag.hidden = true; labelsEl.append(tag); }
  flying.push({ e, path, total: path.total, at, color, size: 1.35, tag });
  for (const b of ride.lit) active[b] = at;
}

// A replayed day from before item-level history: its flow rides the floor as
// unlabeled crates spread over the time that day takes to play, so busy days
// look busy. At most 40 crates a day.
function spawnDay(rec, spanMs) {
  const f = rec.flow || {}, merged = rec.merged || 0;
  const batch = [
    ...Array(f.issues?.in || 0).fill({ kind: "opened", pr: false }),
    ...Array(f.issues?.out || 0).fill({ kind: "closed", pr: false }),
    ...Array(f.ready?.in || 0).fill({ kind: "opened", pr: true }),
    ...Array(Math.min(merged, f.ready?.out || merged)).fill({ kind: "merged", pr: true }),
    ...Array(Math.max(0, (f.ready?.out || 0) - merged)).fill({ kind: "closed", pr: true }),
    ...Array(f.gate?.in || 0).fill({ kind: "gated", pr: true }),
  ];
  const step = Math.max(1, batch.length / 40);
  // interleave the kinds the same way every time this day plays
  const seed = Date.parse(rec.day) / DAY;
  const picks = batch.filter((_, i) => i % step < 1).map((e, i) => [hash(seed + i * 13.7), e]).sort((a, b) => a[0] - b[0]).map((x) => x[1]);
  picks.forEach((e, i) => setTimeout(() => spawn({ ...e, num: null, title: "" }), (i / Math.max(1, picks.length)) * spanMs));
}

// ---------- smoke + rockets ----------

const puffMesh = new THREE.InstancedMesh(new THREE.IcosahedronGeometry(1, 0), new THREE.MeshLambertMaterial({ color: "#e9e4da", flatShading: true, transparent: true, opacity: 0.7 }), 120);
puffMesh.count = 0; puffMesh.frustumCulled = false; scene.add(puffMesh);
let puffs = [];
function puff(k, n = 1) {
  const o = B[k], c = stations[k]?.chimney;
  const [cx, cy, cz] = c ? [o.x + c[0], c[1], o.z + c[2]] : [o.x + o.w / 2 - 0.8, o.h + 1.9, o.z - o.d / 2 + 0.8];
  for (let i = 0; i < n; i++) puffs.push({ x: cx, z: cz, y: cy, at: performance.now() + i * 150, drift: (hash(performance.now() + i) - 0.5) * 0.6 });
}
const launches = [];
const rocket = (() => {
  const g = new THREE.Group();
  const body = new THREE.Mesh(new THREE.CylinderGeometry(0.45, 0.55, 2.6, 8), mat("#efe3cf")); body.position.y = 1.3; g.add(body);
  const nose = new THREE.Mesh(new THREE.ConeGeometry(0.45, 1, 8), mat("#d9704a")); nose.position.y = 3.1; g.add(nose);
  const flame = new THREE.Mesh(new THREE.ConeGeometry(0.4, 1.4, 8), new THREE.MeshBasicMaterial({ color: "#ffb347" })); flame.rotation.x = Math.PI; flame.position.y = -0.6; g.add(flame);
  g.position.set(B.pad.x, B.pad.h, B.pad.z); g.visible = false; scene.add(g);
  return g;
})();

// ---------- signs ----------

const labelsEl = document.getElementById("labels");
const signs = [];
function sign(x, y, z, cls = "") {
  const el = document.createElement("div"); el.className = `sign ${cls}`;
  el.innerHTML = "<b></b><span></span>"; labelsEl.append(el);
  const s = { el, b: el.firstChild, span: el.lastChild, pos: new THREE.Vector3(x, y, z) };
  signs.push(s); return s;
}
const bSign = {}, ySign = {};
for (const [k, o] of Object.entries(B)) { bSign[k] = sign(o.x, (o.top || o.h) + 0.9, o.z); Object.assign(bSign[k].el.dataset, { kind: "station", key: k }); }
const dSign = {};
for (const [k, d] of Object.entries(DISTRICTS)) {
  const [x0, z0, x1] = d.rects[0];
  dSign[k] = sign((x0 + x1) / 2, 0.4, z0 + 0.8, "district");
  dSign[k].clamp = true;
  // on a phone the floor runs down the screen, so the plan's district is named at its top edge, clear of the steps
  if (k === "works") dSign[k].edge = [x0, (x0 + x1) / 2];
  dSign[k].el.style.setProperty("--c", d.color);
  Object.assign(dSign[k].el.dataset, { kind: "district", key: k });
}
for (const [k, y] of Object.entries(Y)) { ySign[k] = sign(y.x, 2.6, y.z, "yard"); Object.assign(ySign[k].el.dataset, { kind: "yard", key: k }); }
// the rework loop beside the maintainer (built with the floor, below)
const LOOP = { x: 50.4 + E, z: 23.4 };
const loopSign = sign(LOOP.x, 1.9, LOOP.z + 0.4, "yard");

// ---------- CI lamp: on the belt into the press, red while CI fails on main ----------
const LAMP = { x: 58.3 + E, z: 13.6 };
const lampLight = new THREE.MeshBasicMaterial({ color: "#56606a" });
{
  const post = new THREE.Mesh(new THREE.CylinderGeometry(0.08, 0.08, 1.8, 6), mat("#2a2a2a"));
  post.position.set(LAMP.x, 0.9, LAMP.z); scene.add(post);
  const bulb = new THREE.Mesh(new THREE.SphereGeometry(0.42, 10, 8), lampLight);
  bulb.position.set(LAMP.x, 1.95, LAMP.z); scene.add(bulb);
}
const ciSign = sign(LAMP.x, 2.9, LAMP.z);
let sig = { works: null, items: null, ci: null }; // recomputed when a record arrives and every 30s
function readSignals() {
  sig = { works: works(), items: items(), ci: ci() };
  const c = sig.ci, names = (rs) => [...new Set(rs.map((r) => r.workflow))].join(", ");
  ciSign.el.hidden = rewind.active || !(c.red.length || c.running.length);
  if (c.red.length) { ciSign.b.textContent = "CI failing on main"; ciSign.span.textContent = names(c.red); ciSign.el.dataset.hot = "1"; }
  else if (c.running.length) { ciSign.b.textContent = "CI running"; ciSign.span.textContent = names(c.running); ciSign.el.dataset.hot = ""; }
  ciSign.w = 0;
  lampLight.color.set(!c.known ? "#56606a" : c.red.length ? "#ff4a3a" : "#4fd27a");
  for (const k of WORKS) {
    const w = sig.works[k], tip = w.running.flatMap((r) => r.numbers || []).map((n) => `#${n}`).join(" ");
    bSign[k].span.textContent = !rewind.active && w.running.length ? `running ${tip}`.trim() : B[k].sub;
    bSign[k].w = 0;
  }
  for (const k of STEPS) {
    const here = sig.items.at[NODE[k].id];
    bSign[k].span.textContent = !rewind.active && here.length ? here.map((n) => `#${n}`).join(" ") : B[k].sub;
    bSign[k].w = 0;
  }
  followRuns();
}
// An item's crate rides into the plan when its run starts and out of its last
// step when the run completes; its stage event moves it in between.
let inPlan = null;
function followRuns() {
  const now = new Map(sig.items.running.map((n) => [n, Object.keys(sig.items.at).find((id) => sig.items.at[id].includes(n)) || null]));
  if (inPlan && !rewind.active) for (const [n, stage] of inPlan) {
    if (now.has(n)) continue;
    const r = [...state.runs.values()].filter((x) => x.flow === PLAN.flow && x.numbers?.includes(n)).sort((a, b) => Date.parse(a.at) - Date.parse(b.at)).at(-1);
    if (r?.state === "completed") spawn({ kind: "finished", num: n, stage: stage || PLAN.starts[0].id, pr: !!state.open.get(n)?.pr });
  }
  inPlan = now;
}
setInterval(readSignals, 3e4);

function updateSigns(s) {
  const text = (sg, b, span, hot = false) => { sg.b.textContent = b; sg.span.textContent = span; sg.el.dataset.hot = hot ? "1" : ""; sg.w = 0; };
  for (const [k, o] of Object.entries(B)) text(bSign[k], o.name, o.sub);
  text(bSign.dock, "new", `${s.in7} this week`);
  text(bSign.press, "merged", `${s.merged7} this week`);
  text(bSign.recycle, "closed", `${s.out7 - s.merged7} this week`);
  const dusty = s.issues.filter((x) => s.now - x.updated > STALE_DAYS * DAY).length;
  const U = (k) => { const n = usual(k, s); return n.ok ? ` · usual ${Math.round(n.lo)}–${Math.round(n.hi)}` : ""; };
  const by = openedBy(rewind.events.length ? rewind.events : state.events, rewind.active ? rewind.t : Date.now());
  text(dSign.front, DISTRICTS.front.name, `${s.in7} opened this week${U("front")} · ${by.contributors} by contributors${sinceLabel(by)}`);
  text(dSign.works, DISTRICTS.works.name, `${s.issues.length} open${U("works")} · ${dusty} untouched 30d+`, dusty / Math.max(1, s.issues.length) > 0.4);
  const oldestReady = s.ready.reduce((a, x) => Math.max(a, s.now - x.created), 0) / DAY;
  text(dSign.desk, DISTRICTS.desk.name, `${s.ready.length} PRs · oldest opened ${Math.floor(oldestReady)}d ago`);
  text(dSign.out, DISTRICTS.out.name, `${s.merged7} merged · ${s.out7 - s.merged7} closed`);
  text(ySign.store, String(s.issues.length), `open issues · ${dusty} untouched 30d+`, dusty / Math.max(1, s.issues.length) > 0.4);
  text(ySign.queue, String(s.ready.length), "PRs ready for review");
  text(ySign.gated, String(s.gated.length), "PRs missing an issue link", s.gated.length > 25);
  text(ySign.drafts, String(s.drafts.length), "draft PRs");
  text(ySign.bots, String(s.bots.length), "bot PRs");
  // sent back: changes requested on a review, or a PR held for a missing issue link
  const events = rewind.events.length ? rewind.events : state.events, T = rewind.active ? rewind.t : Date.now();
  const back = weekCount(events, T, (e) => (e.kind === "review" && e.state === "changes_requested") || e.kind === "gated");
  text(loopSign, String(back.n), back.partial ? `sent back${sinceLabel(back)}` : "sent back this week");
}

// ---------- camera framing ----------
// The camera hovers close over the floor. It drifts toward wherever work just
// happened, and anyone can drag, pinch or scroll to look around; after a while
// it goes back to touring by itself.

let viewW = 0, viewH = 0, pxPerUnit = 10, portrait = false, fitScale = 10;
const corners = [];
for (const x of [-1, W + 1]) for (const y of [-0.6, 4]) for (const z of [N + 1.5, D + 1.5]) corners.push(new THREE.Vector3(x, y, z));
const view = { zoom: 1, want: 1, focus: target.clone(), touchedAt: -1e9 };
if (innerHeight > innerWidth * 1.05) view.focus.set(B.dock.x, 0, B.dock.z);
// On wide screens the board covers the floor's left side: the whole floor fits in
// what it leaves (`lead`), and the view centers there while the board shows (`lean`).
let lead = 0, lean = 0;
const closeZoom = () => (portrait ? 1.85 : ((viewW < 1100 ? 1.45 : 1.3) * innerWidth) / (innerWidth - lead));
let overview = false;

function aim(t) {
  const az = (portrait ? 78 : -9) * (Math.PI / 180);
  const el = (portrait ? 48 : 44) * (Math.PI / 180);
  camera.position.set(target.x + Math.sin(az) * Math.cos(el) * 120, Math.sin(el) * 120, target.z + Math.cos(az) * Math.cos(el) * 120);
  camera.lookAt(target);
  camera.updateMatrixWorld();
}

function frame() {
  const css = getComputedStyle(document.documentElement), px = (k) => parseFloat(css.getPropertyValue(k)) || 0;
  viewW = innerWidth - px("--pane-w"); viewH = innerHeight - px("--bar-h") - px("--pane-h");
  // Orientation and scale come from the whole window, not what an open page
  // leaves of it: opening a page narrows the view but never turns or rescales
  // the floor, so you keep your bearings while it zooms in.
  const fullW = innerWidth, fullH = innerHeight - px("--bar-h");
  portrait = fullH > fullW * 1.05;
  renderer.setSize(viewW, viewH, false);
  // the scale that fits the whole plot between the HUD bars; zoom multiplies it
  const keep = target.clone();
  target.set(W / 2, 0, MID); aim(0);
  let minX = Infinity, maxX = -Infinity, minY = Infinity, maxY = -Infinity;
  for (const c of corners) { const p = c.clone().applyMatrix4(camera.matrixWorldInverse); minX = Math.min(minX, p.x); maxX = Math.max(maxX, p.x); minY = Math.min(minY, p.y); maxY = Math.max(maxY, p.y); }
  const usableH = fullH * (portrait ? 0.62 : 0.76);
  fitScale = Math.min((fullW - (portrait ? 0 : lead)) / (maxX - minX), usableH / (maxY - minY));
  target.copy(keep);
  if (!view.ready) { view.zoom = view.want = overview ? 1 : closeZoom(); view.ready = true; }
  project();
}

function project() {
  pxPerUnit = fitScale * view.zoom;
  const halfW = viewW / pxPerUnit / 2, halfH = viewH / pxPerUnit / 2;
  const shift = (portrait ? 0.03 : 0.035) * viewH / pxPerUnit; // HUD is heavier on top
  const side = portrait ? 0 : lean / pxPerUnit / 2;
  camera.left = -halfW - side; camera.right = halfW - side;
  camera.top = halfH + shift; camera.bottom = -halfH + shift;
  camera.updateProjectionMatrix();
  const px = pxPerUnit * (portrait ? 0.62 : 0.8);
  document.documentElement.style.setProperty("--s", `${Math.max(13, Math.min(52, px))}px`);
  document.body.dataset.near = px > 17 ? "1" : "";
}
addEventListener("resize", () => { const was = portrait; frame(); if (was !== portrait) { view.ready = false; frame(); } });

// where the camera wants to look: the latest busy building, else a slow tour
const TOUR = ["dock", "gate", "intake", ...STEPS, "desk", "press", "recycle"];
let lastBusy = "";
// A live event from Jetstream flies the camera to where that item lands,
// pulses the building and flashes its log line, then the tour resumes.
const LANDS = { opened: "dock", gated: "gate", labeled: "labeler", review: "desk", updated: "desk", merged: "press", closed: "recycle", release: "pad" };
const landOf = (e) => (triaged(e) ? LAST_STEP : e.kind === "stage" ? keyOf[e.stage] : e.kind === "comment" ? (e.pr ? "desk" : "intake") : LANDS[e.kind]);
const live = { k: "", at: -1e9, id: "", flashAt: -1e9 };
const LIVE_MS = 10e3;
function showLive(e) {
  const k = landOf(e);
  if (k) Object.assign(live, { k, at: performance.now() });
  Object.assign(live, { id: e.id, flashAt: Date.now() });
}
function tourPoint(now) {
  if (overview || view.zoom < 1.08) return [W / 2, MID];
  if (now - live.at < LIVE_MS) { const o = B[live.k]; return [o.x, o.z]; }
  let best = "", at = -1e9;
  for (const k in active) if (active[k] > at && now - active[k] < 12e3) { at = active[k]; best = k; }
  if (best) lastBusy = best;
  const k = best || TOUR[Math.floor(now / 11e3) % TOUR.length];
  const o = B[k] || B.desk;
  // on wide screens lean toward the work but keep most of the floor in view
  const pull = portrait ? 1 : 0.4;
  return [W / 2 + (o.x - W / 2) * pull, MID + (o.z - MID) * pull];
}
const clampFocus = () => {
  const m = 4;
  view.focus.x = Math.max(-m, Math.min(W + m, view.focus.x));
  view.focus.z = Math.max(N - m, Math.min(D + m, view.focus.z));
};
const reduceMotion = matchMedia("(prefers-reduced-motion: reduce)");
function steer(now, dt) {
  if (!drilled() && now - view.touchedAt > 30e3) {
    const [x, z] = tourPoint(now);
    const k = 1 - Math.exp(-dt * (now - live.at < LIVE_MS ? 1.4 : 0.35));
    view.focus.x += (x - view.focus.x) * k; view.focus.z += (z - view.focus.z) * k;
    if (now - view.touchedAt > 60e3) view.want = overview ? 1 : closeZoom();
  }
  // zoom and pan ease together and settle in about half a second; with reduced
  // motion they jump
  const still = reduceMotion.matches, kz = still ? 1 : 1 - Math.exp(-dt * 7);
  const before = view.zoom;
  view.zoom += (view.want - view.zoom) * kz;
  const kf = still ? 1 : 1 - Math.exp(-dt * 7);
  target.x += (view.focus.x - target.x) * kf; target.z += (view.focus.z - target.z) * kf;
  if (Math.abs(before - view.zoom) > 1e-4) project();
}

// drag to pan, pinch or scroll to zoom. Pointers are tracked by id and
// forgotten on up, cancel, lost capture, blur and a hidden tab, and a first
// finger down starts clean, so a touch that ended somewhere else can't leave
// the floor stuck thinking a second finger is down. Signs don't take touches:
// they let gestures through, and a tap is matched to a sign by position.
const pointers = new Map();
let dragged = 0, pinch0 = 0, zoom0 = 1;
const resetGesture = () => { pointers.clear(); pinch0 = 0; };
function panBy(dx, dy) {
  const right = new THREE.Vector3().setFromMatrixColumn(camera.matrixWorld, 0); right.y = 0; right.normalize();
  const up = new THREE.Vector3().setFromMatrixColumn(camera.matrixWorld, 1); up.y = 0; up.normalize();
  const el = Math.asin(camera.position.clone().sub(target).normalize().y);
  view.focus.addScaledVector(right, -dx / pxPerUnit).addScaledVector(up, dy / pxPerUnit / Math.sin(el));
  clampFocus();
  target.copy(view.focus);
  view.touchedAt = performance.now();
}
canvas.addEventListener("pointerdown", (e) => {
  if (e.isPrimary) resetGesture();
  pointers.set(e.pointerId, { x: e.clientX, y: e.clientY });
  canvas.setPointerCapture(e.pointerId);
  dragged = 0;
  if (pointers.size === 2) { const [a, b] = [...pointers.values()]; pinch0 = Math.hypot(a.x - b.x, a.y - b.y); zoom0 = view.want; }
});
canvas.addEventListener("pointermove", (e) => {
  const p = pointers.get(e.pointerId); if (!p) return;
  const dx = e.clientX - p.x, dy = e.clientY - p.y;
  p.x = e.clientX; p.y = e.clientY;
  if (pointers.size === 1) { dragged += Math.abs(dx) + Math.abs(dy); if (dragged > 6) { panBy(dx, dy); showTip(null); } }
  else if (pointers.size === 2) {
    const [a, b] = [...pointers.values()];
    view.want = view.zoom = Math.max(0.85, Math.min(4.5, zoom0 * Math.hypot(a.x - b.x, a.y - b.y) / pinch0));
    dragged = 99; view.touchedAt = performance.now(); project();
  }
});
const lift = (e) => { pointers.delete(e.pointerId); if (pointers.size < 2) pinch0 = 0; };
addEventListener("pointerup", lift);
addEventListener("pointercancel", lift);
canvas.addEventListener("lostpointercapture", lift);
addEventListener("blur", resetGesture);
document.addEventListener("visibilitychange", resetGesture);
canvas.addEventListener("wheel", (e) => {
  e.preventDefault();
  view.want = Math.max(0.85, Math.min(4.5, view.want * Math.exp(-e.deltaY * 0.0015)));
  view.touchedAt = performance.now();
}, { passive: false });
canvas.addEventListener("dblclick", () => toggleOverview());
document.getElementById("view-btn").addEventListener("click", toggleOverview);
addEventListener("keydown", (e) => { if (e.key === "o" || e.key === "0") toggleOverview(); });
function toggleOverview() {
  overview = view.want > 1.05 ? true : false;
  view.want = overview ? 1 : closeZoom();
  view.touchedAt = -1e9;
  document.getElementById("view-btn").textContent = overview ? "close up" : "whole floor";
}

// ---------- merging what never moves ----------
// Every mesh that keeps its place is merged into a few meshes, one per look,
// so the floor costs tens of draw calls instead of hundreds. A part that moves
// keeps its own node and its rigid children merge into it. Plain flat colours
// share one material through vertex colours; a material the page changes later
// (anything emissive or see-through, the lamp) keeps its own merged mesh. The
// originals stay in the scene, hidden, so picking still hits them.
function bake() {
  scene.updateMatrixWorld(true);
  const moving = new Set([rocket, crates, movers, chevrons, puffMesh, loop.rider, ...belts.map((b) => b.mesh), ...Object.values(stations).flatMap((s) => s.moving || [])]);
  const flat = new Map(), inv = new THREE.Matrix4(), m4 = new THREE.Matrix4(), col = new THREE.Color();
  const plain = (m) => m.isMeshLambertMaterial && !m.transparent && m.emissive.getHex() === 0 && m.flatShading && !m.map;
  const add = (o, owner) => {
    if (!o.isMesh || o.isInstancedMesh || o === owner || o.userData.keep) return;
    const mats = Array.isArray(o.material) ? o.material : [o.material];
    const groups = Array.isArray(o.material) ? o.geometry.groups : [{ start: 0, count: Infinity, materialIndex: 0 }];
    const g = o.geometry.index ? o.geometry.toNonIndexed() : o.geometry.clone();
    m4.multiplyMatrices(inv.copy(owner.matrixWorld).invert(), o.matrixWorld);
    g.applyMatrix4(m4);
    for (const gr of groups) {
      const mt = mats[gr.materialIndex], p = plain(mt);
      const key = `${owner.uuid}|${p ? "plain" : mt.uuid}|${o.castShadow}|${o.receiveShadow}|${o.renderOrder}`;
      let e = flat.get(key);
      if (!e) flat.set(key, (e = { owner, station: o.userData.station, mat: p ? null : mt, cast: o.castShadow, receive: o.receiveShadow, order: o.renderOrder, pos: [], nor: [], col: p ? [] : null }));
      const pos = g.attributes.position.array, nor = g.attributes.normal.array;
      const a = gr.start * 3, b = Math.min(pos.length, (gr.start + gr.count) * 3);
      e.pos.push(pos.subarray(a, b)); e.nor.push(nor.subarray(a, b));
      if (p) { col.copy(mt.color); const c = new Float32Array(b - a); for (let i = 0; i < c.length; i += 3) c.set([col.r, col.g, col.b], i); e.col.push(c); }
    }
    o.visible = false;
  };
  // the floor itself, then each moving part: a mesh merges into its nearest moving ancestor
  const ownerOf = (o) => { for (let a = o.parent; a; a = a.parent) if (moving.has(a)) return a; return scene; };
  const all = []; scene.traverse((o) => all.push(o));
  for (const o of all) if (!moving.has(o) && o.visible) {
    let hidden = false; for (let a = o.parent; a; a = a.parent) if (!a.visible) hidden = true;
    if (!hidden) add(o, ownerOf(o));
  }
  const cat = (xs) => { const out = new Float32Array(xs.reduce((n, x) => n + x.length, 0)); let i = 0; for (const x of xs) { out.set(x, i); i += x.length; } return out; };
  const vc = new THREE.MeshLambertMaterial({ vertexColors: true, flatShading: true });
  for (const e of flat.values()) {
    const g = new THREE.BufferGeometry();
    g.setAttribute("position", new THREE.BufferAttribute(cat(e.pos), 3));
    g.setAttribute("normal", new THREE.BufferAttribute(cat(e.nor), 3));
    if (e.col) g.setAttribute("color", new THREE.BufferAttribute(cat(e.col), 3));
    const m = new THREE.Mesh(g, e.mat || vc);
    Object.assign(m, { castShadow: e.cast, receiveShadow: e.receive, renderOrder: e.order });
    if (e.owner !== scene) m.userData.station = e.station;
    e.owner.add(m);
  }
}
// After Sheeler: every flat colour muted and slightly desaturated, so the one
// brass accent stays warm. Crates, chevrons and smoke keep their colours.
{
  const hsl = {}, keep = new Set([crates.material, movers.material, chevrons.material, puffMesh.material]);
  scene.traverse((o) => {
    if (!o.isMesh) return;
    for (const m of [].concat(o.material)) {
      if (keep.has(m) || !m.color || m.userData.muted) continue;
      m.userData.muted = true;
      m.color.getHSL(hsl);
      const brass = hsl.h > 0.1 && hsl.h < 0.16 && hsl.s > 0.5;
      m.color.setHSL(hsl.h, hsl.s * (brass ? 0.85 : 0.55), hsl.l * (brass ? 0.95 : 0.9));
    }
  });
}
// After Escher's Metamorphosis: a faint tiling on the floor that turns from
// issue crates at the front into PR chevrons toward the maintainer.
{
  const cv = document.createElement("canvas"), CW = 2480, CH = 680; cv.width = CW; cv.height = CH;
  const g = cv.getContext("2d"), cols = 36, rows = 10, cw = CW / cols, ch = CH / rows;
  const crate = [[0, 0], [.5, 0], [1, 0], [1, .5], [1, 1], [.5, 1], [0, 1], [0, .5]];
  const chevron = [[0, 0], [.5, 0], [.78, 0], [1, .5], [.78, 1], [.5, 1], [0, 1], [.22, .5]];
  for (let c = 0; c < cols; c++) for (let r = 0; r < rows; r++) {
    const t = Math.min(1, Math.max(0, (c - 6) / (cols - 14)));
    g.beginPath();
    crate.forEach(([x, y], i) => { const [ax, ay] = chevron[i], px = (c + x + (ax - x) * t) * cw, py = (r + y + (ay - y) * t) * ch; i ? g.lineTo(px, py) : g.moveTo(px, py); });
    g.closePath();
    g.fillStyle = (c + r) % 2 ? "rgba(0,0,0,0.085)" : "rgba(255,255,255,0.06)"; g.fill();
    if (t < 0.6) {
      g.strokeStyle = `rgba(0,0,0,${0.07 * (1 - t / 0.6)})`; g.lineWidth = 3; g.beginPath();
      g.moveTo(c * cw + cw * .18, r * ch + ch * .36); g.lineTo(c * cw + cw * .82, r * ch + ch * .36);
      g.moveTo(c * cw + cw * .5, r * ch + ch * .18); g.lineTo(c * cw + cw * .5, r * ch + ch * .36); g.stroke();
    }
  }
  const tex = new THREE.CanvasTexture(cv); tex.colorSpace = THREE.SRGBColorSpace; tex.anisotropy = 4;
  const tiles = new THREE.Mesh(new THREE.PlaneGeometry(W - 2, 17), new THREE.MeshBasicMaterial({ map: tex, transparent: true, depthWrite: false }));
  tiles.rotation.x = -Math.PI / 2; tiles.position.set(W / 2 + 2, 0.13, 18); tiles.renderOrder = 1;
  tiles.userData.keep = true; // the merge drops UVs, so the textured floor stays its own mesh
  scene.add(tiles);
}
// After Escher's Ascending and Descending: work sent back rides a small loop
// of twelve steps that climbs all the way round, then drops to the start.
const loop = (() => {
  const n = 12, side = 1.8, h = side / 2, steps = [];
  const at = (i) => {
    const k = i % n, s = Math.floor(k / 3), f = (k % 3) / 3;
    const p = [[-h + f * side, -h], [h, -h + f * side], [h - f * side, h], [-h, h - f * side]][s];
    return [LOOP.x + p[0], LOOP.z + p[1]];
  };
  const tread = mat("#ddd2b6"), riser = mat("#5e5546");
  for (let i = 0; i < n; i++) {
    const [x, z] = at(i), ht = 0.15 + i * 0.15;
    const b = box(0.6, ht, 0.6, [riser, riser, tread, riser, riser, riser]); b.position.set(x, ht / 2, z); scene.add(b); steps.push(ht);
  }
  const rider = new THREE.Mesh(new THREE.BoxGeometry(0.32, 0.32, 0.32), new THREE.MeshLambertMaterial({ color: COLOR.pr, flatShading: true }));
  rider.castShadow = true; scene.add(rider);
  return { at, steps, n, rider };
})();
bake();

// ---------- loop ----------

let last = performance.now();
let litAt = -1e9;
const lastHour = new Set();
// With nothing arriving, running, moving or touched for 30s, the floor keeps
// its belts turning and the camera touring but draws at 20 fps; any of those
// brings back every frame.
const IDLE_MS = 30e3, IDLE_FRAME = 50;
let stirred = performance.now();
for (const t of ["pointerdown", "pointermove", "wheel", "keydown"]) addEventListener(t, () => (stirred = performance.now()), { passive: true });
function tick(now) {
  requestAnimationFrame(tick);
  if (document.hidden) return;
  if (now - stirred > IDLE_MS && now - last < IDLE_FRAME) return;
  const dt = Math.min(0.1, (now - last) / 1000); last = now;
  steer(now, dt);
  aim(now);

  moveBelts(dt);

  // machines move, glow and smoke only for 90s after a live event reaches
  // them; with nothing arriving the floor stands still. Windows are lit only
  // where an event landed in the last hour, or while a flow run is live.
  if (now - litAt > 1000) {
    litAt = now; lastHour.clear();
    const T = rewind.active ? rewind.t : Date.now();
    for (const e of rewind.events.length ? rewind.events : state.events) if (e.at <= T && T - e.at < 36e5 && landOf(e)) lastHour.add(landOf(e));
  }
  const held = snap ? snap.gated.length >= RULES.gated[0] : false;
  { const s = ((now / 1000) * 1.2) % loop.n, i = Math.floor(s), f = s - i, [x0, z0] = loop.at(i), [x1, z1] = loop.at(i + 1);
    loop.rider.position.set(x0 + (x1 - x0) * f, loop.steps[i] + 0.18, z0 + (z1 - z0) * f); }
  const liveSig = !rewind.active && sig.works;
  let busy = rewind.playing || flying.length > 0 || puffs.length > 0 || launches.length > 0 || now - live.at < LIVE_MS
    || Math.abs(view.want - view.zoom) > 1e-3
    || (liveSig && sig.ci.running.length > 0);
  for (const k in stations) {
    // intake and the routines move only while a real Prefect flow run is in them, and a
    // step while an item is at it; the rest (and a replay) for 90s after an event reaches them
    const step = NODE[k];
    const on = liveSig && WORKS.has(k) ? sig.works[k].running.length > 0 : liveSig && step && sig.items.at[step.id].length ? true : now - (active[k] || -1e9) < 9e4;
    // a run in the plan lights every step's windows: its record doesn't say which step it is on
    const lit = liveSig && step && sig.items.running.length > 0;
    // a run that just failed or crashed flickers its windows red for 15 minutes
    const broke = liveSig && (step ? sig.items.broke : WORKS.has(k) && sig.works[k].broke);
    glow[k].emissiveIntensity = on || broke || lit || lastHour.has(k) ? 1.25 + (on ? 0.25 * Math.sin(now / 160) : 0) : 0;
    stations[k].animate(now, dt, on, k === "gate" && held);
    const base = (glow[k].userData.base ??= glow[k].emissive.getHex());
    glow[k].emissive.setHex(broke && Math.sin(now / 90) > -0.3 ? 0xff3a2a : base);
    if (on || broke) busy = true;
    const since = k === live.k ? now - live.at : 1e9;
    stations[k].group.scale.setScalar(since < 2400 ? 1 + 0.09 * Math.sin(since / 120) * (1 - since / 2400) : 1);
  }
  // smoke thins out over those 90s; live, the press smokes while CI runs on
  // main and the works chimneys while their flow runs do
  for (const k of ["press", "intake", "desk"]) {
    const signal = !liveSig ? null : k === "press" ? sig.ci.running.length > 0 : WORKS.has(k) ? sig.works[k].running.length > 0 : null;
    const left = signal === null ? 1 - (now - (active[k] || -1e9)) / 9e4 : signal ? 0.8 : 0;
    if (left > 0 && Math.random() < dt * 1.5 * left) puff(k);
  }

  // crates in flight
  let n = 0;
  // when a burst rides one belt the tags would stack; the crate furthest along keeps
  // its tag, and any tag that would overlap one already placed waits its turn
  const placed = [];
  flying = flying.filter((f) => {
    if (now < f.at) return true;
    let d = ((now - f.at) / 1000) * 5.5;
    if (d >= f.total) { if (f.e.kind === "merged") puff("press", 6); f.tag?.remove(); return false; }
    const q = f.path.at(d), c = CRATE * f.size;
    tmpV.set(q.x, 0.24 + c / 2, q.z);
    if (f.tag) {
      const p = tmpV.clone(); p.y += c + 0.4; p.project(camera);
      const x = ((p.x + 1) / 2) * viewW, y = ((1 - p.y) / 2) * viewH;
      const w = (f.tagW ||= f.tag.offsetWidth || 50), h = (f.tagH ||= f.tag.offsetHeight || 20);
      const clash = [...hudRects, ...signBoxes].some((r) => x + w / 2 > r.left && x - w / 2 < r.right && y > r.top && y - h < r.bottom) || placed.some((r) => Math.abs(r.x - x) < (r.w + w) / 2 && Math.abs(r.y - y) < (r.h + h) / 2);
      f.tag.hidden = clash;
      if (!clash) { placed.push({ x, y, w, h }); f.tag.style.transform = `translate(${x}px, ${y}px) translate(-50%, -100%)`; }
    }
    tmpQ.identity(); tmpS.set(c, c, c);
    movers.setMatrixAt(n, tmpM.compose(tmpV, tmpQ, tmpS));
    movers.setColorAt(n, tmpC.set(f.color));
    n++;
    return true;
  });
  movers.count = n;
  movers.instanceMatrix.needsUpdate = true;
  if (movers.instanceColor) movers.instanceColor.needsUpdate = true;

  // smoke
  let p = 0;
  puffs = puffs.filter((q) => {
    const age = (now - q.at) / 1000; if (age < 0) return true; if (age > 3.2) return false;
    const s = 0.35 + age * 0.35;
    tmpV.set(q.x + q.drift * age, q.y + age * 1.4, q.z - age * 0.3); tmpQ.identity(); tmpS.set(s, s, s);
    puffMesh.setMatrixAt(p++, tmpM.compose(tmpV, tmpQ, tmpS));
    return p < 120;
  });
  puffMesh.count = p; puffMesh.instanceMatrix.needsUpdate = true;

  // releases launch
  const L = launches[0];
  if (L && now >= L.at) {
    const age = (now - L.at) / 1000;
    rocket.visible = age < 6;
    rocket.position.y = B.pad.h + Math.max(0, age - 1) ** 2 * 2.2;
    rocket.children[2].scale.setScalar(0.8 + Math.random() * 0.6);
    if (age >= 6) launches.shift();
  }

  renderer.render(scene, camera);
  if (busy) stirred = now;

  // signs follow their anchors. They are placed in order of rank, and one that
  // would cover a sign already placed fades out, so no two ever print over each other
  const boxes = [];
  for (const s of signsByRank) {
    if (s.el.hidden) continue;
    if (s.edge) s.pos.x = s.edge[portrait ? 0 : 1];
    tmpV.copy(s.pos).project(camera);
    let x = ((tmpV.x + 1) / 2) * viewW;
    // district signs never fall off the edge: they slide along it instead
    if (s.clamp) { const h = s.el.offsetWidth / 2 + 8; const right = viewW; s.off = x < 0 || x > right; s.el.style.visibility = s.off ? "hidden" : ""; x = Math.min(right - h, Math.max(h, x)); }
    let y = ((1 - tmpV.y) / 2) * viewH;
    if (!s.w) { s.w = s.el.offsetWidth; s.h = s.el.offsetHeight; }
    // a faded sign needs a little extra room to come back, so it doesn't flicker
    const m = s.under ? 5 : 0;
    const hit = (r) => x + s.w / 2 + m > r.left && x - s.w / 2 - m < r.right && y + m > r.top && y - s.h - m < r.bottom;
    // a district sign that would cover another one stacks below it
    if (s.clamp && !s.off) for (const r of boxes) if (hit(r)) y = r.bottom + s.h + 4;
    s.el.style.transform = `translate(${x}px, ${y}px) translate(-50%, -100%)`;
    // a sign under a HUD panel fades out instead of printing through it
    const under = hudRects.some(hit) || boxes.some(hit);
    if (!under && !s.off) boxes.push({ left: x - s.w / 2 - 4, right: x + s.w / 2 + 4, top: y - s.h - 2, bottom: y + 2 });
    if (under !== !!s.under) { s.under = under; s.el.dataset.under = under ? "1" : ""; }
  }
  signBoxes = boxes;
}
let signBoxes = [];
let hudRects = [];
const rankOf = (s) => (s.clamp ? 0 : s === ciSign ? 1 : B[s.el.dataset.key]?.shape === "routine" ? 4 : NODE[s.el.dataset.key] ? 2 : 3);
const signsByRank = [...signs].sort((a, b) => rankOf(a) - rankOf(b));
const measureHud = () => {
  hudRects = ["status", "log", "hurts"].map((id) => document.getElementById(id)).concat([...document.querySelectorAll(".legend, .rewind")])
    .map((el) => el.getBoundingClientRect()).filter((r) => r.width && r.height)
    .map((r) => ({ left: r.left - 8, right: r.right + 8, top: r.top - 6, bottom: r.bottom + 6 }));
  for (const s of signs) s.w = 0;
  const board = document.getElementById("hurts").getBoundingClientRect(), right = Math.round(board.width && !portrait ? board.right : 0);
  if (right === lean) return;
  lean = right;
  if (right && right !== lead) {
    const was = fitScale;
    lead = right; frame();
    if (!overview) { view.zoom *= was / fitScale; view.want *= was / fitScale; }
  }
  project();
};
setInterval(measureHud, 1000);
addEventListener("resize", measureHud);

// ---------- verdict + HUD ----------

// the gate's light turns red at this many PRs missing an issue link
const RULES = { gated: [10, 25] };
// The headline names the problem number furthest above its usual range, with
// that range next to it; the next one follows. Arrivals alone are never a
// problem: a burst of maintainer PRs is work, not a backlog.
const HEAD = {
  desk: { label: (v) => `review wait ${v}d`, unit: "d" },
  gate: { label: (v) => `missing an issue link ${v}`, unit: "" },
  stale: { label: (v) => `untouched 30d+ ${v}%`, unit: "%" },
  net: { label: (v) => `open items ${v > 0 ? "+" : ""}${v} this week`, unit: "", signed: true },
};
function verdict(s) {
  const ns = Object.keys(HEAD).map((k) => ({ k, n: usual(k, s) }));
  const sg = (v) => `${v > 0 ? "+" : ""}${Math.round(v)}`;
  const range = (k, n) => (HEAD[k].signed ? `usual ${sg(n.lo)} to ${sg(n.hi)}` : `usual ${Math.round(n.lo)}–${Math.round(n.hi)}${HEAD[k].unit}`);
  const rest = ""; // the status line under the headline carries the counts
  if (!ns.some((x) => x.n.ok)) return { state: "idle", word: "no usual range yet", why: rest };
  const over = ns.filter((x) => x.n.ok && x.n.above).sort((a, b) => (b.n.now - b.n.hi) / Math.max(1, b.n.hi - b.n.lo) - (a.n.now - a.n.hi) / Math.max(1, a.n.hi - a.n.lo));
  if (!over.length) return { state: "good", word: "all within usual range", why: rest };
  const [a, b] = over, extreme = /90 days/.test(a.n.word);
  return {
    state: extreme ? "bad" : "warn", word: HEAD[a.k].label(a.n.now),
    why: [range(a.k, a.n) + (extreme ? ` · ${a.n.word}` : ""), b && `${HEAD[b.k].label(b.n.now)}, ${range(b.k, b.n)}`].filter(Boolean).join(" · "),
  };
}

const GH = "https://github.com/PrefectHQ/fastmcp";
const linkOf = (e) => e.url || (e.num ? `${GH}/${e.pr ? "pull" : "issues"}/${e.num}` : `${GH}/releases`);
const esc = (s) => String(s).replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[c]);
function ago(ms) {
  const s = Math.max(0, Math.round(ms / 1000));
  if (s < 60) return `${s}s`; if (s < 3600) return `${Math.round(s / 60)}m`;
  if (s < 86400) return `${Math.round(s / 3600)}h`; return `${Math.round(s / 86400)}d`;
}

// ---------- the log ----------
// Who did what, in plain words, newest first. Bot comments, pushes and plain
// labels are noise here; a maintainer talking on their own PR is too. Several
// events on one item by one person within ten minutes become one line.

const MAINTAINERS = new Set(["zzstoatzz"]);
const NOISE = new Set(["botcomment", "pushed", "labeled", "unlabeled", "checks", "assigned", "unassigned"]);
// kinds the log can say in words; a kind added to the records later stays out until it has a verb
const SAID = new Set(["opened", "reopened", "merged", "closed", "comment", "review", "review_requested", "gated", "ungated", "updated", "drafted", "release"]);
const talk = (e) => e.kind === "comment" || e.kind === "review";
const authorOf = (e) => e.author || state.open.get(e.num)?.author || "";
const titleOf = (e) => e.title || state.open.get(e.num)?.title || "";
function verbOf(e) {
  if (e.kind === "review") return { approved: "approved", changes_requested: "asked for changes on" }[e.state] || "reviewed";
  if (e.kind === "closed") return e.pr ? "closed without merging" : "closed";
  if (e.kind === "review_requested") return e.reviewer ? `asked ${e.reviewer} to review` : "asked for a review of";
  return { opened: "opened", reopened: "reopened", merged: "merged", closed: "closed without merging", comment: "commented on", gated: "flagged", ungated: "cleared the issue-link flag on", updated: "marked ready", drafted: "moved back to draft", release: "released" }[e.kind] || "updated";
}
function logEntries(events) {
  const out = [];
  for (const e of events.slice().reverse()) {
    if (NOISE.has(e.kind) || !SAID.has(e.kind)) continue;
    // before records carried an author, "updated" also meant a push
    if (e.kind === "updated" && !e.author) continue;
    const author = authorOf(e);
    if (talk(e) && author && e.actor === author && MAINTAINERS.has(e.actor)) continue;
    const prev = out.at(-1);
    if (prev && prev.actor === e.actor && prev.nums.includes(e.num) && prev.last - e.at < 6e5) { prev.last = e.at; continue; }
    // a maintainer's comments with no author on record: one line across items
    const loose = talk(e) && !author && MAINTAINERS.has(e.actor);
    if (loose && prev?.loose && prev.actor === e.actor && prev.last - e.at < 6e5) { if (!prev.nums.includes(e.num)) prev.nums.push(e.num); prev.last = e.at; continue; }
    out.push({ ...e, author, loose, nums: [e.num], last: e.at });
    if (out.length >= 3) break;
  }
  return out;
}
function logLine(e, now) {
  const ready = new Set((snap?.ready || []).map((x) => x.number));
  const tag = !talk(e) || !e.author ? ""
    : e.actor === e.author && ready.has(e.num) ? "author replied"
    : e.actor !== e.author && MAINTAINERS.has(e.actor) ? "maintainer replied" : "";
  const who = e.actor || "";
  const face = who && !/\[bot\]$/.test(who) ? `<img src="https://avatars.githubusercontent.com/${encodeURIComponent(who)}?s=40" alt="" width="20" height="20" loading="lazy">` : `<i class="face"></i>`;
  const what = e.kind === "release" ? `<span class="t">${esc(e.title)}</span>`
    : e.nums.length > 1 ? e.nums.map((n) => `<b>#${n}</b>`).join(", ")
    : `<b>#${e.num}</b> <span class="t">${esc(titleOf(e))}</span>${e.kind === "gated" ? " <span class=\"why\">for a missing issue link</span>" : ""}`;
  const flash = e.id === live.id && now - live.flashAt < 8e3 ? ' class="new"' : "";
  return `<li data-k="${e.kind}"${flash}><a href="${esc(linkOf(e))}" target="_blank" rel="noopener"${e.excerpt ? ` title="${esc(e.excerpt)}"` : ""}>${face}`
    + `<span class="l1"><span class="who">${esc(who)}</span> ${esc(verbOf(e))} ${what}</span>${tag ? `<em>${tag}</em>` : ""}<span class="ago">${ago(now - e.at)}</span></a></li>`;
}

// One line, like "2026-11-23 20:35 · 134 open · ci green · live".
// The time is a button that opens history; while replaying it shows the replayed moment.
const pad = (n) => String(n).padStart(2, "0");
const stamp = (t) => { const d = new Date(t); return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`; };
const lineWhen = document.getElementById("line-when"), lineRest = document.getElementById("line-rest"), lineLive = document.getElementById("line-live");
lineWhen.addEventListener("click", () => openHistory());
lineLive.addEventListener("click", () => goLive());
function statusLine(now) {
  lineWhen.textContent = stamp(rewind.active ? rewind.t : now);
  lineWhen.setAttribute("aria-label", rewind.active ? "history: replaying this moment" : "open history");
  const age = now - state.updatedAt;
  const fresh = rewind.active ? "replaying"
    : !state.updatedAt ? (state.error ? "can't reach fastmcp-triage.prefect.io, retrying" : "loading")
    : age > 45 * 6e4 ? `updated ${ago(age)} ago`
    : state.feed === "live" ? "live"
    : state.feed === "reconnecting" ? "reconnecting"
    : `updated ${ago(age)} ago`;
  const c = sig.ci;
  const ciWord = rewind.active || !c?.known ? "" : c.red.length ? "ci failing" : c.running.length ? "ci running" : "ci green";
  const bits = snap ? [`${snap.open.length} open`, ciWord, fresh] : [fresh];
  const html = bits.filter(Boolean).map((b) => ` · <span>${esc(b)}</span>`).join("");
  if (lineRest.dataset.html !== html) { lineRest.innerHTML = html; lineRest.dataset.html = html; }
  lineRest.dataset.ci = c?.red.length && !rewind.active ? "red" : "";
  lineLive.hidden = !rewind.active;
}

let snap = null;
function hud() {
  const now = Date.now();
  // the queue says where items are stuck and who acts next; the usual-range
  // verdict is only the fallback for when that record can't be read, and for history
  const q = !rewind.active && state.queue;
  if (snap) {
    const v = q ? headline(q, now) : verdict(snap);
    const el = document.getElementById("status");
    el.dataset.state = v.state;
    document.getElementById("status-word").textContent = v.word;
    document.getElementById("status-why").textContent = v.why;
    document.title = `${v.word} · fastmcp triage floor`;
  }
  renderBoard(document.getElementById("hurts"), q, now, !q);
  statusLine(now);
  const at = rewind.active ? rewind.t : now;
  const html = logEntries(rewind.active ? eventsUntil(at) : state.events).map((e) => logLine(e, at)).join("");
  // rewriting unchanged rows would restart the new-entry flash
  const log = document.getElementById("log");
  if (log.dataset.html !== html) { log.innerHTML = html; log.dataset.html = html; }
}

function refresh() {
  if (!state.loadedAt.open) return;
  snap = rewind.active ? snapshotAt(rewind.t, snapshot()) : snapshot();
  sizeBelts(rewind.active ? rewind.t : Date.now());
  placeCrates(snap);
  updateSigns(snap);
  readSignals();
  refreshDrill(snap);
  hud();
}

// ---------- picking ----------

const tip = document.getElementById("tip");
const ray = new THREE.Raycaster(), ndc = new THREE.Vector2();
let hovered = null;
function pick(x, y) {
  ndc.set((x / viewW) * 2 - 1, -(y / viewH) * 2 + 1);
  ray.setFromCamera(ndc, camera);
  const hit = ray.intersectObject(crates, false)[0];
  return hit ? crateItems[hit.instanceId] : null;
}
function showTip(c, x, y) {
  hovered = c;
  if (!c) { tip.hidden = true; canvas.style.cursor = ""; return; }
  const it = c.item;
  tip.innerHTML = `<b>#${it.number}</b>${esc(it.title)}<span>${it.pr ? "PR" : "issue"} · ${Math.round((Date.now() - it.created) / DAY)}d old${c.stale ? " · untouched 30d+" : ""}${it.labels.length ? ` · ${esc(it.labels.slice(0, 3).join(", "))}` : ""}</span>`;
  tip.hidden = false;
  tip.style.left = `${Math.min(viewW - tip.offsetWidth - 8, Math.max(8, x + 14))}px`;
  tip.style.top = `${Math.min(viewH - tip.offsetHeight - 8, Math.max(8, y + 14))}px`;
  canvas.style.cursor = "pointer";
}
canvas.addEventListener("pointermove", (e) => {
  if (e.pointerType !== "mouse" || pointers.size) return;
  const c = signAt(e.clientX, e.clientY) ? null : pick(e.clientX, e.clientY);
  showTip(c, e.clientX, e.clientY);
  if (!c) canvas.style.cursor = signAt(e.clientX, e.clientY) || pickStation(e.clientX, e.clientY) ? "pointer" : "";
});
// the sign under a point, if any: signs let touches through, so taps find them here
function signAt(x, y) {
  for (const s of signs) {
    if (!s.el.dataset.kind || s.el.hidden || s.under || s.el.style.visibility === "hidden") continue;
    const r = s.el.getBoundingClientRect();
    if (r.width && x >= r.left - 6 && x <= r.right + 6 && y >= r.top - 6 && y <= r.bottom + 6) return s.el.dataset;
  }
  return null;
}
canvas.addEventListener("pointerleave", () => showTip(null));
function pickStation(x, y) {
  ndc.set((x / viewW) * 2 - 1, -(y / viewH) * 2 + 1);
  ray.setFromCamera(ndc, camera);
  const hit = ray.intersectObjects(Object.values(stations).map((st) => st.group), true)[0];
  return hit?.object.userData.station || null;
}
// every tap lands in one of four districts: fly there and open its story card
// ---------- pages for one building, yard or item ----------
const eventsNow = () => ({ list: rewind.events.length ? rewind.events : state.events, T: rewind.active ? rewind.t : Date.now() });
const districtLink = (k) => `<button type="button" class="more" data-key="${k}">${esc(DISTRICTS[k].name)} numbers</button>`;
const GH_ITEM = (n) => `https://github.com/PrefectHQ/fastmcp/issues/${n}`;
const when = (t) => new Date(t).toLocaleString([], { month: "short", day: "numeric", hour: "numeric", minute: "2-digit" });
const day = (t) => new Date(t).toLocaleDateString([], { month: "short", day: "numeric" });
const took = (s) => (s < 90 ? `${Math.round(s)}s` : s < 5400 ? `${Math.round(s / 60)}m` : `${Math.round(s / 3600)}h`);
const OK_RUN = new Set(["completed", "running", "retrying", "scheduled", "pending"]);
const RANK = { failed: 4, crashed: 4, degraded: 3, cancelled: 2, running: 1, retrying: 1, pending: 1, scheduled: 1, completed: 0 };
// what each building is for, in a line
const PURPOSE = {
  dock: "Where new issues and PRs arrive.", gate: "Holds PRs that don't link an issue.", labeler: "Adds a type label (and lang:) to new issues; they go straight on to intake.",
  intake: "Picks up new issues and PRs, and starts one run of the item plan for each.", desk: "Maintainers review, decide and merge.",
  press: "PRs merged into main.", pad: "Releases published to PyPI.", recycle: "Issues and PRs closed without merging.",
  ...Object.fromEntries(ROUTINES.map((r) => [r.id, r.does])),
};
const YARD_PURPOSE = { drafts: "Draft PRs, not yet marked ready for review.", bots: "PRs opened by bots." };
// a flow and its subflow run on the same items at once: one batch
function batchesOf(runs) {
  const out = [];
  for (const r of [...runs].sort((a, b) => Date.parse(a.startedAt || a.at) - Date.parse(b.startedAt || b.at))) {
    const key = [...(r.numbers || [])].sort().join(","), start = Date.parse(r.startedAt || r.at), end = Date.parse(r.at);
    const b = out.find((x) => x.key === key && Math.abs(x.start - start) < 15 * 6e4);
    if (b) { b.runs.push(r); b.start = Math.min(b.start, start); b.end = Math.max(b.end, end); if ((RANK[r.state] ?? 2) > (RANK[b.state] ?? 2)) b.state = r.state; }
    else out.push({ key, numbers: r.numbers || [], start, end, state: r.state, runs: [r] });
  }
  return out.sort((a, b) => b.end - a.end);
}
const itemOf = (n, meta = "") => { const x = state.open.get(n); return { n, title: x ? x.title : "closed since", url: x ? x.url : GH_ITEM(n), labels: x ? x.labels : null, meta }; };
const eventItem = (e, T) => ({ n: e.num, title: titleOf(e), url: linkOf(e), meta: `${esc(e.actor || "")} · ${ago(T - e.at)} ago`, labels: state.open.get(e.num)?.labels ?? [] });
const statusOf = (r) => `<span class="pg-state${OK_RUN.has(r) ? "" : " bad"}">${esc(r)}</span>`;

// what lands at each building
const HERE = { dock: "opened", gate: "flagged for a missing issue link", labeler: "labeled", desk: "reviewed or marked ready", press: "merged", recycle: "closed", pad: "released" };

// ---- question pages: the building's question, how it has answered, examples ----
// every event record: the replay loads them all at start; live ones follow
const withHistory = () => { const r = rewind.events; if (!r.length) return null; const last = r.at(-1).at; return r.concat(state.events.filter((e) => e.at > last)); };
const ex = (n, title, url, meta) => ({ n, title, url, meta });
const exRows = (xs) => `<ol class="pg-rows">${xs.map((x) => `<li><a href="${esc(x.url)}" target="_blank" rel="noopener"><b class="n">#${x.n}</b><span class="t">${esc(x.title)}</span><span class="m">${x.meta}</span></a></li>`).join("")}</ol>`;
const loading = `<div class="pg-viz pg-loading"><p>Reading every event record…</p></div>`;
const TYPE_COLOR = { bug: "#e8743f", enhancement: "#3fb8a8", feature: "#3fb8a8", documentation: "#b49be8", question: "#8fb7ff" };
const examples = (title, groupsOf) => `<section class="pg-examples"><h2>${esc(title)}</h2>${groupsOf.map((g) => `<div class="pg-exgroup"><h3><span class="pg-chip" style="--c:${g.color}"><i></i>${esc(g.name)}</span></h3>${exRows(g.items)}</div>`).join("")}</section>`;
function sentBy(n) { const x = state.open.get(n); if (!x) return "closed"; return x.bot ? "bot" : TEAM.has(x.author) ? "maintainer" : "contributor"; }

const NEW_TO_REPO = new Set(["FIRST_TIME_CONTRIBUTOR", "FIRST_TIMER", "NONE"]);
const weeklyFromDays = (f, n = 12) => { const D = (state.days || []).slice(-n * 7), out = []; for (let i = 0; i < D.length; i += 7) { const w = D.slice(i, i + 7); out.push({ t: Date.parse(`${w[0].day}T12:00:00Z`), v: w.reduce((s, d) => s + (f(d) || 0), 0) }); } return out; };
const weekLabel = (t) => new Date(t).toLocaleDateString([], { month: "short", day: "numeric" });
const chips = (xs) => `<p class="pg-chips">${xs.map(([name, n, c]) => `<span class="pg-chip" style="--c:${c}"><i></i>${esc(name)} <b>${n}</b></span>`).join("")}</p>`;

// from event history: when someone first answered an item a contributor opened
function firstResponses(h, T) {
  const opened = new Map(), out = [];
  for (const e of h) {
    if (e.at > T) break;
    if (e.kind === "opened" && e.num && !opened.has(e.num)) opened.set(e.num, { e, first: null });
    else if ((e.kind === "comment" || e.kind === "review") && opened.has(e.num)) { const o = opened.get(e.num); if (!o.first && e.actor !== o.e.actor) o.first = e; }
  }
  for (const o of opened.values()) if (!o.e.bot && !TEAM.has(o.e.actor)) out.push({ ...o, hours: o.first ? (o.first.at - o.e.at) / 36e5 : null });
  return out;
}
// whose move it is on a PR ready for review, from its latest events
function whoseMove(x, h) {
  let lastAuthor = 0, lastTeam = 0;
  for (const e of h) if (e.num === x.number) { if (e.actor === x.author && (e.kind === "pushed" || e.kind === "comment" || e.kind === "updated" || e.kind === "opened" || e.kind === "reopened")) lastAuthor = e.at; else if (!e.bot && e.actor !== x.author && (e.kind === "review" || e.kind === "comment")) lastTeam = e.at; }
  return !lastAuthor && !lastTeam ? "no activity recorded" : lastTeam > lastAuthor ? "waiting on the author" : "waiting on a maintainer";
}
// the latest of an event kind per item, from history
const latestBy = (h, kind) => { const m = new Map(); for (const e of h) if (e.kind === kind && e.num) m.set(e.num, e); return m; };
const hrs = (h) => (h < 1 ? `${Math.round(h * 60)}m` : h < 48 ? `${Math.round(h)}h` : `${Math.round(h / 24)}d`);

// The plan writes one "stage" event per item (fastmcp#6770): which step decided
// it, its outcome and where the item went next.
const STAGE_COLOR = { reproduced: "#f0684f", not_reproduced: "#7fd69a", evidence_needed: "#b49be8", maintainer: "#f2c14e", environment_failure: "#9a8f86" };
const words = (s) => String(s || "").replace(/[_:]/g, " ");
// every flow that ran in the last day, by name as recorded
function runsStrip(T) {
  const runs = [...state.runs.values()].filter((r) => Date.parse(r.at) > T - DAY && Date.parse(r.at) <= T), by = new Map();
  for (const r of runs) { const f = by.get(r.flow) || { n: 0, bad: 0 }; f.n++; if (!OK_RUN.has(r.state)) f.bad++; by.set(r.flow, f); }
  return by.size ? `<div class="pg-side"><div><h3>flow runs, last 24 hours</h3>${chips([...by.entries()].sort((a, b) => b[1].n - a[1].n).map(([f, x]) => [`${f}${x.bad ? ` · ${x.bad} failed` : ""}`, x.n, x.bad ? "#f0684f" : "#6f8f8a"]))}</div></div>` : "";
}
// One page per step of the plan: what it is, what it is joined to, what it has
// decided when its events say so, and the plan's latest runs.
function stepPage(n, T) {
  const at = sig.items?.at[n.id] || [], inRun = sig.items?.running || [];
  const live = rewind.active ? null : at.length ? { on: true, text: `${at.map((x) => `#${x}`).join(" ")} here now` } : { text: inRun.length ? `${inRun.length} in the plan now` : "no item in the plan now" };
  const joined = (ids) => chips(ids.map((id) => { const o = PLAN.nodes.find((x) => x.id === id); return [o.name, o.agent ? "agent" : "code", o.agent ? "#a77be0" : "#3f9a92"]; }));
  const sides = [[n.from, "takes work from"], [n.to, "hands work to"]].filter(([ids]) => ids.length);
  const runs = [...state.runs.values()].filter((r) => r.flow === PLAN.flow && Date.parse(r.at) <= T).sort((a, b) => Date.parse(b.at) - Date.parse(a.at));
  const evs = (withHistory() || []).filter((e) => e.kind === "stage" && e.stage === n.id && e.at <= T);
  return [
    header({ kicker: `item plan · step ${n.rank + 1} of ${PLAN.ranks.length}`, title: n.name, purpose: esc(doesOf(n)), live, meta: `<span class="pg-flow">${esc(kindOf(n))}</span>` }),
    `<div class="pg-side">${sides.map(([ids, title]) => `<div><h3>${title}</h3>${joined(ids)}</div>`).join("")}</div>`,
    ...(evs.length ? decided(n, evs, T) : STEP_HISTORY[n.id]?.(T) || []),
    table({ title: "latest runs of the plan", closed: true, cols: ["state", "item", "took", "updated"], align: ["", "", "num", "num"], rows: runs.slice(0, 30).map((r) => [statusOf(r.state), (r.numbers || []).map((x) => `<a href="${esc(GH_ITEM(x))}" target="_blank" rel="noopener">#${x}</a>`).join(" "), r.startedAt ? took((Date.parse(r.at) - Date.parse(r.startedAt)) / 1000) : "", `${ago(T - Date.parse(r.at))} ago`]) }),
    runsStrip(T),
    foot([runs.length ? "" : `No ${esc(PLAN.flow)} runs on record yet. This building lights up when one starts.`, evs.length ? `Outcomes from stage events since ${esc(when(evs[0].at))}.` : "", PLAN.live ? "This step and its paths come from the published plan." : "The published plan can't be read, so this step comes from the copy built into the page."]),
  ];
}
function decided(n, evs, T) {
  const latest = new Map(); for (const e of evs) latest.set(e.num, e);
  const list = [...latest.values()].reverse(), by = new Map();
  for (const e of list) { const k = e.outcome || e.decision || "no outcome"; if (!by.has(k)) by.set(k, []); by.get(k).push(e); }
  const segs = [...by.entries()].map(([k, xs]) => ({ name: words(k), key: k, color: STAGE_COLOR[k] || "#6f8f8a", v: xs.length })).sort((a, b) => b.v - a.v);
  const dest = new Map(); for (const e of list) if (e.destination) dest.set(e.destination, (dest.get(e.destination) || 0) + 1);
  return [
    hbars(segs, { title: `outcome of the ${list.length} item${list.length === 1 ? "" : "s"} it decided since ${day(evs[0].at)}` }),
    dest.size ? `<div class="pg-side"><div><h3>where items went next</h3>${chips([...dest.entries()].sort((a, b) => b[1] - a[1]).map(([d, c]) => [words(d), c, "#8fb7ff"]))}</div></div>` : "",
    examples("latest of each", segs.map((g) => ({ name: g.name, color: g.color, items: by.get(g.key).slice(0, 3).map((e) => ex(e.num, titleOf(e), linkOf(e), `${ago(T - e.at)} ago`)) }))),
  ];
}
// before stage events, the labels triage applied are the only record of what assess decided
const STEP_HISTORY = { assess: (T) => labelHistory(T) };
const ASK = {
  intake(T) {
    const h = withHistory();
    const seen = new Set(), opened = [];
    for (const e of h || []) if ((e.kind === "opened" || e.kind === "reopened") && e.num && e.at <= T && !seen.has(e.num)) { seen.add(e.num); opened.push(e); }
    const kind = (e) => (e.bot ? "bots" : TEAM.has(e.actor) ? "maintainers" : !e.association ? "contributors, not recorded" : NEW_TO_REPO.has(e.association) ? "first-time contributors" : "returning contributors");
    const COLORS = { "first-time contributors": "#7fd69a", "returning contributors": "#3fb8a8", "contributors, not recorded": "#5f7d77", maintainers: "#8fb7ff", bots: "#7d8a99" };
    const by = new Map(); for (const e of opened) { const k = kind(e); if (!by.has(k)) by.set(k, []); by.get(k).push(e); }
    const segs = [...by.entries()].map(([k, xs]) => ({ name: k, color: COLORS[k], v: xs.length })).sort((a, b) => b.v - a.v);
    const contrib = opened.filter((e) => !e.bot && !TEAM.has(e.actor)), first = contrib.filter((e) => NEW_TO_REPO.has(e.association));
    const since = h?.[0]?.at, recorded = opened.find((e) => e.association);
    return [
      question({ kicker: "intake", q: "Who sent it?", answer: h ? `${opened.length} issues and PRs opened since ${day(since)}: <b>${contrib.length} from contributors</b>${recorded ? ` (${first.length} first-time)` : ""}, ${(by.get("maintainers") || []).length} from maintainers, ${(by.get("bots") || []).length} from bots.` : "" }),
      h ? hbars(segs, { title: "opened or reopened, by who sent it" }) : loading,
      h ? `<div class="pg-side"><div><h3>what they opened</h3>${chips([["issues", opened.filter((e) => !e.pr).length, "#e8743f"], ["PRs", opened.filter((e) => e.pr).length, "#5b8fe0"]])}</div>${recorded ? `<div><h3>PRs that name an issue they close</h3>${chips([["names one", opened.filter((e) => e.pr && e.links.length).length, "#7fd69a"], ["names none", opened.filter((e) => e.pr && !e.links.length && e.association).length, "#f2c14e"]])}</div>` : ""}</div>` : "",
      h && segs.length ? examples("latest from each", segs.map((g) => ({ name: g.name, color: g.color, items: by.get(g.name).slice(-3).reverse().map((e) => ex(e.num, titleOf(e), linkOf(e), `${esc(e.actor)} · ${ago(T - e.at)} ago`)) }))) : "",
      (() => { const bs = batchesOf([...state.runs.values()].filter((r) => STATION_OF[r.flow] === "intake" && Date.parse(r.at) <= T)); return table({ title: "intake batches", closed: true, cols: ["state", "items", "queued", "took", "finished"], align: ["", "", "num", "num", "num"], rows: bs.slice(0, 30).map((b) => { const q = Math.min(...b.runs.map((r) => (Date.parse(r.startedAt || r.at) - Date.parse(r.createdAt || r.startedAt || r.at)) / 1000)); return [statusOf(b.state), b.numbers.slice(0, 8).map((n) => `<a href="${esc(GH_ITEM(n))}" target="_blank" rel="noopener">#${n}</a>`).join(" ") + (b.numbers.length > 8 ? ` +${b.numbers.length - 8}` : ""), Number.isFinite(q) && q >= 0 ? took(q) : "", took((b.end - b.start) / 1000), `${ago(T - b.end)} ago`]; }) }); })(),
      foot([`From opened events since ${since ? esc(when(since)) : "event records start"}. First-time versus returning comes from GitHub's author association, recorded ${recorded ? `since ${esc(when(recorded.at))}` : "from fastmcp#6768 on"}; items opened before then show as not recorded.`]),
    ];
  },
  press(T) {
    const h = withHistory(), weeks = weeklyFromDays((d) => d.merged);
    const merged = (h || []).filter((e) => e.kind === "merged" && e.at <= T).reverse();
    const who = new Map(); for (const e of merged) who.set(e.actor, (who.get(e.actor) || 0) + 1);
    const wk = weeks.at(-1)?.v ?? 0, prev = weeks.slice(-5, -1).map((w) => w.v), avg = prev.length ? Math.round(prev.reduce((a, b) => a + b, 0) / prev.length) : 0;
    return [
      question({ kicker: "merged", q: "What got merged?", answer: `<b>${snap?.merged7 ?? wk} PRs</b> merged this week. The four weeks before averaged ${avg}.` }),
      vbars(weeks.map((w) => ({ v: w.v, label: weekLabel(w.t) })), { title: "merged per week, from the daily records", every: 3 }),
      h && who.size ? `<div class="pg-side"><div><h3>merged by, since ${esc(day(h[0].at))}</h3>${chips([...who.entries()].sort((a, b) => b[1] - a[1]).slice(0, 8).map(([a, n]) => [a, n, "#7fd69a"]))}</div></div>` : "",
      merged.length ? examples("latest", [{ name: "merged", color: "#7fd69a", items: merged.slice(0, 6).map((e) => ex(e.num, titleOf(e), linkOf(e), `${esc(e.actor)} · ${ago(T - e.at)} ago`)) }]) : "",
      foot(["Weekly counts come from the daily records; names and examples from merged events."]),
    ];
  },
  recycle(T) {
    const h = withHistory();
    const swept = new Set((h || []).filter((e) => e.kind === "labeled" && e.label === "sweep:close").map((e) => e.num));
    const closed = (h || []).filter((e) => e.kind === "closed" && e.num && e.at <= T).reverse();
    const openerOf = new Map(), gatedNums = new Set(); for (const e of h || []) { if ((e.kind === "opened" || e.kind === "reopened") && e.num && !openerOf.has(e.num)) openerOf.set(e.num, e.actor); if (e.kind === "gated" || (e.kind === "labeled" && e.label === "missing-issue-link")) gatedNums.add(e.num); }
    const prCloser = (e) => (gatedNums.has(e.num) || e.bot ? "PR closed by the issue-link gate" : e.actor && e.actor === (openerOf.get(e.num) || state.open.get(e.num)?.author) ? "PR closed by its author" : "PR closed by a maintainer");
    const why = (e) => (e.pr ? prCloser(e) : e.reason === "not_planned" ? "issue: not planned" : e.reason === "duplicate" ? "issue: duplicate" : e.reason === "completed" ? "issue: completed" : swept.has(e.num) ? "issue: stale sweep" : "issue: reason not recorded");
    const COLORS = { "issue: completed": "#7fd69a", "issue: not planned": "#9a8f86", "issue: duplicate": "#8fb7ff", "issue: stale sweep": "#b06a5e", "issue: reason not recorded": "#4a5553", "PR closed by its author": "#5b8fe0", "PR closed by a maintainer": "#3d6fc4", "PR closed by the issue-link gate": "#f2c14e" };
    const by = new Map(); for (const e of closed) { const k = why(e); if (!by.has(k)) by.set(k, []); by.get(k).push(e); }
    const segs = [...by.entries()].map(([k, xs]) => ({ name: k, color: COLORS[k], v: xs.length, muted: k === "issue: reason not recorded" })).sort((a, b) => (a.muted - b.muted) || b.v - a.v);
    return [
      question({ kicker: "closed", q: "Why was it closed?", answer: h ? `${closed.length} closed without merging since ${day(h[0]?.at)}. ${segs[0] ? `Most often: <b>${esc(segs[0].name)}</b>, ${segs[0].v}.` : ""}` : "" }),
      h ? hbars(segs, { title: "closed without merging, by what closed it" }) : loading,
      h && segs.length ? examples("examples", segs.map((g) => ({ name: g.name, color: g.color, items: by.get(g.name).slice(0, 3).map((e) => ex(e.num, titleOf(e), linkOf(e), `${esc(e.actor)} · ${ago(T - e.at)} ago`)) }))) : "",
      foot(["Issues carry GitHub's close reason. PRs closed without merging have none, so they're split by who closed them: their author, a maintainer, or the issue-link gate (a bot, or a PR that had the missing-issue-link label)."]),
    ];
  },
  labeler(T) {
    const h = withHistory();
    const evs = (h || []).filter((e) => e.kind === "labeled" && e.actor === "github-actions[bot]" && TYPE_COLOR[e.label] && e.at <= T);
    const by = new Map(); for (const e of evs) { const k = e.label === "feature" ? "enhancement" : e.label; if (!by.has(k)) by.set(k, []); by.get(k).push(e); }
    const segs = [...by.entries()].map(([k, xs]) => ({ name: k, color: TYPE_COLOR[k], v: xs.length })).sort((a, b) => b.v - a.v);
    const since = h?.[0]?.at;
    const open = [...state.open.values()].filter((x) => !x.pr), openBy = (l) => open.filter((x) => x.labels.includes(l)).length;
    const top = segs[0];
    return [
      question({ kicker: "labeler", q: "What kind of thing is it?", answer: h ? (top ? `It labeled ${evs.length} new items since ${day(since)}: <b>${top.v} ${esc(top.name === "bug" ? "bugs" : top.name)}</b>, ${segs.slice(1).map((s) => `${s.v} ${esc(s.name)}`).join(", ")}.` : "It hasn't labeled anything since event records start.") : "" }),
      h ? hbars(segs, { title: "type labels it applied" }) : loading,
      h && segs.length ? examples("latest of each", segs.map((g) => ({ name: g.name, color: g.color, items: by.get(g.name).slice(-3).reverse().map((e) => ex(e.num, titleOf(e), linkOf(e), `${ago(T - e.at)} ago`)) }))) : "",
      `<p class="pg-aside">Open issues now: ${["bug", "enhancement", "documentation"].map((l) => `<span class="pg-chip" style="--c:${TYPE_COLOR[l]}"><i></i>${l} <b>${openBy(l)}</b></span>`).join(" ")} <span class="pg-chip" style="--c:#efe3cf"><i></i>no type <b>${open.filter((x) => !["bug", "enhancement", "feature", "documentation"].some((l) => x.labels.includes(l))).length}</b></span></p>`,
      foot([`Type labels from the label-issue-type and label-pr-type actions (github-actions), since ${since ? esc(when(since)) : "event records start"}. "ignore in release notes" is a release label, so it's left out.`]),
    ];
  },
  gate(T) {
    const D = (state.days || []).filter((d) => d.flow?.gate).slice(-84), weeks = [];
    for (let i = 0; i < D.length; i += 7) { const w = D.slice(i, i + 7); weeks.push({ week: w[0].day, in: w.reduce((n, d) => n + (d.flow.gate.in || 0), 0), out: w.reduce((n, d) => n + (d.flow.gate.out || 0), 0) }); }
    const held = (snap?.gated || []).slice().sort((a, b) => a.created - b.created), tin = weeks.reduce((n, w) => n + w.in, 0), tout = weeks.reduce((n, w) => n + w.out, 0);
    return [
      question({ kicker: "gate", q: "Does this PR link an issue?", answer: `<b>${held.length} PRs</b> are held for a missing issue link now. Over the last ${weeks.length} weeks it held ${tin} and released ${tout}.` }),
      vinout(weeks.map((w) => ({ in: w.in, out: w.out, label: new Date(`${w.week}T12:00:00Z`).toLocaleDateString([], { month: "short", day: "numeric" }) })), { title: "held and released per week", inName: "held", outName: "released", every: 3 }),
      held.length ? examples("held now", [{ name: "missing an issue link", color: "#f2c14e", items: held.map((x) => ex(x.number, x.title, x.url, `${days(T - x.created)}d open · ${esc(x.author || "")}`)) }]) : "",
      (() => { const h = withHistory() || [], gatedAt = new Map(); const ends = { "issue linked": 0, "closed while held": 0 }; for (const e of h) { if (e.kind === "gated") gatedAt.set(e.num, e.at); else if (gatedAt.has(e.num) && e.kind === "ungated") { ends["issue linked"]++; gatedAt.delete(e.num); } else if (gatedAt.has(e.num) && (e.kind === "closed" || e.kind === "merged")) { ends["closed while held"]++; gatedAt.delete(e.num); } } return ends["issue linked"] + ends["closed while held"] ? `<div class="pg-side"><div><h3>how holds ended</h3>${chips([["issue linked", ends["issue linked"], "#7fd69a"], ["closed while held", ends["closed while held"], "#9a8f86"]])}</div></div>` : ""; })(),
      foot(["Held and released counts come from the daily records. How a hold ended is recorded from fastmcp#6768 on."]),
    ];
  },
  desk(T) {
    const ready = (snap?.ready || []).slice().sort((a, b) => a.created - b.created), ages = ready.map((x) => (T - x.created) / DAY);
    const sorted = [...ages].sort((a, b) => a - b), med = sorted.length ? Math.round(sorted[Math.floor(sorted.length / 2)]) : 0, o = ready[0];
    return [
      question({ kicker: "maintainer", q: "What's waiting on a human?", answer: ready.length ? `<b>${ready.length} PRs</b> are ready for review. Half have waited ${med} days or more.` : "Nothing is waiting for review." }),
      (() => { const BINS = [[0, 7], [7, 14], [14, 30], [30, 60], [60, 90], [90, Infinity]], HEAT = ["#7fd69a", "#a9d67f", "#f2c14e", "#f29a4e", "#f0684f", "#d9473a"]; return vbars(BINS.map(([lo, hi], i) => ({ v: ages.filter((a) => a >= lo && a < hi).length, label: hi === Infinity ? `${lo}d+` : `${lo}–${hi}d`, color: HEAT[i] })), { title: "ready PRs by days waiting", foot: o ? `oldest: <a href="${esc(o.url)}" target="_blank" rel="noopener">#${o.number}</a> ${esc(o.title)}, <b>${days(T - o.created)} days</b>${o.author ? `, by ${esc(o.author)}` : ""}` : "" }); })(),
      (() => {
        const h = withHistory(); if (!h) return "";
        const moves = new Map(); for (const x of ready) { const m = whoseMove(x, h); moves.set(m, (moves.get(m) || 0) + 1); }
        const fr = firstResponses(h, T), got = fr.filter((o) => o.hours != null).map((o) => o.hours).sort((a, b) => a - b), waiting = fr.filter((o) => o.hours == null);
        const req = latestBy(h, "review_requested"), checks = latestBy(h, "checks"), sized = new Map(); for (const e of h) if (e.num && Number.isFinite(e.additions)) sized.set(e.num, e);
        const reviewers = new Map(); for (const x of ready) { const r = req.get(x.number); if (r?.reviewer) reviewers.set(r.reviewer, (reviewers.get(r.reviewer) || 0) + 1); }
        const failing = ready.filter((x) => ["failure", "timed_out", "action_required"].includes(checks.get(x.number)?.conclusion)).length, passing = ready.filter((x) => checks.get(x.number)?.conclusion === "success").length;
        const size = (e) => { const n = (e.additions || 0) + (e.deletions || 0); return n < 50 ? "small" : n < 400 ? "medium" : "large"; }, sizes = { small: 0, medium: 0, large: 0 }; for (const x of ready) { const e = sized.get(x.number); if (e) sizes[size(e)]++; }
        const extra = [reviewers.size ? `<div><h3>review requested from</h3>${chips([...reviewers.entries()].sort((a, b) => b[1] - a[1]).slice(0, 6).map(([a, n]) => [a, n, "#d8c08a"]))}</div>` : "",
          failing + passing ? `<div><h3>checks on the ready PRs</h3>${chips([["passing", passing, "#7fd69a"], ["failing", failing, "#f0684f"]])}</div>` : "",
          sizes.small + sizes.medium + sizes.large ? `<div><h3>size of the ready PRs</h3>${chips([["under 50 lines", sizes.small, "#7fd69a"], ["50–400", sizes.medium, "#f2c14e"], ["over 400", sizes.large, "#f0684f"]])}</div>` : ""].join("");
        return `${extra ? `<div class="pg-side">${extra}</div>` : ""}<div class="pg-side"><div><h3>whose move, on the ${ready.length} ready</h3>${chips([["waiting on a maintainer", moves.get("waiting on a maintainer") || 0, "#f2c14e"], ["waiting on the author", moves.get("waiting on the author") || 0, "#8fb7ff"], ["no activity recorded", moves.get("no activity recorded") || 0, "#4a5553"]])}</div><div><h3>first response to contributors, since ${esc(day(h[0].at))}</h3>${chips([["median", got.length ? hrs(got[Math.floor(got.length / 2)]) : "–", "#7fd69a"], ["answered", got.length, "#3fb8a8"], ["no response yet", waiting.length, "#f0684f"]])}</div></div>`;
      })(),
      (() => { const h = withHistory() || [], wk = h.filter((e) => e.kind === "review" && e.at > T - 7 * DAY && e.at <= T); if (!wk.length) return ""; const st = (s) => wk.filter((e) => e.state === s).length; const who = new Map(); for (const e of wk) who.set(e.actor, (who.get(e.actor) || 0) + 1); return `<div class="pg-side"><div><h3>reviews this week</h3>${chips([["approved", st("approved"), "#7fd69a"], ["changes requested", st("changes_requested"), "#f0684f"], ["commented", st("commented"), "#8fb7ff"]])}</div><div><h3>reviewers</h3>${chips([...who.entries()].sort((a, b) => b[1] - a[1]).slice(0, 6).map(([a, n]) => [a, n, "#d8c08a"]))}</div></div>`; })(),
      ready.length ? examples("waiting longest", [{ name: "ready for review", color: "#e8b931", items: ready.slice(0, 5).map((x) => ex(x.number, x.title, x.url, `${days(T - x.created)}d · ${esc(x.author || "")}`)) }]) : "",
      foot(["Age is days since the PR was opened, the same measure as the median review wait.", "Whose move comes from each PR's latest push, comment or review since event records start; a first response is the first comment or review on a contributor's item by someone other than them."]),
    ];
  },
};

function labelHistory(T) {
  const h = withHistory();
  const evs = (h || []).filter((e) => e.kind === "labeled" && e.actor === "fastmcp-triage-reviewer[bot]" && e.at <= T);
  const VERDICT = { "sweep:close": ["closing as stale", "#9a8f86"], "needs:triage": ["needs a maintainer", "#f2c14e"], "needs MRE": ["needs a reproduction", "#b49be8"], "potential-duplicate": ["possible duplicate", "#8fb7ff"] };
  const items = new Map();
  for (const e of evs) { const it = items.get(e.num) || { n: e.num, title: titleOf(e), url: linkOf(e), at: e.at, verdict: null, areas: new Set() }; it.at = Math.max(it.at, e.at); if (VERDICT[e.label]) it.verdict = e.label; else it.areas.add(e.label); items.set(e.num, it); }
  const list = [...items.values()].sort((a, b) => b.at - a.at);
  const groupsOf = new Map(); for (const it of list) { const v = it.verdict || "routed"; if (!groupsOf.has(v)) groupsOf.set(v, []); groupsOf.get(v).push(it); }
  const name = (v) => (v === "routed" ? ["given an area, no flag", "#3fb8a8"] : VERDICT[v]);
  const segs = [...groupsOf.entries()].map(([v, xs]) => ({ name: name(v)[0], color: name(v)[1], v: xs.length, key: v, note: v === "routed" ? "an area label only" : `label: ${v}` })).sort((a, b) => b.v - a.v);
  const areas = new Map(); for (const it of list) for (const a of it.areas) areas.set(a, (areas.get(a) || 0) + 1);
  const who = { contributor: 0, maintainer: 0, bot: 0, closed: 0 }; for (const it of list) who[sentBy(it.n)]++;
  const since = h?.[0]?.at;
  return [
    h ? hbars(segs, { title: "the flag triage put on each item" }) : loading,
    h && list.length ? `<div class="pg-side"><div><h3>areas it chose</h3><p class="pg-chips">${[...areas.entries()].sort((a, b) => b[1] - a[1]).map(([a, n]) => `<span class="pg-chip" style="--c:#6f8f8a"><i></i>${esc(a)} <b>${n}</b></span>`).join("")}</p></div><div><h3>who sent them</h3><p class="pg-chips"><span class="pg-chip" style="--c:#7fd69a"><i></i>contributors <b>${who.contributor}</b></span><span class="pg-chip" style="--c:#8fb7ff"><i></i>maintainers <b>${who.maintainer}</b></span><span class="pg-chip" style="--c:#7d8a99"><i></i>bots <b>${who.bot}</b></span><span class="pg-chip" style="--c:#4a5553"><i></i>closed since <b>${who.closed}</b></span></p></div></div>` : "",
    h && segs.length ? examples("examples", segs.map((g) => ({ name: g.name, color: g.color, items: groupsOf.get(g.key).slice(0, 3).map((it) => ex(it.n, it.title, it.url, `${[...it.areas].join(", ") || ""}${it.areas.size ? " · " : ""}${ago(T - it.at)} ago`)) }))) : "",
    foot([`Labels fastmcp-triage-reviewer applied, since ${since ? esc(when(since)) : "event records start"}. They predate stage events, so the flags (needs:triage, needs MRE, sweep:close) stand in for one; an item with only an area label wasn't flagged.`, "First-time versus returning contributors isn't recorded yet."]),
  ];
}
for (const k of STEPS) ASK[k] = (T) => stepPage(NODE[k], T);
// Maps, so a name from the address bar only ever reaches one of these.
const PAGES = new Map(Object.entries(ASK));
const HISTORY = new Map([["drafts", (d) => d.drafts], ["bots", (d) => d.bots]]);
const YARD_DRILLS = new Map([["gated", "gate"], ["queue", "desk"], ["store", "works"]]);

function stationCard(k) {
  const page = PAGES.get(k);
  if (typeof page === "function") return () => { const { T } = eventsNow(), dk = districtOf("station", k); return { title: B[k].name, html: page(T).join("") + districtLink(dk) }; };
  return () => {
    const o = B[k], { list, T } = eventsNow(), here = (e) => landOf(e) === k, dk = districtOf("station", k);
    const evs = list.filter((e) => here(e) && e.at <= T).reverse();
    const week = weekCount(list, T, here);
    const flows = Object.keys(STATION_OF).filter((f) => STATION_OF[f] === k);
    const all = [...state.runs.values()];
    const since = all.length ? Math.min(...all.map((r) => Date.parse(r.startedAt || r.at))) : T;
    const sections = [];
    const notes = [];
    if (WORKS.has(k)) {
      const batches = batchesOf(all.filter((r) => STATION_OF[r.flow] === k && Date.parse(r.at) <= T));
      const w = sig.works?.[k];
      const live = w?.running.length ? { on: true, text: "running now" } : batches[0] ? { text: `idle · last batch ${ago(T - batches[0].end)} ago` } : { text: "no runs yet" };
      sections.push(header({ kicker: DISTRICTS[dk].name, title: o.name, purpose: esc(PURPOSE[k] || ""), live, meta: flows.map((f) => `<span class="pg-flow">${esc(f)}</span>`).join("") }));
      if (!batches.length) {
        sections.push(strip([{ v: 0, label: `batches since ${day(since)}`, lead: true }]));
        sections.push(`<section class="pg-empty"><p>The floor's feed has no ${esc(flows.join(" or "))} runs since ${esc(when(since))}, so this page can't say when it last ran. The building lights up when a run record arrives.</p></section>`);
      } else {
        const seen = new Map(); for (const b of batches) for (const n of b.numbers) if (!seen.has(n)) seen.set(n, b);
        const failed = batches.filter((b) => !OK_RUN.has(b.state)).length;
        const secs = batches.map((b) => (b.end - b.start) / 1000).sort((a, c) => a - c);
        sections.push(strip([
          { v: seen.size, label: `items since ${day(since)}`, lead: true },
          { v: batches.length, label: batches.length === 1 ? "batch" : "batches" },
          { v: failed, label: "failed or degraded", bad: failed > 0 },
          { v: took(secs[Math.floor(secs.length / 2)]), label: "median batch" },
        ]));
        const items = [...seen.entries()].map(([n, b]) => itemOf(n, `${ago(T - b.end)} ago`));
        sections.push(groups({ title: "its items now, by label", note: "Runs don't record what they decided yet, so this groups the items by the labels they carry now.", groups: byType(items) }));
        const H = 3600e3, from = Math.floor(since / H) * H, n = Math.max(2, Math.ceil((T - from) / H));
        const buckets = Array.from({ length: Math.min(n, 72) }, (_, i) => ({ t: from + (n - Math.min(n, 72) + i) * H, v: 0 }));
        for (const b of batches) { const i = buckets.findIndex((x) => b.end >= x.t && b.end < x.t + H); if (i >= 0) buckets[i].v += b.numbers.length; }
        sections.push(vbars(buckets.map((x) => ({ v: x.v, label: new Date(x.t).toLocaleString([], { hour: "numeric" }) })), { title: `items per hour since ${when(since)}`, every: 6 }));
        sections.push(table({ title: "recent batches", closed: true, cols: ["state", "items", "took", "finished"], align: ["", "", "num", "num"], rows: batches.slice(0, 30).map((b) => [statusOf(b.state), b.numbers.slice(0, 8).map((n) => `<a href="${esc(GH_ITEM(n))}" target="_blank" rel="noopener">#${n}</a>`).join(" ") + (b.numbers.length > 8 ? ` +${b.numbers.length - 8}` : ""), took((b.end - b.start) / 1000), `${ago(T - b.end)} ago`]) }));
        notes.push(`Run records start ${esc(when(since))}; a usual range for runs needs 7 days of them.`);
        if (batches.some((b) => b.runs.length > 1)) notes.push(`${esc(flows.join(" and "))} run together on each batch, so each batch is one row.`);
      }
      if (evs.length) sections.push(timeline({ title: HERE[k] || "latest here", items: evs.slice(0, 8).map((e) => ({ when: `${ago(T - e.at)} ago`, what: `<a href="${esc(linkOf(e))}" target="_blank" rel="noopener">#${e.num}</a> ${esc(titleOf(e))} <span class="by">${esc(e.actor || "")}</span>` })) }));
    } else {
      const trend = rewind.active ? null : stationTrend(k, snap);
      sections.push(header({ kicker: DISTRICTS[dk].name, title: o.name, purpose: esc(PURPOSE[k] || o.sub || ""), live: evs[0] ? { text: `last one ${ago(T - evs[0].at)} ago` } : null }));
      const stats = trend
        ? [{ v: trend.now, label: trend.unit, lead: true, bad: trend.bad, note: `${trend.word && trend.word !== "within usual range" ? `${trend.word} · ` : ""}${trend.range}`, noteBad: trend.bad }]
        : [{ v: week.n, label: `${HERE[k] || "here"} ${week.partial ? sinceLabel(week).trim() : "this week"}`, lead: true }];
      if (evs[0]) stats.push({ v: ago(T - evs[0].at).replace(" ago", ""), label: "since the last one" });
      sections.push(strip(stats));
      const uniq = []; const got = new Set(); for (const e of evs) if (e.num && !got.has(e.num)) { got.add(e.num); uniq.push(e); }
      if (k === "labeler") {
        const byLabel = new Map(); for (const e of evs) { const l = e.label || "a label"; if (!byLabel.has(l)) byLabel.set(l, { name: l, color: ({ bug: "#e8743f", enhancement: "#3fb8a8", feature: "#3fb8a8", documentation: "#b49be8" })[l] || "#d8c08a", items: [] }); byLabel.get(l).items.push(eventItem(e, T)); }
        sections.push(groups({ title: "labels it applied", groups: [...byLabel.values()].sort((a, b) => b.items.length - a.items.length) }));
      } else if (uniq.length) {
        const prs = uniq.filter((e) => e.pr), iss = uniq.filter((e) => !e.pr);
        sections.push(groups({ title: "what landed here", groups: [{ name: "PRs", color: "#5b8fe0", items: prs.map((e) => eventItem(e, T)) }, { name: "issues", color: "#e8743f", items: iss.map((e) => eventItem(e, T)) }].filter((g) => g.items.length) }));
      }
      if (trend?.chart) sections.push(chartBand({ title: "last 90 days", svg: trend.chart, caption: chartCaption }));
      if (evs.length) notes.push(`Items come from the latest ${list.length} events, since ${esc(day(list[0]?.at || T))}.`);
    }
    sections.push(foot(notes));
    return { title: o.name, html: sections.join("") + districtLink(dk) };
  };
}
function itemCard(x, yardKey) {
  return () => {
    const { list, T } = eventsNow(), mine = list.filter((e) => e.num === x.number && e.at <= T).reverse();
    const idle = T - x.updated, stale = idle > STALE_DAYS * DAY;
    const chips = (x.labels.length ? x.labels : ["unlabeled"]).map((l) => `<span class="pg-chip" style="--c:${({ bug: "#e8743f", enhancement: "#3fb8a8", feature: "#3fb8a8", documentation: "#b49be8", unlabeled: "#efe3cf" })[l] || "#d8c08a"}"><i></i>${esc(l)}</span>`).join("");
    const sections = [
      header({ kicker: Y[yardKey]?.name || "", title: `#${x.number} ${x.title}`, purpose: `${x.pr ? (x.draft ? "Draft PR" : "PR") : "Issue"}${x.author ? ` by ${esc(x.author)}` : ""}`, meta: `${chips}<a class="pg-gh" href="${esc(x.url)}" target="_blank" rel="noopener">open on GitHub ↗</a>` }),
      strip([{ v: `${days(T - x.created)}d`, label: "open", lead: true }, { v: `${days(idle)}d`, label: "since last activity", bad: stale, note: stale ? "untouched 30d+" : "", noteBad: stale }]),
      timeline({ title: "on the floor", items: mine.slice(0, 12).map((e) => ({ when: `${ago(T - e.at)} ago`, what: `${esc(e.actor || "")} ${esc(verbOf(e))}${e.label ? ` <span class="pg-chip" style="--c:#d8c08a"><i></i>${esc(e.label)}</span>` : ""}` })) }),
      foot([mine.length ? `From the latest ${list.length} floor events.` : `No floor events for #${x.number} in the latest ${list.length}.`]),
    ];
    return { title: `#${x.number}`, html: sections.join("") + districtLink(districtOf("yard", yardKey)) };
  };
}
function yardCard(k) {
  return () => {
    const now = snap?.now || Date.now(), items = (snap?.[k] || []).slice().sort((a, b) => a.created - b.created);
    const ages = items.map((x) => (now - x.created) / DAY).sort((a, b) => a - b);
    const stale = items.filter((x) => now - x.updated > STALE_DAYS * DAY).length;
    const dk = districtOf("yard", k);
    const sections = [
      header({ kicker: DISTRICTS[dk].name, title: Y[k].name, purpose: esc(YARD_PURPOSE[k] || "") }),
      strip([{ v: items.length, label: "open now", lead: true }, { v: items[0] ? `${days(now - items[0].created)}d` : "–", label: "oldest" }, { v: ages.length ? `${Math.round(ages[Math.floor(ages.length / 2)])}d` : "–", label: "median age" }, { v: stale, label: "untouched 30d+", bad: stale > 0 }]),
      (() => { const f = HISTORY.get(k); if (typeof f !== "function") return ""; const D = (state.days || []).filter((d) => Number.isFinite(f(d))).slice(-84), wk = []; for (let i = D.length - 1; i >= 0; i -= 7) wk.unshift({ t: Date.parse(`${D[i].day}T12:00:00Z`), v: f(D[i]) }); return vbars(wk.map((w) => ({ v: w.v, label: new Date(w.t).toLocaleDateString([], { month: "short", day: "numeric" }), color: "#9db9e6" })), { title: "open at the end of each week, from the daily records", every: 3 }); })(),
      groups({ title: "by label", groups: byType(items.map((x) => ({ n: x.number, title: x.title, url: x.url, labels: x.labels, meta: `${days(now - x.created)}d` }))) }),
      table({ title: "all, oldest first", cols: ["#", "title", "author", "open", "idle"], align: ["", "", "", "num", "num"], rows: items.map((x) => [`<a href="${esc(x.url)}" target="_blank" rel="noopener">#${x.number}</a>`, `<span class="t">${esc(x.title)}</span>`, esc(x.author || ""), `${days(now - x.created)}d`, `${days(now - x.updated)}d`]) }),
    ];
    return { title: Y[k].name, html: sections.join("") + districtLink(dk) };
  };
}
const days = (ms) => Math.max(0, Math.floor(ms / DAY));
// Each building, yard and crate opens its own panel; a district sign opens its
// district's numbers; a tap on bare floor opens nothing and closes any panel.
// the view before the first page opened, so closing returns to it exactly
let prior = null;
function drill(kind, key, focus = null) {
  const dk = kind === "district" ? key : districtOf(kind, key);
  const d = DISTRICTS[dk]; if (!d) return;
  if (!drilled()) prior = { x: view.focus.x, z: view.focus.z, zoom: view.want };
  showTip(null);
  if (focus) openCard(`item:${focus.number}`, itemCard(focus, key));
  else if (kind === "station") openCard(`station:${key}`, stationCard(key));
  else if (kind === "yard" && YARD_DRILLS.has(key)) openDrill(YARD_DRILLS.get(key), snap);
  else if (kind === "yard") openCard(`yard:${key}`, yardCard(key));
  else openDrill(dk, snap);
  const [x0, z0, x1, z1] = d.rects[0];
  const o = kind === "yard" ? Y[key] : kind === "station" ? B[key] : null;
  view.focus.set(o ? o.x : (x0 + x1) / 2, 0, o ? o.z : (z0 + z1) / 2);
  const span = Math.max(x1 - x0, (z1 - z0) * 0.6);
  view.want = o ? (portrait ? 2.6 : 2.1) : Math.min(portrait ? 2.6 : 2.2, Math.max(1.15, 34 / span));
  view.touchedAt = performance.now();
  project();
}
document.addEventListener("drill:pick", (e) => (e.detail === "gate" ? drill("yard", "gated") : drill("district", e.detail)));
document.addEventListener("drill:close", () => {
  resetGesture();
  if (prior) { view.focus.x = prior.x; view.focus.z = prior.z; view.want = prior.zoom; prior = null; }
  else view.want = overview ? 1 : closeZoom();
  view.touchedAt = performance.now();
  project();
});
canvas.addEventListener("click", (e) => {
  if (dragged > 6) return;
  const sg = signAt(e.clientX, e.clientY);
  if (sg) return drill(sg.kind, sg.key);
  const c = pick(e.clientX, e.clientY);
  if (c) return drill("yard", Object.keys(Y).find((k) => Y[k] === c.yard), c.item);
  const st = pickStation(e.clientX, e.clientY);
  if (st) return drill("station", st);
  if (drilled()) closeDrill();
});

// ---------- boot ----------


async function guarded(fn) {
  try { const out = await fn(); state.error = ""; return out ?? true; }
  catch (err) { state.error = err.message || "offline"; console.warn("[floor]", err); return null; }
}

frame();
// The first render compiles every shader and holds the main thread, so it waits
// until the HUD has painted the snapshot (or 1.5s, if the feed is slow).
let rendering = false;
const startRendering = () => { if (!rendering) { rendering = true; requestAnimationFrame(tick); } };
setTimeout(startRendering, 1500);
(async () => {
  for (let wait = 5e3; !(await guarded(loadFeed)); wait = Math.min(60e3, wait * 2)) {
    hud();
    await new Promise((r) => setTimeout(r, wait));
  }
  refresh();
  document.body.dataset.ready = "1";
  // ?d= reopens a page: a district key, or station:, yard: or item: and its key
  const [dk, dv] = (new URLSearchParams(location.search).get("d") || "").split(":");
  if (dk === "station" && B[dv]) drill("station", dv);
  else if (dk === "yard" && Y[dv]) drill("yard", dv);
  else if (dk === "item") { const yk = Object.keys(Y).find((k) => (snap?.[k] || []).some((x) => String(x.number) === dv)); if (yk) drill("yard", yk, snap[yk].find((x) => String(x.number) === dv)); }
  else if (dk) document.dispatchEvent(new CustomEvent("drill:pick", { detail: dk }));
  measureHud();
  requestAnimationFrame(() => setTimeout(startRendering, 0));
  // while rewound, live events are kept (the feed stores them) and shown on return
  listen({ onEvent: (e) => { if (rewind.active) return; spawn(e); showLive(e); hud(); }, onSnapshot: refresh, onSignal: readSignals, onStatus: hud,
    // the floor is built once, so a plan with a new shape needs a fresh page; not while a page is open
    onPlan: (rec) => { const next = readPlan(rec); if (next && next.shape !== PLAN.shape) (function reload() { drilled() || rewind.active ? setTimeout(reload, 5e3) : location.reload(); })(); } });
  // a jump in time clears whatever was riding the belts at the old moment
  const clearBelts = () => { for (const f of flying) f.tag?.remove(); flying = []; };
  initRewind({ refresh, paint: hud, event: (e) => { spawn(e); hud(); }, day: spawnDay, clear: clearBelts });
  setInterval(hud, 10e3);
  if (!rewind.active && !new URLSearchParams(location.search).get("d")) openHistory();
})();
